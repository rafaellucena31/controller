// As máquinas do hub: a barra por cima da lista de conversas (de que máquina
// são as conversas à vista), a folha para escolher outra, e a linha do
// cabeçalho da conversa que diz se a máquina dela está ligada.
//
//   ● ALS EUPTFWW069  online  ⇄ ▾   <- barra: toca para trocar; ⇄ volta à anterior
//   ┌──────────────────────────┐
//   │ ● ALS EUPTFWW069  online │
//   │ ○ WS WSPTLWLB4M2W273     │    <- outra instância: a ligação muda
//   │ ▣ Hub                    │    <- conversas que não são de máquina nenhuma
//   └──────────────────────────┘
//
// Com vários hubs ligados a barra diz também o hub, e a folha tem as máquinas
// de cada um: escolher uma de outro hub passa a app para ele.

import 'package:flutter/material.dart';

import '../api/models.dart';
import '../state/app_state.dart';
import 'common.dart';
import 'screen/screen_page.dart';
import 'theme.dart';

/// Só o ecrã da máquina se alcança por este hub: o controller-server dela está
/// ligado a ele, mas o COMPILOT não (está fechado, ou ligado a outro hub).
bool machineScreenOnly(Machine m) => !m.online && m.screenServer;

/// «online», «só ecrã», ou «offline · há 2 h».
String machineStatus(Machine m) {
  if (m.online) return 'online';
  if (machineScreenOnly(m)) return 'só ecrã';
  if (m.seen == null) return 'offline';
  final ago = fmtAgo(m.seen);
  if (ago == 'agora') return 'offline · agora mesmo';
  return ago.contains('/') ? 'offline · desde $ago' : 'offline · há $ago';
}

/// O que a máquina aceita de pedidos feitos aqui, por extenso.
String machineShareText(Machine m) => switch (m.share) {
      'write' => 'lê e altera ficheiros',
      'read' => 'só leitura',
      _ => 'não aceita pedidos de outros dispositivos',
    };

/// «1 pedido a correr», «3 pedidos a correr», ou '' sem nenhum.
String machineBusyText(Machine m) => switch (m.busy) {
      <= 0 => '',
      1 => '1 pedido a correr',
      _ => '${m.busy} pedidos a correr',
    };

/// A altura do botão de voltar na barra das máquinas: a barra dá-lhe o espaço
/// da sua margem, para não crescer.
const switchBackHeight = 36.0;

/// O botão que volta à máquina em que se estava antes (quem trabalha em duas
/// alterna entre elas com um toque). Um ponto marca que ela tem pedidos a
/// correr. Sem máquina anterior não mostra nada.
class MachineSwitchBack extends StatelessWidget {
  /// Mostra o nome da máquina ao lado do ícone.
  final bool withName;
  const MachineSwitchBack({super.key, this.withName = false});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    // Vindo de outro hub, volta-se a ele; senão, à máquina anterior deste.
    final hub = app.hubs.back;
    final prev = hub == null ? app.previousMachine : hub.currentMachine;
    if (app.switching || (hub == null && (prev == null || !app.hub.machines))) return const SizedBox.shrink();
    final busy = prev == null ? '' : machineBusyText(prev);
    final name = [
      if (hub != null) hub.profile?.label ?? '',
      if (prev != null) prev.name,
    ].where((s) => s.isNotEmpty).join(' · ');
    final tip = 'Voltar a $name${busy.isEmpty ? '' : ' ($busy)'}';
    Future<void> go() async {
      if (hub != null) {
        app.hubs.select(hub);
        return;
      }
      try {
        await app.selectMachine(prev);
      } catch (_) {
        // Sem conseguir voltar a ligar, a app fica no ecrã de ligação.
      }
    }

    final icon = Badge(
      isLabelVisible: busy.isNotEmpty,
      smallSize: 7,
      backgroundColor: p.warn,
      child: Icon(Icons.swap_horiz, size: 20, color: p.muted),
    );
    if (!withName) {
      return IconButton(
        tooltip: tip,
        icon: icon,
        onPressed: go,
        padding: EdgeInsets.zero,
        constraints: const BoxConstraints.tightFor(width: 44, height: switchBackHeight),
        style: IconButton.styleFrom(tapTargetSize: MaterialTapTargetSize.shrinkWrap),
      );
    }
    return Tooltip(
      message: tip,
      child: TextButton.icon(
        onPressed: go,
        icon: icon,
        label: Text(name, maxLines: 1, overflow: TextOverflow.ellipsis),
        style: TextButton.styleFrom(
          foregroundColor: p.muted,
          textStyle: Theme.of(context).textTheme.bodySmall?.copyWith(fontSize: 12.5),
          padding: const EdgeInsets.symmetric(horizontal: 8),
          minimumSize: const Size(0, 28),
          tapTargetSize: MaterialTapTargetSize.shrinkWrap,
        ),
      ),
    );
  }
}

/// O ponto do estado de uma máquina: verde ligada, cinzento desligada, só o
/// contorno a verde se dela só se alcança o ecrã.
class MachineDot extends StatelessWidget {
  final bool online;
  final bool screenOnly;
  final double size;
  const MachineDot({super.key, required this.online, this.screenOnly = false, this.size = 9});

  MachineDot.of(Machine m, {Key? key, double size = 9})
      : this(key: key, online: m.online, screenOnly: machineScreenOnly(m), size: size);

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Container(
      width: size,
      height: size,
      decoration: BoxDecoration(
        color: online ? p.ok : Colors.transparent,
        shape: BoxShape.circle,
        border: online ? null : Border.all(color: screenOnly ? p.ok : p.muted, width: 1.5),
      ),
    );
  }
}

/// A barra por cima da lista: a máquina cujas conversas se estão a ver.
class MachineBar extends StatelessWidget {
  const MachineBar({super.key});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final several = app.hubs.several;
    final known = app.hub.machines && app.machines != null;
    if (!known && !several) return const SizedBox.shrink();
    final m = app.currentMachine;
    final back = (app.hubs.back != null || app.previousMachine != null) && !app.switching;
    final hubName = several ? app.profile?.label ?? '' : '';
    final String name;
    final String status;
    if (app.switching) {
      name = 'A trocar de máquina…';
      status = '';
    } else if (m != null) {
      name = hubName.isEmpty ? m.name : '$hubName · ${m.name}';
      status = machineStatus(m);
    } else if (!known) {
      name = hubName;
      status = '';
    } else {
      name = hubName.isEmpty ? 'Hub' : hubName;
      status = 'conversas sem máquina';
    }
    return Material(
      color: p.bg,
      child: InkWell(
        onTap: app.switching ? null : () => showMachineSheet(context),
        child: Container(
          decoration: BoxDecoration(border: Border(bottom: BorderSide(color: p.line))),
          // A altura é a do botão de voltar, haja ou não: a barra não cresce
          // quando ele aparece.
          padding: const EdgeInsets.fromLTRB(16, 1, 8, 1),
          constraints: const BoxConstraints(minHeight: switchBackHeight + 3),
          child: Row(children: [
            if (m != null) MachineDot.of(m) else Icon(Icons.dns_outlined, size: 15, color: p.muted),
            const SizedBox(width: 10),
            // O nome tem prioridade: o estado só ocupa o que sobrar.
            Expanded(
              child: Row(children: [
                Flexible(
                  child: Text(name,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(color: p.text, fontSize: 13.5, fontWeight: FontWeight.w600)),
                ),
                if (status.isNotEmpty) ...[
                  const SizedBox(width: 8),
                  Text(status,
                      maxLines: 1, style: TextStyle(color: m != null && m.online ? p.ok : p.muted, fontSize: 12.5)),
                ],
              ]),
            ),
            const MachineSwitchBack(),
            const SizedBox(width: 8),
            // Com o botão de voltar, o espaço é do nome da máquina.
            if (!back) Text('Máquinas', style: TextStyle(color: p.muted, fontSize: 12)),
            Icon(Icons.expand_more, size: 18, color: p.muted),
          ]),
        ),
      ),
    );
  }
}

/// A folha com as máquinas do hub: escolher de qual se veem as conversas.
Future<void> showMachineSheet(BuildContext context) {
  final app = AppScope.read(context);
  return showModalBottomSheet<void>(
    context: context,
    isScrollControlled: true,
    builder: (sheet) => _MachineSheet(app: app),
  );
}

class _MachineSheet extends StatelessWidget {
  final AppState app;
  const _MachineSheet({required this.app});

  Future<void> _pick(BuildContext context, AppState app, Machine? m) async {
    Navigator.pop(context);
    try {
      await app.hubs.goMachine(app, m);
    } catch (_) {
      // Sem conseguir voltar a ligar, a app fica no ecrã de ligação, que
      // mostra o erro da tentativa seguinte.
    }
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final hubs = app.hubs;
    return ListenableBuilder(
      listenable: hubs,
      builder: (context, _) {
        final several = hubs.several;
        return SafeArea(
          child: ConstrainedBox(
            constraints: BoxConstraints(maxHeight: MediaQuery.sizeOf(context).height * 0.8),
            child: ListView(shrinkWrap: true, children: [
              if (!several) const SectionTitle('Máquinas'),
              for (final a in hubs.apps) ...[
                if (several) SectionTitle('${a.profile?.label ?? ''}${a.connected ? '' : ' · sem ligação'}'),
                ..._machines(context, a, p),
              ],
              // Ligar outro hub, ou desligar um destes.
              if (app.settings.profiles.length > 1) ...[
                const Divider(height: 1),
                ListTile(
                  leading: Icon(Icons.hub_outlined, color: p.muted, size: 20),
                  title: const Text('Ligar ou desligar hubs'),
                  onTap: () {
                    Navigator.of(context).popUntil((r) => r.isFirst);
                    hubs.showTab(settingsTab);
                  },
                ),
              ],
              const SizedBox(height: 8),
            ]),
          ),
        );
      },
    );
  }

  /// As linhas de um hub: as máquinas dele, as conversas sem máquina e os
  /// outros dispositivos.
  List<Widget> _machines(BuildContext context, AppState app, Palette p) {
    final here = app == app.hubs.current;
    if (!app.hub.machines) {
      return [
        ListTile(
          selected: here,
          selectedTileColor: p.accent.withValues(alpha: 0.12),
          leading: Icon(Icons.dns_outlined, color: p.muted, size: 20),
          title: const Text('Conversas deste hub'),
          onTap: () {
            Navigator.pop(context);
            app.hubs.select(app);
          },
        ),
      ];
    }
    final desktops = app.chatDesktops;
    final others = (app.machines ?? const <Machine>[]).where((m) => !m.isDesktop).toList();
    return [
      if (desktops.isEmpty)
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 4, 16, 12),
          child: Text(
              'Ainda nenhum COMPILOT se apresentou a este hub. As máquinas aparecem aqui quando o COMPILOT delas '
              'estiver atualizado e ligado.',
              style: TextStyle(color: p.muted, fontSize: 13)),
        ),
      for (final m in desktops)
        ListTile(
          dense: false,
          selected: here && m.id == app.machineId && m.instance == app.instance,
          selectedTileColor: p.accent.withValues(alpha: 0.12),
          leading: Padding(
            padding: const EdgeInsets.only(top: 6, left: 4),
            child: MachineDot.of(m, size: 11),
          ),
          title: Text(m.name, maxLines: 1, overflow: TextOverflow.ellipsis),
          subtitle: Text(
            [
              machineStatus(m),
              if (m.busy > 0) machineBusyText(m),
              // Sem o COMPILOT ligado aqui não há pedidos a aceitar ou recusar.
              machineScreenOnly(m) ? 'pelo servidor · COMPILOT não ligado a este hub' : machineShareText(m),
              if (m.instance != app.instance) 'outra instância',
            ].join(' · '),
            style: TextStyle(color: p.muted, fontSize: 12),
          ),
          trailing: canSeeScreen(app, m)
              ? IconButton(
                  tooltip: 'Ver o ecrã de «${m.name}»',
                  icon: const Icon(Icons.desktop_windows_outlined, size: 20),
                  onPressed: () {
                    // A folha fecha-se; o ecrã abre por cima da app.
                    final nav = Navigator.of(context);
                    nav.pop();
                    nav.push(MaterialPageRoute<void>(builder: (_) => ScreenPage(app: app, machine: screenTarget(app, m))));
                  },
                )
              : !m.online && m.instance == app.instance
                  ? IconButton(
                      tooltip: 'Esquecer esta máquina',
                      icon: const Icon(Icons.close, size: 18),
                      onPressed: () async {
                        final ok = await confirm(context,
                            title: 'Esquecer «${m.name}»?',
                            message: 'Sai da lista das máquinas. As conversas dela ficam no hub, e ela volta a '
                                'aparecer se o COMPILOT dela se ligar.',
                            ok: 'Esquecer');
                        if (ok && context.mounted) await guard(context, () => app.forgetMachine(m));
                      },
                    )
                  : null,
          onTap: () => _pick(context, app, m),
        ),
      ListTile(
        dense: false,
        selected: here && app.machineId == hubMachine,
        selectedTileColor: p.accent.withValues(alpha: 0.12),
        leading: Icon(Icons.dns_outlined, color: p.muted, size: 20),
        title: const Text('Hub'),
        subtitle: Text('Conversas que não são de máquina nenhuma: correm só no hub, sem ficheiros de um computador.',
            style: TextStyle(color: p.muted, fontSize: 12)),
        trailing: switch (hubScreen(app)) {
          final Machine h when h.online => IconButton(
              tooltip: 'Ver o ecrã de «${h.name}»',
              icon: const Icon(Icons.desktop_windows_outlined, size: 20),
              onPressed: () {
                final nav = Navigator.of(context);
                nav.pop();
                nav.push(MaterialPageRoute<void>(builder: (_) => ScreenPage(app: app, machine: h)));
              },
            ),
          _ => null,
        },
        onTap: () => _pick(context, app, null),
      ),
      if (others.isNotEmpty) ...[
        const SectionTitle('Outros dispositivos'),
        for (final m in others)
          ListTile(
            dense: true,
            leading: Icon(Icons.smartphone, size: 18, color: m.online ? p.ok : p.muted),
            title: Text(m.self ? '${m.name} (este)' : m.name, maxLines: 1, overflow: TextOverflow.ellipsis),
            subtitle: Text(machineStatus(m), style: TextStyle(color: p.muted, fontSize: 12)),
          ),
      ],
    ];
  }
}

/// A linha do cabeçalho de uma conversa: a máquina dela e se está ligada.
/// [machineId] é o id, [hubMachine], ou '' (não mostra nada).
class MachineLine extends StatelessWidget {
  final String machineId;
  const MachineLine({super.key, required this.machineId});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    if (!app.hub.machines || machineId.isEmpty) return const SizedBox.shrink();
    final m = machineId == hubMachine ? null : app.machine(machineId);
    // O ecrã que se pode ver daqui: o da máquina, ou o da máquina do hub.
    final view = machineId == hubMachine ? hubScreen(app) : m;
    final Widget lead;
    final String name;
    final String note;
    Color color = p.muted;
    if (machineId == hubMachine) {
      lead = Icon(Icons.dns_outlined, size: 14, color: p.muted);
      name = 'Hub';
      note = 'sem máquina: o modelo não tem ficheiros de um computador';
    } else if (m == null) {
      lead = const MachineDot(online: false);
      name = 'Máquina desconhecida';
      note = 'os pedidos correm sem os ficheiros dela';
    } else if (!m.online) {
      lead = MachineDot.of(m);
      name = m.name;
      note = '${machineScreenOnly(m) ? 'só ecrã' : 'offline'} · sem os ficheiros dela';
    } else {
      lead = const MachineDot(online: true);
      name = m.name;
      color = p.ok;
      note = switch (m.share) {
        'write' => 'online',
        'read' => 'online · só leitura',
        _ => 'online · não aceita pedidos daqui',
      };
    }
    return Container(
      width: double.infinity,
      decoration: BoxDecoration(color: p.bg, border: Border(bottom: BorderSide(color: p.line))),
      padding: const EdgeInsets.fromLTRB(16, 6, 8, 6),
      child: Row(children: [
        lead,
        const SizedBox(width: 8),
        Expanded(
          child: Text.rich(
            TextSpan(children: [
              TextSpan(text: name, style: TextStyle(color: p.text, fontWeight: FontWeight.w600)),
              TextSpan(text: '  $note', style: TextStyle(color: color)),
            ]),
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: const TextStyle(fontSize: 12.5),
          ),
        ),
        // Destravar à distância o que está à espera no ecrã da máquina.
        if (view != null && canSeeScreen(app, view))
          IconButton(
            tooltip: 'Ver o ecrã de «${view.name}»',
            icon: Icon(Icons.desktop_windows_outlined, size: 18, color: p.muted),
            onPressed: () => openScreen(context, view),
            padding: EdgeInsets.zero,
            constraints: const BoxConstraints.tightFor(width: 40, height: 28),
            style: IconButton.styleFrom(tapTargetSize: MaterialTapTargetSize.shrinkWrap),
          ),
        // Com a lista escondida (ou no telemóvel) é por aqui que se alterna.
        const MachineSwitchBack(withName: true),
      ]),
    );
  }
}

/// O aviso sobre a máquina no último pedido feito aqui, ou null se correu
/// tudo como pedido.
///
/// [online] diz se a máquina está ligada agora: enquanto continuar offline, a
/// linha da máquina já o diz e o aviso seria repetido.
String? turnMachineNotice(TurnMachine? via, {required bool askedWrite, bool online = true}) {
  if (via == null) return null;
  return switch (via.state) {
    'offline' => online
        ? '«${via.name}» estava offline no último pedido: correu sem os ficheiros dela.'
        : null,
    'denied' =>
      '«${via.name}» não aceita pedidos de outros dispositivos (muda-se nas Definições do COMPILOT dessa máquina): '
          'este pedido corre sem os ficheiros dela.',
    _ => askedWrite && !via.write
        ? '«${via.name}» só aceita leitura de outros dispositivos: este pedido não pode alterar ficheiros nem correr comandos.'
        : null,
  };
}
