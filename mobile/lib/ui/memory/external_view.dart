// «Memória externa»: as memórias de outras empresas que esta instância lê
// (memconnectors.tsx, ExternalMemory, ExternalForm e ExternalNote).
//
// Os nomes e os textos que vêm de uma memória externa são de terceiros: o
// corpo das notas mostra-se sempre como texto simples, nunca como Markdown.

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../common.dart';
import '../theme.dart';
import 'mem_common.dart';

const _allProjectsName = 'Todos os meus projetos';
final _aliasPattern = RegExp(r'^[a-z0-9][a-z0-9-]{0,31}$');

String _projectLabel(ExtProject p) => [
      p.name.isEmpty ? p.id : p.name,
      if (p.local.isNotEmpty) p.local,
      if (p.pending) (p.mirrored ? 'atualização por descarregar' : 'por descarregar'),
      if (p.gone) 'já não é partilhado',
    ].join(' · ');

String _sourceState(ExtNoteSource s) => externalStateLabel(
    state: s.state, reason: s.reason, checked: s.checked, staleAt: s.staleAt, frozenAt: s.frozenAt);

class ExternalView extends StatefulWidget {
  const ExternalView({super.key});

  @override
  State<ExternalView> createState() => _ExternalViewState();
}

class _ExternalViewState extends State<ExternalView> with MemLoader {
  List<External> _list = const [];

  @override
  Future<void> fetch() async => _list = await memApi(context).externals();

  Future<void> _form([External? initial]) async {
    await pushDetail<void>(context, (_) => ExternalFormPage(initial: initial));
    if (mounted) reload();
  }

  Future<void> _remove(External e) async {
    if (!await confirm(context,
        title: 'Remover «${e.alias}»?',
        message: 'O hub apaga a cópia local e as ligações aos teus projetos.',
        ok: 'Remover',
        danger: true)) {
      return;
    }
    if (!mounted) return;
    final api = memApi(context);
    await act(() => api.extRemove(e.id));
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    String mine(String id) => id == allProjectsKey ? _allProjectsName : (app.project(id)?.name ?? 'Projeto apagado');
    return MemList(onRefresh: reload, children: [
      const Hint(
          'As conversas dos projetos ligados leem estas notas. Depois de as ler, o que a conversa quiser gravar vai para «Por rever», salvo se for aceite automaticamente. Consultar ou procurar notas no painel não marca nenhuma conversa.'),
      ButtonRow([
        OutlinedButton(onPressed: busy ? null : reload, child: const Text('Atualizar lista')),
        FilledButton(onPressed: busy ? null : _form, child: const Text('Adicionar memória')),
      ]),
      ...loadErrorBanner,
      const SizedBox(height: 6),
      if (!loaded)
        const Waiting()
      else if (_list.isEmpty && loadError.isEmpty)
        const Hint('Ainda não há memórias externas nesta instância.'),
      for (final e in _list)
        MemCard(key: ValueKey(e.id), children: [
          Text('${e.alias} · ${e.name}', style: const TextStyle(fontWeight: FontWeight.w700, fontSize: 15)),
          Hint(e.relay),
          Text(
              externalStateLabel(
                  state: e.state, reason: e.reason, checked: e.checked, staleAt: e.staleAt, frozenAt: e.frozenAt),
              style: TextStyle(color: p.text, fontSize: 13.5)),
          if (e.error.isNotEmpty) Banner2(e.error, kind: 'warn'),
          if (e.links.isEmpty) const Hint('Sem projetos ligados.'),
          for (final l in e.links.entries)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: Text(
                  '${mine(l.key)} → ${l.value.map((id) {
                    final x = e.projects.where((x) => x.id == id);
                    return x.isEmpty ? id : _projectLabel(x.first);
                  }).join(', ')}',
                  style: TextStyle(color: p.text, fontSize: 13.5, height: 1.35)),
            ),
          ButtonRow([
            // Uma cópia congelada por revogação não se volta a verificar.
            if (!e.frozen || e.reason != 'revoked')
              OutlinedButton(
                onPressed: busy ? null : () => act(() => memApi(context).extSync(e.id)),
                child: Text(e.frozen ? 'Verificar de novo' : 'Atualizar agora'),
              ),
            OutlinedButton(onPressed: busy ? null : () => _form(e), child: const Text('Mudar ligações')),
            OutlinedButton(
              style: OutlinedButton.styleFrom(foregroundColor: p.bad),
              onPressed: busy ? null : () => _remove(e),
              child: const Text('Remover'),
            ),
          ]),
          for (final x in e.projects.where((x) => x.mirrored))
            Align(
              alignment: Alignment.centerLeft,
              child: TextButton(
                onPressed: () =>
                    pushDetail<void>(context, (_) => ExternalNotesPage(memory: e, project: x)),
                child: Text('Ver notas de ${e.alias}/${x.local.isEmpty ? x.id : x.local}'),
              ),
            ),
        ]),
    ]);
  }
}

/// As notas de um projeto de uma memória externa (da cópia local).
class ExternalNotesPage extends StatefulWidget {
  final External memory;
  final ExtProject project;
  const ExternalNotesPage({super.key, required this.memory, required this.project});

  @override
  State<ExternalNotesPage> createState() => _ExternalNotesPageState();
}

class _ExternalNotesPageState extends State<ExternalNotesPage> with MemLoader {
  List<MemNote> _notes = const [];

  @override
  Future<void> fetch() async => _notes = await memApi(context).extNotes(widget.memory.id, widget.project.id);

  @override
  Widget build(BuildContext context) {
    final source = widget.memory.source(widget.project);
    return Scaffold(
      appBar: AppBar(title: Text('${source.alias}/${source.local}')),
      body: MemList(onRefresh: reload, children: [
        ...loadErrorBanner,
        if (!loaded) const Waiting() else if (_notes.isEmpty && loadError.isEmpty) const Hint('Ainda não há notas aqui.'),
        for (final n in _notes) ExternalNoteCard(source: source, project: widget.project.id, note: n),
      ]),
    );
  }
}

/// Uma nota externa numa lista (na memória externa e na procura). Só de leitura.
class ExternalNoteCard extends StatelessWidget {
  final ExtNoteSource source;

  /// Id do projeto EXTERNO.
  final String project;
  final MemNote note;
  const ExternalNoteCard({super.key, required this.source, required this.project, required this.note});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    void open() =>
        pushDetail<void>(context, (_) => ExternalNotePage(source: source, project: project, note: note));
    return MemCard(onTap: open, children: [
      HeadWrap([NoteName(note.name), Tag('${source.alias}/${source.local}')]),
      const SizedBox(height: 4),
      Text('${_sourceState(source)} · Só de leitura', style: TextStyle(color: p.muted, fontSize: 12.5)),
      if (note.description.isNotEmpty)
        Padding(
          padding: const EdgeInsets.only(top: 6),
          // Texto de terceiros: texto simples.
          child: Text(note.description, style: TextStyle(color: p.text, fontSize: 13.5, height: 1.35)),
        ),
      ButtonRow([TextButton(onPressed: open, child: const Text('abrir'))]),
    ]);
  }
}

/// Uma nota externa aberta. O corpo é texto de terceiros e por isso aparece
/// tal e qual, em texto simples: nem Markdown, nem links que se possam abrir.
class ExternalNotePage extends StatefulWidget {
  final ExtNoteSource source;
  final String project;
  final MemNote note;
  const ExternalNotePage({super.key, required this.source, required this.project, required this.note});

  @override
  State<ExternalNotePage> createState() => _ExternalNotePageState();
}

class _ExternalNotePageState extends State<ExternalNotePage> with MemLoader {
  ExtNote? _open;

  @override
  Future<void> fetch() async =>
      _open = await memApi(context).extRead(widget.source.id, widget.project, widget.note.name);

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final origin = _open?.source ?? widget.source;
    final note = _open?.note ?? widget.note;
    return Scaffold(
      appBar: AppBar(title: Text(widget.note.name)),
      body: MemList(onRefresh: reload, children: [
        HeadWrap([
          Tag('${origin.alias}/${origin.local}'),
          Text('${_sourceState(origin)} · Só de leitura', style: TextStyle(color: p.muted, fontSize: 12.5)),
        ]),
        const SizedBox(height: 8),
        Text(note.description, style: const TextStyle(fontWeight: FontWeight.w600, height: 1.35)),
        ...loadErrorBanner,
        if (!loaded) const Waiting() else if (_open != null) PlainBox(note.body),
      ]),
    );
  }
}

/// Adicionar uma memória externa (link + password → «Ver» → alias, nomes
/// locais e ligações) ou, com [initial], mudar só as ligações de uma que já existe.
class ExternalFormPage extends StatefulWidget {
  final External? initial;
  const ExternalFormPage({super.key, this.initial});

  @override
  State<ExternalFormPage> createState() => _ExternalFormPageState();
}

class _ExternalFormPageState extends State<ExternalFormPage> {
  // O link traz o segredo da memória: fica só nestes campos, escondido, e
  // não é guardado em lado nenhum.
  final _link = TextEditingController();
  final _password = TextEditingController();
  final _alias = TextEditingController();
  final Map<String, TextEditingController> _names = {};
  ExtProbe? _probe;
  late Map<String, List<String>> _links = {
    for (final e in (widget.initial?.links ?? const <String, List<String>>{}).entries) e.key: [...e.value],
  };
  bool _busy = false;
  String _error = '';

  External? get _initial => widget.initial;

  @override
  void dispose() {
    _link.dispose();
    _password.dispose();
    _alias.dispose();
    for (final c in _names.values) {
      c.dispose();
    }
    super.dispose();
  }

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

  void _forgetProbe() {
    if (_probe != null) setState(() => _probe = null);
  }

  /// «Ver»: o hub vai ao relay buscar o que a memória tem (até minuto e meio).
  Future<void> _check() {
    final api = memApi(context);
    setState(() {
      _probe = null;
      _links = {};
      _names.clear(); // os campos antigos saem do ecrã nesta mesma reconstrução
    });
    return _run(() async {
      final r = await api.extProbe(_link.text.trim(), _password.text);
      if (mounted) setState(() => _probe = r);
    });
  }

  List<ExtProject> get _projects => _initial?.projects ?? _probe?.projects ?? const [];

  TextEditingController _nameOf(ExtProject p) => _names.putIfAbsent(p.id, () => TextEditingController(text: p.suggest));

  String _localName(ExtProject p) => p.local.isNotEmpty ? p.local : _nameOf(p).text;

  void _toggle(String mine, String id) => setState(() {
        final list = [...?_links[mine]];
        list.contains(id) ? list.remove(id) : list.add(id);
        if (list.isEmpty) {
          _links.remove(mine);
        } else {
          _links[mine] = list;
        }
      });

  Future<void> _submit() {
    final api = memApi(context);
    // Só os projetos ainda sem nome local levam um nome novo.
    final names = {
      for (final p in _projects)
        if (p.local.isEmpty && p.suggest.isNotEmpty) p.id: _localName(p),
    };
    return _run(() async {
      final initial = _initial;
      if (initial != null) {
        await api.extSetLinks(initial.id, _links, names);
      } else {
        await api.extAdd(
            link: _link.text.trim(), password: _password.text, alias: _alias.text, links: _links, names: names);
      }
      if (mounted) Navigator.pop(context, true);
    });
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    final initial = _initial;
    final probe = _probe;
    final has = initial != null || probe != null;
    final frozen = initial?.frozen ?? false;
    final blocked = probe != null && (probe.own || probe.added.isNotEmpty);
    final projects = _projects;
    // Uma linha por projeto meu, mais «todos»; e as ligações a projetos que
    // entretanto desapareceram, para se poderem desligar.
    final rows = <(String, String, bool)>[
      (allProjectsKey, _allProjectsName, true),
      for (final x in app.projects) (x.id, x.name, true),
      for (final id in _links.keys)
        if (id != allProjectsKey && app.project(id) == null) (id, 'Projeto apagado', false),
    ];
    return Scaffold(
      appBar: AppBar(title: Text(initial == null ? 'Adicionar memória' : 'Mudar ligações')),
      body: ListView(padding: const EdgeInsets.all(16), children: [
        if (initial == null) ...[
          TextField(
            controller: _link,
            enabled: !_busy,
            obscureText: true,
            autocorrect: false,
            enableSuggestions: false,
            decoration: const InputDecoration(labelText: 'Link da memória'),
            onChanged: (_) => _forgetProbe(),
          ),
          const SizedBox(height: 12),
          TextField(
            controller: _password,
            enabled: !_busy,
            obscureText: true,
            autocorrect: false,
            enableSuggestions: false,
            decoration: const InputDecoration(labelText: 'Password'),
            onChanged: (_) => _forgetProbe(),
          ),
          ButtonRow([FilledButton(onPressed: _busy ? null : _check, child: const Text('Ver'))]),
        ],
        if (has) ...[
          const SizedBox(height: 8),
          Text('${initial == null ? '' : '${initial.alias} · '}${initial?.name ?? probe!.name}',
              style: const TextStyle(fontWeight: FontWeight.w700, fontSize: 15)),
          Hint(initial?.relay ?? probe!.relay),
          if (blocked)
            Banner2(
                probe.own
                    ? 'Esta memória pertence à própria instância.'
                    : 'Já adicionaste esta memória como «${probe.added}».',
                kind: 'warn')
          else ...[
            if (initial == null) ...[
              const SizedBox(height: 8),
              TextField(
                controller: _alias,
                enabled: !_busy,
                maxLength: 32,
                autocorrect: false,
                decoration: const InputDecoration(labelText: 'Alias', hintText: 'ex.: equipa-1', counterText: ''),
                onChanged: (_) => setState(() {}),
              ),
              const Hint(
                  'Usa minúsculas, algarismos e hífenes (até 32). Começa por uma letra ou um algarismo. O hub só guarda os nomes dos projetos ligados. Depois ficam fixos.'),
            ],
            if (frozen)
              const Banner2('Cópia congelada. Só podes ligar projetos que já estão na cópia ou desligar projetos.',
                  kind: 'warn'),
            const SizedBox(height: 8),
            for (final x in projects)
              if (initial != null)
                Padding(
                  padding: const EdgeInsets.only(bottom: 6),
                  child: Text('${_projectLabel(x)}${x.local.isEmpty && x.suggest.isNotEmpty ? ' · ${x.suggest}' : ''}',
                      style: TextStyle(color: p.text, fontSize: 13.5)),
                )
              else if (x.local.isNotEmpty || x.id == companyPackage)
                Padding(
                  padding: const EdgeInsets.only(bottom: 10),
                  child: InputDecorator(
                    decoration: InputDecoration(
                        labelText: '${x.name.isEmpty ? x.id : x.name} · Nome local (fixo)', enabled: false),
                    child: Text(x.local.isNotEmpty ? x.local : (x.suggest.isNotEmpty ? x.suggest : x.id),
                        style: TextStyle(color: p.muted)),
                  ),
                )
              else
                Padding(
                  padding: const EdgeInsets.only(bottom: 10),
                  child: TextField(
                    controller: _nameOf(x),
                    enabled: !_busy,
                    maxLength: 32,
                    autocorrect: false,
                    decoration: InputDecoration(labelText: '${x.name} (${x.notes}) · Nome local', counterText: ''),
                    onChanged: (_) => setState(() {}),
                  ),
                ),
            if (projects.isEmpty)
              const Hint('Esta memória não tem projetos.')
            else ...[
              const Padding(
                padding: EdgeInsets.symmetric(vertical: 8),
                child: Text('Que projetos externos queres ligar a cada projeto teu?',
                    style: TextStyle(fontWeight: FontWeight.w700)),
              ),
              for (final row in rows)
                MemCard(key: ValueKey('row-${row.$1}'), children: [
                  Text(row.$2, style: const TextStyle(fontWeight: FontWeight.w600)),
                  for (final x in projects)
                    () {
                      final checked = _links[row.$1]?.contains(x.id) ?? false;
                      // Um projeto indisponível já ligado ainda se pode desligar.
                      final unavailable = !x.canLink(frozen) || !row.$3;
                      final local = _localName(x);
                      return CheckLine(
                        '${x.name.isEmpty ? x.id : x.name}${local.isEmpty ? '' : ' · $local'}${unavailable ? ' (indisponível)' : ''}',
                        value: checked,
                        onChanged: _busy || (!checked && unavailable) ? null : (_) => _toggle(row.$1, x.id),
                      );
                    }(),
                ]),
            ],
          ],
        ],
        if (_error.isNotEmpty) Banner2(_error),
        if (_busy) const Waiting('A comunicar com o hub…'),
        ButtonRow([
          TextButton(onPressed: _busy ? null : () => Navigator.pop(context), child: const Text('Cancelar')),
          if (has && !blocked)
            FilledButton(
              onPressed: _busy || (initial == null && !_aliasPattern.hasMatch(_alias.text)) ? null : _submit,
              child: Text(initial == null ? 'Adicionar' : 'Guardar ligações'),
            ),
        ]),
      ]),
    );
  }
}
