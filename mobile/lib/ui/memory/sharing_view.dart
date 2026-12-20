// «Partilha»: os conectores da instância — o lado que publica a memória para
// outros a lerem (memconnectors.tsx, Sharing e NewConnector). A app só recebe
// vistas do hub, salvo o link e a password que memory.conn.create devolve uma
// única vez.

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../common.dart';
import '../theme.dart';
import 'mem_common.dart';
import 'memory_relay_page.dart';

const _relayHelp = 'Consulta Definições → Relay das memórias.';

String connectorStateLabel(Connector c) {
  if (c.revoked) return 'Revogado';
  if (c.revoking) return c.halted ? 'A revogar · parado' : 'A revogar · por confirmar';
  if (c.halted) return 'Parado';
  if (c.pending) return 'Por confirmar';
  if (c.state == 'registering') return 'A registar';
  if (c.state == 'registered') return 'Registado · a aguardar publicação';
  return c.published == null ? 'Publicado' : 'Publicado em ${fmtDateTime(c.published)}';
}

String connectorCoverage(Connector c) => [
      if (c.all)
        'Todos os projetos, incluindo os futuros'
      else
        for (final p in c.projects) p.name.isEmpty ? 'Projeto apagado' : p.name,
      if (c.company) 'Empresa',
    ].join(' · ');

class SharingView extends StatefulWidget {
  const SharingView({super.key});

  @override
  State<SharingView> createState() => _SharingViewState();
}

class _SharingViewState extends State<SharingView> with MemLoader {
  List<Connector> _list = const [];
  MemoryRelayInfo? _relay;

  @override
  Future<void> fetch() async {
    final api = memApi(context);
    // Um erro nas definições do relay não deve esconder a lista da instância.
    Object? relayError;
    final relay = api.relay().then<MemoryRelayInfo?>((v) => v, onError: (Object e) {
      relayError = e;
      return null;
    });
    final list = await api.connectors();
    _relay = await relay;
    _list = list;
    if (relayError != null) throw relayError!;
  }

  Future<void> _new() async {
    await pushDetail<void>(context, (_) => const NewConnectorPage());
    if (mounted) reload();
  }

  Future<void> _sync(Connector c) async {
    final api = memApi(context);
    if (await act(() => api.connSync(c.id)) && mounted) {
      showInfo(context, 'Sincronização pedida. Atualiza a lista para ver o resultado.');
    }
  }

  Future<void> _revoke(Connector c) async {
    if (!await confirm(context,
        title: 'Revogar «${c.name}»?',
        message: 'É definitivo. Quem já descarregou notas mantém a sua cópia.',
        ok: 'Revogar',
        danger: true)) {
      return;
    }
    if (!mounted) return;
    final api = memApi(context);
    var revoked = true;
    final ok = await act(() async => revoked = (await api.connRevoke(c.id)).revoked);
    if (ok && !revoked && mounted) showInfo(context, 'O relay ainda não confirmou a revogação.');
  }

  Future<void> _delete(Connector c) async {
    if (!await confirm(context,
        title: 'Apagar o registo local do conector revogado «${c.name}»?', ok: 'Apagar', danger: true)) {
      return;
    }
    if (!mounted) return;
    final api = memApi(context);
    await act(() => api.connDelete(c.id));
  }

  Future<void> _held(Connector c) async {
    await pushDetail<void>(context, (_) => HeldNotesPage(connector: c));
    if (mounted) reload();
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final ready = _relay?.usable ?? false;
    return MemList(onRefresh: reload, children: [
      ButtonRow([
        OutlinedButton(onPressed: busy ? null : reload, child: const Text('Atualizar lista')),
        FilledButton(onPressed: busy || !ready ? null : _new, child: const Text('Novo conector')),
      ]),
      ...loadErrorBanner,
      if (loaded && !ready)
        Banner2(
          'Não foi possível confirmar um relay utilizável para partilhar memórias. $_relayHelp',
          kind: 'warn',
          action: TextButton(
            onPressed: () async {
              await Navigator.of(context).push(MaterialPageRoute<void>(builder: (_) => const MemoryRelayPage()));
              if (mounted) reload();
            },
            child: const Text('Abrir'),
          ),
        ),
      const SizedBox(height: 6),
      if (!loaded)
        const Waiting()
      else if (_list.isEmpty && loadError.isEmpty)
        const Hint('Ainda não há conectores nesta instância.'),
      for (final c in _list)
        MemCard(key: ValueKey(c.id), children: [
          Text(c.name, style: const TextStyle(fontWeight: FontWeight.w700, fontSize: 15)),
          const SizedBox(height: 2),
          Text(connectorCoverage(c), style: TextStyle(color: p.text, fontSize: 13.5, height: 1.35)),
          Hint('${connectorStateLabel(c)} · ${c.relay}'),
          if (c.error.isNotEmpty) Banner2(c.error, kind: 'warn'),
          ButtonRow([
            if (c.revoked)
              OutlinedButton(
                style: OutlinedButton.styleFrom(foregroundColor: p.bad),
                onPressed: busy ? null : () => _delete(c),
                child: const Text('Apagar'),
              )
            else ...[
              OutlinedButton(onPressed: busy ? null : () => _sync(c), child: const Text('Sincronizar agora')),
              if (!c.revoking) ...[
                OutlinedButton(onPressed: busy ? null : () => _held(c), child: const Text('Notas retidas')),
                OutlinedButton(
                  style: OutlinedButton.styleFrom(foregroundColor: p.bad),
                  onPressed: busy ? null : () => _revoke(c),
                  child: const Text('Revogar'),
                ),
              ],
            ],
          ]),
        ]),
    ]);
  }
}

/// As notas que um conector não envia, e a autorização para as enviar mesmo assim.
class HeldNotesPage extends StatefulWidget {
  final Connector connector;
  const HeldNotesPage({super.key, required this.connector});

  @override
  State<HeldNotesPage> createState() => _HeldNotesPageState();
}

class _HeldNotesPageState extends State<HeldNotesPage> with MemLoader {
  List<HeldNote> _notes = const [];

  @override
  Future<void> fetch() async => _notes = await memApi(context).connHeld(widget.connector.id);

  Future<void> _toggle(HeldNote n) async {
    final c = widget.connector;
    if (!n.allowed &&
        !await confirm(context,
            title: 'Enviar «${n.name}» mesmo assim?',
            message: 'A nota ${n.reason}. Quem tiver acesso a «${c.name}» poderá ler esta versão.',
            ok: 'Enviar mesmo assim')) {
      return;
    }
    if (!mounted) return;
    final api = memApi(context);
    // A resposta já traz a lista atualizada: não é preciso voltar a pedi-la.
    await act(() async {
      final held = await api.connAllow(c.id, n, !n.allowed);
      if (mounted) setState(() => _notes = held);
    }, refresh: false);
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Scaffold(
      appBar: AppBar(title: Text('Notas retidas · ${widget.connector.name}')),
      body: MemList(onRefresh: reload, children: [
        ...loadErrorBanner,
        if (!loaded) const Waiting() else if (_notes.isEmpty && loadError.isEmpty) const Hint('Não há notas retidas.'),
        for (final n in _notes)
          MemCard(key: ValueKey('${n.project}/${n.name}'), children: [
            HeadWrap([
              Text(n.projectName, style: TextStyle(color: p.muted, fontSize: 13)),
              NoteName(n.name),
            ]),
            const SizedBox(height: 4),
            Text(n.reason, style: TextStyle(color: p.text, fontSize: 13.5, height: 1.35)),
            if (n.allowed) const Hint('Envio autorizado para esta versão.'),
            ButtonRow([
              OutlinedButton(
                onPressed: busy ? null : () => _toggle(n),
                child: Text(n.allowed ? 'Voltar a reter' : 'Enviar mesmo assim'),
              ),
            ]),
          ]),
      ]),
    );
  }
}

/// «Novo conector»: escolher o que partilhar, pré-visualizar e criar. No fim
/// mostra o link e a password, que o hub não volta a dar.
class NewConnectorPage extends StatefulWidget {
  const NewConnectorPage({super.key});

  @override
  State<NewConnectorPage> createState() => _NewConnectorPageState();
}

class _NewConnectorPageState extends State<NewConnectorPage> {
  final _name = TextEditingController();
  final _password = TextEditingController();
  bool _all = false;
  final Set<String> _projects = {};
  bool _company = false;
  ConnPreview? _preview;

  /// O link e a password do conector criado ficam só aqui, no estado deste
  /// ecrã: nunca são guardados no dispositivo nem escritos em registos, e
  /// desaparecem quando o ecrã fecha.
  ConnCreated? _created;
  bool _busy = false;
  String _error = '';

  @override
  void dispose() {
    _name.dispose();
    _password.dispose();
    _created = null;
    super.dispose();
  }

  /// Mudar o que se partilha deita fora a pré-visualização.
  void _change(VoidCallback f) => setState(() {
        f();
        _preview = null;
      });

  Future<void> _run(Future<void> Function() action) async {
    setState(() {
      _busy = true;
      _error = '';
    });
    try {
      await action();
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
    if (mounted) setState(() => _busy = false);
  }

  Future<void> _check() {
    final api = memApi(context);
    return _run(() async {
      final r = await api.connPreview(all: _all, projects: _projects.toList(), company: _company);
      if (mounted) setState(() => _preview = r);
    });
  }

  /// Sem tempo limite: o hub fala com o relay e pode levar até minuto e meio.
  Future<void> _create() {
    final api = memApi(context);
    return _run(() async {
      final request = api.connCreate(
        name: _name.text.trim(),
        password: _password.text,
        all: _all,
        projects: _projects.toList(),
        company: _company,
      );
      _password.clear(); // a password escrita não fica no campo à espera da resposta
      final r = await request;
      if (mounted) setState(() => _created = r);
    });
  }

  @override
  Widget build(BuildContext context) {
    final created = _created;
    return Scaffold(
      appBar: AppBar(title: Text(created == null ? 'Novo conector' : created.connector.name)),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: created == null ? _form(context) : _result(context, created),
      ),
    );
  }

  List<Widget> _form(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    final preview = _preview;
    final canPreview = _all || _company || _projects.isNotEmpty;
    return [
      TextField(
        controller: _name,
        enabled: !_busy,
        maxLength: 80,
        decoration: const InputDecoration(labelText: 'Nome do conector', counterText: ''),
        onChanged: (_) => setState(() {}),
      ),
      const SizedBox(height: 12),
      const Hint('Que projetos partilhar'),
      RadioGroup<bool>(
        groupValue: _all,
        onChanged: (v) {
          if (_busy || v == null) return;
          _change(() {
            _all = v;
            _projects.clear();
          });
        },
        child: const Column(children: [
          RadioListTile<bool>(value: false, title: Text('Só os que eu escolher'), contentPadding: EdgeInsets.zero),
          RadioListTile<bool>(
              value: true, title: Text('Todos os projetos, incluindo os futuros'), contentPadding: EdgeInsets.zero),
        ]),
      ),
      if (!_all && app.projects.isEmpty) const Hint('Esta empresa ainda não tem projetos.'),
      if (!_all)
        Padding(
          padding: const EdgeInsets.only(left: 16),
          child: Column(children: [
            for (final x in app.projects)
              CheckLine(
                x.name,
                value: _projects.contains(x.id),
                onChanged: _busy ? null : (on) => _change(() => on ? _projects.add(x.id) : _projects.remove(x.id)),
              ),
          ]),
        ),
      CheckLine(
        'Incluir a memória da empresa',
        value: _company,
        onChanged: _busy ? null : (on) => _change(() => _company = on),
      ),
      if (preview != null)
        MemCard(children: [
          const Text('Pré-visualização', style: TextStyle(fontWeight: FontWeight.w700)),
          if (preview.relay.isEmpty)
            const Banner2('Sem relay utilizável. $_relayHelp', kind: 'warn')
          else
            Hint(preview.relay),
          if (preview.future) const Banner2('Também vais partilhar os projetos que criares no futuro.', kind: 'warn'),
          for (final item in preview.items) ...[
            Padding(
              padding: const EdgeInsets.only(top: 6),
              child: Text.rich(TextSpan(children: [
                TextSpan(text: item.name, style: const TextStyle(fontWeight: FontWeight.w700)),
                TextSpan(text: ' · A enviar: ${item.sending} · Retidas: ${item.held.length}'),
              ])),
            ),
            for (final h in item.held)
              Padding(
                padding: const EdgeInsets.only(left: 12, top: 2),
                child: Text('${h.name} — ${h.reason}', style: TextStyle(color: p.muted, fontSize: 13, height: 1.35)),
              ),
          ],
          const SizedBox(height: 12),
          TextField(
            controller: _password,
            enabled: !_busy,
            obscureText: true,
            autocorrect: false,
            enableSuggestions: false,
            decoration: const InputDecoration(
              labelText: 'Password opcional (mínimo de 12 caracteres)',
              hintText: 'Deixa vazio para o hub gerar',
            ),
          ),
          if (preview.relay.isNotEmpty) const Hint('Podes configurar o relay em Definições → Relay das memórias.'),
        ]),
      if (_error.isNotEmpty) Banner2(_error),
      if (_busy) const Waiting('A comunicar com o hub…'),
      ButtonRow([
        TextButton(onPressed: _busy ? null : () => Navigator.pop(context), child: const Text('Cancelar')),
        if (preview != null && preview.relay.isNotEmpty)
          FilledButton(onPressed: _busy || _name.text.trim().isEmpty ? null : _create, child: const Text('Criar'))
        else
          FilledButton(onPressed: _busy || !canPreview ? null : _check, child: const Text('Pré-visualizar')),
      ]),
    ];
  }

  List<Widget> _result(BuildContext context, ConnCreated r) => [
        if (r.warning.isNotEmpty) Banner2(r.warning, kind: 'warn'),
        const Text('Guarda o link e a password agora. Não voltam a ser mostrados.',
            style: TextStyle(fontWeight: FontWeight.w700, height: 1.35)),
        const SizedBox(height: 12),
        const Hint('Link'),
        PlainBox(r.link, mono: true),
        ButtonRow([
          OutlinedButton(onPressed: () => copyText(context, r.link), child: const Text('Copiar link')),
        ]),
        const SizedBox(height: 8),
        const Hint('Password'),
        PlainBox(r.password, mono: true),
        ButtonRow([
          OutlinedButton(onPressed: () => copyText(context, r.password), child: const Text('Copiar password')),
          FilledButton(onPressed: () => Navigator.pop(context), child: const Text('Fechar')),
        ]),
      ];
}
