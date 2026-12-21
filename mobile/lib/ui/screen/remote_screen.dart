// Remote: as máquinas do hub, se estão ligadas, e o botão para abrir o ecrã
// de cada uma (ver e controlar, em screen_page.dart).
//
// O hub só passa o ecrã a quem está na instância da máquina: abrir uma
// máquina de outra instância (outra empresa) leva primeiro a app para lá,
// como escolhê-la na lista das máquinas.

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
  if (!m.online) return 'Desligada do hub: o COMPILOT dela não está a correr ou não tem rede.';
  if (!m.screen) {
    return 'Não deixa ver o ecrã. Liga-se nas Definições do COMPILOT dela: «Deixar ver e controlar o ecrã desta máquina».';
  }
  return '';
}

class RemoteScreen extends StatefulWidget {
  const RemoteScreen({super.key});

  @override
  State<RemoteScreen> createState() => _RemoteScreenState();
}

class _RemoteScreenState extends State<RemoteScreen> {
  /// A máquina que se está a abrir (a app está a passar para a instância dela).
  String _opening = '';

  Future<void> _open(Machine m) async {
    final app = AppScope.read(context);
    if (m.instance != app.instance) {
      setState(() => _opening = _key(m));
      try {
        await app.selectMachine(m);
        // Quem veio abrir o ecrã não quer a conversa que lá estava aberta por cima dele.
        app.reopen = null;
      } catch (e) {
        if (mounted) showError(context, e);
        return;
      } finally {
        if (mounted) setState(() => _opening = '');
      }
      if (!mounted) return;
    }
    // O que a máquina recusar aparece na página, com «Tentar outra vez».
    await openScreen(context, m);
  }

  static String _key(Machine m) => '${m.instance}|${m.id}';

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final desktops = app.desktops;

    final Widget body;
    if (!app.connected && desktops.isEmpty) {
      body = const EmptyState(icon: Icons.cloud_off_outlined, text: 'Sem ligação ao hub.');
    } else if (!app.hub.machines) {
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
          for (final m in desktops)
            Padding(
              padding: const EdgeInsets.only(bottom: 10),
              child: _RemoteTile(
                key: ValueKey(_key(m)),
                machine: m,
                opening: _opening == _key(m),
                // Uma abertura de cada vez: a troca de instância mexe na ligação toda.
                onOpen: app.switching ? null : () => _open(m),
              ),
            ),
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
  const _RemoteTile({super.key, required this.machine, required this.opening, required this.onOpen});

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
        MachineDot(online: m.online, size: 11),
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
                TextSpan(text: machineStatus(m), style: TextStyle(color: m.online ? p.ok : p.muted)),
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
