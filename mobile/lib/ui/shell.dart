// A moldura da app depois de ligada: as quatro áreas (Conversas, Memória,
// Coworking, Definições) e a faixa do estado da ligação.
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

import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../state/app_state.dart';
import '../state/chat_store.dart';
import 'chat/chat_view.dart';
import 'common.dart';
import 'conversations.dart';
import 'cowork/cowork_screen.dart';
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

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final app = AppScope.read(context);
    if (_app != app) {
      _app = app;
      app.chats.onTurnDone = _onTurnDone;
    }
  }

  @override
  void dispose() {
    if (_app?.chats.onTurnDone == _onTurnDone) _app?.chats.onTurnDone = null;
    super.dispose();
  }

  /// Um pedido acabou: vibra e, se a conversa não estiver à vista, avisa.
  void _onTurnDone(Chat chat, bool ok) {
    if (!mounted || !(_app?.settings.notify ?? false)) return;
    HapticFeedback.mediumImpact();
    final visible = _tab == 0 && _chat == chat;
    if (visible) return;
    final title = chat.title.isEmpty ? 'conversa' : '«${chat.title}»';
    ScaffoldMessenger.maybeOf(context)
      ?..hideCurrentSnackBar()
      ..showSnackBar(SnackBar(
        content: Text(ok ? 'Pedido concluído em $title.' : 'O pedido em $title acabou com erro.'),
        action: SnackBarAction(label: 'Abrir', onPressed: () => _open(chat)),
      ));
  }

  void _open(Chat chat) {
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

    final guests = app.cowork?.shares.fold<int>(0, (n, s) => n + s.guests.length) ?? 0;
    final dests = [
      (Icons.forum_outlined, Icons.forum, 'Conversas', 0),
      (Icons.psychology_alt_outlined, Icons.psychology_alt, 'Memória', app.pendingReviews),
      (Icons.groups_outlined, Icons.groups, 'Coworking', guests),
      (Icons.settings_outlined, Icons.settings, 'Definições', 0),
    ];

    Widget icon(IconData i, int badge) => badge > 0 ? Badge(label: Text('$badge'), child: Icon(i)) : Icon(i);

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
      _ => const SettingsScreen(),
    };

    final palette = Palette.of(context);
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
                      icon: icon(d.$1, d.$4), selectedIcon: icon(d.$2, d.$4), label: Text(d.$3)),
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
            NavigationDestination(icon: icon(d.$1, d.$4), selectedIcon: icon(d.$2, d.$4), label: d.$3),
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
