// «Hoje»: o que mudou na memória desde a meia-noite (hora local), o estado da
// memória automática e as propostas à espera.

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../common.dart';
import '../theme.dart';
import 'accounts_bar.dart';
import 'backfill_panel.dart';
import 'entry_list.dart';
import 'mem_common.dart';
import 'memory_auto_page.dart';

class TodayView extends StatefulWidget {
  final MemNav nav;
  const TodayView({super.key, required this.nav});

  @override
  State<TodayView> createState() => _TodayViewState();
}

class _TodayViewState extends State<TodayView> with MemLoader {
  List<MemEntry> _entries = const [];
  ExtractInfo? _extract;

  @override
  Future<void> fetch() async {
    final api = memApi(context);
    final now = DateTime.now();
    final extract = loadExtract(api);
    final entries = await api.journal(since: DateTime(now.year, now.month, now.day));
    _extract = await extract;
    _entries = entries;
  }

  String _status(ExtractInfo x) {
    if (!x.allowed) return 'Este hub não tem a memória automática (--memory-extract).';
    if (!x.config.enabled) return 'Memória automática desligada (liga-a nas Definições).';
    final saved = _entries.where((e) => e.origin.author == 'extract').length;
    final alone = saved == 0
        ? ''
        : ' · $saved nota${saved == 1 ? '' : 's'} gravada${saved == 1 ? '' : 's'} sozinha${saved == 1 ? '' : 's'}';
    return 'Memória automática ligada: ${x.runsToday} de ${x.config.daily} leituras hoje$alone.';
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    final x = _extract;
    final pending = app.pendingReviews;
    return MemList(onRefresh: reload, children: [
      const Hint('O que as conversas, a memória automática e tu mudaram na memória desde a meia-noite.'),
      ...loadErrorBanner,
      if (x != null)
        MemCard(children: [
          Text(_status(x), style: TextStyle(color: p.text, fontSize: 13.5, height: 1.35)),
          const SizedBox(height: 6),
          AccountsBar(x.accounts, codex: x.codex),
          ButtonRow([
            TextButton(
              onPressed: () async {
                await Navigator.of(context).push(MaterialPageRoute<void>(builder: (_) => const MemoryAutoPage()));
                if (mounted) reload();
              },
              child: const Text('Definições da memória automática'),
            ),
          ]),
        ]),
      if (x != null && x.on) BackfillPanel(autoAccept: x.config.autoAcceptExtract == true, onChange: reload),
      if (pending > 0)
        Banner2(
          '$pending proposta${pending == 1 ? '' : 's'} à espera de aprovação.',
          kind: 'info',
          action: TextButton(
            onPressed: () => widget.nav(const MemView(MemKind.review)),
            child: const Text('Ver «Por rever»'),
          ),
        ),
      if (!loaded)
        const Waiting()
      else
        EntryList(
          entries: _entries,
          busy: busy,
          act: act,
          onOpen: (e) => widget.nav(MemView.scope(e.project, open: e.name)),
        ),
    ]);
  }
}
