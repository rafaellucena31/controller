// Remote: as máquinas do hub, se estão ligadas, e o botão para abrir o ecrã
// de cada uma (ver e controlar, em screen_page.dart).
//
// O hub só passa o ecrã a quem está na instância da máquina: abrir uma
// máquina de outra instância (outra empresa) leva primeiro a app para lá,
// como escolhê-la na lista das máquinas.
//
// Um hub com --screen mostra também o ecrã da máquina onde corre. Se ela já
// estiver na lista (tem COMPILOT), a linha é a mesma e abre-se pelo hub.

import 'package:flutter/material.dart';

import '../../api/models.dart';
import '../../state/app_state.dart';
import '../common.dart';
import '../machines.dart';
import '../theme.dart';
import 'screen_page.dart';

/// Porque é que não dá para abrir o ecrã de [m] ('' = dá).
String remoteBlocked(AppState app, Machine m) {
  if (!app.hub.screen) return 'O hub ainda não passa o ecrã das máquinas: falta atualizá-lo.';
  if (!m.online && m.id == hubMachine) return 'Sem ligação ao hub.';
  if (m.screenServer) return '';
  if (!m.online) return 'Desligada do hub: o COMPILOT dela não está a correr ou não tem rede.';
  if (!m.screen) {
    return 'Não deixa ver o ecrã. Liga-se nas Definições do COMPILOT dela: «Deixar ver e controlar o ecrã desta máquina».';
  }
  return '';
}

/// As linhas de um hub: uma por máquina, cada uma com o caminho por onde se abre.
List<Machine> remoteMachines(AppState app) {
  final out = <Machine>[];
  for (final d in app.desktops) {
    final m = screenTarget(app, d);
    if (m.id == hubMachine && out.any((x) => x.id == hubMachine)) continue;
    out.add(m);
  }
  final own = hubScreen(app);
  if (own != null && !out.any((x) => x.id == hubMachine)) out.add(own);
  return out;
}

class RemoteScreen extends StatefulWidget {
  const RemoteScreen({super.key});

  @override
  State<RemoteScreen> createState() => _RemoteScreenState();
}

class _RemoteScreenState extends State<RemoteScreen> {
  /// A máquina que se está a abrir (a app está a passar para a instância dela).
  String _opening = '';

  Future<void> _open(AppState app, Machine m) async {
    // Passar para outra instância religa ao hub, e a lista daqui fica vazia por
    // um instante: a página do ecrã abre já, a dizer que está a ligar.
    if (m.instance != app.instance) {
      setState(() => _opening = _key(app, m));
      final before = app.currentMachine;
      try {
        await Navigator.of(context).push(MaterialPageRoute<void>(
            builder: (_) => ScreenPage(app: app, machine: m, prepare: () => _goTo(app, m))));
      } finally {
        if (mounted) setState(() => _opening = '');
      }
      // Nessa instância não há conversas para ver: volta-se à máquina de antes.
      if (m.remoteOnly && app.instance == m.instance) {
        try {
          await app.selectMachine(before);
          app.reopen = null;
        } catch (_) {
          // Sem ligação: a app fica no ecrã de ligação, que mostra o erro.
        }
      }
      return;
    }
    // O que a máquina recusar aparece na página, com «Tentar outra vez».
    await Navigator.of(context).push(MaterialPageRoute<void>(builder: (_) => ScreenPage(app: app, machine: m)));
  }

  /// Leva a app para a instância da máquina, se ainda não estiver nela.
  static Future<void> _goTo(AppState app, Machine m) async {
    if (m.instance == app.instance) return;
    await app.selectMachine(m);
    // Quem veio abrir o ecrã não quer a conversa que lá estava aberta por cima dele.
    app.reopen = null;
  }

  static String _key(AppState app, Machine m) => '${app.shellKey}|${m.instance}|${m.id}';

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    return ListenableBuilder(listenable: app.hubs, builder: (context, _) => _page(context, app, p));
  }

  Widget _page(BuildContext context, AppState app, Palette p) {
    final several = app.hubs.several;
    // Com vários hubs ligados, as máquinas de todos: abrir um ecrã não obriga a
    // passar para o hub dele.
    final hubs = several ? app.hubs.apps : [app];
    final desktops = [for (final a in hubs) ...remoteMachines(a)];

    final Widget body;
    if (!app.connected && desktops.isEmpty && (app.switching || app.connecting)) {
      body = const Center(child: CircularProgressIndicator());
    } else if (!app.connected && desktops.isEmpty) {
      body = const EmptyState(icon: Icons.cloud_off_outlined, text: 'Sem ligação ao hub.');
    } else if (desktops.isEmpty && !app.hub.machines) {
      body = const EmptyState(icon: Icons.desktop_windows_outlined, text: 'Este hub não tem lista de máquinas.');
    } else if (desktops.isEmpty) {
      body = const EmptyState(
        icon: Icons.desktop_windows_outlined,
        text: 'Ainda nenhum COMPILOT se apresentou a este hub.\n\nAs máquinas aparecem aqui quando o COMPILOT delas '
            'estiver atualizado e ligado.',
      );
    } else {
      body = ListView(
        padding: const EdgeInsets.fromLTRB(12, 0, 12, 24),
        children: [
          for (final a in hubs) ...[
            if (several && remoteMachines(a).isNotEmpty) SectionTitle(a.profile?.label ?? ''),
            for (final m in remoteMachines(a))
              Padding(
                padding: const EdgeInsets.only(bottom: 10),
                child: AppScope(
                  key: ValueKey(_key(a, m)),
                  state: a,
                  child: _RemoteTile(
                    machine: m,
                    opening: _opening == _key(a, m),
                    // Uma abertura de cada vez: a troca de instância mexe na ligação toda.
                    onOpen: a.switching ? null : () => _open(a, m),
                  ),
                ),
              ),
          ],
        ],
      );
    }

    return Align(
      alignment: Alignment.topCenter,
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 820),
        child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 14, 16, 4),
            child: Text('Remote', style: TextStyle(color: p.text, fontSize: 20, fontWeight: FontWeight.w700)),
          ),
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 0, 16, 12),
            child: Text('Ver e controlar o ecrã de uma máquina, com o rato e o teclado.',
                style: TextStyle(color: p.muted, fontSize: 13)),
          ),
          Expanded(child: body),
        ]),
      ),
    );
  }
}

class _RemoteTile extends StatelessWidget {
  final Machine machine;
  final bool opening;
  final VoidCallback? onOpen;
  const _RemoteTile({required this.machine, required this.opening, required this.onOpen});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final m = machine;
    final blocked = remoteBlocked(app, m);
    final other = m.instance != app.instance;
    return Container(
      decoration: BoxDecoration(
          color: p.panel, borderRadius: BorderRadius.circular(12), border: Border.all(color: p.line)),
      padding: const EdgeInsets.fromLTRB(16, 12, 12, 12),
      child: Row(children: [
        MachineDot(online: m.online || m.screenServer, size: 11),
        const SizedBox(width: 14),
        Expanded(
          child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
            Text(m.name,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(color: p.text, fontSize: 15.5, fontWeight: FontWeight.w600)),
            const SizedBox(height: 2),
            Text.rich(
              TextSpan(children: [
                if (m.online || !m.screenServer)
                  TextSpan(text: machineStatus(m), style: TextStyle(color: m.online ? p.ok : p.muted)),
                if (m.id == hubMachine) TextSpan(text: ' · pelo hub', style: TextStyle(color: p.muted)),
                // O COMPILOT está fechado ou noutro hub, mas o ecrã vê-se na mesma.
                if (m.screenServer && !m.online) TextSpan(text: 'online', style: TextStyle(color: p.ok)),
                if (m.screenServer) TextSpan(text: ' · pelo servidor', style: TextStyle(color: p.muted)),
                if (m.screenServer && !m.online)
                  TextSpan(text: ' · COMPILOT não ligado a este hub', style: TextStyle(color: p.muted)),
                if (other) TextSpan(text: ' · outra instância', style: TextStyle(color: p.muted)),
              ]),
              style: const TextStyle(fontSize: 12.5),
            ),
            if (blocked.isNotEmpty && (m.online || !app.hub.screen))
              Padding(
                padding: const EdgeInsets.only(top: 4),
                child: Text(blocked, style: TextStyle(color: p.muted, fontSize: 12)),
              ),
          ]),
        ),
        const SizedBox(width: 12),
        FilledButton.tonalIcon(
          onPressed: blocked.isEmpty ? onOpen : null,
          icon: opening
              ? const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2))
              : const Icon(Icons.desktop_windows_outlined, size: 18),
          label: Text(opening ? 'A abrir…' : 'Abrir'),
        ),
      ]),
    );
  }
}
