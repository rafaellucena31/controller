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

import 'package:flutter/material.dart';

import '../api/models.dart';
import '../state/app_state.dart';
import 'common.dart';
import 'screen/screen_page.dart';
import 'theme.dart';

/// «online», ou «offline · há 2 h».
String machineStatus(Machine m) {
  if (m.online) return 'online';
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
    final prev = app.previousMachine;
    if (prev == null || app.switching || !app.hub.machines) return const SizedBox.shrink();
    final busy = machineBusyText(prev);
    final tip = 'Voltar a ${prev.name}${busy.isEmpty ? '' : ' ($busy)'}';
    Future<void> go() async {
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
        label: Text(prev.name, maxLines: 1, overflow: TextOverflow.ellipsis),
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

/// O ponto do estado de uma máquina: verde ligada, cinzento desligada.
class MachineDot extends StatelessWidget {
  final bool online;
  final double size;
  const MachineDot({super.key, required this.online, this.size = 9});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Container(
      width: size,
      height: size,
      decoration: BoxDecoration(
        color: online ? p.ok : Colors.transparent,
        shape: BoxShape.circle,
        border: online ? null : Border.all(color: p.muted, width: 1.5),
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
    if (!app.hub.machines || app.machines == null) return const SizedBox.shrink();
    final m = app.currentMachine;
    final back = app.previousMachine != null && !app.switching;
    final String name;
    final String status;
    if (app.switching) {
      name = 'A trocar de máquina…';
      status = '';
    } else if (m != null) {
      name = m.name;
      status = machineStatus(m);
    } else {
      name = 'Hub';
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
            if (m != null) MachineDot(online: m.online) else Icon(Icons.dns_outlined, size: 15, color: p.muted),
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

  Future<void> _pick(BuildContext context, Machine? m) async {
    Navigator.pop(context);
    try {
      await app.selectMachine(m);
    } catch (_) {
      // Sem conseguir voltar a ligar, a app fica no ecrã de ligação, que
      // mostra o erro da tentativa seguinte.
    }
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return ListenableBuilder(
      listenable: app,
      builder: (context, _) {
        final desktops = app.desktops;
        final others = (app.machines ?? const <Machine>[]).where((m) => !m.isDesktop).toList();
        return SafeArea(
          child: ConstrainedBox(
            constraints: BoxConstraints(maxHeight: MediaQuery.sizeOf(context).height * 0.8),
            child: ListView(shrinkWrap: true, children: [
              const SectionTitle('Máquinas'),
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
                  selected: m.id == app.machineId && m.instance == app.instance,
                  selectedTileColor: p.accent.withValues(alpha: 0.12),
                  leading: Padding(
                    padding: const EdgeInsets.only(top: 6, left: 4),
                    child: MachineDot(online: m.online, size: 11),
                  ),
                  title: Text(m.name, maxLines: 1, overflow: TextOverflow.ellipsis),
                  subtitle: Text(
                    [
                      machineStatus(m),
                      if (m.busy > 0) machineBusyText(m),
                      machineShareText(m),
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
                            nav.push(MaterialPageRoute<void>(builder: (_) => ScreenPage(app: app, machine: m)));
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
                  onTap: () => _pick(context, m),
                ),
              ListTile(
                dense: false,
                selected: app.machineId == hubMachine,
                selectedTileColor: p.accent.withValues(alpha: 0.12),
                leading: Icon(Icons.dns_outlined, color: p.muted, size: 20),
                title: const Text('Hub'),
                subtitle: Text('Conversas que não são de máquina nenhuma: correm só no hub, sem ficheiros de um computador.',
                    style: TextStyle(color: p.muted, fontSize: 12)),
                onTap: () => _pick(context, null),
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
              const SizedBox(height: 8),
            ]),
          ),
        );
      },
    );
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
      lead = const MachineDot(online: false);
      name = m.name;
      note = 'offline · sem os ficheiros dela';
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
        if (m != null && canSeeScreen(app, m))
          IconButton(
            tooltip: 'Ver o ecrã de «${m.name}»',
            icon: Icon(Icons.desktop_windows_outlined, size: 18, color: p.muted),
            onPressed: () => openScreen(context, m),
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
