// A moldura da app depois de ligada: as seis áreas (Conversas, Memória,
// Coworking, Remote, Definições, Ajuda), o painel «Concluídas» (entre
// Coworking e Remote, por cima da área à vista) e a faixa do estado da ligação.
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
// a conversa que lá estava aberta, e um pedido que acabe numa conversa que não
// está à vista fica nas «Concluídas». Com a app à frente, toca o som e, se for
// noutra máquina, aparece um aviso com um botão para a abrir; a notificação do
// sistema só vai com a app atrás (ou o ecrã desligado):
//
//   pedido acabou ──► app à frente? ── sim ──► som + aviso (outra máquina) + conta
//                                  └─ não ──► notificação do sistema + conta
//
// Vários hubs ligados: a moldura mostra um (há uma por hub), mas trata dos
// avisos de todos, e a conta das «Concluídas» é a soma. Abrir uma conversa de
// outro hub passa a app para ele.

import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../api/models.dart';
import '../state/app_state.dart';
import '../state/chat_store.dart';
import '../state/done_store.dart';
import '../state/hubs.dart';
import '../state/settings.dart';
import 'chat/chat_view.dart';
import 'common.dart';
import 'conversations.dart';
import 'done/done_panel.dart';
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
  HubSet? _hubs;
  Chat? _chat;
  AppState? _app;

  /// Há uma conversa por reabrir já marcada para o fim deste desenho.
  bool _reopening = false;

  /// Quando acabou o último pedido feito aqui em cada máquina.
  final Map<String, DateTime> _turnDone = {};

  /// Quando acabou o último pedido feito aqui em cada conversa (o aviso dele
  /// já foi dado: o do hub não se repete).
  final Map<String, DateTime> _ownDone = {};

  /// A conversa de uma notificação em que se tocou, à espera de a poder abrir.
  String? _notice;

  /// A barra lateral (no tablet): o painel das «Concluídas» abre-se ao lado dela.
  final _railKey = GlobalKey();

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final app = AppScope.read(context);
    if (_app != app) {
      _app = app;
      _hubs?.removeListener(_onHubs);
      final hubs = _hubs = app.hubs;
      hubs
        ..onTurnDone = _onTurnDone
        ..onMachineDone = _onMachineDone
        ..onDone = _onDone
        ..addListener(_onHubs);
      _tab = hubs.takeTab() ?? _tab;
      app.device.onNotice = _onNotice;
      unawaited(app.device.takeNotice().then((k) {
        if (k != null) _onNotice(k);
      }).catchError((_) {}));
      if (app.settings.notify) unawaited(app.device.askNotifications().catchError((_) {}));
    }
  }

  @override
  void dispose() {
    final hubs = _hubs;
    if (hubs != null) {
      hubs.removeListener(_onHubs);
      // A moldura do hub seguinte pode já ter posto os dela.
      if (hubs.onTurnDone == _onTurnDone) hubs.onTurnDone = null;
      if (hubs.onMachineDone == _onMachineDone) hubs.onMachineDone = null;
      if (hubs.onDone == _onDone) hubs.onDone = null;
    }
    super.dispose();
  }

  /// Mudou alguma coisa num dos hubs: a conta das «Concluídas» é de todos.
  void _onHubs() {
    if (!mounted || _hubs?.current != _app) return; // esta moldura vai sair
    setState(() => _tab = _hubs?.takeTab() ?? _tab);
  }

  /// O nome do hub, se houver mais do que um ligado.
  String _hubName(AppState app) => app.hubs.several ? app.profile?.label ?? '' : '';

  /// A conversa é de uma máquina que não é a que se está a ver.
  bool _elsewhere(Chat chat) {
    final app = _app!;
    return app.byMachine && chat.machine.isNotEmpty && chat.machine != app.machineId;
  }

  /// Um pedido feito aqui acabou: vibra (num aparelho que vibre) e, com a app
  /// à frente, toca o som de notificação e avisa se a conversa não está à
  /// vista. A notificação do sistema (só com a app atrás) vem do hub
  /// (turn.watch); um hub sem isso, avisa-se daqui.
  void _onTurnDone(AppState app, Chat chat, bool ok) {
    if (!mounted || !app.settings.notify) return;
    HapticFeedback.mediumImpact();
    final away = app == _app && _elsewhere(chat);
    if (away) _turnDone[chat.machine] = DateTime.now();
    _ownDone[chat.key] = DateTime.now();
    final visible = _tab == 0 && _chat == chat;
    if (app.chats.foreground) {
      unawaited(app.device.sound().catchError((_) {}));
      if (visible) return;
    }
    final machine =
        !away ? '' : (chat.machine == hubMachine ? 'Hub' : app.machine(chat.machine)?.name ?? 'outra máquina');
    final name = [app == _app ? '' : _hubName(app), machine].where((s) => s.isNotEmpty).join(' · ');
    final where = name.isEmpty ? '' : ' ($name)';
    if (!app.hub.turnDone && !chat.isNew && !app.chats.foreground) {
      app.done.post(chat.key,
          title: chat.title.isEmpty ? 'Pedido concluído' : chat.title,
          text: [ok ? 'Concluído' : 'Acabou com erro', name].where((s) => s.isNotEmpty).join(' · '));
    }
    if (visible) return;
    final title = chat.title.isEmpty ? 'conversa' : '«${chat.title}»';
    ScaffoldMessenger.maybeOf(context)
      ?..hideCurrentSnackBar()
      ..showSnackBar(SnackBar(
        persist: false, // com um botão, o aviso ficaria até alguém o fechar
        content: Text(ok ? 'Pedido concluído em $title$where.' : 'O pedido em $title$where acabou com erro.'),
        action: SnackBarAction(label: 'Abrir', onPressed: () => _openThere(app, chat)),
      ));
  }

  /// Um pedido acabou numa máquina que não está à vista (noutra empresa, por
  /// exemplo): avisa, com um botão para lá ir.
  void _onMachineDone(AppState app, Machine m) {
    if (!mounted || !app.settings.notify) return;
    // Um hub com turn.watch diz que conversa foi: o aviso é o de _onDone.
    if (app.hub.turnDone) return;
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
        action: SnackBarAction(label: 'Ir', onPressed: () => _goTo(app, m)),
      ));
  }

  /// O hub diz que um pedido acabou numa conversa que não está à vista (desta
  /// instância ou de outra). Com a app atrás: notificação do sistema (com som).
  /// Com a app à frente: o som e, se a conversa for de outra máquina, um aviso
  /// com «Abrir». Um que acabou há muito (a app esteve fechada) fica só nas
  /// «Concluídas».
  void _onDone(AppState app, DoneTurn d, bool here) {
    if (!mounted || !app.settings.notify) return;
    final ended = d.ended;
    if (ended != null && DateTime.now().difference(ended).inMinutes >= 5) return;
    final it = DoneItem.of(d);
    final where = doneWhere(app, it);
    // Um pedido feito aqui já deu o seu aviso (_onTurnDone), com o nome da conversa.
    final mine = _ownDone[d.session];
    final told = mine != null && DateTime.now().difference(mine).inSeconds < 15;
    if (!app.chats.foreground) {
      app.done.post(d.session,
          title: d.title.isEmpty ? 'Pedido concluído' : d.title,
          text: [d.error ? 'Acabou com erro' : 'Concluído', where].where((s) => s.isNotEmpty).join(' · '),
          detail: [d.summary, d.question].where((s) => s.isNotEmpty).join('\n'));
      return;
    }
    if (told) return;
    unawaited(app.device.sound().catchError((_) {}));
    final away =
        app != _app || !here || (app.byMachine && d.machine.isNotEmpty && d.machine != app.machineId);
    if (!away) return; // na máquina à vista: o ponto na lista e a conta chegam
    final title = d.title.isEmpty ? 'uma conversa' : '«${d.title}»';
    ScaffoldMessenger.maybeOf(context)
      ?..hideCurrentSnackBar()
      ..showSnackBar(SnackBar(
        duration: const Duration(seconds: 8),
        persist: false,
        content: Text(d.error
            ? 'O pedido em $title${where.isEmpty ? '' : ' ($where)'} acabou com erro.'
            : 'Pedido concluído em $title${where.isEmpty ? '' : ' ($where)'}.'),
        action: SnackBarAction(label: 'Abrir', onPressed: () => _openDone(app, it)),
      ));
  }

  /// Tocou-se numa notificação: abre a conversa dela, logo que se possa.
  void _onNotice(String key) {
    _notice = key;
    _tryNotice();
  }

  /// O hub da conversa de uma notificação, pelo que cada perfil guarda. null =
  /// ainda não está ligado (a app está a abrir).
  AppState? _noticeApp(String key) {
    for (final p in _app!.settings.profiles) {
      if (!p.done.containsKey(key) && !p.unseen.contains(key)) continue;
      final a = _hubs!.of(p.id);
      if (a != null || p.on == true) return a;
    }
    return _app;
  }

  void _tryNotice() {
    final key = _notice;
    final app = key == null || _app == null ? null : _noticeApp(key);
    if (key == null || app == null || !mounted || !app.connected || app.hub.version.isEmpty) return;
    if (app.hub.machines && app.machines == null) return; // a lista das máquinas ainda não chegou
    _notice = null;
    DoneItem? it;
    for (final x in app.done.items) {
      if (x.session == key) it = x;
    }
    final d = app.profile?.done[key];
    it ??= d == null ? null : DoneItem.of(d);
    if (it != null) {
      unawaited(_openDone(app, it));
    } else {
      final s = app.session(key);
      if (s != null) unawaited(_openThere(app, app.chats.forSession(s)));
    }
  }

  /// Abre a conversa de um cartão das «Concluídas»: se for de outra máquina (ou
  /// de outra instância), passa primeiro a vê-la, e a conversa abre-se lá.
  Future<void> _openDone(AppState app, DoneItem it) async {
    final p = app.profile;
    if (p == null) return;
    if (app != _hubs!.current) {
      await _goHub(app, it.instance, it.machine, it.project, it.session);
      return;
    }
    if (it.instance == app.instance) {
      var s = app.session(it.session);
      if (s == null && app.project(it.project) != null) {
        await app.refreshSessions(it.project, quiet: true);
        s = app.session(it.session);
      }
      if (!mounted) return;
      if (s == null) {
        app.chats.markSeen(it.session);
        showError(context, 'Esta conversa já não existe.');
        return;
      }
      await _openThere(app, app.chats.forSession(s));
      return;
    }
    Machine? m;
    for (final x in app.desktops) {
      if (x.id == it.machine && x.instance == it.instance) m = x;
    }
    if (m == null) {
      showError(context, 'A máquina desta conversa não está na lista: abre-a pela outra empresa (⇄).');
      return;
    }
    // A conversa fica como o sítio dessa máquina: a troca abre-a (reopen).
    p.places[Profile.placeKey(it.instance, m.id)] = Place(project: it.project, session: it.session);
    try {
      await app.selectMachine(m);
    } catch (e) {
      if (mounted) showError(context, e);
      return;
    }
    if (mounted && _tab != 0) setState(() => _tab = 0);
  }

  /// Abre uma conversa de outro hub: a app passa para ele, e a moldura dele
  /// abre-a.
  Future<void> _goHub(AppState app, String instance, String machine, String project, String session) async {
    try {
      final ok = await _hubs!
          .goConversation(app, instance: instance, machine: machine, project: project, session: session);
      if (!ok && mounted) showError(context, 'A máquina desta conversa não está na lista de «${app.profile?.label}».');
    } catch (e) {
      if (mounted) showError(context, e);
    }
  }

  /// O painel das «Concluídas»: ao lado da barra lateral no tablet, uma folha
  /// de baixo no telemóvel.
  Future<void> _showDone() async {
    // O aviso em baixo diz o mesmo que um cartão: não fica por trás do painel.
    ScaffoldMessenger.maybeOf(context)?.hideCurrentSnackBar();
    Widget panel(BuildContext ctx) => DonePanel(
          onOpen: (app, it) {
            Navigator.of(ctx).pop();
            unawaited(_openDone(app, it));
          },
          onClose: () => Navigator.of(ctx).pop(),
        );
    if (!isWide(context)) {
      await showModalBottomSheet<void>(
        context: context,
        isScrollControlled: true,
        useSafeArea: true,
        builder: (ctx) => FractionallySizedBox(heightFactor: 0.85, child: panel(ctx)),
      );
      return;
    }
    final palette = Palette.of(context);
    final rail = _railKey.currentContext?.findRenderObject() as RenderBox?;
    final left = rail == null || !rail.hasSize ? 81.0 : rail.localToGlobal(Offset.zero).dx + rail.size.width + 1;
    await showGeneralDialog<void>(
      context: context,
      barrierDismissible: true,
      barrierLabel: 'Fechar',
      barrierColor: Colors.black38,
      transitionDuration: const Duration(milliseconds: 160),
      pageBuilder: (ctx, _, __) => SafeArea(
        left: false,
        child: Align(
          alignment: Alignment.centerLeft,
          child: Padding(
            padding: EdgeInsets.only(left: left),
            child: Material(
              elevation: 6,
              color: palette.bg,
              child: SizedBox(
                width: (MediaQuery.sizeOf(ctx).width - left - 16).clamp(280.0, 480.0),
                height: double.infinity,
                child: panel(ctx),
              ),
            ),
          ),
        ),
      ),
      transitionBuilder: (ctx, a, _, child) => FadeTransition(opacity: a, child: child),
    );
  }

  /// Passa a ver uma máquina; a conversa que lá estava aberta reabre-se.
  Future<void> _goTo(AppState app, Machine m) async {
    try {
      await _hubs!.goMachine(app, m);
    } catch (e) {
      if (mounted) showError(context, e);
      return;
    }
    if (mounted && _tab != 0) setState(() => _tab = 0);
  }

  /// Abre uma conversa que pode ser de outra máquina: passa primeiro a ver
  /// essa máquina (e o projeto da conversa), para a lista condizer.
  Future<void> _openThere(AppState app, Chat chat) async {
    if (app != _hubs!.current) {
      await _goHub(app, app.instance, chat.machine, chat.project, chat.key);
      return;
    }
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
    if (_notice != null) WidgetsBinding.instance.addPostFrameCallback((_) => _tryNotice());
    // Cada máquina lembra-se de onde se estava nela.
    if (app.connected) app.notePlace(_chat == null || _chat!.isNew ? '' : _chat!.key);

    final guests = app.cowork?.shares.fold<int>(0, (n, s) => n + s.guests.length) ?? 0;
    final palette = Palette.of(context);
    final dests = [
      (Icons.forum_outlined, Icons.forum, 'Conversas', 0, null),
      (Icons.psychology_alt_outlined, Icons.psychology_alt, 'Memória', app.pendingReviews, null),
      (Icons.groups_outlined, Icons.groups, 'Coworking', guests, null),
      (Icons.desktop_windows_outlined, Icons.desktop_windows, 'Remote', 0, null),
      (Icons.settings_outlined, Icons.settings, 'Definições', 0, null),
      (Icons.help_outline, Icons.help, 'Ajuda', 0, null),
    ];

    // «Concluídas» não é uma área: abre o painel por cima da que está à vista.
    // A conta é verde: são respostas por ver, não coisas por fazer.
    const doneAt = 3;
    final rail = [
      ...dests.take(doneAt),
      (Icons.check_circle_outline, Icons.check_circle, 'Concluídas', app.hubs.apps.fold<int>(0, (n, a) => n + a.done.count), palette.ok as Color?),
      ...dests.skip(doneAt),
      // Também não é uma área. No telemóvel a barra já está cheia: bloqueia-se
      // nas Definições.
      if (wide && app.hubs.lock.enabled) (Icons.lock_outline, Icons.lock, 'Bloquear', 0, null),
    ];
    final selected = _tab < doneAt ? _tab : _tab + 1;
    void select(int i) {
      if (i == doneAt) {
        unawaited(_showDone());
        return;
      }
      if (i > dests.length) {
        app.hubs.lock.lock();
        return;
      }
      setState(() => _tab = i < doneAt ? i : i - 1);
    }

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

    // Ctrl+L bloqueia, como no COMPILOT. Só aqui: no ecrã de uma máquina, que
    // é outra página, a combinação vai para a máquina.
    Widget keys(Widget child) => CallbackShortcuts(
          bindings: {const SingleActivator(LogicalKeyboardKey.keyL, control: true): app.hubs.lock.lock},
          child: child,
        );

    if (wide) {
      return Scaffold(
        backgroundColor: palette.panel,
        body: keys(Row(children: [
          SafeArea(
            right: false,
            child: NavigationRail(
              key: _railKey,
              selectedIndex: selected,
              onDestinationSelected: select,
              labelType: NavigationRailLabelType.all,
              leading: const Padding(padding: EdgeInsets.only(top: 8, bottom: 12), child: LinkDot(size: 12)),
              destinations: [
                for (final d in rail)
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
        ])),
      );
    }
    return Scaffold(
      backgroundColor: top,
      body: keys(SafeArea(bottom: false, child: ColoredBox(color: palette.bg, child: content))),
      bottomNavigationBar: NavigationBar(
        selectedIndex: selected,
        onDestinationSelected: select,
        destinations: [
          for (final d in rail)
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
