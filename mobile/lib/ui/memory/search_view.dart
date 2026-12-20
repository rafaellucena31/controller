// «Procurar»: nas notas da empresa e dos projetos, nos títulos e resumos das
// conversas e, com a memória externa, nas cópias locais.

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../common.dart';
import '../theme.dart';
import 'external_view.dart';
import 'mem_common.dart';

class SearchView extends StatefulWidget {
  final MemNav nav;
  const SearchView({super.key, required this.nav});

  @override
  State<SearchView> createState() => _SearchViewState();
}

class _SearchViewState extends State<SearchView> {
  final _query = TextEditingController();
  List<MemHit>? _hits;
  bool _busy = false;
  String _error = '';
  int _seq = 0;

  @override
  void dispose() {
    _query.dispose();
    super.dispose();
  }

  Future<void> _run() async {
    final q = _query.text.trim();
    if (q.isEmpty) return;
    final seq = ++_seq;
    setState(() {
      _busy = true;
      _error = '';
      _hits = null;
    });
    try {
      final hits = await memApi(context).search(q, external: AppScope.read(context).memoryExternal);
      if (!mounted || seq != _seq) return;
      setState(() => _hits = hits);
    } catch (e) {
      if (!mounted || seq != _seq) return;
      setState(() => _error = errorText(e));
    }
    if (mounted && seq == _seq) setState(() => _busy = false);
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    final hits = _hits;
    final external = hits?.where((h) => h.external != null).length ?? 0;
    return MemList(onRefresh: _run, children: [
      Hint('Nas notas da empresa e dos projetos${app.memoryExternal ? ', nas cópias locais das memórias externas' : ''} '
          'e nos títulos e resumos das conversas. Todas as palavras têm de aparecer.'),
      const SizedBox(height: 6),
      Row(children: [
        Expanded(
          child: TextField(
            controller: _query,
            textInputAction: TextInputAction.search,
            decoration: const InputDecoration(hintText: 'ex.: documentação 119'),
            onChanged: (_) => setState(() {}),
            onSubmitted: (_) => _run(),
          ),
        ),
        const SizedBox(width: 8),
        FilledButton(
          onPressed: _busy || _query.text.trim().isEmpty ? null : _run,
          child: const Text('Procurar'),
        ),
      ]),
      const SizedBox(height: 10),
      if (_error.isNotEmpty) Banner2(_error),
      if (_busy) const Waiting('A procurar…'),
      if (hits != null && hits.any((h) => h.externalTruncated))
        Hint('São apresentados apenas os primeiros $external resultados externos. Afina a procura para ver os restantes.'),
      if (hits != null && hits.isEmpty) const Hint('Nada encontrado.'),
      for (final h in hits ?? const <MemHit>[])
        if (h.external != null)
          ExternalNoteCard(source: h.external!, project: h.project, note: h.note)
        else if (h.session != null)
          MemCard(
            onTap: () => widget.nav(MemView.scope(h.project, sessions: true)),
            children: [
              HeadWrap([
                Text(h.session!.title.isEmpty ? 'Conversa' : h.session!.title,
                    style: const TextStyle(fontWeight: FontWeight.w600)),
                Text(scopeName(app, h.project), style: TextStyle(color: p.muted, fontSize: 13)),
                const Tag('Conversa'),
              ]),
              if (h.session!.summary.isNotEmpty)
                Padding(
                  padding: const EdgeInsets.only(top: 6),
                  child: Text(h.session!.summary, style: TextStyle(color: p.text, fontSize: 13.5, height: 1.35)),
                ),
            ],
          )
        else
          MemCard(
            onTap: () => widget.nav(MemView.scope(h.project, open: h.note.name)),
            children: [
              HeadWrap([
                NoteName(h.note.name),
                Text(scopeName(app, h.project), style: TextStyle(color: p.muted, fontSize: 13)),
                Tag(typeLabel(h.note.type)),
              ]),
              if (h.note.description.isNotEmpty)
                Padding(
                  padding: const EdgeInsets.only(top: 6),
                  child: Text(h.note.description, style: TextStyle(color: p.text, fontSize: 13.5, height: 1.35)),
                ),
            ],
          ),
    ]);
  }
}
