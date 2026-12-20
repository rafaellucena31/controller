// O uso das contas numa linha por motor, como na app de secretária
// (memauto.tsx, AccountsBar): o último valor que o hub viu, sem chamadas extra.

import 'package:flutter/material.dart';

import '../../api/models.dart';
import '../common.dart';
import '../theme.dart';
import '../usage.dart';

class AccountsBar extends StatelessWidget {
  final List<AccountUsage> accounts;

  /// O hub tem o Codex (senão só se mostra o Claude).
  final bool codex;
  const AccountsBar(this.accounts, {super.key, this.codex = true});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final by = {for (final a in accounts) a.engine: a};
    return Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
      for (final e in ['claude', if (codex) 'codex']) _line(p, e, by[e]),
    ]);
  }

  Widget _line(Palette p, String engine, AccountUsage? a) {
    final small = TextStyle(color: p.muted, fontSize: 12.5, height: 1.35);
    if (a == null || a.seen == null) {
      return Text('${engineLabel(engine)}: sem dados (ainda não foi usado desde que o hub arrancou)', style: small);
    }
    final rejected = a.status == 'rejected';
    final hot = rejected || (a.worst ?? 0) >= 90;
    final usage = rejected
        ? 'esgotada'
        : (a.windows.isEmpty ? '—' : a.windows.map((w) => '${w.used.round()}% (${windowLabel(w.name)})').join(' · '));
    final old = DateTime.now().difference(a.seen!).inHours >= 6;
    return Text.rich(
      TextSpan(children: [
        TextSpan(text: engineLabel(engine), style: const TextStyle(fontWeight: FontWeight.w700)),
        TextSpan(text: '${a.plan.isEmpty ? '' : ' ${a.plan}'}: $usage'),
        TextSpan(text: ' · visto às ${fmtTime(a.seen)}${old ? ' (velho)' : ''}', style: small),
      ]),
      style: TextStyle(color: hot ? p.warn : p.text, fontSize: 12.5, height: 1.35),
    );
  }
}
