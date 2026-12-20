// «Por rever»: as propostas que só entram na memória com aprovação. Aceitar,
// rejeitar (com motivo opcional), editar antes de aceitar e aceitar todas.

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../../core/agent_client.dart';
import '../common.dart';
import '../theme.dart';
import 'mem_common.dart';
import 'mem_diff.dart';
import 'note_form.dart';

class ReviewView extends StatefulWidget {
  const ReviewView({super.key});

  @override
  State<ReviewView> createState() => _ReviewViewState();
}

class _ReviewViewState extends State<ReviewView> with MemLoader {
  List<MemProposal> _pending = const [];
  ExtractInfo? _extract;

  @override
  bool get countsReview => false; // o próprio carregamento atualiza a contagem

  @override
  Future<void> fetch() async {
    final api = memApi(context);
    final app = AppScope.read(context);
    final extract = loadExtract(api);
    final pending = await api.pending();
    _extract = await extract;
    _pending = pending;
    // O emblema da app acompanha o que esta lista acabou de ver.
    app.refreshReviewCount();
  }

  Future<void> _acceptAll(List<MemProposal> batch) async {
    final secrets = batch.where((p) => p.has('secret')).length;
    if (secrets > 0 &&
        !await confirm(context,
            title: '$secrets proposta(s) parecem ter um segredo. Aceitar todas na mesma?', ok: 'Aceitar todas')) {
      return;
    }
    if (!mounted) return;
    final api = memApi(context);
    await act(() async {
      final r = await api.acceptAll();
      if (r.failed.isNotEmpty) {
        throw AgentException(
            '${r.accepted} aceite(s); ${r.failed.length} falharam: ${r.failed.values.join('; ')}');
      }
    });
  }

  Future<void> _reject(MemProposal p) async {
    final why = await promptText(context,
        title: 'Rejeitar «${p.note.name}»', hint: 'Porque não? (opcional)', ok: 'Rejeitar');
    if (why == null || !mounted) return;
    final api = memApi(context);
    await act(() => api.reject(p.id, why: why));
  }

  Future<void> _edit(MemProposal p) async {
    final app = AppScope.read(context);
    final api = memApi(context);
    final create = p.action == 'create';
    final saved = await pushDetail<bool>(
      context,
      (_) => NoteFormPage(
        title: 'Editar a proposta',
        initial: p.note,
        fixedName: !create,
        // Só uma nota nova pode mudar de âmbito.
        scopes: create ? {'': 'Empresa', for (final x in app.projects) x.id: x.name} : null,
        scope: p.project,
        onSave: (n, scope) => api.editProposal(p.id, create ? scope : p.project, n),
      ),
    );
    if (saved == true && mounted) reload();
  }

  void _show(MemProposal p) {
    if (p.action == 'create') {
      pushDetail<void>(context, (_) => NoteTextPage(title: p.note.name, note: p.note));
      return;
    }
    final api = memApi(context);
    pushDetail<void>(
      context,
      (_) => DiffPage(
        title: 'Diferenças · ${p.note.name}',
        // Aqui o «antes» é a nota atual e o «depois» é a proposta.
        loadBefore: () => api.read(p.project, p.note.name),
        after: p.action == 'delete' ? null : p.note,
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    final x = _extract;
    final autoAccept = x != null &&
        ((app.memoryExternal && x.config.autoAcceptConnector == true) ||
            (x.allowed && x.config.autoAcceptExtract == true));
    final batch = _pending.where((q) => q.batchable).toList();
    return MemList(onRefresh: reload, children: [
      if (autoAccept)
        const Banner2(
            'Algumas propostas são aceites sozinhas. Podes desligar esta opção em Definições → Memória automática → Aprovação automática.',
            kind: 'warn'),
      const Hint('As propostas que ficaram nesta lista só entram na memória com a tua aprovação.'),
      if (batch.length < _pending.length)
        const Hint(
            '«Aceitar todas» deixa de fora as propostas de convidados e de conversas que leram memória externa. Aceita-as uma a uma.'),
      ...loadErrorBanner,
      if (batch.length > 1)
        ButtonRow([
          FilledButton(
            onPressed: busy ? null : () => _acceptAll(batch),
            child: Text('Aceitar todas (${batch.length})'),
          ),
        ]),
      const SizedBox(height: 6),
      if (!loaded) const Waiting() else if (_pending.isEmpty && loadError.isEmpty) const Hint('Nada à espera.'),
      for (final q in _pending)
        MemCard(key: ValueKey(q.id), children: [
          HeadWrap([
            Tag(proposalActionLabel(q.action), color: q.action == 'delete' ? p.bad : p.accent),
            NoteName(q.note.name),
            Text(scopeName(app, q.project), style: TextStyle(color: p.muted, fontSize: 13)),
          ]),
          const SizedBox(height: 4),
          Text('${fmtTime(q.created)} · ${whoLabel(app, q.origin)}', style: TextStyle(color: p.muted, fontSize: 12.5)),
          if (q.has('connector')) ...[
            const SizedBox(height: 6),
            HeadWrap([
              Tag('Leu memória externa', color: p.warn),
              Text(sourceLabels(q.origin.sources), style: TextStyle(color: p.muted, fontSize: 13)),
            ]),
            const Banner2('Esta conversa leu memória externa antes de escrever. Confirma o conteúdo antes de aceitar.',
                kind: 'warn'),
          ],
          if (q.has('secret'))
            const Banner2('Parece ter um segredo (password, chave ou token). Guarda só onde ele está.', kind: 'warn'),
          for (final f in q.flags)
            if (proposalFlagTexts[f] != null)
              f == 'no-quote' ? Banner2(proposalFlagTexts[f]!, kind: 'warn') : Hint(proposalFlagTexts[f]!),
          if (q.note.description.isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(top: 6),
              child: Text(q.note.description, style: TextStyle(color: p.text, fontSize: 14, height: 1.35)),
            ),
          if (q.reason.isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(top: 6),
              child: HeadWrap([
                Text('Motivo: ${q.reason}', style: TextStyle(color: p.muted, fontSize: 13, height: 1.35)),
                if (q.confidence.isNotEmpty)
                  Tag(confidenceLabel(q.confidence),
                      color: q.confidence == 'high' ? p.ok : (q.confidence == 'low' ? p.warn : p.muted)),
              ]),
            ),
          if (q.quote.isNotEmpty)
            Container(
              width: double.infinity,
              margin: const EdgeInsets.only(top: 8),
              padding: const EdgeInsets.only(left: 10, top: 2, bottom: 2),
              decoration: BoxDecoration(border: Border(left: BorderSide(color: p.line, width: 3))),
              child: Text(q.quote, style: TextStyle(color: p.muted, fontSize: 13, height: 1.35, fontStyle: FontStyle.italic)),
            ),
          ButtonRow([
            TextButton(onPressed: () => _show(q), child: Text(q.action == 'create' ? 'ver texto' : 'diferenças')),
            if (q.action != 'delete') OutlinedButton(onPressed: busy ? null : () => _edit(q), child: const Text('Editar')),
            OutlinedButton(onPressed: busy ? null : () => _reject(q), child: const Text('Rejeitar')),
            FilledButton(
              onPressed: busy ? null : () => act(() => memApi(context).accept(q.id)),
              child: const Text('Aceitar'),
            ),
          ]),
        ]),
    ]);
  }
}
