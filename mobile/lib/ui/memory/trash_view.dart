// «Lixo»: as notas apagadas da instância. Recuperar volta a gravá-las como
// estavam; se o nome já estiver ocupado, pede-se outro.

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../common.dart';
import '../theme.dart';
import 'mem_common.dart';
import 'mem_diff.dart';

class TrashView extends StatefulWidget {
  const TrashView({super.key});

  @override
  State<TrashView> createState() => _TrashViewState();
}

class _TrashViewState extends State<TrashView> with MemLoader {
  List<MemEntry> _entries = const [];

  @override
  Future<void> fetch() async => _entries = await memApi(context).trash();

  /// Pede o nome com que recuperar; null = cancelou.
  Future<String?> _askName(MemEntry e, String taken) {
    final ctl = TextEditingController(text: '$taken-antiga');
    final scope = scopeName(AppScope.read(context), e.project);
    return showDialog<String>(
      context: context,
      builder: (c) => AlertDialog(
        title: const Text('Recuperar com outro nome'),
        content: Column(mainAxisSize: MainAxisSize.min, crossAxisAlignment: CrossAxisAlignment.start, children: [
          Text('Já há uma nota «$taken» em $scope. Recuperar com outro nome:'),
          const SizedBox(height: 12),
          TextField(controller: ctl, autofocus: true, autocorrect: false, maxLength: 64),
        ]),
        actions: [
          TextButton(onPressed: () => Navigator.pop(c), child: const Text('Cancelar')),
          FilledButton(onPressed: () => Navigator.pop(c, ctl.text), child: const Text('Recuperar')),
        ],
      ),
    );
  }

  Future<void> _restore(MemEntry e) async {
    final api = memApi(context);
    var name = '';
    await act(() async {
      for (;;) {
        try {
          await api.restore(e.id, name: name);
          return;
        } catch (err) {
          // O único erro que a app trata à parte: o nome está ocupado.
          if (!errorText(err).contains('já existe') || !mounted) rethrow;
          final next = (await _askName(e, name.isEmpty ? e.name : name))?.trim().toLowerCase();
          if (next == null || next.isEmpty) return;
          name = next;
        }
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    return MemList(onRefresh: reload, children: [
      const Hint('Notas apagadas. Recuperar volta a gravá-las tal como estavam.'),
      ...loadErrorBanner,
      if (!loaded) const Waiting() else if (_entries.isEmpty && loadError.isEmpty) const Hint('O lixo está vazio.'),
      for (final e in _entries)
        MemCard(key: ValueKey(e.id), children: [
          HeadWrap([
            NoteName(e.name),
            Text(scopeName(app, e.project), style: TextStyle(color: p.muted, fontSize: 13)),
          ]),
          const SizedBox(height: 4),
          Text('${fmtTime(e.ts)} · ${whoLabel(app, e.origin)}', style: TextStyle(color: p.muted, fontSize: 12.5)),
          if ((e.prev?.description ?? '').isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(top: 6),
              child: Text(e.prev!.description, style: TextStyle(color: p.text, fontSize: 13.5, height: 1.35)),
            ),
          ButtonRow([
            if (e.prev != null)
              TextButton(
                onPressed: () => pushDetail<void>(context, (_) => NoteTextPage(title: e.name, note: e.prev!)),
                child: const Text('ver'),
              ),
            OutlinedButton(onPressed: busy ? null : () => _restore(e), child: const Text('Recuperar')),
          ]),
        ]),
    ]);
  }
}
