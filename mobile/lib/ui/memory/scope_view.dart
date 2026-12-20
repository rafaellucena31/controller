// As notas de um âmbito — a empresa ou um projeto — e, num projeto, as
// memórias que ele também lê e o que a memória automática sabe de cada
// conversa («Por conversa»).

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../../api/models.dart';
import '../common.dart';
import '../theme.dart';
import 'correct_page.dart';
import 'entry_list.dart';
import 'mem_common.dart';
import 'note_form.dart';

class ScopeView extends StatefulWidget {
  /// '' = empresa.
  final String project;

  /// Nota a abrir logo que a lista chegar.
  final String open;

  /// Começar no separador «Por conversa».
  final bool sessions;

  const ScopeView({super.key, required this.project, this.open = '', this.sessions = false});

  @override
  State<ScopeView> createState() => _ScopeViewState();
}

class _ScopeViewState extends State<ScopeView> with MemLoader {
  late bool _sessionsTab = widget.sessions && widget.project.isNotEmpty;
  List<MemNote> _notes = const [];
  Map<String, MemSessionState> _states = const {};
  bool _auto = false;
  bool _opened = false;

  /// Conversa que «Ler agora» está a ler (uma de cada vez).
  String _reading = '';
  final Map<String, String> _readError = {};

  String get _pid => widget.project;

  @override
  Future<void> fetch() async {
    final api = memApi(context);
    final app = AppScope.read(context);
    final extract = loadExtract(api);
    final notes = await api.list(_pid);
    if (_pid.isNotEmpty) {
      app.refreshSessions(_pid, quiet: true);
      try {
        _states = {for (final s in await api.sessions(_pid)) s.session: s};
      } catch (_) {
        // Hub anterior à memória automática: a lista de conversas fica sem estado.
      }
    }
    _auto = (await extract)?.on ?? false;
    _notes = notes;
    if (widget.open.isNotEmpty && !_opened) {
      _opened = true;
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) _openNote(widget.open);
      });
    }
  }

  Future<void> _openNote(String name) async {
    await pushDetail<void>(context, (_) => NotePage(project: _pid, name: name));
    if (mounted) reload();
  }

  Future<void> _history(String name) async {
    final api = memApi(context);
    await pushDetail<void>(
      context,
      (_) => JournalPage(
        title: 'Histórico · $name',
        showScope: false,
        load: () => api.journal(project: _pid, name: name),
      ),
    );
    if (mounted) reload();
  }

  Future<void> _newNote() async {
    final api = memApi(context);
    final saved = await pushDetail<bool>(
      context,
      (_) => NoteFormPage(
        title: 'Nova nota',
        initial: const MemNote(type: 'project'),
        onSave: (n, _) => api.write(_pid, n),
      ),
    );
    if (saved == true && mounted) reload();
  }

  Future<void> _whatChanged(Session s) async {
    final api = memApi(context);
    await pushDetail<void>(
      context,
      (_) => JournalPage(
        title: 'O que mudou · ${s.title.isEmpty ? 'Conversa' : s.title}',
        load: () => api.journal(session: s.id),
      ),
    );
    if (mounted) reload();
  }

  /// «Ler agora»: bloqueia enquanto o modelo lê, por isso só o botão fica à
  /// espera; o resto da vista continua a funcionar.
  Future<void> _readNow(String id) async {
    final api = memApi(context);
    final app = AppScope.read(context);
    setState(() {
      _reading = id;
      _readError.remove(id);
    });
    try {
      final st = await api.extractRun(id);
      if (mounted) setState(() => _states = {..._states, id: st});
    } catch (e) {
      if (mounted) setState(() => _readError[id] = errorText(e));
    }
    app.refreshReviewCount(); // a leitura pode ter deixado propostas
    if (mounted) setState(() => _reading = '');
  }

  /// Até onde a memória automática leu uma conversa, numa linha.
  String _readState(MemSessionState st) {
    final parts = <String>[];
    if (st.read > 0 && st.lastRun != null) {
      parts.add('lida até à mensagem ${st.read}${st.readBy.isEmpty ? '' : ' pelo ${engineName(st.readBy)}'}, ${fmtTime(st.lastRun)}');
    } else if (st.baseline > 0) {
      parts.add('${st.baseline} mensage${st.baseline == 1 ? 'm' : 'ns'} anteriores à memória automática '
          '(só «Processar conversas anteriores» as lê)');
    } else if (st.lastRun == null) {
      parts.add('ainda não lida');
    }
    if (st.nextTry != null && st.failures > 0) parts.add('tenta de novo às ${fmtTime(st.nextTry)}');
    return parts.join(' · ');
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    final project = app.project(_pid);
    final others = app.projects.where((x) => x.id != _pid).toList();
    final links = project?.memoryFrom ?? const <String>[];
    return MemList(onRefresh: reload, children: [
      Hint(_pid.isEmpty
          ? 'Notas da empresa: todos os projetos desta instância as leem. As propostas sem aprovação automática ficam em «Por rever».'
          : 'Notas deste projeto: as conversas dele leem-nas e escrevem-nas.'),
      ...loadErrorBanner,
      if (project != null && others.isNotEmpty)
        MemCard(children: [
          Text('Lê também a memória de:', style: TextStyle(color: p.muted, fontSize: 13)),
          for (final o in others)
            CheckLine(
              o.name,
              value: links.contains(o.id),
              onChanged: busy
                  ? null
                  : (on) => act(
                        () => app.setProjectMemory(_pid, on ? [...links, o.id] : links.where((x) => x != o.id).toList()),
                        refresh: false,
                      ),
            ),
        ]),
      if (_pid.isNotEmpty)
        Padding(
          padding: const EdgeInsets.only(bottom: 10),
          child: SegmentedButton<bool>(
            showSelectedIcon: false,
            segments: const [
              ButtonSegment(value: false, label: Text('Notas')),
              ButtonSegment(value: true, label: Text('Por conversa')),
            ],
            selected: {_sessionsTab},
            onSelectionChanged: (s) => setState(() => _sessionsTab = s.first),
          ),
        ),
      if (!_sessionsTab) ...[
        ButtonRow([FilledButton(onPressed: busy ? null : _newNote, child: const Text('+ Nova nota'))]),
        const SizedBox(height: 8),
        if (!loaded) const Waiting() else if (_notes.isEmpty && loadError.isEmpty) const Hint('Ainda não há notas aqui.'),
        for (final n in _notes)
          MemCard(key: ValueKey(n.name), onTap: () => _openNote(n.name), children: [
            HeadWrap([NoteName(n.name), Tag(typeLabel(n.type))]),
            if (n.description.isNotEmpty)
              Padding(
                padding: const EdgeInsets.only(top: 6),
                child: Text(n.description, style: TextStyle(color: p.text, fontSize: 13.5, height: 1.35)),
              ),
            ButtonRow([
              TextButton(onPressed: () => _history(n.name), child: const Text('histórico')),
              TextButton(onPressed: () => _openNote(n.name), child: const Text('abrir')),
            ]),
          ]),
      ] else ...[
        if ((app.sessions[_pid] ?? const <Session>[]).isEmpty) const Hint('Este projeto ainda não tem conversas.'),
        for (final s in app.sessions[_pid] ?? const <Session>[]) _sessionCard(p, s),
      ],
    ]);
  }

  Widget _sessionCard(Palette p, Session s) {
    final st = _states[s.id];
    final error = _readError[s.id] ??
        (st != null && st.failures > 0 && st.lastError.isNotEmpty ? 'A última leitura falhou: ${st.lastError}' : '');
    final state = st == null ? '' : _readState(st);
    return MemCard(key: ValueKey(s.id), children: [
      Text(s.title.isEmpty ? 'Conversa' : s.title, style: const TextStyle(fontWeight: FontWeight.w600)),
      const SizedBox(height: 2),
      Text([fmtTime(s.updated), if (state.isNotEmpty) state].join(' · '),
          style: TextStyle(color: p.muted, fontSize: 12.5, height: 1.35)),
      if (st != null && st.summary.isNotEmpty)
        Padding(
          padding: const EdgeInsets.only(top: 6),
          child: Text(st.summary, style: TextStyle(color: p.text, fontSize: 13.5, height: 1.35)),
        ),
      if (error.isNotEmpty) Banner2(error, kind: 'warn'),
      ButtonRow([
        TextButton(onPressed: () => _whatChanged(s), child: const Text('o que mudou')),
        if (_auto)
          OutlinedButton(
            onPressed: _reading.isNotEmpty ? null : () => _readNow(s.id),
            child: Text(_reading == s.id ? 'A ler…' : 'Ler agora'),
          ),
      ]),
    ]);
  }
}

/// Uma nota aberta: o texto e o que se pode fazer com ela.
class NotePage extends StatefulWidget {
  final String project;
  final String name;
  const NotePage({super.key, required this.project, required this.name});

  @override
  State<NotePage> createState() => _NotePageState();
}

class _NotePageState extends State<NotePage> with MemLoader {
  MemNote? _note;

  @override
  Future<void> fetch() async => _note = await memApi(context).read(widget.project, widget.name);

  Future<void> _edit(MemNote n) async {
    final api = memApi(context);
    final saved = await pushDetail<bool>(
      context,
      (_) => NoteFormPage(
        title: 'Editar a nota',
        initial: n,
        fixedName: true,
        onSave: (x, _) => api.write(widget.project, x, version: n.version),
      ),
    );
    if (saved == true && mounted) reload();
  }

  Future<void> _delete(MemNote n) async {
    if (!await confirm(context,
        title: 'Apagar a nota «${n.name}»?',
        message: 'Fica no lixo e pode ser recuperada.',
        ok: 'Apagar',
        danger: true)) {
      return;
    }
    if (!mounted) return;
    final api = memApi(context);
    final ok = await act(() => api.delete(widget.project, n.name, n.version), refresh: false);
    if (ok && mounted) Navigator.pop(context);
  }

  Future<void> _correct(MemNote n) async {
    final r = await pushDetail<String>(context, (_) => CorrectPage(project: widget.project, note: n));
    if (!mounted) return;
    if (r == CorrectPage.deleted) {
      Navigator.pop(context);
    } else if (r == CorrectPage.changed) {
      reload();
    }
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    final n = _note;
    return Scaffold(
      appBar: AppBar(title: Text(widget.name)),
      body: MemList(onRefresh: reload, children: [
        ...loadErrorBanner,
        if (!loaded) const Waiting(),
        if (n != null) ...[
          HeadWrap([
            Tag(typeLabel(n.type)),
            Text(scopeName(app, widget.project), style: TextStyle(color: p.muted, fontSize: 13)),
          ]),
          const SizedBox(height: 8),
          Text(n.description, style: const TextStyle(fontWeight: FontWeight.w600, height: 1.35)),
          const SizedBox(height: 10),
          if (n.body.isEmpty) const Hint('Sem texto.') else Md(n.body),
          const SizedBox(height: 10),
          ButtonRow([
            OutlinedButton(onPressed: busy ? null : () => _correct(n), child: const Text('Pedir correção')),
            OutlinedButton(onPressed: busy ? null : () => _edit(n), child: const Text('Editar')),
            OutlinedButton(
              style: OutlinedButton.styleFrom(foregroundColor: p.bad),
              onPressed: busy ? null : () => _delete(n),
              child: const Text('Apagar'),
            ),
          ]),
        ],
      ]),
    );
  }
}
