// A lista de entradas do diário (mais recentes primeiro), usada no «Hoje», no
// histórico de uma nota e em «o que mudou» de uma conversa. Cada entrada tem
// as suas diferenças e, quando foi gravada sozinha, o «Desfazer».

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../common.dart';
import '../theme.dart';
import 'mem_common.dart';
import 'mem_diff.dart';

class EntryList extends StatelessWidget {
  final List<MemEntry> entries;
  final bool showScope;

  /// Corre uma ação de desfazer e recarrega; null = sem «Desfazer».
  final Future<bool> Function(Future<void> Function() action)? act;

  /// «abrir»: salta para a nota no seu âmbito.
  final void Function(MemEntry e)? onOpen;
  final bool busy;

  const EntryList({super.key, required this.entries, this.showScope = true, this.act, this.onOpen, this.busy = false});

  /// O estado depois de cada entrada é o «antes» da entrada seguinte (mais
  /// recente) da mesma nota. Na mais recente é a nota tal como está agora:
  /// fica de fora do mapa e vai-se buscar; se a entrada não deixou versão, é nada.
  Map<String, MemNote?> _after() {
    final out = <String, MemNote?>{};
    final newer = <String, MemEntry>{};
    for (final e in entries) {
      final key = '${e.project}/${e.name}';
      final n = newer[key];
      if (n != null) {
        out[e.id] = n.prev;
      } else if (e.version.isEmpty) {
        out[e.id] = null;
      }
      newer[key] = e;
    }
    return out;
  }

  Future<void> _undo(BuildContext context, MemEntry e) async {
    final api = memApi(context);
    final run = act;
    if (run == null) return;
    if (e.action == 'delete') {
      if (await confirm(context, title: 'Recuperar a nota «${e.name}»?', ok: 'Recuperar')) {
        await run(() => api.restore(e.id));
      }
    } else if (e.action == 'update' && e.prev != null && e.version.isNotEmpty) {
      if (await confirm(context, title: 'Repor a versão anterior de «${e.name}»?', ok: 'Repor')) {
        await run(() => api.write(e.project, e.prev!, version: e.version));
      }
    } else if (e.action == 'create' && e.version.isNotEmpty) {
      if (await confirm(context,
          title: 'Desfazer a criação de «${e.name}»?', message: 'A nota fica no lixo.', ok: 'Desfazer')) {
        await run(() => api.delete(e.project, e.name, e.version));
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    if (entries.isEmpty) return const Hint('Nada.');
    final after = _after();
    return Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
      for (final e in entries)
        MemCard(children: [
          HeadWrap([
            Tag(entryActionLabel(e.action),
                color: e.action == 'delete' ? p.bad : (e.action == 'create' ? p.ok : p.accent)),
            NoteName(e.name),
            if (e.origin.autoAccepted.isNotEmpty) Tag('aceite sozinha', color: p.ok),
            if (showScope) Text(scopeName(app, e.project), style: TextStyle(color: p.muted, fontSize: 13)),
          ]),
          const SizedBox(height: 4),
          Text('${fmtTime(e.ts)} · ${whoLabel(app, e.origin)}', style: TextStyle(color: p.muted, fontSize: 12.5)),
          if (e.origin.sources.isNotEmpty) Hint('depois de ler ${sourceLabels(e.origin.sources)}'),
          if (e.origin.why.isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: Text(e.origin.why, style: TextStyle(color: p.text, fontSize: 13, height: 1.35)),
            ),
          ButtonRow([
            TextButton(
              onPressed: () => pushDetail<void>(
                context,
                (_) => DiffPage(
                  title: 'Diferenças · ${e.name}',
                  before: e.prev,
                  after: after[e.id],
                  loadAfter: after.containsKey(e.id) ? null : () => memApi(context).read(e.project, e.name),
                  entryVersion: e.version,
                ),
              ),
              child: const Text('diferenças'),
            ),
            if (onOpen != null && e.version.isNotEmpty)
              TextButton(onPressed: () => onOpen!(e), child: const Text('abrir')),
            // Só o que entrou sem ninguém ver: aceite sozinha, ou nota nova da memória automática.
            if (act != null &&
                (e.origin.autoAccepted.isNotEmpty ||
                    (e.origin.author == 'extract' && e.action == 'create' && e.version.isNotEmpty)))
              OutlinedButton(onPressed: busy ? null : () => _undo(context, e), child: const Text('Desfazer')),
          ]),
        ]),
    ]);
  }
}

/// Página com um pedaço do diário: o histórico de uma nota ou o que uma
/// conversa mudou. Quem a abre recarrega quando ela fecha (pode ter havido
/// um «Desfazer»).
class JournalPage extends StatefulWidget {
  final String title;
  final Future<List<MemEntry>> Function() load;
  final bool showScope;
  final String empty;
  const JournalPage({super.key, required this.title, required this.load, this.showScope = true, this.empty = 'Nada.'});

  @override
  State<JournalPage> createState() => _JournalPageState();
}

class _JournalPageState extends State<JournalPage> with MemLoader {
  List<MemEntry> _entries = const [];

  @override
  Future<void> fetch() async => _entries = await widget.load();

  @override
  Widget build(BuildContext context) => Scaffold(
        appBar: AppBar(title: Text(widget.title)),
        body: MemList(onRefresh: reload, children: [
          ...loadErrorBanner,
          if (!loaded)
            const Waiting()
          else if (_entries.isEmpty && loadError.isEmpty)
            Hint(widget.empty)
          else
            EntryList(entries: _entries, showScope: widget.showScope, busy: busy, act: act),
        ]),
      );
}
