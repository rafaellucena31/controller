// A moldura da app depois de ligada: as seis áreas (Conversas, Memória,
// Coworking, Remote, Definições, Ajuda) e a faixa do estado da ligação.
//
//   telemóvel (< 720)            tablet (>= 720)
//   ┌──────────────┐             ┌────┬─────────┬──────────────┐
//   │ lista        │  toque →    │    │ lista   │ conversa     │
//   │              │  conversa   │rail│         │              │
//   ├──────────────┤  em ecrã    │    │         │              │
//   │ barra de nav │  inteiro    └────┴─────────┴──────────────┘
//   └──────────────┘
//
// No tablet, um botão no cabeçalho da conversa esconde a lista (a conversa
// fica com o ecrã todo) e volta a mostrá-la. Sem conversa aberta a lista
// aparece sempre: é por ela que se escolhe uma.
//
// Várias máquinas (duas empresas, por exemplo): ao trocar de máquina reabre-se
// a conversa que lá estava aberta, e um pedido que acabe numa máquina que não
// está à vista dá um aviso com um botão para lá ir.

import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../api/models.dart';
import '../state/app_state.dart';
import '../state/chat_store.dart';
import 'chat/chat_view.dart';
import 'common.dart';
import 'conversations.dart';
import 'screen/remote_screen.dart';
import 'cowork/cowork_screen.dart';
import 'help/help_screen.dart';
import 'memory/memory_screen.dart';
import 'settings/settings_screen.dart';
import 'theme.dart';

class Shell extends StatefulWidget {
  const Shell({super.key});

  @override
  State<Shell> createState() => _ShellState();
}

class _ShellState extends State<Shell> {
  int _tab = 0;
  Chat? _chat;
  AppState? _app;

  /// Há uma conversa por reabrir já marcada para o fim deste desenho.
  bool _reopening = false;

  /// Quando acabou o último pedido feito aqui em cada máquina.
  final Map<String, DateTime> _turnDone = {};

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final app = AppScope.read(context);
    if (_app != app) {
      _app = app;
      app.chats.onTurnDone = _onTurnDone;
      app.onMachineDone = _onMachineDone;
    }
  }

  @override
  void dispose() {
    if (_app?.chats.onTurnDone == _onTurnDone) _app?.chats.onTurnDone = null;
    if (_app?.onMachineDone == _onMachineDone) _app?.onMachineDone = null;
    super.dispose();
  }

  /// A conversa é de uma máquina que não é a que se está a ver.
  bool _elsewhere(Chat chat) {
    final app = _app!;
    return app.byMachine && chat.machine.isNotEmpty && chat.machine != app.machineId;
  }

  /// Um pedido acabou: vibra e, se a conversa não estiver à vista, avisa.
  void _onTurnDone(Chat chat, bool ok) {
    if (!mounted || !(_app?.settings.notify ?? false)) return;
    final app = _app!;
    HapticFeedback.mediumImpact();
    final away = _elsewhere(chat);
    if (away) _turnDone[chat.machine] = DateTime.now();
    final visible = _tab == 0 && _chat == chat;
    if (visible) return;
    final title = chat.title.isEmpty ? 'conversa' : '«${chat.title}»';
    final where = !away
        ? ''
        : ' (${chat.machine == hubMachine ? 'Hub' : app.machine(chat.machine)?.name ?? 'outra máquina'})';
    ScaffoldMessenger.maybeOf(context)
      ?..hideCurrentSnackBar()
      ..showSnackBar(SnackBar(
        persist: false, // com um botão, o aviso ficaria até alguém o fechar
        content: Text(ok ? 'Pedido concluído em $title$where.' : 'O pedido em $title$where acabou com erro.'),
        action: SnackBarAction(label: 'Abrir', onPressed: () => _openThere(chat)),
      ));
  }

  /// Um pedido acabou numa máquina que não está à vista (noutra empresa, por
  /// exemplo): avisa, com um botão para lá ir.
  void _onMachineDone(Machine m) {
    if (!mounted || !(_app?.settings.notify ?? false)) return;
    final app = _app!;
    // Um pedido feito aqui já deu o seu aviso, com o nome da conversa.
    final mine = _turnDone[m.id];
    if (m.instance == app.instance && mine != null && DateTime.now().difference(mine).inSeconds < 15) return;
    HapticFeedback.mediumImpact();
    final left = m.busy <= 0 ? '' : ' Ainda tem ${m.busy} a correr.';
    ScaffoldMessenger.maybeOf(context)
      ?..hideCurrentSnackBar()
      ..showSnackBar(SnackBar(
        duration: const Duration(seconds: 8),
        persist: false,
        content: Text('Um pedido acabou em «${m.name}».$left'),
        action: SnackBarAction(label: 'Ir', onPressed: () => _goTo(m)),
      ));
  }

  /// Passa a ver uma máquina; a conversa que lá estava aberta reabre-se.
  Future<void> _goTo(Machine m) async {
    final app = _app!;
    try {
      await app.selectMachine(m);
    } catch (e) {
      if (mounted) showError(context, e);
      return;
    }
    if (mounted && _tab != 0) setState(() => _tab = 0);
  }

  /// Abre uma conversa que pode ser de outra máquina: passa primeiro a ver
  /// essa máquina (e o projeto da conversa), para a lista condizer.
  Future<void> _openThere(Chat chat) async {
    final app = _app!;
    if (_elsewhere(chat)) {
      final m = app.machine(chat.machine);
      if (m != null || chat.machine == hubMachine) {
        await app.selectMachine(m);
        app.reopen = null; // abre-se esta, não a que lá estava aberta
      }
    }
    if (!mounted || app.chats.byKey(chat.key) != chat) return;
    if (app.project(chat.project) != null) app.selectProject(chat.project);
    _open(chat);
  }

  /// Depois de trocar de máquina: reabre a conversa que lá estava aberta, ou
  /// fecha a que cá estava (era da outra máquina).
  void _reopen(AppState app) {
    final want = app.reopen;
    if (want == null || app.switching || _reopening) return;
    Chat? chat;
    if (want.isNotEmpty) {
      final s = app.session(want);
      if (s == null) return; // as conversas dela ainda não chegaram
      chat = app.chats.forSession(s);
    }
    _reopening = true;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      _reopening = false;
      if (!mounted || app.reopen != want) return;
      app.reopen = null;
      if (chat != null) {
        _open(chat);
      } else {
        _dismissChat();
      }
    });
  }

  /// Deixa de ter uma conversa aberta (no telemóvel, sai do ecrã dela).
  void _dismissChat() {
    if (!isWide(context)) Navigator.of(context).popUntil((r) => r.isFirst);
    if (_chat != null) setState(() => _chat = null);
  }

  void _open(Chat chat) {
    // Quem escolhe uma conversa já não quer a que estava por reabrir.
    _app?.reopen = null;
    final wide = isWide(context);
    setState(() {
      _tab = 0;
      _chat = chat;
    });
    if (!wide) {
      Navigator.of(context).popUntil((r) => r.isFirst);
      Navigator.of(context)
          .push(MaterialPageRoute<void>(builder: (_) => ChatPage(chat: chat, onOpen: _open)))
          .then((_) {
        if (mounted && _chat == chat) setState(() => _chat = null);
      });
    }
  }

  void _closeChat() => setState(() => _chat = null);

  void _toggleList() {
    final s = AppScope.read(context).settings;
    setState(() => s.listHidden = !s.listHidden);
    unawaited(s.save().catchError((_) {}));
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final wide = isWide(context);
    // Uma conversa apagada (ou de um projeto apagado) deixa de estar selecionada.
    if (_chat != null && app.chats.byKey(_chat!.key) != _chat) _chat = null;
    _reopen(app);
    // Cada máquina lembra-se de onde se estava nela.
    if (app.connected) app.notePlace(_chat == null || _chat!.isNew ? '' : _chat!.key);

    final guests = app.cowork?.shares.fold<int>(0, (n, s) => n + s.guests.length) ?? 0;
    final palette = Palette.of(context);
    // A conta das conversas é verde: são respostas por ver, não coisas por fazer.
    final dests = [
      (Icons.forum_outlined, Icons.forum, 'Conversas', app.chats.unseenCount, palette.ok),
      (Icons.psychology_alt_outlined, Icons.psychology_alt, 'Memória', app.pendingReviews, null),
      (Icons.groups_outlined, Icons.groups, 'Coworking', guests, null),
      (Icons.desktop_windows_outlined, Icons.desktop_windows, 'Remote', 0, null),
      (Icons.settings_outlined, Icons.settings, 'Definições', 0, null),
      (Icons.help_outline, Icons.help, 'Ajuda', 0, null),
    ];

    Widget icon(IconData i, int badge, Color? color) => badge > 0
        ? Badge(
            label: Text('$badge'),
            backgroundColor: color,
            textColor: color == null ? null : Colors.white,
            child: Icon(i))
        : Icon(i);

    // A lista só se esconde com uma conversa aberta.
    final listHidden = wide && _chat != null && app.settings.listHidden;

    final body = switch (_tab) {
      0 => wide
          ? Row(children: [
              // Escondida, a lista continua montada (não perde a pesquisa nem
              // a posição), só não ocupa espaço.
              Offstage(
                offstage: listHidden,
                child: SizedBox(width: 340, child: ConversationList(selected: _chat, onOpen: _open)),
              ),
              if (!listHidden) const VerticalDivider(width: 1),
              Expanded(
                child: _chat == null
                    ? const EmptyState(
                        icon: Icons.forum_outlined, text: 'Escolhe uma conversa, ou começa uma nova.')
                    : ChatView(
                        key: ObjectKey(_chat),
                        chat: _chat!,
                        onOpen: _open,
                        onClose: _closeChat,
                        listHidden: listHidden,
                        onToggleList: _toggleList,
                      ),
              ),
            ])
          : ConversationList(selected: null, onOpen: _open),
      1 => const MemoryScreen(),
      2 => const CoworkScreen(),
      3 => const RemoteScreen(),
      4 => const SettingsScreen(),
      _ => const HelpScreen(),
    };

    // A zona da barra de estado fica da cor do cabeçalho da aba: só as
    // conversas têm um cabeçalho em painel.
    final top = _tab == 0 ? palette.panel : palette.bg;
    final content = Column(children: [
      const LinkBanner(),
      Expanded(child: body),
    ]);

    if (wide) {
      return Scaffold(
        backgroundColor: palette.panel,
        body: Row(children: [
          SafeArea(
            right: false,
            child: NavigationRail(
              selectedIndex: _tab,
              onDestinationSelected: (i) => setState(() => _tab = i),
              labelType: NavigationRailLabelType.all,
              leading: const Padding(padding: EdgeInsets.only(top: 8, bottom: 12), child: LinkDot(size: 12)),
              destinations: [
                for (final d in dests)
                  NavigationRailDestination(
                      icon: icon(d.$1, d.$4, d.$5), selectedIcon: icon(d.$2, d.$4, d.$5), label: Text(d.$3)),
              ],
            ),
          ),
          const VerticalDivider(width: 1),
          Expanded(
            child: ColoredBox(
              color: top,
              child: SafeArea(left: false, child: ColoredBox(color: palette.bg, child: content)),
            ),
          ),
        ]),
      );
    }
    return Scaffold(
      backgroundColor: top,
      body: SafeArea(bottom: false, child: ColoredBox(color: palette.bg, child: content)),
      bottomNavigationBar: NavigationBar(
        selectedIndex: _tab,
        onDestinationSelected: (i) => setState(() => _tab = i),
        destinations: [
          for (final d in dests)
            NavigationDestination(icon: icon(d.$1, d.$4, d.$5), selectedIcon: icon(d.$2, d.$4, d.$5), label: d.$3),
        ],
      ),
    );
  }
}

/// O ponto do estado da ligação: verde ligado, amarelo a (re)ligar, cinzento desligado.
class LinkDot extends StatelessWidget {
  final double size;
  const LinkDot({super.key, this.size = 10});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final (color, label) = app.connected
        ? (p.ok, 'Ligado')
        : (app.connecting || app.link.reconnecting)
            ? (p.warn, app.connecting ? 'A ligar…' : 'A religar…')
            : (p.muted, 'Desligado');
    return Tooltip(
      message: label,
      child: Container(width: size, height: size, decoration: BoxDecoration(color: color, shape: BoxShape.circle)),
    );
  }
}

/// A faixa no topo quando não há ligação ao hub: o que se passa e o que fazer.
class LinkBanner extends StatelessWidget {
  const LinkBanner({super.key});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    if (app.connected) return const SizedBox.shrink();
    final l = app.link;
    final String text;
    final Widget action;
    if (app.connecting) {
      text = 'A ligar…';
      action = const SizedBox.shrink();
    } else if (l.reconnecting) {
      final n = l.attempts > 0 ? ' (${l.attempts})' : '';
      text = 'A ligação caiu. A app está a tentar de novo sozinha$n.'
          '${l.lastError.isEmpty ? '' : '\nÚltimo erro: ${l.lastError}'}';
      action = TextButton(onPressed: app.disconnect, child: const Text('Parar'));
    } else {
      text = 'Desligado do hub.';
      action = TextButton(
        onPressed: () => guard(context, () => app.connect(keep: true)),
        child: const Text('Ligar'),
      );
    }
    final c = l.reconnecting || app.connecting ? p.warn : p.muted;
    return Material(
      color: Color.alphaBlend(c.withValues(alpha: 0.14), p.panel),
      child: Padding(
        padding: const EdgeInsets.fromLTRB(16, 6, 6, 6),
        child: Row(children: [
          Icon(Icons.cloud_off_outlined, size: 18, color: c),
          const SizedBox(width: 10),
          Expanded(child: Text(text, style: TextStyle(color: p.text, fontSize: 13))),
          action,
        ]),
      ),
    );
  }
}
