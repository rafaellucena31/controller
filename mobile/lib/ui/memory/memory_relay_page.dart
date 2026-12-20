// «Relay das memórias»: por onde o hub publica e lê as memórias partilhadas
// (memrelay.tsx). Vale para o hub inteiro, em todas as instâncias.
//
// Guardar faz-se em dois passos, obrigatórios no hub: primeiro uma
// pré-visualização (quantos conectores mudam de endereço e a revisão), depois
// a confirmação com essa revisão.

import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../api/memory_models.dart';
import '../../core/agent_client.dart';
import '../common.dart';
import 'mem_common.dart';

final _linkPattern =
    RegExp(r'^https://[^/?#]+/m/([a-f0-9]{32})#([\w-]{43})(?:&pin=[a-f\d]{64})?$', caseSensitive: false);

/// Reescreve um link original com o endereço e o pin em uso do conector.
/// Tudo local: o segredo (a seguir ao #) nunca sai da app. Lança com o texto
/// a mostrar se o link não servir.
String rewriteMemoryLink(String original, List<Connector> connectors) {
  final m = _linkPattern.firstMatch(original.trim());
  if (m == null) throw AgentException('Cola o link original completo, incluindo o segredo a seguir ao #.');
  final id = m[1]!.toLowerCase();
  for (final c in connectors) {
    if (c.id == id && !c.revoking && !c.revoked) {
      return '${c.relay}/m/${c.id}#${m[2]}${c.pin.isEmpty ? '' : '&pin=${c.pin}'}';
    }
  }
  throw AgentException('Esta instância não tem um conector ativo com esse ID.');
}

class MemoryRelayPage extends StatefulWidget {
  const MemoryRelayPage({super.key});

  @override
  State<MemoryRelayPage> createState() => _MemoryRelayPageState();
}

class _MemoryRelayPageState extends State<MemoryRelayPage> {
  MemoryRelayInfo? _info;
  String _loadError = '';
  final _url = TextEditingController();
  final _token = TextEditingController();
  final _pin = TextEditingController();
  final _link = TextEditingController();
  bool _busy = false;
  String _error = '';
  String _message = '';

  /// O resultado de «Atualizar um link», mostrado junto desse campo.
  String _linkError = '';
  String _linkMessage = '';
  Timer? _timer;

  @override
  void initState() {
    super.initState();
    _load();
  }

  @override
  void dispose() {
    _timer?.cancel();
    _url.dispose();
    _token.dispose();
    _pin.dispose();
    _link.dispose();
    super.dispose();
  }

  Future<void> _load() async {
    try {
      final r = await memApi(context).relay();
      if (mounted) _show(r);
    } catch (e) {
      if (mounted) setState(() => _loadError = errorText(e));
    }
  }

  void _show(MemoryRelayInfo r) {
    setState(() {
      _info = r;
      _loadError = '';
      _url.text = r.url;
      _pin.text = r.pin;
      _token.clear();
      _link.clear();
    });
    _watchPending();
  }

  /// Enquanto houver limpezas por confirmar no relay anterior, pergunta de 15
  /// em 15 segundos se já acabaram.
  void _watchPending() {
    _timer?.cancel();
    if ((_info?.pending ?? 0) <= 0) return;
    _timer = Timer.periodic(const Duration(seconds: 15), (_) async {
      if (_busy) return;
      try {
        final r = await memApi(context).relay();
        if (!mounted || _info == null) return;
        setState(() => _info = _info!.withPending(r.pending));
        if (r.pending <= 0) _timer?.cancel();
      } catch (_) {
        // O aviso fica até o hub confirmar a limpeza.
      }
    });
  }

  void _edited() => setState(() {
        _message = _error = _linkMessage = _linkError = '';
      });

  /// [rooms] = voltar ao relay das salas (url vazio).
  Future<void> _save(bool rooms) async {
    final api = memApi(context);
    final url = rooms ? '' : _url.text.trim();
    final pin = _pin.text.trim();
    final token = _token.text;
    setState(() {
      _busy = true;
      _error = _message = _linkError = _linkMessage = '';
    });
    try {
      final pre = await api.relayPreview(url: url, token: token, pin: pin);
      if (pre.moving > 0) {
        if (!mounted) return;
        final change = pre.moving == 1 ? '1 conector vai mudar' : '${pre.moving} conectores vão mudar';
        final ok = await confirm(
          context,
          title: 'Mudar para ${url.isEmpty ? 'o relay das salas' : url}?',
          message: '$change de endereço ou de pin neste hub. Quem consome estas memórias precisa do novo link. '
              'A password mantém-se.\n\nGuarda os links originais para os atualizares aqui.',
          ok: 'Mudar',
        );
        if (!ok) return;
      }
      // O hub fala com o relay: pode levar até dois minutos, sem tempo limite aqui.
      final r = await api.relayCommit(url: url, token: token, pin: pin, revision: pre.revision);
      if (!mounted) return;
      _show(r);
      setState(
          () => _message = pre.moving > 0 ? 'Guardado. O hub vai voltar a publicar as memórias.' : 'Guardado no hub.');
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// «Atualizar um link»: o hub só dá o destino (endereço e pin); o segredo do
  /// link original fica aqui e vai direto para a área de transferência.
  Future<void> _copyLink() async {
    final api = memApi(context);
    setState(() {
      _busy = true;
      _error = _message = _linkError = _linkMessage = '';
    });
    try {
      final link = rewriteMemoryLink(_link.text, await api.connectors());
      await Clipboard.setData(ClipboardData(text: link));
      if (!mounted) return;
      setState(() {
        _link.clear();
        _linkMessage = 'Link copiado. O segredo foi mantido sem verificação. Quem já usa esta memória tem de remover a '
            'memória externa antiga antes de adicionar o novo link. A password mantém-se.';
      });
    } catch (e) {
      if (mounted) setState(() => _linkError = errorText(e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final info = _info;
    return Scaffold(
      appBar: AppBar(title: const Text('Relay das memórias')),
      body: MemTheme(
        child: !app.connected
            ? const EmptyState(icon: Icons.cloud_off_outlined, text: 'Sem ligação ao hub.')
            : RefreshIndicator(
                onRefresh: _load,
                child: ListView(
                  physics: const AlwaysScrollableScrollPhysics(),
                  padding: const EdgeInsets.all(16),
                  children: info == null
                      ? [if (_loadError.isNotEmpty) Banner2(_loadError) else const Waiting('A ler as definições do hub…')]
                      : _form(info),
                ),
              ),
      ),
    );
  }

  List<Widget> _form(MemoryRelayInfo info) => [
        if (info.unreadable)
          const Banner2(
              'Configuração ilegível. A publicação está parada. Guarda uma nova configuração para reparar. O hub vai conservar uma cópia do ficheiro anterior.',
              kind: 'warn')
        else
          Text.rich(TextSpan(children: [
            const TextSpan(text: 'Relay em uso — '),
            TextSpan(
                text: info.own ? 'próprio' : (info.rooms ? 'o das salas' : 'nenhum'),
                style: const TextStyle(fontWeight: FontWeight.w700)),
          ])),
        if (info.pending > 0)
          Banner2(
              'Há ${info.pending == 1 ? 'uma limpeza' : '${info.pending} limpezas'} por confirmar no relay anterior.',
              kind: 'warn'),
        const Hint(
            'Vale para todo o hub, em todas as instâncias. O hub liga-se diretamente ao relay por um túnel cifrado, sem proxy.',
            padding: EdgeInsets.symmetric(vertical: 10)),
        TextField(
          controller: _url,
          enabled: !_busy,
          autocorrect: false,
          keyboardType: TextInputType.url,
          decoration: const InputDecoration(labelText: 'Endereço do relay', hintText: 'wss://relay.exemplo'),
          onChanged: (_) => _edited(),
        ),
        const SizedBox(height: 12),
        TextField(
          controller: _token,
          enabled: !_busy,
          obscureText: true,
          autocorrect: false,
          enableSuggestions: false,
          decoration: InputDecoration(
            labelText: 'Token do relay',
            hintText: info.hasToken ? 'Deixa vazio para manter o token atual' : 'Por definir',
          ),
          onChanged: (_) => _edited(),
        ),
        const SizedBox(height: 12),
        TextField(
          controller: _pin,
          enabled: !_busy,
          autocorrect: false,
          decoration: const InputDecoration(labelText: 'Pin do certificado (SHA-256, opcional)'),
          onChanged: (_) => _edited(),
        ),
        if (!info.rooms) const Hint('Este hub não tem relay das salas. Sem relay próprio, não pode partilhar memórias.'),
        if (_error.isNotEmpty) Banner2(_error),
        if (_busy) const Waiting('A comunicar com o hub…') else if (_message.isNotEmpty) Banner2(_message, kind: 'info'),
        ButtonRow([
          OutlinedButton(
            // Só faz sentido com um relay próprio em uso, e nunca deixando conectores sem relay.
            onPressed: _busy || (!info.own && !info.unreadable) || (!info.rooms && info.connectors > 0)
                ? null
                : () => _save(true),
            child: const Text('Usar o relay das salas'),
          ),
          FilledButton(
            onPressed: _busy || _url.text.trim().isEmpty ? null : () => _save(false),
            child: const Text('Guardar'),
          ),
        ]),
        if (!info.unreadable && info.connectors > 0) ...[
          const Padding(
            padding: EdgeInsets.only(top: 20, bottom: 2),
            child: Text('Atualizar um link', style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700)),
          ),
          const Hint(
              'Cola um link desta instância para o copiar com o endereço e o pin em uso. A app não envia o segredo do link ao hub.'),
          const SizedBox(height: 6),
          TextField(
            controller: _link,
            enabled: !_busy,
            obscureText: true,
            autocorrect: false,
            enableSuggestions: false,
            decoration: const InputDecoration(labelText: 'Link original'),
            onChanged: (_) => _edited(),
            onSubmitted: (_) => _copyLink(),
          ),
          ButtonRow([
            OutlinedButton(
              onPressed: _busy || _link.text.trim().isEmpty ? null : _copyLink,
              child: const Text('Copiar link atualizado'),
            ),
          ]),
          if (_linkError.isNotEmpty) Banner2(_linkError),
          if (_linkMessage.isNotEmpty) Banner2(_linkMessage, kind: 'info'),
        ],
      ];
}
