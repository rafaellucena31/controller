// Uma conversa: o cabeçalho (título, uso, controlo remoto, agentes), as
// mensagens, a fila e o compositor. Serve tanto no painel do tablet como no
// ecrã inteiro do telemóvel ([ChatPage]).
//
// Com um teclado físico o foco não se perde: uma letra carregada fora da
// caixa vai para ela, e Shift+Tab passa o foco para as mensagens, que as
// setas rolam (chat_keys.dart).

import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../api/models.dart';
import '../../state/app_state.dart';
import '../../state/chat_store.dart';
import '../common.dart';
import '../machines.dart';
import '../cowork/cowork_screen.dart';
import '../memory/memory_links.dart';
import '../theme.dart';
import '../usage.dart';
import 'artifact_page.dart';
import 'chat_keys.dart';
import 'composer.dart';
import 'files_sheet.dart';
import 'messages.dart';

/// A conversa em ecrã inteiro (telemóvel).
class ChatPage extends StatelessWidget {
  final Chat chat;
  final void Function(Chat chat) onOpen;
  const ChatPage({super.key, required this.chat, required this.onOpen});

  @override
  Widget build(BuildContext context) => Scaffold(
        backgroundColor: Palette.of(context).panel,
        body: SafeArea(
          bottom: false,
          child: ColoredBox(
            color: Palette.of(context).bg,
            child: ChatView(
            chat: chat,
            onOpen: (c) {
              // Outra conversa (nova ou bifurcação) substitui esta no ecrã.
              Navigator.of(context).pushReplacement(
                  MaterialPageRoute<void>(builder: (_) => ChatPage(chat: c, onOpen: onOpen)));
            },
              onClose: () => Navigator.of(context).maybePop(),
              showBack: true,
            ),
          ),
        ),
      );
}

/// Quantas mensagens se desenham de cada vez; as anteriores vêm a pedido.
const _page = 40;

class ChatView extends StatefulWidget {
  final Chat chat;
  final void Function(Chat chat) onOpen;
  final VoidCallback onClose;
  final bool showBack;

  /// No tablet: esconde ou mostra a lista de conversas ao lado. Sem isto
  /// (telemóvel) o botão não aparece.
  final VoidCallback? onToggleList;
  final bool listHidden;
  const ChatView({
    super.key,
    required this.chat,
    required this.onOpen,
    required this.onClose,
    this.showBack = false,
    this.onToggleList,
    this.listHidden = false,
  });

  @override
  State<ChatView> createState() => _ChatViewState();
}

class _ChatViewState extends State<ChatView> {
  int _shown = _page;
  Timer? _usageTimer;
  Timer? _filesTimer;
  late AppState _app;
  ModalRoute<dynamic>? _route;
  final _scroll = ScrollController();
  final _listFocus = FocusNode(debugLabel: 'mensagens');
  final _composer = GlobalKey<ComposerState>();

  @override
  void initState() {
    super.initState();
    FocusManager.instance.addLateKeyEventHandler(_lateKey);
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      _app.chats.show(widget.chat);
    });
    // O uso das contas muda sem a conversa mexer: relê-se de minuto a minuto.
    _usageTimer = Timer.periodic(const Duration(seconds: 60), (_) => _app.chats.refreshUsage(widget.chat));
    // Com um pedido a correr, os ficheiros mexidos vão aparecendo.
    _filesTimer = Timer.periodic(const Duration(seconds: 5), (_) {
      if (widget.chat.busy) unawaited(_app.chats.refreshFiles(widget.chat));
    });
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _app = AppScope.read(context);
    _route = ModalRoute.of(context);
  }

  @override
  void dispose() {
    FocusManager.instance.removeLateKeyEventHandler(_lateKey);
    _usageTimer?.cancel();
    _filesTimer?.cancel();
    _app.chats.hide(widget.chat);
    _scroll.dispose();
    _listFocus.dispose();
    super.dispose();
  }

  /// Uma tecla com o foco nas mensagens: Shift+Tab volta à caixa.
  KeyEventResult _listKey(FocusNode _, KeyEvent ev) {
    if (isShiftTab(ev)) {
      _composer.currentState?.focus();
      return KeyEventResult.handled;
    }
    return _key(ev);
  }

  /// Uma tecla que nenhum widget com foco usou (o foco num botão, em lado
  /// nenhum). Não com outra página ou janela por cima, nem com o foco numa
  /// caixa de texto: essa recebe o que se escreve pelo teclado do sistema.
  KeyEventResult _lateKey(KeyEvent ev) {
    if (!mounted || _app.hubs.lock.locked || !(_route?.isCurrent ?? true) || _inTextField()) return KeyEventResult.ignored;
    return _key(ev);
  }

  static bool _inTextField() {
    final ctx = FocusManager.instance.primaryFocus?.context;
    return ctx != null && (ctx.widget is EditableText || ctx.findAncestorStateOfType<EditableTextState>() != null);
  }

  /// Uma letra vai para a caixa (e fica lá escrita); as setas, PgUp, PgDn,
  /// Home e End rolam as mensagens.
  KeyEventResult _key(KeyEvent ev) {
    if (ev is KeyUpEvent) return KeyEventResult.ignored;
    final k = HardwareKeyboard.instance;
    final typed = typedText(ev,
        ctrl: k.isControlPressed,
        leftAlt: k.logicalKeysPressed.contains(LogicalKeyboardKey.altLeft),
        meta: k.isMetaPressed);
    final composer = _composer.currentState;
    if (typed != null && composer != null) {
      composer.type(typed);
      return KeyEventResult.handled;
    }
    // Com Shift as setas alargam a seleção do texto das mensagens.
    if (k.isShiftPressed || k.isControlPressed || k.isAltPressed || k.isMetaPressed || !_scroll.hasClients) {
      return KeyEventResult.ignored;
    }
    final pos = _scroll.position;
    final to = scrollTarget(ev.logicalKey,
        pixels: pos.pixels, viewport: pos.viewportDimension, min: pos.minScrollExtent, max: pos.maxScrollExtent);
    if (to == null) return KeyEventResult.ignored;
    _scroll.jumpTo(to);
    if (ev.logicalKey == LogicalKeyboardKey.home) _toTop(5);
    return KeyEventResult.handled;
  }

  /// O princípio só se sabe ao lá chegar: a lista desenha as mensagens à
  /// medida e a altura total cresce. Volta-se lá até ela parar de crescer.
  void _toTop(int tries) {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || !_scroll.hasClients || tries <= 0) return;
      final pos = _scroll.position;
      if (pos.pixels >= pos.maxScrollExtent) return;
      _scroll.jumpTo(pos.maxScrollExtent);
      _toTop(tries - 1);
    });
  }

  Chat get chat => widget.chat;

  Session? get _session => chat.isNew ? null : _app.session(chat.key);

  void _newChat() => widget.onOpen(_app.chats.newChat(chat.project));

  /// Bifurcar: a conversa seguinte continua esta numa cópia; a original fica.
  VoidCallback? get _fork {
    final s = _session;
    if (s == null || s.isCodex || chat.busy) return null;
    return () => widget.onOpen(_app.chats.newChat(chat.project, forkOf: s));
  }

  Future<void> _rename() async {
    final s = _session;
    if (s == null) return;
    final t = await promptText(context, title: 'Renomear conversa', initial: s.title, maxLength: 120);
    if (t != null && mounted) await guard(context, () => _app.renameSession(s, t));
  }

  Future<void> _toggleRemote() async {
    if (chat.remoteUrl.isNotEmpty) {
      final ok = await confirm(context,
          title: 'Desligar o controlo remoto?',
          message: 'A conversa deixa de estar aberta no claude.ai e na app do Claude.',
          ok: 'Desligar');
      if (!ok || !mounted) return;
    }
    final was = chat.remoteUrl.isNotEmpty || chat.remoteLater;
    var changed = true;
    final ok = await guard(context, () async => changed = await _app.chats.toggleRemote(chat));
    // Marcado para o fim do pedido: o aviso por cima da conversa já o diz.
    if (!ok || was || !mounted || chat.remoteLater) return;
    showInfo(
        context,
        changed
            ? 'Controlo remoto ligado: a conversa está aberta na app do Claude (separador Code) e no claude.ai.'
            : 'O controlo remoto já estava ligado noutro dispositivo: a app passou a acompanhá-lo.');
  }

  void _artifact(String url) {
    Navigator.of(context).push(MaterialPageRoute<void>(builder: (_) => ArtifactPage(url: url)));
  }

  Future<void> _menu(String action) async {
    switch (action) {
      case 'rename':
        await _rename();
      case 'memory':
        await showMemoryLinksSheet(context, chat: chat);
      case 'cowork':
        final s = _session;
        if (s != null) await showCoworkSheet(context, session: s);
      case 'files':
        await showFilesSheet(context, chat);
      case 'fork':
        _fork?.call();
      case 'remote':
        await _toggleRemote();
      case 'remote-open':
        await openLink(context, chat.remoteUrl);
      case 'remote-copy':
        await copyText(context, chat.remoteUrl, 'Link do claude.ai copiado.');
      case 'reload':
        chat.historyLoaded = false;
        await _app.chats.loadHistory(chat);
        await _app.chats.refreshUsage(chat);
      case 'new':
        _newChat();
    }
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    return ListenableBuilder(
      listenable: chat,
      builder: (context, _) {
        final p = Palette.of(context);
        final s = _session;
        final codex = chat.isCodex;
        final msgs = chat.msgs;
        final start = msgs.length > _shown ? msgs.length - _shown : 0;
        final visible = msgs.sublist(start);

        return Column(children: [
          _Header(
            chat: chat,
            session: s,
            showBack: widget.showBack,
            onBack: widget.onClose,
            onToggleList: widget.onToggleList,
            listHidden: widget.listHidden,
            onMenu: _menu,
            canFork: _fork != null,
            onRename: s == null ? null : _rename,
          ),
          MachineLine(machineId: chat.machine),
          if (turnMachineNotice(chat.via,
                  askedWrite: chat.askedWrite, online: app.machine(chat.machine)?.online ?? false)
              case final String note)
            _Notice(icon: Icons.desktop_access_disabled_outlined, text: note, color: p.warn),
          if (chat.forkOf.isNotEmpty && chat.isNew)
            const _Notice(icon: Icons.call_split, text: 'O próximo pedido cria a cópia; a conversa original fica como está.'),
          if (codex)
            const _Notice(
                icon: Icons.info_outline,
                text: 'Esta conversa é com o Codex CLI do hub. Não tem controlo remoto, bifurcação nem mensagens a meio do pedido.'),
          if (chat.watching)
            const _Notice(icon: Icons.visibility_outlined, text: 'A acompanhar um pedido feito noutro dispositivo.'),
          if (chat.remoteUrl.isNotEmpty)
            _Notice(
              icon: Icons.smartphone,
              text: 'Controlo remoto ligado: a conversa está aberta no claude.ai.',
              color: p.ok,
            ),
          if (chat.remoteLater)
            _Notice(
              icon: Icons.schedule,
              text: chat.busy
                  ? 'O controlo remoto liga-se sozinho quando este pedido acabar, mesmo com a app fechada.'
                  : 'A ligar o controlo remoto…',
              color: p.accent,
            ),
          if (chat.remoteError.isNotEmpty)
            _Notice(
                icon: Icons.phonelink_off_outlined, text: 'O controlo remoto não ligou: ${chat.remoteError}', color: p.warn),
          Expanded(
            child: _Focusable(
              focusNode: _listFocus,
              onKeyEvent: _listKey,
              child: chat.loadingHistory && msgs.isEmpty
                  ? const Center(child: CircularProgressIndicator())
                  : chat.historyError.isNotEmpty && msgs.isEmpty
                      ? EmptyState(
                          icon: Icons.error_outline,
                          text: chat.historyError,
                          action: OutlinedButton(onPressed: () => _menu('reload'), child: const Text('Tentar de novo')),
                        )
                      : msgs.isEmpty
                          ? EmptyState(
                              icon: Icons.chat_bubble_outline,
                              text: app.connected
                                  ? 'Escreve o primeiro pedido desta conversa.'
                                  : 'Sem ligação ao hub.',
                            )
                          : SelectionArea(
                              child: ListView.builder(
                                controller: _scroll,
                                // De baixo para cima: a lista fica colada ao fim enquanto a resposta cresce.
                                reverse: true,
                                padding: const EdgeInsets.symmetric(vertical: 8),
                                itemCount: visible.length + (start > 0 ? 1 : 0),
                                itemBuilder: (context, i) {
                                  if (i == visible.length) {
                                    return Center(
                                      child: TextButton(
                                        onPressed: () => setState(() => _shown += _page),
                                        child: Text('Ver mensagens anteriores ($start)'),
                                      ),
                                    );
                                  }
                                  final m = visible[visible.length - 1 - i];
                                  return _Centered(child: MessageView(msg: m, agents: chat.agents, codex: codex));
                                },
                              ),
                            ),
            ),
          ),
          if (chat.queue.isNotEmpty) _QueueStrip(chat: chat),
          const Divider(),
          _Centered(
            child: Composer(
              key: _composer,
              chat: chat,
              onNew: _newChat,
              onFork: _fork,
              onArtifact: _artifact,
              onLeave: _listFocus.requestFocus,
            ),
          ),
        ]);
      },
    );
  }
}

/// As mensagens com o foco do teclado: um contorno e, em baixo, as teclas
/// que servem ali. As teclas só ficam [hintTime]: estão à frente do texto.
class _Focusable extends StatefulWidget {
  static const hintTime = Duration(seconds: 2);

  final FocusNode focusNode;
  final FocusOnKeyEventCallback onKeyEvent;
  final Widget child;
  const _Focusable({required this.focusNode, required this.onKeyEvent, required this.child});

  @override
  State<_Focusable> createState() => _FocusableState();
}

class _FocusableState extends State<_Focusable> {
  late bool _on = widget.focusNode.hasFocus;
  bool _hint = false;
  Timer? _hintTimer;

  @override
  void initState() {
    super.initState();
    widget.focusNode.addListener(_focusChanged);
  }

  @override
  void dispose() {
    _hintTimer?.cancel();
    widget.focusNode.removeListener(_focusChanged);
    super.dispose();
  }

  void _focusChanged() {
    final on = widget.focusNode.hasFocus;
    if (on == _on) return;
    _hintTimer?.cancel();
    if (on) _hintTimer = Timer(_Focusable.hintTime, () => setState(() => _hint = false));
    setState(() => _on = _hint = on);
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Focus(
      focusNode: widget.focusNode,
      onKeyEvent: widget.onKeyEvent,
      child: Stack(children: [
        Positioned.fill(
          child: DecoratedBox(
            position: DecorationPosition.foreground,
            decoration: BoxDecoration(
              border: Border.all(color: _on ? p.accent.withValues(alpha: 0.7) : Colors.transparent, width: 2),
            ),
            child: widget.child,
          ),
        ),
        if (_hint)
          Positioned(
            right: 12,
            bottom: 10,
            child: IgnorePointer(
              child: DecoratedBox(
                decoration: BoxDecoration(color: p.panel2, borderRadius: BorderRadius.circular(8)),
                child: Padding(
                  padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
                  child: Text('↑ ↓ PgUp PgDn rolam · Shift+Tab volta à caixa',
                      style: TextStyle(color: p.muted, fontSize: 12)),
                ),
              ),
            ),
          ),
      ]),
    );
  }
}

/// Limita a largura do texto nos ecrãs largos, para as linhas não ficarem compridas demais.
class _Centered extends StatelessWidget {
  final Widget child;
  const _Centered({required this.child});

  @override
  Widget build(BuildContext context) => Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 860),
          // Ocupa a largura toda: senão uma resposta curta ficava ao centro.
          child: SizedBox(width: double.infinity, child: child),
        ),
      );
}

class _Notice extends StatelessWidget {
  final IconData icon;
  final String text;
  final Color? color;
  const _Notice({required this.icon, required this.text, this.color});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final c = color ?? p.muted;
    return Container(
      width: double.infinity,
      color: Color.alphaBlend(c.withValues(alpha: 0.1), p.bg),
      padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 7),
      child: Row(children: [
        Icon(icon, size: 15, color: c),
        const SizedBox(width: 8),
        Expanded(child: Text(text, style: TextStyle(color: p.muted, fontSize: 12.5))),
      ]),
    );
  }
}

class _Header extends StatelessWidget {
  final Chat chat;
  final Session? session;
  final bool showBack;
  final VoidCallback onBack;
  final VoidCallback? onToggleList;
  final bool listHidden;
  final void Function(String action) onMenu;
  final bool canFork;
  final VoidCallback? onRename;

  const _Header({
    required this.chat,
    required this.session,
    required this.showBack,
    required this.onBack,
    required this.onToggleList,
    required this.listHidden,
    required this.onMenu,
    required this.canFork,
    required this.onRename,
  });

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final s = session;
    final remoteOn = chat.remoteUrl.isNotEmpty;
    // O controlo remoto só existe nas conversas com o Claude que já estão no hub.
    // A meio de um pedido só se marca para o fim dele, se o hub o souber fazer.
    final canRemote = s != null &&
        !s.isCodex &&
        app.connected &&
        !chat.remotePending &&
        (!chat.busy || chat.remoteTurn || app.hub.remoteLater);
    final shares = s == null ? const <Share>[] : (app.cowork?.ofSession(s.id) ?? const <Share>[]);
    final guests = shares.fold<int>(0, (n, x) => n + x.guests.length);
    final coworkOn = s != null && app.cowork != null && (app.cowork!.enabled || shares.isNotEmpty);
    final running = chat.agents.runningCount;
    final files = chat.files?.length ?? 0;
    final title = chat.title.isEmpty ? 'Nova conversa' : chat.title;

    return Material(
      color: p.panel,
      child: Container(
        decoration: BoxDecoration(border: Border(bottom: BorderSide(color: p.line))),
        padding: EdgeInsets.fromLTRB(showBack || onToggleList != null ? 0 : 12, 4, 0, 4),
        child: Row(children: [
          if (showBack) IconButton(tooltip: 'Voltar', icon: const Icon(Icons.arrow_back), onPressed: onBack),
          if (onToggleList != null)
            IconButton(
              tooltip: listHidden ? 'Mostrar a lista de conversas' : 'Esconder a lista de conversas',
              icon: Icon(listHidden ? Icons.menu : Icons.menu_open),
              onPressed: onToggleList,
            ),
          Expanded(
            child: InkWell(
              onTap: onRename,
              borderRadius: BorderRadius.circular(8),
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 6),
                child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
                  Text(title,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(color: p.text, fontSize: 15.5, fontWeight: FontWeight.w600)),
                  const SizedBox(height: 2),
                  UsageLine(chat: chat),
                ]),
              ),
            ),
          ),
          if (chat.agents.all.isNotEmpty)
            TextButton.icon(
              onPressed: () => showAgentsSheet(context, chat),
              icon: Icon(Icons.smart_toy_outlined, size: 18, color: running > 0 ? p.accent : p.muted),
              label: Text(running > 0 ? '$running' : '${chat.agents.all.length}',
                  style: TextStyle(color: running > 0 ? p.accent : p.muted)),
            ),
          if (files > 0)
            IconButton(
              tooltip: 'Ficheiros alterados nesta conversa',
              icon: Badge(label: Text('$files'), child: const Icon(Icons.description_outlined)),
              onPressed: () => onMenu('files'),
            ),
          if (coworkOn)
            IconButton(
              tooltip: 'Coworking',
              icon: guests > 0
                  ? Badge(label: Text('$guests'), child: Icon(Icons.groups, color: p.ok))
                  : Icon(shares.isEmpty ? Icons.group_add_outlined : Icons.groups_outlined),
              onPressed: () => onMenu('cowork'),
            ),
          if (s != null && !s.isCodex)
            IconButton(
              tooltip: remoteOn
                  ? 'Desligar o controlo remoto'
                  : chat.remoteLater
                      ? 'Já não ligar o controlo remoto no fim do pedido'
                      : chat.busy && app.hub.remoteLater
                          ? 'Ligar o controlo remoto quando o pedido acabar'
                          : 'Ligar o controlo remoto (claude.ai)',
              icon: chat.remotePending
                  ? const SizedBox(width: 18, height: 18, child: CircularProgressIndicator(strokeWidth: 2))
                  : Icon(
                      remoteOn
                          ? Icons.smartphone
                          : chat.remoteLater
                              ? Icons.schedule
                              : Icons.phonelink_off_outlined,
                      color: remoteOn ? p.ok : (chat.remoteLater ? p.accent : null)),
              onPressed: canRemote ? () => onMenu('remote') : null,
            ),
          PopupMenuButton<String>(
            tooltip: 'Mais',
            onSelected: onMenu,
            itemBuilder: (_) => [
              const PopupMenuItem(value: 'new', child: Text('Nova conversa')),
              if (s != null) const PopupMenuItem(value: 'rename', child: Text('Renomear')),
              if (app.memoryEnabled) const PopupMenuItem(value: 'memory', child: Text('Memória…')),
              if (s != null) PopupMenuItem(value: 'files', child: Text(files > 0 ? 'Ficheiros ($files)' : 'Ficheiros')),
              if (coworkOn) const PopupMenuItem(value: 'cowork', child: Text('Coworking')),
              if (s != null && !s.isCodex)
                PopupMenuItem(value: 'fork', enabled: canFork, child: const Text('Bifurcar')),
              if (remoteOn) ...const [
                PopupMenuItem(value: 'remote-open', child: Text('Abrir no claude.ai')),
                PopupMenuItem(value: 'remote-copy', child: Text('Copiar o link do claude.ai')),
              ],
              if (s != null) PopupMenuItem(value: 'reload', enabled: !chat.active, child: const Text('Reler a conversa')),
            ],
          ),
        ]),
      ),
    );
  }
}

/// A segunda linha do cabeçalho: o uso das contas e o tamanho da conversa.
class UsageLine extends StatelessWidget {
  final Chat chat;
  const UsageLine({super.key, required this.chat});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final u = chat.usage;
    final accounts = (u != null && u.accounts.isNotEmpty) ? u.accounts : app.accounts;
    final parts = <Widget>[for (final a in accounts) AccountChip(a)];
    if (u != null) {
      final String text;
      var color = p.muted;
      if (u.window > 0) {
        final pct = u.used * 100 / u.window;
        text = 'Conversa ${fmtTokens(u.used)} / ${fmtTokens(u.window)} (${pct.round()}%)';
        color = usageColor(p, pct);
      } else if (u.used > 0) {
        text = 'Conversa ${fmtTokens(u.used)} tokens';
      } else {
        text = 'Conversa —';
      }
      parts.add(Tooltip(
        triggerMode: TooltipTriggerMode.tap,
        showDuration: const Duration(seconds: 6),
        message: [
          'Contexto: ${u.used} tokens${u.window > 0 ? ' de ${u.window}' : ''}',
          if (u.compacted) 'compactada: ${u.pre} → ${u.used}',
          if (u.compactions > 0) 'Compactações: ${u.compactions}',
          'Entrada ${fmtTokens(u.input)} · saída ${fmtTokens(u.output)}',
          'Cache lida ${fmtTokens(u.cacheRead)} · escrita ${fmtTokens(u.cacheWrite)}',
        ].join('\n'),
        child: Text('$text${u.compacted ? ' ↘' : ''}', style: TextStyle(color: color, fontSize: 12)),
      ));
    }
    if (parts.isEmpty) {
      final proj = app.project(chat.project)?.name ?? '';
      return Text(proj, maxLines: 1, overflow: TextOverflow.ellipsis, style: TextStyle(color: p.muted, fontSize: 12));
    }
    return Wrap(spacing: 10, runSpacing: 2, children: parts);
  }
}

/// A fila de pedidos à espera, por cima do compositor.
class _QueueStrip extends StatelessWidget {
  final Chat chat;
  const _QueueStrip({required this.chat});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.read(context);
    final p = Palette.of(context);
    return Container(
      width: double.infinity,
      color: p.panel,
      padding: const EdgeInsets.fromLTRB(12, 6, 4, 2),
      child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
        for (var i = 0; i < chat.queue.length; i++)
          Row(children: [
            Tag(i == 0 ? 'A seguir' : 'Na fila'),
            const SizedBox(width: 8),
            Expanded(
              child: Text(chat.queue[i].prompt,
                  maxLines: 1, overflow: TextOverflow.ellipsis, style: TextStyle(color: p.text, fontSize: 13)),
            ),
            IconButton(
              tooltip: 'Tirar da fila',
              visualDensity: VisualDensity.compact,
              icon: Icon(Icons.close, size: 18, color: p.muted),
              onPressed: () => app.chats.unqueue(chat, chat.queue[i]),
            ),
          ]),
      ]),
    );
  }
}

/// Todos os agentes lançados nesta conversa, os que ainda correm primeiro.
Future<void> showAgentsSheet(BuildContext context, Chat chat) => showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      builder: (_) => DraggableScrollableSheet(
        expand: false,
        initialChildSize: 0.6,
        maxChildSize: 0.92,
        builder: (context, scroll) => ListenableBuilder(
          listenable: chat,
          builder: (context, _) {
            final list = [...chat.agents.all.where((a) => a.running), ...chat.agents.all.where((a) => !a.running)];
            return ListView(
              controller: scroll,
              // O fim da lista fica acima da barra do sistema.
              padding: EdgeInsets.fromLTRB(12, 0, 12, 16 + MediaQuery.viewPaddingOf(context).bottom),
              children: [
                const SectionTitle('Agentes desta conversa'),
                for (final a in list) AgentCard(key: ValueKey(a.id), agent: a),
              ],
            );
          },
        ),
      ),
    );
