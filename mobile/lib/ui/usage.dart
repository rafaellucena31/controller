// Como se mostra o uso das contas (Claude, Codex) e o tamanho da conversa.
// Os textos são os da app de secretária (usage.tsx, memauto.tsx).

import 'package:flutter/material.dart';

import '../api/models.dart';
import 'common.dart';
import 'theme.dart';

String engineLabel(String engine) => engine == 'codex' ? 'Codex' : 'Claude';

/// Nome de uma janela de uso: «5 h», «semana», …
///
/// `seven_day` é a semana de todos os modelos. `seven_day_overage_included`
/// é a semana dos modelos de uma lista à parte que o Claude Code lê da API do
/// uso (os «overage-included models»): nesta conta, o Fable.
String windowLabel(String name) {
  const known = {
    'five_hour': '5 h',
    'seven_day': 'semana',
    'seven_day_opus': 'semana, Opus',
    'seven_day_sonnet': 'semana, Sonnet',
    'seven_day_overage_included': 'semana, Fable',
  };
  final k = known[name];
  if (k != null) return k;
  final m = RegExp(r'^(\d+)_min$').firstMatch(name);
  if (m != null) return '${m[1]} min';
  return name.replaceAll('_', ' ');
}

/// O nome curto de uma janela, para o cabeçalho da conversa: «5 h»,
/// «semana», «Fable», «Opus»…
String windowShort(String name) => switch (name) {
      'seven_day_opus' => 'Opus',
      'seven_day_sonnet' => 'Sonnet',
      'seven_day_overage_included' => 'Fable',
      _ => windowLabel(name),
    };

/// As janelas pela ordem do cabeçalho: 5 h, a semana de todos os modelos, e
/// depois as de modelos à parte.
List<AccountWindow> headerWindows(List<AccountWindow> windows) {
  int rank(String n) => switch (n) { 'five_hour' => 0, 'seven_day' => 1, _ => 2 };
  return [...windows]..sort((a, b) {
      final r = rank(a.name).compareTo(rank(b.name));
      return r != 0 ? r : a.name.compareTo(b.name);
    });
}

/// 950 → «950», 45 300 → «45k», 1 250 000 → «1.3M».
String fmtTokens(int n) {
  if (n < 1000) return '$n';
  if (n < 999500) return '${(n / 1000).round()}k';
  return '${(n / 1e6).toStringAsFixed(1)}M';
}

Color usageColor(Palette p, double pct) => pct > 95 ? p.bad : (pct > 80 ? p.warn : p.muted);

const _weekdays = ['seg', 'ter', 'qua', 'qui', 'sex', 'sáb', 'dom'];

String _resets(DateTime t) {
  final l = t.toLocal();
  return '${_weekdays[l.weekday - 1]} ${l.hour.toString().padLeft(2, '0')}:${l.minute.toString().padLeft(2, '0')}';
}

/// As linhas do detalhe de uma conta: uma por janela e quando foi visto.
List<String> accountDetail(AccountUsage a) {
  final out = <String>[
    for (final w in a.windows)
      '${windowLabel(w.name)}: ${w.used.round()}%${w.resetsAt == null ? '' : ' (renova ${_resets(w.resetsAt!)})'}',
  ];
  if (a.seen == null) {
    out.add('sem dados (ainda não foi usado desde que o hub arrancou)');
  } else {
    final old = DateTime.now().difference(a.seen!).inHours >= 6;
    out.add('visto às ${fmtTime(a.seen)}${old ? ' (velho)' : ''}');
  }
  return out;
}

/// «Claude semana 47% · Fable 91%»: cada janela de uso com a sua
/// percentagem e a cor do aviso dela.
class AccountChip extends StatelessWidget {
  final AccountUsage account;
  const AccountChip(this.account, {super.key});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final name = engineLabel(account.engine);
    final rejected = account.status == 'rejected';
    final windows = headerWindows(account.windows);
    final Widget text;
    if (rejected || windows.isEmpty) {
      text = Text(rejected ? '$name esgotada' : '$name sem dados',
          style: TextStyle(color: rejected ? p.bad : p.muted, fontSize: 12));
    } else {
      text = Text.rich(
        TextSpan(children: [
          TextSpan(text: '$name '),
          for (final (i, w) in windows.indexed) ...[
            if (i > 0) const TextSpan(text: ' · '),
            TextSpan(
                text: '${windowShort(w.name)} ${w.used.round()}%', style: TextStyle(color: usageColor(p, w.used))),
          ],
        ]),
        style: TextStyle(color: p.muted, fontSize: 12),
      );
    }
    return Tooltip(
      message: accountDetail(account).join('\n'),
      triggerMode: TooltipTriggerMode.tap,
      showDuration: const Duration(seconds: 6),
      child: text,
    );
  }
}

/// Um cartão por conta, com uma barra por janela de uso (para as Definições).
class AccountsCard extends StatelessWidget {
  final List<AccountUsage> accounts;
  const AccountsCard(this.accounts, {super.key});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    if (accounts.isEmpty) {
      return Text('Sem dados de uso (ainda não houve pedidos desde que o hub arrancou).',
          style: TextStyle(color: p.muted, fontSize: 13));
    }
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        for (final a in accounts) ...[
          Row(children: [
            Text(engineLabel(a.engine), style: const TextStyle(fontWeight: FontWeight.w600)),
            if (a.plan.isNotEmpty) ...[const SizedBox(width: 8), Tag(a.plan)],
            if (a.status == 'rejected') ...[const SizedBox(width: 8), Tag('esgotada', color: p.bad)],
          ]),
          const SizedBox(height: 6),
          if (a.windows.isEmpty)
            Text('sem dados', style: TextStyle(color: p.muted, fontSize: 13))
          else
            for (final w in a.windows)
              Padding(
                padding: const EdgeInsets.only(bottom: 8),
                child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
                  Row(children: [
                    Expanded(child: Text(windowLabel(w.name), style: TextStyle(color: p.muted, fontSize: 12))),
                    Text('${w.used.round()}%${w.resetsAt == null ? '' : ' · renova ${_resets(w.resetsAt!)}'}',
                        style: TextStyle(color: usageColor(p, w.used), fontSize: 12)),
                  ]),
                  const SizedBox(height: 4),
                  ClipRRect(
                    borderRadius: BorderRadius.circular(4),
                    child: LinearProgressIndicator(
                      value: (w.used / 100).clamp(0, 1).toDouble(),
                      minHeight: 6,
                      backgroundColor: p.panel2,
                      color: w.used > 95 ? p.bad : (w.used > 80 ? p.warn : p.accent),
                    ),
                  ),
                ]),
              ),
          if (a.seen != null)
            Text(accountDetail(a).last, style: TextStyle(color: p.muted, fontSize: 11)),
          const SizedBox(height: 12),
        ],
      ],
    );
  }
}
