// O primeiro ecrã: as ligações guardadas (um perfil por hub/instância) e o
// formulário para criar ou alterar uma. A password do link só fica no
// dispositivo se o utilizador o pedir (cofre do sistema).

import 'package:flutter/material.dart';

import '../state/settings.dart';
import 'common.dart';
import 'theme.dart';

class ConnectScreen extends StatefulWidget {
  const ConnectScreen({super.key});

  @override
  State<ConnectScreen> createState() => _ConnectScreenState();
}

class _ConnectScreenState extends State<ConnectScreen> {
  /// O perfil em edição; null = a lista.
  Profile? _editing;
  String _busy = ''; // id do perfil a ligar
  String _error = '';

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final app = AppScope.read(context);
    if (app.autoConnectTried) return;
    app.autoConnectTried = true;
    WidgetsBinding.instance.addPostFrameCallback((_) => _autoConnect());
  }

  /// Ao abrir a app: liga sozinho ao último perfil, se tiver a password guardada.
  Future<void> _autoConnect() async {
    final s = AppScope.read(context).settings;
    if (!s.autoConnect) return;
    final p = s.profile(s.lastProfile);
    if (p == null || !p.remember) return;
    final pw = await s.password(p.id);
    if (pw.isEmpty || !mounted) return;
    await _connect(p, password: pw, keep: true);
  }

  Future<void> _connect(Profile p, {String? password, String? token, bool keep = false}) async {
    final app = AppScope.read(context);
    final s = app.settings;
    var pw = password ?? await s.password(p.id);
    if (pw.isEmpty) {
      if (!mounted) return;
      pw = await promptText(context, title: 'Password do link', label: p.label, ok: 'Ligar', obscure: true) ?? '';
      if (pw.isEmpty) return;
    }
    final tok = token ?? await s.relayToken(p.id);
    if (!mounted) return;
    setState(() {
      _busy = p.id;
      _error = '';
    });
    try {
      await app.open(p, password: pw, relayToken: tok, keep: keep);
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    } finally {
      if (mounted) setState(() => _busy = '');
    }
  }

  Future<void> _delete(Profile p) async {
    final ok = await confirm(context,
        title: 'Apagar a ligação «${p.label}»?',
        message: 'Só apaga o que está guardado neste dispositivo. O hub fica como está.',
        ok: 'Apagar',
        danger: true);
    if (!ok || !mounted) return;
    await AppScope.read(context).settings.removeProfile(p.id);
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final profiles = app.settings.profiles;
    final editing = _editing ?? (profiles.isEmpty ? Profile.create() : null);

    return Scaffold(
      body: SafeArea(
        child: Center(
          child: ConstrainedBox(
            constraints: const BoxConstraints(maxWidth: 520),
            child: ListView(
              padding: const EdgeInsets.fromLTRB(20, 28, 20, 28),
              children: [
                Row(children: [
                  Container(
                    width: 40,
                    height: 40,
                    decoration: BoxDecoration(color: p.accent, borderRadius: BorderRadius.circular(10)),
                    child: Icon(Icons.hub_outlined, color: p.accentInk),
                  ),
                  const SizedBox(width: 12),
                  Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
                    Text('COMPILOT', style: TextStyle(color: p.text, fontSize: 22, fontWeight: FontWeight.w700)),
                    Text('Ligar a um hub', style: TextStyle(color: p.muted, fontSize: 13)),
                  ]),
                ]),
                const SizedBox(height: 20),
                if (_error.isNotEmpty) Banner2(_error),
                if (editing != null)
                  _ProfileForm(
                    key: ValueKey(editing.id),
                    profile: editing,
                    isNew: app.settings.profile(editing.id) == null,
                    busy: _busy == editing.id,
                    onCancel: profiles.isEmpty ? null : () => setState(() => _editing = null),
                    onSubmit: (prof, pw, tok) async {
                      // Ao alterar, o token em branco quer dizer «manter o
                      // guardado» (é o que o campo diz), não «apagar».
                      final keepToken = tok.isEmpty && app.settings.profile(prof.id) != null;
                      await app.settings.putProfile(prof, password: pw, relayToken: keepToken ? null : tok);
                      if (!mounted) return;
                      setState(() => _editing = null);
                      if (pw.isNotEmpty) await _connect(prof, password: pw, token: keepToken ? null : tok);
                    },
                  )
                else ...[
                  for (final prof in profiles)
                    Padding(
                      padding: const EdgeInsets.only(bottom: 10),
                      child: Card(
                        child: ListTile(
                          dense: false,
                          contentPadding: const EdgeInsets.fromLTRB(16, 6, 6, 6),
                          leading: Icon(
                              switch (prof.mode) {
                                'direct' => Icons.lan_outlined,
                                'auto' => Icons.swap_horiz,
                                _ => Icons.cloud_outlined,
                              },
                              color: p.accent),
                          title: Text(prof.label, maxLines: 1, overflow: TextOverflow.ellipsis),
                          subtitle: Text(
                            [
                              switch (prof.mode) {
                                'direct' => 'rede local',
                                'auto' => 'rede local, senão relay',
                                _ => 'relay',
                              },
                              if (prof.name.trim().isNotEmpty) prof.target,
                              if (prof.instance.isNotEmpty) 'instância ${prof.instance}',
                            ].join(' · '),
                            maxLines: 2,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(color: p.muted, fontSize: 12),
                          ),
                          trailing: _busy == prof.id
                              ? const Padding(
                                  padding: EdgeInsets.all(12),
                                  child: SizedBox(width: 20, height: 20, child: CircularProgressIndicator(strokeWidth: 2)))
                              : PopupMenuButton<String>(
                                  tooltip: 'Opções',
                                  onSelected: (v) => v == 'edit' ? setState(() => _editing = prof) : _delete(prof),
                                  itemBuilder: (_) => const [
                                    PopupMenuItem(value: 'edit', child: Text('Alterar')),
                                    PopupMenuItem(value: 'delete', child: Text('Apagar')),
                                  ],
                                ),
                          onTap: _busy.isNotEmpty ? null : () => _connect(prof),
                        ),
                      ),
                    ),
                  const SizedBox(height: 6),
                  OutlinedButton.icon(
                    onPressed: () => setState(() => _editing = Profile.create()),
                    icon: const Icon(Icons.add),
                    label: const Text('Nova ligação'),
                  ),
                ],
              ],
            ),
          ),
        ),
      ),
    );
  }
}

class _ProfileForm extends StatefulWidget {
  final Profile profile;
  final bool isNew;
  final bool busy;
  final VoidCallback? onCancel;
  final Future<void> Function(Profile profile, String password, String relayToken) onSubmit;

  const _ProfileForm({
    super.key,
    required this.profile,
    required this.isNew,
    required this.busy,
    required this.onCancel,
    required this.onSubmit,
  });

  @override
  State<_ProfileForm> createState() => _ProfileFormState();
}

class _ProfileFormState extends State<_ProfileForm> {
  late final _name = TextEditingController(text: widget.profile.name);
  late final _hub = TextEditingController(text: widget.profile.hubAddr);
  late final _relay = TextEditingController(text: widget.profile.relayUrl);
  late final _room = TextEditingController(text: widget.profile.relayRoom);
  late final _pin = TextEditingController(text: widget.profile.relayPin);
  late final _instance = TextEditingController(text: widget.profile.instance);
  final _token = TextEditingController();
  final _password = TextEditingController();
  late String _mode = widget.profile.mode;
  late bool _remember = widget.profile.remember;
  bool _advanced = false;
  String _error = '';

  @override
  void dispose() {
    for (final c in [_name, _hub, _relay, _room, _pin, _instance, _token, _password]) {
      c.dispose();
    }
    super.dispose();
  }

  String? _validate() {
    final relay = _relay.text.trim();
    if (_mode != 'direct' && !RegExp(r'^wss?://[^\s/]+').hasMatch(relay)) {
      return 'O relay tem de ser um endereço wss://…';
    }
    if (_mode != 'relay' && !RegExp(r'^[^\s:]+:\d{1,5}$').hasMatch(_hub.text.trim())) {
      return 'O hub tem de ser host:porta (por exemplo 192.168.1.20:5600).';
    }
    final inst = _instance.text.trim();
    if (inst.isNotEmpty && !RegExp(r'^[A-Za-z0-9-]{8,64}$').hasMatch(inst)) {
      return 'Instância inválida: 8 a 64 letras, dígitos ou hífenes.';
    }
    if (widget.isNew && _password.text.isEmpty) return 'Falta a password do link.';
    return null;
  }

  Future<void> _submit() async {
    final err = _validate();
    if (err != null) {
      setState(() => _error = err);
      return;
    }
    setState(() => _error = '');
    final p = widget.profile
      ..name = _name.text.trim()
      ..mode = _mode
      ..hubAddr = _hub.text.trim()
      ..relayUrl = _relay.text.trim()
      ..relayRoom = _room.text.trim()
      ..relayPin = _pin.text.trim().replaceAll(':', '').toLowerCase()
      ..instance = _instance.text.trim()
      ..remember = _remember;
    await widget.onSubmit(p, _password.text, _token.text);
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    const gap = SizedBox(height: 12);
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(16),
        child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
          Text(widget.isNew ? 'Nova ligação' : 'Alterar ligação',
              style: const TextStyle(fontSize: 16, fontWeight: FontWeight.w600)),
          gap,
          TextField(
            controller: _name,
            decoration: const InputDecoration(labelText: 'Nome (opcional)', hintText: 'ex.: Escritório'),
            textInputAction: TextInputAction.next,
          ),
          gap,
          SegmentedButton<String>(
            showSelectedIcon: false,
            segments: const [
              ButtonSegment(value: 'auto', label: Text('Auto'), icon: Icon(Icons.swap_horiz)),
              ButtonSegment(value: 'direct', label: Text('Local'), icon: Icon(Icons.lan_outlined)),
              ButtonSegment(value: 'relay', label: Text('Relay'), icon: Icon(Icons.cloud_outlined)),
            ],
            selected: {_mode},
            onSelectionChanged: (s) => setState(() => _mode = s.first),
          ),
          Padding(
            padding: const EdgeInsets.only(top: 8),
            child: Text(
                switch (_mode) {
                  'auto' => 'Automático: tenta primeiro o hub na rede local; se não o alcançar, vai pelo relay.',
                  'direct' => 'Só pela rede local (ou VPN), diretamente ao hub.',
                  _ => 'Só pelo relay, de qualquer rede.',
                },
                style: TextStyle(color: p.muted, fontSize: 12)),
          ),
          gap,
          if (_mode != 'relay') ...[
            TextField(
              controller: _hub,
              decoration: const InputDecoration(labelText: 'Hub na rede local', hintText: '192.168.1.20:5600'),
              keyboardType: TextInputType.url,
              autocorrect: false,
              textInputAction: TextInputAction.next,
            ),
            if (_mode == 'auto') gap,
          ],
          if (_mode != 'direct') ...[
            TextField(
              controller: _relay,
              decoration: const InputDecoration(labelText: 'Relay', hintText: 'wss://relay.exemplo:8443'),
              keyboardType: TextInputType.url,
              autocorrect: false,
              textInputAction: TextInputAction.next,
            ),
            gap,
            TextField(
              controller: _token,
              obscureText: true,
              decoration: InputDecoration(
                labelText: 'Token do relay',
                hintText: widget.isNew ? null : 'Deixa vazio para manter o guardado',
              ),
              autocorrect: false,
              enableSuggestions: false,
              textInputAction: TextInputAction.next,
            ),
          ],
          gap,
          TextField(
            controller: _instance,
            decoration: const InputDecoration(
                labelText: 'Instância (opcional)',
                hintText: 'só é precisa se a máquina não aparecer na lista',
                helperText: 'Depois de ligar escolhes a máquina; a app usa a instância dela.',
                helperMaxLines: 2),
            autocorrect: false,
            enableSuggestions: false,
            textInputAction: TextInputAction.next,
          ),
          gap,
          TextField(
            controller: _password,
            obscureText: true,
            decoration: InputDecoration(
              labelText: 'Password do link',
              hintText: widget.isNew ? null : 'Deixa vazio para manter a guardada',
            ),
            autocorrect: false,
            enableSuggestions: false,
            onSubmitted: (_) => _submit(),
          ),
          SwitchListTile(
            contentPadding: EdgeInsets.zero,
            value: _remember,
            onChanged: (v) => setState(() => _remember = v),
            title: const Text('Guardar a password neste dispositivo'),
            subtitle: Text('No cofre do sistema. Sem isto, é pedida de cada vez.',
                style: TextStyle(color: p.muted, fontSize: 12)),
          ),
          if (_mode != 'direct') ...[
            Align(
              alignment: Alignment.centerLeft,
              child: TextButton.icon(
                onPressed: () => setState(() => _advanced = !_advanced),
                icon: Icon(_advanced ? Icons.expand_less : Icons.expand_more),
                label: const Text('Avançado'),
              ),
            ),
            if (_advanced) ...[
              TextField(
                controller: _room,
                decoration: const InputDecoration(labelText: 'Sala no relay', hintText: 'compilot'),
                autocorrect: false,
              ),
              gap,
              TextField(
                controller: _pin,
                decoration: const InputDecoration(
                    labelText: 'Pin do certificado (SHA-256)', hintText: 'só com certificado autoassinado'),
                autocorrect: false,
              ),
              gap,
            ],
          ],
          if (_error.isNotEmpty) Banner2(_error),
          const SizedBox(height: 4),
          Row(children: [
            if (widget.onCancel != null)
              TextButton(onPressed: widget.busy ? null : widget.onCancel, child: const Text('Cancelar')),
            const Spacer(),
            FilledButton.icon(
              onPressed: widget.busy ? null : _submit,
              icon: widget.busy
                  ? const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2))
                  : const Icon(Icons.link),
              label: Text(_password.text.isEmpty && !widget.isNew ? 'Guardar' : 'Guardar e ligar'),
            ),
          ]),
        ]),
      ),
    );
  }
}
