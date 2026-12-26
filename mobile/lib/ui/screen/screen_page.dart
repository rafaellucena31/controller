// O ecrã de uma máquina, para destravar à distância o que precisa de uma
// pessoa (uma autenticação, um diálogo à espera): vê-se o ecrã principal e
// mexe-se o rato e o teclado. A máquina não mostra aviso nenhum.
//
//   toque ............ clique            toque longo ....... botão direito
//   dois toques ...... duplo clique      dois dedos ........ aproximar a vista
//   arrastar ......... deslocar (roda); com «Arrastar» ligado, arrasta o rato
//
// Um rato e um teclado ligados ao tablet funcionam diretamente (mexer,
// carregar, largar, roda, teclas e atalhos), e o que se escreve no teclado do
// ecrã segue letra a letra («Ao vivo»).
//
// As imagens pedem-se uma de cada vez (screen.frame espera por uma mudança):
// uma rede lenta dá menos imagens, não imagens atrasadas.

import 'dart:async';
import 'dart:math' as math;
import 'dart:ui' as ui;

import 'package:flutter/gestures.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../api/hub_api.dart';
import '../../api/models.dart';
import '../../core/agent_client.dart' show AgentException;
import '../../state/app_state.dart';
import '../common.dart';
import '../theme.dart';
import 'screen_canvas.dart';
import 'screen_pace.dart';
import 'screen_view.dart';

/// Abre o ecrã de [machine] por cima do que estiver à vista.
Future<void> openScreen(BuildContext context, Machine machine) {
  final app = AppScope.read(context);
  return Navigator.of(context)
      .push(MaterialPageRoute<void>(builder: (_) => ScreenPage(app: app, machine: screenTarget(app, machine))));
}

/// A máquina do próprio hub, se ele mostrar o ecrã dela (hub com --screen).
Machine? hubScreen(AppState app, {String name = ''}) {
  if (!app.hub.screenHub) return null;
  final host = app.hub.hostname;
  return Machine(
    id: hubMachine,
    name: name.isNotEmpty ? name : (host.isEmpty ? 'Hub' : host),
    host: host,
    instance: app.instance,
    online: app.connected,
    screen: true,
  );
}

String _shortHost(String h) => h.trim().split('.').first.toLowerCase();

/// Por onde se abre o ecrã de [m]. Se for a máquina onde o hub corre e ele
/// mostrar o ecrã dela, é pelo hub: não depende do COMPILOT de lá, e não há
/// dois caminhos para o mesmo ecrã.
Machine screenTarget(AppState app, Machine m) {
  final host = _shortHost(m.host);
  if (host.isEmpty || !m.isDesktop || host != _shortHost(app.hub.hostname)) return m;
  return hubScreen(app, name: m.name) ?? m;
}

/// A máquina mostra o ecrã a esta app: está ligada, é desta instância,
/// deixa (Definições do COMPILOT dela) e o hub sabe passar o pedido.
bool canSeeScreen(AppState app, Machine machine) {
  final m = screenTarget(app, machine);
  return app.hub.screen && m.isDesktop && ((m.online && m.screen) || m.screenServer) && !m.self && m.instance == app.instance;
}

class ScreenPage extends StatefulWidget {
  final AppState app;
  final Machine machine;

  /// O que é preciso antes de pedir o ecrã (passar para a instância da
  /// máquina). Corre com a página já aberta, a dizer que está a ligar.
  final Future<void> Function()? prepare;
  const ScreenPage({super.key, required this.app, required this.machine, this.prepare});

  /// Quanto se espera pela ligação ao hub antes de dizer que não a há.
  @visibleForTesting
  static Duration linkWait = const Duration(seconds: 20);

  @override
  State<ScreenPage> createState() => _ScreenPageState();
}

class _ScreenPageState extends State<ScreenPage> with WidgetsBindingObserver {
  /// Muda de cada vez que a sessão começa ou para: o que ficou a meio de uma
  /// sessão anterior desiste.
  int _run = 0;
  String? _session;
  bool _starting = true;
  String? _error;

  Uint8List? _frame;
  int? _sum;

  /// A imagem composta: a última inteira com os bocados que vieram depois
  /// desenhados por cima. Só existe a partir do primeiro bocado; até lá
  /// desenha-se [_frame] tal como veio.
  ui.Image? _canvas;

  /// O tamanho das imagens, ajustado à rede.
  final _pace = ScreenPace();
  Size _remote = Size.zero;

  ScreenView? _view;

  /// Um dedo a arrastar: false desloca (roda), true arrasta com o botão do rato.
  bool _dragMode = false;
  bool _sharp = false;
  bool _keys = false;

  final _queue = ScreenInputQueue();
  bool _pumping = false;

  // O gesto em curso.
  bool _twoFingers = false;

  /// Houve dois dedos neste gesto. Até saírem todos, o que sobrar no ecrã não
  /// mexe na máquina: ao largar um dedo depois de aproximar, o outro ainda lá
  /// está, e não é para deslocar a página nem arrastar o rato.
  bool _pinched = false;
  Offset? _dragAt;
  Offset? _scrollAt;
  final _wheel = WheelMeter();
  Offset? _doubleAt;

  /// Quantos dedos estão no ecrã, e onde pousou o primeiro (o gesto só é
  /// reconhecido uns pontos depois; o clique e a roda são de onde pousou).
  int _fingers = 0;
  Offset? _downAt;

  /// O botão de um rato físico que está carregado.
  String? _mouseButton;

  // Onde foi o último toque, para se ver que saiu.
  Offset? _mark;
  Timer? _markTimer;

  final _text = TextEditingController();
  final _textFocus = FocusNode();
  final _pageFocus = FocusNode(debugLabel: 'ecrã');
  bool _hideText = false;
  final _mods = <String>{};

  /// Ao vivo: o que se escreve na caixa segue logo, letra a letra. Desligado,
  /// escreve-se a linha e manda-se com «Enviar».
  bool _live = true;

  /// O que já seguiu do que está na caixa (ao vivo).
  String _typed = '';

  String get _machine => widget.machine.id;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    // O ecrã da máquina quer a altura toda: sem barras do sistema (nem a de
    // título da janela, no DeX) enquanto está aberto.
    widget.app.fullScreen.enter();
    unawaited(_start());
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    widget.app.fullScreen.leave();
    _stop();
    _canvas?.dispose();
    _canvas = null;
    _markTimer?.cancel();
    _text.dispose();
    _textFocus.dispose();
    _pageFocus.dispose();
    super.dispose();
  }

  // Com a app em segundo plano ninguém está a ver: a sessão acaba e recomeça
  // ao voltar.
  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      if (_session == null && !_starting && _error == null) unawaited(_start());
    } else if (state == AppLifecycleState.paused || state == AppLifecycleState.hidden) {
      if (_session != null || _starting) {
        _stop();
        if (mounted) setState(() => _starting = false);
      }
    }
  }

  Future<void> _start() async {
    final run = ++_run;
    setState(() {
      _error = null;
      _starting = true;
    });
    try {
      // Enquanto se liga (ou volta a ligar) vê-se que está a ligar; o erro só
      // aparece se a ligação não vier.
      final limit = Stopwatch()..start();
      final prepare = widget.prepare;
      if (prepare != null) {
        // Só depois de a página estar montada: preparar mexe no estado da app.
        await Future<void>.value();
        await prepare();
      }
      if (run != _run || !mounted) return;
      if (!widget.app.connected) {
        final left = ScreenPage.linkWait - limit.elapsed;
        await widget.app.waitConnected().timeout(left.isNegative ? Duration.zero : left,
            onTimeout: () => throw AgentException('Sem ligação ao hub.'));
        if (run != _run || !mounted) return;
      }
      final api = widget.app.api;
      if (api == null) throw AgentException('Sem ligação ao hub.');
      final s = await api.screenStart(_machine);
      if (run != _run || !mounted) {
        // Fechou-se a página entretanto: a sessão que acabou de abrir não fica.
        unawaited(api.screenStop(_machine, s.session).catchError((_) {}));
        return;
      }
      setState(() {
        _session = s.session;
        _starting = false;
        if (s.screenW > 0 && s.screenH > 0) _remote = Size(s.screenW.toDouble(), s.screenH.toDouble());
      });
      await _frames(api, run, s.session);
    } catch (e) {
      if (run != _run || !mounted) return;
      _queue.clear();
      setState(() {
        _session = null;
        _starting = false;
        _error = errorText(e);
      });
    }
  }

  Future<void> _frames(HubApi api, int run, String session) async {
    // O ecrã parou com a imagem reduzida: o pedido seguinte traz uma nítida.
    var sharpen = false;
    while (mounted && run == _run) {
      final ask = _sharp ? (side: 2560, quality: 80) : _pace.ask;
      final timer = Stopwatch()..start();
      final f = await api.screenFrame(_machine, session,
          have: sharpen ? null : _sum, side: ask.side, quality: ask.quality, waitMs: 1500);
      if (!mounted || run != _run) return;
      sharpen = false;
      if (!f.changed || f.data.isEmpty) {
        sharpen = !_sharp && _pace.still();
        continue;
      }
      final waited = f.waitedMs;
      _pace.changed(net: waited == null ? null : timer.elapsed - Duration(milliseconds: waited), full: !f.patch);
      if (f.patch || _canvas != null) {
        final ok = await _compose(f, run);
        if (!mounted || run != _run) return;
        if (!ok) {
          if (f.patch) {
            // O bocado não assenta na imagem que se tem: pede-se a inteira.
            _sum = null;
            continue;
          }
          _setCanvas(null); // a imagem não se deixou abrir aqui: desenha-se como veio
        }
      }
      setState(() {
        if (!f.patch) _frame = f.data;
        _sum = f.sum;
        if (f.screenW > 0 && f.screenH > 0) _remote = Size(f.screenW.toDouble(), f.screenH.toDouble());
      });
    }
  }

  /// Junta a imagem que chegou à composta: uma inteira substitui-a, um bocado
  /// é desenhado por cima. false = não deu (o bocado não é desta imagem, ou
  /// não se deixou abrir).
  Future<bool> _compose(ScreenFrame f, int run) async {
    ui.Image? piece;
    ui.Image? own;
    try {
      piece = await decodeImage(f.data);
      if (!mounted || run != _run) return false;
      if (!f.patch) {
        _setCanvas(piece);
        piece = null;
        return true;
      }
      var base = _canvas;
      if (base == null) {
        final bytes = _frame;
        if (bytes == null) return false;
        own = base = await decodeImage(bytes);
        if (!mounted || run != _run) return false;
      }
      if (base.width != f.width ||
          base.height != f.height ||
          piece.width != f.w ||
          piece.height != f.h ||
          f.x < 0 ||
          f.y < 0 ||
          f.x + f.w > base.width ||
          f.y + f.h > base.height) {
        return false;
      }
      final next = await pasteImage(base, piece, f.x, f.y);
      if (!mounted || run != _run) {
        next.dispose();
        return false;
      }
      _setCanvas(next);
      return true;
    } catch (_) {
      return false;
    } finally {
      piece?.dispose();
      own?.dispose();
    }
  }

  /// Troca a imagem composta; a anterior liberta-se depois de sair do ecrã.
  void _setCanvas(ui.Image? image) {
    final old = _canvas;
    if (identical(old, image)) return;
    setState(() => _canvas = image);
    if (old != null) WidgetsBinding.instance.addPostFrameCallback((_) => old.dispose());
  }

  /// Para a sessão (sem mexer no que está desenhado).
  void _stop() {
    _run++;
    final s = _session;
    _session = null;
    _queue.clear();
    final api = widget.app.api;
    if (s != null && api != null) unawaited(api.screenStop(_machine, s).catchError((_) {}));
  }

  // --- rato e teclado ---

  void _send(Iterable<Json> events) {
    if (_session == null) return;
    _queue.addAll(events);
    unawaited(_pump());
  }

  /// Um pedido de cada vez, pela ordem em que os gestos foram feitos.
  Future<void> _pump() async {
    if (_pumping) return;
    _pumping = true;
    try {
      while (mounted) {
        final s = _session;
        final api = widget.app.api;
        if (s == null || api == null || _queue.isEmpty) break;
        await api.screenInput(_machine, s, _queue.take());
      }
    } catch (e) {
      _queue.clear();
      if (mounted) showError(context, e);
    } finally {
      _pumping = false;
    }
  }

  Offset? _remoteAt(Offset local, {bool clampOutside = false}) => _view?.toRemote(local, clampOutside: clampOutside);

  void _showMark(Offset local) {
    _markTimer?.cancel();
    setState(() => _mark = local);
    _markTimer = Timer(const Duration(milliseconds: 350), () {
      if (mounted) setState(() => _mark = null);
    });
  }

  void _tap(Offset local, {String button = 'left', bool twice = false}) {
    final n = _remoteAt(local);
    if (n == null || _session == null) return;
    _send([twice ? doubleEvent(n) : clickEvent(n, button: button)]);
    _showMark(local);
  }

  void _scaleStart(ScaleStartDetails d) {
    _twoFingers = d.pointerCount >= 2;
    if (_twoFingers) _pinched = true;
    _lastScale = 1;
    _dragAt = null;
    _scrollAt = null;
    _wheel.reset();
    if (_pinched) return;
    final n = _remoteAt(_downAt ?? d.localFocalPoint);
    if (n == null) return;
    if (_dragMode) {
      _dragAt = n;
      _send([downEvent(n)]);
    } else {
      _scrollAt = n;
    }
  }

  void _scaleUpdate(ScaleUpdateDetails d) {
    final view = _view;
    if (view == null) return;
    if (d.pointerCount >= 2) {
      // Dois dedos mexem só a vista: nada segue para a máquina.
      if (!_twoFingers) return;
      final factor = _lastScale > 0 && d.scale > 0 ? d.scale / _lastScale : 1.0;
      setState(() => _view = view.panBy(d.focalPointDelta).zoomAt(d.localFocalPoint, factor));
      _lastScale = d.scale;
      return;
    }
    if (_dragAt != null) {
      final n = view.toRemote(d.localFocalPoint, clampOutside: true)!;
      _dragAt = n;
      _send([moveEvent(n)]);
    } else if (_scrollAt != null) {
      final delta = _wheel.add(d.focalPointDelta.dy);
      if (delta != 0) _send([wheelEvent(_scrollAt!, delta)]);
    }
  }

  void _fingerUp() {
    _fingers = math.max(0, _fingers - 1);
    if (_fingers == 0) _pinched = false;
  }

  /// A escala do gesto de dois dedos na atualização anterior.
  double _lastScale = 1;

  void _scaleEnd(ScaleEndDetails d) {
    final at = _dragAt;
    if (at != null) _send([upEvent(at)]);
    _dragAt = null;
    _scrollAt = null;
    _twoFingers = false;
  }

  // --- rato e teclado físicos ligados ao tablet ---

  void _mouseDown(PointerDownEvent e) {
    final n = _remoteAt(e.localPosition);
    if (n == null) return;
    final button = mouseButtonName(e.buttons);
    _mouseButton = button;
    _send([downEvent(n, button: button)]);
  }

  /// Com um botão carregado o rato para na borda da imagem; sem isso, fora
  /// da imagem não há ecrã.
  void _mouseMove(PointerEvent e) {
    final n = _remoteAt(e.localPosition, clampOutside: _mouseButton != null);
    if (n != null) _send([moveEvent(n)]);
  }

  void _mouseUp(PointerEvent e) {
    final button = _mouseButton;
    if (button == null) return;
    _mouseButton = null;
    final n = _remoteAt(e.localPosition, clampOutside: true);
    if (n != null) _send([upEvent(n, button: button)]);
  }

  void _mouseWheel(PointerScrollEvent e) {
    final n = _remoteAt(e.localPosition);
    final delta = mouseWheelDelta(e.scrollDelta.dy);
    if (n != null && delta != 0) _send([wheelEvent(n, delta)]);
  }

  KeyEventResult _hardwareKey(FocusNode node, KeyEvent e) {
    // Com a caixa de texto em foco é ela que recebe o que se escreve.
    if (_session == null || e is KeyUpEvent || _textFocus.hasFocus) return KeyEventResult.ignored;
    final hk = HardwareKeyboard.instance;
    final mods = {
      ..._mods,
      if (hk.isControlPressed) 'ctrl',
      if (hk.isAltPressed) 'alt',
      if (hk.isShiftPressed) 'shift',
      if (hk.isMetaPressed) 'win',
    };
    final events = hardwareKeyEvents(e.logicalKey, e.character, mods);
    if (events.isEmpty) return KeyEventResult.ignored;
    _send(events);
    if (_mods.isNotEmpty) setState(_mods.clear);
    return KeyEventResult.handled;
  }

  void _key(String key) {
    _send([keyEvent(key, _mods)]);
    if (_mods.isNotEmpty) setState(_mods.clear);
  }

  /// Ao vivo: cada mudança na caixa segue logo para a máquina.
  void _typedChanged(String now) {
    if (!_live) return;
    final before = _typed;
    var events = liveTyping(before, now);
    if (_mods.isNotEmpty) {
      // Com uma tecla segurada, a letra é um atalho e não fica na caixa.
      final added = now.startsWith(before) ? now.substring(before.length) : '';
      if (isShortcutKey(added)) {
        events = [keyEvent(added, _mods)];
        _text.value = TextEditingValue(text: before, selection: TextSelection.collapsed(offset: before.length));
        now = before;
      }
      setState(_mods.clear);
    }
    _typed = now;
    _send(events);
  }

  /// O «enviar» do teclado do ecrã: ao vivo é o Enter; senão manda a linha.
  void _submitted() {
    if (_live) {
      _send([keyEvent('Enter', _mods)]);
      _text.clear();
      _typed = '';
      if (_mods.isNotEmpty) setState(_mods.clear);
    } else {
      _type();
    }
    _textFocus.requestFocus();
  }

  void _setLive(bool on) {
    setState(() {
      _live = on;
      _text.clear();
      _typed = '';
    });
  }

  void _type({bool enter = false}) {
    final text = _text.text;
    if (text.isEmpty && !enter) return;
    _send(typedEvents(text, mods: _mods, enter: enter));
    _text.clear();
    if (_mods.isNotEmpty) setState(_mods.clear);
  }

  // --- o que se vê ---

  String get _status {
    if (_error != null) return 'parado';
    if (_starting) return 'a ligar…';
    if (_session == null) return 'em pausa';
    final size = _remote.isEmpty ? '' : '${_remote.width.round()} × ${_remote.height.round()} · ';
    return '$size${_dragMode ? 'um dedo arrasta o rato' : 'um dedo desloca'}';
  }

  void _help() {
    showDialog<void>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('Gestos'),
        content: const Text('Toque: clique.\n'
            'Dois toques: duplo clique.\n'
            'Toque longo: botão direito.\n'
            'Arrastar com um dedo: deslocar a página. Com «Arrastar» ligado (a mão, em cima), arrasta com o botão do '
            'rato carregado: mover uma janela, selecionar texto.\n'
            'Dois dedos: aproximar e mover a vista, sem mexer na máquina.\n\n'
            'Um rato e um teclado ligados ao tablet funcionam diretamente, como se estivessem na máquina.\n\n'
            'O teclado abre uma caixa para escrever e as teclas que o tablet não tem. Com «Ao vivo» cada letra segue '
            'logo; sem ele, escreve-se a linha e manda-se com «Enviar». Ctrl, Alt, Shift e Win ficam seguradas até à '
            'tecla seguinte: Ctrl e depois «v» cola.\n\n'
            'O ecrã de bloqueio do Windows e as janelas de administrador não se deixam controlar.'),
        actions: [TextButton(onPressed: () => Navigator.pop(context), child: const Text('Fechar'))],
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final live = _session != null;
    return Scaffold(
      backgroundColor: Colors.black,
      appBar: AppBar(
        title: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Text(widget.machine.name, style: const TextStyle(fontSize: 15), maxLines: 1, overflow: TextOverflow.ellipsis),
          Text(_status,
              style: TextStyle(fontSize: 11.5, color: live ? p.ok : p.muted),
              maxLines: 1,
              overflow: TextOverflow.ellipsis),
        ]),
        actions: [
          IconButton(
            tooltip: _dragMode ? 'Arrastar: ligado (um dedo arrasta o rato)' : 'Arrastar: desligado (um dedo desloca)',
            isSelected: _dragMode,
            icon: const Icon(Icons.pan_tool_outlined),
            selectedIcon: Icon(Icons.pan_tool, color: p.accent),
            onPressed: () => setState(() => _dragMode = !_dragMode),
          ),
          IconButton(
            tooltip: _keys ? 'Esconder o teclado' : 'Teclado',
            isSelected: _keys,
            icon: const Icon(Icons.keyboard_outlined),
            selectedIcon: Icon(Icons.keyboard, color: p.accent),
            onPressed: () => setState(() {
              _keys = !_keys;
              // Sem a caixa, as teclas de um teclado físico vão direto à máquina.
              if (!_keys) _pageFocus.requestFocus();
            }),
          ),
          PopupMenuButton<String>(
            tooltip: 'Mais',
            onSelected: (v) {
              switch (v) {
                case 'sharp':
                  setState(() => _sharp = !_sharp);
                case 'fit':
                  setState(() => _view = _view == null ? null : ScreenView.fit(_view!.viewport, _view!.screen));
                case 'help':
                  _help();
              }
            },
            itemBuilder: (context) => [
              CheckedPopupMenuItem(value: 'sharp', checked: _sharp, child: const Text('Mais nitidez (mais lento)')),
              const PopupMenuItem(value: 'fit', child: Text('Ver o ecrã inteiro')),
              const PopupMenuItem(value: 'help', child: Text('Gestos')),
            ],
          ),
        ],
      ),
      body: SafeArea(
        child: Column(children: [
          Expanded(child: Focus(focusNode: _pageFocus, autofocus: true, onKeyEvent: _hardwareKey, child: _body(p))),
          if (_keys) _keyboard(p),
        ]),
      ),
    );
  }

  Widget _body(Palette p) {
    return LayoutBuilder(builder: (context, box) {
      final viewport = box.biggest;
      final frame = _frame;
      final view = _remote.isEmpty
          ? null
          : (_view == null ? ScreenView.fit(viewport, _remote) : _view!.resized(viewport, _remote));
      _view = view;
      return Stack(fit: StackFit.expand, children: [
        if (frame != null && view != null)
          Positioned.fromRect(
            rect: view.rect,
            child: Opacity(
              opacity: _session == null ? 0.35 : 1,
              child: _canvas != null
                  ? RawImage(
                      key: const ValueKey('screen-frame'),
                      image: _canvas,
                      fit: BoxFit.fill,
                      filterQuality: FilterQuality.medium)
                  : Image.memory(frame,
                      key: const ValueKey('screen-frame'),
                      fit: BoxFit.fill,
                      gaplessPlayback: true,
                      filterQuality: FilterQuality.medium),
            ),
          ),
        if (_session != null && view != null)
          Positioned.fill(
            // Um rato físico manda diretamente; os dedos passam pelos gestos.
            child: Listener(
              onPointerDown: (e) {
                if (e.kind == PointerDeviceKind.mouse) {
                  _mouseDown(e);
                } else if (++_fingers == 1) {
                  _downAt = e.localPosition;
                }
              },
              onPointerMove: (e) {
                if (e.kind == PointerDeviceKind.mouse) _mouseMove(e);
              },
              onPointerHover: _mouseMove,
              onPointerUp: (e) => e.kind == PointerDeviceKind.mouse ? _mouseUp(e) : _fingerUp(),
              onPointerCancel: (e) => e.kind == PointerDeviceKind.mouse ? _mouseUp(e) : _fingerUp(),
              onPointerSignal: (e) {
                if (e is PointerScrollEvent) _mouseWheel(e);
              },
              child: GestureDetector(
                key: const ValueKey('screen-touch'),
                behavior: HitTestBehavior.opaque,
                supportedDevices: const {
                  PointerDeviceKind.touch,
                  PointerDeviceKind.stylus,
                  PointerDeviceKind.invertedStylus,
                },
                onTapUp: (d) => _tap(d.localPosition),
                onDoubleTapDown: (d) => _doubleAt = d.localPosition,
                onDoubleTap: () {
                  final at = _doubleAt;
                  if (at != null) _tap(at, twice: true);
                },
                onLongPressStart: (d) {
                  HapticFeedback.mediumImpact();
                  _tap(d.localPosition, button: 'right');
                },
                onScaleStart: _scaleStart,
                onScaleUpdate: _scaleUpdate,
                onScaleEnd: _scaleEnd,
              ),
            ),
          ),
        if (_mark != null)
          Positioned(
            left: _mark!.dx - 14,
            top: _mark!.dy - 14,
            child: IgnorePointer(
              child: Container(
                width: 28,
                height: 28,
                decoration: BoxDecoration(
                  shape: BoxShape.circle,
                  color: p.accent.withValues(alpha: 0.35),
                  border: Border.all(color: Colors.white, width: 1.5),
                ),
              ),
            ),
          ),
        if (_error != null)
          _notice(p, Icons.desktop_access_disabled_outlined, _error!, 'Tentar outra vez')
        else if (_starting || (_session != null && frame == null))
          _wait(p)
        else if (_session == null)
          _notice(p, Icons.pause_circle_outline, 'A partilha do ecrã está parada.', 'Continuar'),
      ]);
    });
  }

  Widget _wait(Palette p) {
    return Center(
      child: Column(mainAxisSize: MainAxisSize.min, children: [
        const CircularProgressIndicator(),
        const SizedBox(height: 14),
        Text('A ligar a «${widget.machine.name}»…', style: TextStyle(color: p.muted, fontSize: 14)),
      ]),
    );
  }

  Widget _notice(Palette p, IconData icon, String text, String action) {
    return Center(
      child: Container(
        constraints: const BoxConstraints(maxWidth: 420),
        margin: const EdgeInsets.all(24),
        padding: const EdgeInsets.all(20),
        decoration:
            BoxDecoration(color: p.panel, borderRadius: BorderRadius.circular(12), border: Border.all(color: p.line)),
        child: Column(mainAxisSize: MainAxisSize.min, children: [
          Icon(icon, size: 34, color: p.muted),
          const SizedBox(height: 12),
          Text(text, textAlign: TextAlign.center, style: TextStyle(color: p.text, fontSize: 14)),
          const SizedBox(height: 16),
          FilledButton(onPressed: () => unawaited(_start()), child: Text(action)),
        ]),
      ),
    );
  }

  Widget _keyboard(Palette p) {
    final live = _session != null;
    Widget chip(String label, VoidCallback? onTap, {bool on = false, String? tip}) {
      final w = Padding(
        padding: const EdgeInsets.only(right: 6),
        child: Material(
          color: on ? p.accent : p.panel2,
          borderRadius: BorderRadius.circular(8),
          child: InkWell(
            borderRadius: BorderRadius.circular(8),
            onTap: onTap,
            child: Container(
              constraints: const BoxConstraints(minWidth: 44, minHeight: 38),
              alignment: Alignment.center,
              padding: const EdgeInsets.symmetric(horizontal: 10),
              child: Text(label,
                  style: TextStyle(
                      color: onTap == null ? p.muted : (on ? p.accentInk : p.text),
                      fontSize: 13,
                      fontWeight: FontWeight.w600)),
            ),
          ),
        ),
      );
      return tip == null ? w : Tooltip(message: tip, child: w);
    }

    Widget mod(String id, String label) => chip(
        label,
        live
            ? () => setState(() {
                  if (!_mods.remove(id)) _mods.add(id);
                })
            : null,
        on: _mods.contains(id),
        tip: 'Segurar $label até à tecla seguinte');
    Widget key(String id, String label, [String? tip]) => chip(label, live ? () => _key(id) : null, tip: tip);

    return Container(
      decoration: BoxDecoration(color: p.panel, border: Border(top: BorderSide(color: p.line))),
      padding: const EdgeInsets.fromLTRB(10, 8, 10, 8),
      child: Column(mainAxisSize: MainAxisSize.min, children: [
        SingleChildScrollView(
          scrollDirection: Axis.horizontal,
          child: Row(children: [
            chip('Ao vivo', live ? () => _setLive(!_live) : null,
                on: _live, tip: _live ? 'Ao vivo: cada letra segue logo' : 'Ao vivo desligado: escreve-se a linha e manda-se'),
            const SizedBox(width: 6),
            mod('ctrl', 'Ctrl'),
            mod('alt', 'Alt'),
            mod('shift', 'Shift'),
            mod('win', 'Win'),
            const SizedBox(width: 6),
            key('Escape', 'Esc'),
            key('Tab', 'Tab'),
            key('Enter', 'Enter'),
            key('Backspace', '⌫', 'Apagar para trás'),
            key('Delete', 'Del'),
            key('ArrowLeft', '←'),
            key('ArrowUp', '↑'),
            key('ArrowDown', '↓'),
            key('ArrowRight', '→'),
            key('Home', 'Home'),
            key('End', 'End'),
            key('PageUp', 'PgUp'),
            key('PageDown', 'PgDn'),
            key('F5', 'F5'),
          ]),
        ),
        const SizedBox(height: 8),
        Row(children: [
          Expanded(
            child: TextField(
              key: const ValueKey('screen-text'),
              controller: _text,
              focusNode: _textFocus,
              enabled: live,
              obscureText: _hideText,
              // O que aqui se escreve pode ser uma password: o teclado do
              // tablet não a deve aprender nem sugerir.
              autocorrect: false,
              enableSuggestions: false,
              keyboardType: TextInputType.visiblePassword,
              textInputAction: TextInputAction.send,
              onChanged: _typedChanged,
              onSubmitted: (_) => _submitted(),
              decoration: InputDecoration(
                isDense: true,
                hintText: _mods.isNotEmpty
                    ? 'Uma letra para o atalho (ex.: v)'
                    : (_live ? 'Escrever: segue logo para a máquina' : 'Escrever na máquina…'),
                suffixIcon: IconButton(
                  tooltip: _hideText ? 'Mostrar o que escrevo' : 'Esconder o que escrevo (passwords)',
                  icon: Icon(_hideText ? Icons.visibility_off_outlined : Icons.visibility_outlined, size: 18),
                  onPressed: () => setState(() => _hideText = !_hideText),
                ),
              ),
            ),
          ),
          if (!_live) ...[
            const SizedBox(width: 8),
            OutlinedButton(onPressed: live ? _type : null, child: const Text('Enviar')),
            const SizedBox(width: 6),
            FilledButton(onPressed: live ? () => _type(enter: true) : null, child: const Text('Enviar + Enter')),
          ],
        ]),
      ]),
    );
  }
}
