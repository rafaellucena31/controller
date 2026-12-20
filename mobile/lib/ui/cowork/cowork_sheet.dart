// A folha de coworking de uma conversa: os links dela e o formulário para
// criar outro. O link e a password abrem a conversa no browser de outra
// pessoa; quem trata de tudo é o hub.
//
// A password de um link acabado de criar só vive no estado desta folha: o hub
// guarda apenas a chave derivada, por isso é aqui o único sítio onde se vê.
// Ao fechar a folha desaparece. Nunca é guardada nem escrita em registos.

import 'dart:math';

import 'package:flutter/material.dart';

import '../../api/models.dart';
import '../common.dart';
import '../theme.dart';
import 'share_tile.dart';

/// O mínimo que o hub aceita (MinSharePassword).
const minSharePassword = 8;

/// Password fácil de ditar: sem letras que se confundem (0/O, 1/l/I).
String suggestPassword([Random? random]) {
  const abc = 'abcdefghjkmnpqrstuvwxyz23456789';
  final r = random ?? Random.secure();
  final s = List.generate(16, (_) => abc[r.nextInt(abc.length)]).join();
  return '${s.substring(0, 4)}-${s.substring(4, 8)}-${s.substring(8, 12)}-${s.substring(12)}';
}

class CoworkSheet extends StatefulWidget {
  final Session session;
  const CoworkSheet({super.key, required this.session});

  @override
  State<CoworkSheet> createState() => _CoworkSheetState();
}

class _CoworkSheetState extends State<CoworkSheet> {
  /// id do link → a password com que foi criado nesta folha.
  final Map<String, String> _fresh = {};

  /// Links criados aqui que o cowork.watch ainda não trouxe (a resposta do
  /// create pode chegar antes da lista nova), com a lista que havia nessa altura.
  final Map<String, (Share, ShareList?)> _unlisted = {};
  bool _another = false;

  void _onCreated(Share s, String password) {
    setState(() {
      _fresh[s.id] = password;
      _unlisted[s.id] = (s, AppScope.read(context).cowork);
      _another = false;
    });
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final list = app.cowork;
    final session = widget.session;
    final title = app.session(session.id)?.title ?? session.title;

    final listed = list?.ofSession(session.id) ?? const <Share>[];
    // Mal chega uma lista nova manda ela: o link criado aqui ou vem lá, ou já
    // foi revogado.
    _unlisted.removeWhere((id, v) => !identical(v.$2, list) || listed.any((s) => s.id == id));
    final mine = [...listed, for (final v in _unlisted.values) v.$1];

    final List<Widget> body;
    if (!app.connected) {
      body = const [EmptyState(icon: Icons.cloud_off_outlined, text: 'Sem ligação ao hub.')];
    } else if (list == null) {
      body = const [EmptyState(icon: Icons.groups_outlined, text: 'Este hub não tem coworking.')];
    } else {
      body = [
        Text(
          'Um link secreto que abre «${title.isEmpty ? 'esta conversa' : title}» noutro computador ou no telemóvel. '
          'A página abre em branco: quem o recebe mantém Shift+A (ou um dedo no ecrã) durante 5 segundos e escreve '
          'a password. Não tem prazo: vale até o revogares.',
          style: TextStyle(color: p.muted, fontSize: 13, height: 1.4),
        ),
        const SizedBox(height: 12),
        for (final s in mine)
          Padding(
            padding: const EdgeInsets.only(bottom: 10),
            child: ShareTile(key: ValueKey(s.id), share: s, password: _fresh[s.id]),
          ),
        if (!list.enabled)
          const Banner2('Este hub não está ligado a um relay: não há por onde abrir um link novo.', kind: 'warn')
        else if (mine.isEmpty || _another)
          CreateLinkForm(session: session.id, onCreated: _onCreated)
        else
          Align(
            alignment: Alignment.centerLeft,
            child: TextButton.icon(
              style: TextButton.styleFrom(minimumSize: const Size(44, 44)),
              onPressed: () => setState(() => _another = true),
              icon: const Icon(Icons.add_link, size: 18),
              label: const Text('Criar outro link para esta conversa'),
            ),
          ),
      ];
    }

    // Um Scaffold próprio: os avisos («Link copiado.», erros) têm de aparecer
    // por cima da folha, e não no ecrã que ficou por baixo dela.
    return ScaffoldMessenger(
      child: Scaffold(
        backgroundColor: Colors.transparent,
        body: Column(children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 4, 4, 4),
            child: Row(children: [
              Icon(Icons.groups_outlined, color: p.muted),
              const SizedBox(width: 10),
              Expanded(
                child: Text('Coworking', style: TextStyle(color: p.text, fontSize: 17, fontWeight: FontWeight.w600)),
              ),
              IconButton(
                tooltip: 'Fechar',
                onPressed: () => Navigator.maybePop(context),
                icon: const Icon(Icons.close),
              ),
            ]),
          ),
          Expanded(
            // São poucas peças: uma coluna inteira, para o teclado poder
            // trazer à vista qualquer campo.
            child: SingleChildScrollView(
              padding: const EdgeInsets.fromLTRB(16, 4, 16, 20),
              child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: body),
            ),
          ),
        ]),
      ),
    );
  }
}

/// O formulário «Criar link»: password, nível e memória.
class CreateLinkForm extends StatefulWidget {
  final String session;

  /// O link criado e a password que o abre (só para mostrar uma vez).
  final void Function(Share share, String password) onCreated;

  const CreateLinkForm({super.key, required this.session, required this.onCreated});

  @override
  State<CreateLinkForm> createState() => _CreateLinkFormState();
}

class _CreateLinkFormState extends State<CreateLinkForm> {
  final _password = TextEditingController(text: suggestPassword());
  String _level = 'full';
  bool _memory = false;
  bool _busy = false;

  @override
  void dispose() {
    _password.dispose();
    super.dispose();
  }

  // O hub conta runas, não unidades UTF-16.
  bool get _longEnough => _password.text.runes.length >= minSharePassword;

  Future<void> _create() async {
    if (_busy || !_longEnough) return;
    final api = AppScope.read(context).api;
    if (api == null) {
      showError(context, 'Sem ligação ao hub.');
      return;
    }
    final password = _password.text;
    setState(() => _busy = true);
    try {
      // Só isto segue: sem root, scope, modelo nem esforço. Esta app não tem
      // ferramentas de máquina para dar ao link (ver share_tile.dart).
      final s = await api.createShare(
        session: widget.session,
        password: password,
        level: _level,
        memoryWrite: _level == 'full' && _memory,
      );
      if (!mounted) return;
      _password.text = suggestPassword();
      widget.onCreated(s, password);
    } catch (e) {
      if (mounted) showError(context, e);
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final small = TextStyle(color: p.muted, fontSize: 12, height: 1.35);
    return Card(
      child: Padding(
        padding: const EdgeInsets.fromLTRB(14, 14, 14, 14),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          TextField(
            controller: _password,
            enabled: !_busy,
            autocorrect: false,
            enableSuggestions: false,
            // Teclado de password visível: não aprende nem sugere o que se escreve.
            keyboardType: TextInputType.visiblePassword,
            style: const TextStyle(fontFamily: 'monospace', fontSize: 15),
            onChanged: (_) => setState(() {}),
            onSubmitted: (_) => _create(),
            decoration: InputDecoration(
              labelText: 'Password do link',
              helperText: _longEnough ? 'Pelo menos $minSharePassword caracteres.' : null,
              errorText: _longEnough ? null : 'Pelo menos $minSharePassword caracteres.',
              suffixIcon: IconButton(
                tooltip: 'Gerar outra',
                onPressed: _busy ? null : () => setState(() => _password.text = suggestPassword()),
                icon: const Icon(Icons.refresh),
              ),
            ),
          ),
          const SizedBox(height: 6),
          RadioGroup<String>(
            groupValue: _level,
            onChanged: (v) {
              if (!_busy && v != null) setState(() => _level = v);
            },
            child: const Column(children: [
              RadioListTile<String>(
                value: 'full',
                contentPadding: EdgeInsets.zero,
                title: Text('Acesso completo'),
                subtitle: Text('Conversar, e mexer em ficheiros e comandos do computador que servir o link.'),
              ),
              RadioListTile<String>(
                value: 'view',
                contentPadding: EdgeInsets.zero,
                title: Text('Só ver a conversa'),
              ),
            ]),
          ),
          if (_level == 'full')
            CheckboxListTile(
              value: _memory,
              onChanged: _busy ? null : (v) => setState(() => _memory = v == true),
              contentPadding: EdgeInsets.zero,
              controlAffinity: ListTileControlAffinity.leading,
              title: const Text('Pode corrigir a memória'),
              subtitle: const Text('O que o convidado pedir grava na memória como tu (para alguém de confiança, como um '
                  'chefe). Sem isto, lê a memória toda e o que pedir para guardar fica em «Por rever».'),
            ),
          const SizedBox(height: 6),
          Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
            Padding(
              padding: const EdgeInsets.only(top: 1, right: 6),
              child: Icon(Icons.info_outline, size: 14, color: p.muted),
            ),
            Expanded(
              child: Text(
                  'Esta app não dá ferramentas ao link: ele só mexe em ficheiros e comandos enquanto um COMPILOT '
                  'do computador desta instância estiver ligado.',
                  style: small),
            ),
          ]),
          const SizedBox(height: 12),
          SizedBox(
            width: double.infinity,
            child: FilledButton(
              style: FilledButton.styleFrom(minimumSize: const Size(44, 46)),
              onPressed: _busy || !_longEnough ? null : _create,
              child: Text(_busy ? 'A criar…' : 'Criar link'),
            ),
          ),
        ]),
      ),
    );
  }
}
