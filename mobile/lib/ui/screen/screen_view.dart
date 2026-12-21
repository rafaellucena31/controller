// As contas do ecrã remoto, sem interface: onde a imagem fica na área
// disponível (encaixada, com zoom e deslocamento locais), que ponto do ecrã
// da máquina está debaixo de um dedo, e a fila dos eventos de rato e teclado.

import 'dart:math' as math;
import 'package:flutter/gestures.dart' show kMiddleMouseButton, kSecondaryMouseButton;
import 'package:flutter/services.dart';

import '../../api/models.dart';

/// A imagem do ecrã remoto dentro da área disponível.
///
///   ┌───────────── área ─────────────┐
///   │        ┌── imagem ──┐          │   zoom 1: encaixada e centrada
///   │        │   • dedo   │          │   zoom > 1: [origin] é o canto dela
///   │        └────────────┘          │
///   └────────────────────────────────┘
class ScreenView {
  static const maxZoom = 6.0;

  /// A área disponível na app.
  final Size viewport;

  /// O tamanho do ecrã da máquina (só a proporção conta).
  final Size screen;
  final double zoom;

  /// O canto de cima à esquerda da imagem, na área.
  final Offset origin;

  const ScreenView._(this.viewport, this.screen, this.zoom, this.origin);

  /// A imagem inteira, encaixada e centrada.
  factory ScreenView.fit(Size viewport, Size screen) => ScreenView._(viewport, screen, 1, Offset.zero)._clamped();

  /// A mesma vista noutra área ou com outro ecrã (a app rodou, o teclado abriu).
  ScreenView resized(Size viewport, Size screen) {
    if (viewport == this.viewport && screen == this.screen) return this;
    // O centro do que se estava a ver continua no centro.
    final c = toRemote(this.viewport.center(Offset.zero), clampOutside: true) ?? const Offset(0.5, 0.5);
    final next = ScreenView._(viewport, screen, zoom, Offset.zero);
    final size = next.size;
    return ScreenView._(
            viewport, screen, zoom, viewport.center(Offset.zero) - Offset(c.dx * size.width, c.dy * size.height))
        ._clamped();
  }

  bool get valid => viewport.width > 0 && viewport.height > 0 && screen.width > 0 && screen.height > 0;

  /// O tamanho da imagem com zoom 1.
  Size get fitted {
    if (!valid) return Size.zero;
    final k = math.min(viewport.width / screen.width, viewport.height / screen.height);
    return Size(screen.width * k, screen.height * k);
  }

  Size get size => fitted * zoom;

  /// Onde a imagem se desenha.
  Rect get rect => origin & size;

  ScreenView _clamped() {
    final s = size;
    double axis(double o, double len, double room) =>
        // Mais pequena do que a área: ao centro. Maior: sem deixar margem vazia.
        len <= room ? (room - len) / 2 : o.clamp(room - len, 0.0);
    return ScreenView._(viewport, screen, zoom,
        Offset(axis(origin.dx, s.width, viewport.width), axis(origin.dy, s.height, viewport.height)));
  }

  /// O ponto do ecrã da máquina (0..1 em cada eixo) debaixo de [local], ou
  /// null se o dedo está fora da imagem. Com [clampOutside], um ponto de
  /// fora conta como a borda mais próxima.
  Offset? toRemote(Offset local, {bool clampOutside = false}) {
    if (!valid) return null;
    final r = rect;
    if (!clampOutside && !r.contains(local)) return null;
    return Offset(((local.dx - r.left) / r.width).clamp(0.0, 1.0), ((local.dy - r.top) / r.height).clamp(0.0, 1.0));
  }

  /// Aproxima ou afasta, deixando debaixo de [focal] o que lá estava.
  ScreenView zoomAt(Offset focal, double factor) {
    if (!valid || factor <= 0) return this;
    final next = (zoom * factor).clamp(1.0, maxZoom);
    final k = next / zoom;
    return ScreenView._(viewport, screen, next, focal - (focal - origin) * k)._clamped();
  }

  ScreenView panBy(Offset delta) => ScreenView._(viewport, screen, zoom, origin + delta)._clamped();
}

/// Quantas unidades de roda vale cada ponto que o dedo anda (120 = um dente).
const wheelPerPoint = 3.0;

/// O máximo de eventos por pedido e de caracteres por texto (os de internal/screen).
const maxScreenEvents = 200;
const maxScreenText = 2000;
const _maxWheel = 12000;

Json _at(String type, Offset n) => {'type': type, 'x': n.dx, 'y': n.dy};

Json moveEvent(Offset n) => _at('move', n);
Json clickEvent(Offset n, {String button = 'left'}) => {..._at('click', n), 'button': button};
Json doubleEvent(Offset n) => {..._at('double', n), 'button': 'left'};
Json downEvent(Offset n, {String button = 'left'}) => {..._at('down', n), 'button': button};
Json upEvent(Offset n, {String button = 'left'}) => {..._at('up', n), 'button': button};
Json wheelEvent(Offset n, int delta) => {..._at('wheel', n), 'delta': delta};
Json keyEvent(String key, [Iterable<String> mods = const []]) => {
      'type': 'key',
      'key': key,
      if (mods.isNotEmpty)
        'mods': [
          for (final m in modOrder)
            if (mods.contains(m)) m
        ],
    };

/// As teclas que se seguram, pela ordem em que se carregam.
const modOrder = ['ctrl', 'alt', 'shift', 'win'];

final _oneKey = RegExp(r'^[A-Za-z0-9]$');

/// O que se manda quando se escreve [text] na app: com teclas seguradas e uma
/// só letra ou dígito é um atalho (Ctrl+V); senão é texto, em pedaços. Com
/// [enter], termina com Enter.
List<Json> typedEvents(String text, {Iterable<String> mods = const [], bool enter = false}) {
  final out = <Json>[];
  if (mods.isNotEmpty && _oneKey.hasMatch(text)) {
    out.add(keyEvent(text, mods));
  } else {
    final runes = text.runes.toList();
    for (var i = 0; i < runes.length; i += maxScreenText) {
      out.add(
          {'type': 'text', 'text': String.fromCharCodes(runes.sublist(i, math.min(i + maxScreenText, runes.length)))});
    }
  }
  if (enter) out.add(keyEvent('Enter'));
  return out;
}

/// Os eventos à espera de seguir para a máquina, por ordem. Com a rede lenta
/// não se acumulam: um movimento a seguir a outro fica só o último, e a roda
/// soma-se.
class ScreenInputQueue {
  final _pending = <Json>[];

  bool get isEmpty => _pending.isEmpty;
  int get length => _pending.length;

  void add(Json e) {
    if (_pending.isNotEmpty) {
      final last = _pending.last;
      if (e['type'] == 'move' && last['type'] == 'move') {
        _pending[_pending.length - 1] = e;
        return;
      }
      if (e['type'] == 'wheel' && last['type'] == 'wheel') {
        final sum = (intOf(last['delta']) + intOf(e['delta'])).clamp(-_maxWheel, _maxWheel);
        if (sum == 0) {
          _pending.removeLast();
        } else {
          _pending[_pending.length - 1] = {...e, 'delta': sum};
        }
        return;
      }
    }
    _pending.add(e);
  }

  void addAll(Iterable<Json> events) => events.forEach(add);

  /// Tira o próximo pedido (até [max] eventos).
  List<Json> take([int max = maxScreenEvents]) {
    final n = math.min(max, _pending.length);
    final out = _pending.sublist(0, n);
    _pending.removeRange(0, n);
    return out;
  }

  void clear() => _pending.clear();
}

/// Um dente da roda do rato, nas unidades do Windows.
const wheelNotch = 120;

/// A roda a partir do dedo: junta os pontos andados e dá dentes inteiros (há
/// aplicações que só entendem dentes inteiros, ou que contam cada mensagem
/// como um). Dedo para baixo = o conteúdo desce = roda para cima (positiva).
class WheelMeter {
  double _rest = 0;

  int add(double dy) {
    _rest += dy * wheelPerPoint;
    final whole = (_rest / wheelNotch).truncate() * wheelNotch;
    _rest -= whole;
    return whole.clamp(-_maxWheel, _maxWheel);
  }

  void reset() => _rest = 0;
}

/// A escrita ao vivo: o que mudou na caixa de [before] para [after] vira
/// teclas na máquina — apaga para trás o que saiu do fim e escreve o que
/// entrou. (O cursor da máquina está sempre no fim do que se escreveu.)
List<Json> liveTyping(String before, String after) {
  final a = before.runes.toList();
  final b = after.runes.toList();
  var same = 0;
  while (same < a.length && same < b.length && a[same] == b[same]) {
    same++;
  }
  return [
    for (var i = same; i < a.length; i++) keyEvent('Backspace'),
    ...typedEvents(String.fromCharCodes(b.sublist(same))),
  ];
}

/// Uma só letra ou dígito: o que, com uma tecla segurada, faz um atalho.
bool isShortcutKey(String text) => _oneKey.hasMatch(text);

final _named = <LogicalKeyboardKey, String>{
  LogicalKeyboardKey.enter: 'Enter',
  LogicalKeyboardKey.numpadEnter: 'Enter',
  LogicalKeyboardKey.tab: 'Tab',
  LogicalKeyboardKey.escape: 'Escape',
  LogicalKeyboardKey.backspace: 'Backspace',
  LogicalKeyboardKey.delete: 'Delete',
  LogicalKeyboardKey.space: 'Space',
  LogicalKeyboardKey.arrowLeft: 'ArrowLeft',
  LogicalKeyboardKey.arrowRight: 'ArrowRight',
  LogicalKeyboardKey.arrowUp: 'ArrowUp',
  LogicalKeyboardKey.arrowDown: 'ArrowDown',
  LogicalKeyboardKey.home: 'Home',
  LogicalKeyboardKey.end: 'End',
  LogicalKeyboardKey.pageUp: 'PageUp',
  LogicalKeyboardKey.pageDown: 'PageDown',
  LogicalKeyboardKey.f1: 'F1',
  LogicalKeyboardKey.f2: 'F2',
  LogicalKeyboardKey.f3: 'F3',
  LogicalKeyboardKey.f4: 'F4',
  LogicalKeyboardKey.f5: 'F5',
  LogicalKeyboardKey.f6: 'F6',
  LogicalKeyboardKey.f7: 'F7',
  LogicalKeyboardKey.f8: 'F8',
  LogicalKeyboardKey.f9: 'F9',
  LogicalKeyboardKey.f10: 'F10',
  LogicalKeyboardKey.f11: 'F11',
  LogicalKeyboardKey.f12: 'F12',
};

bool _printable(String? c) => c != null && c.isNotEmpty && c.runes.every((r) => r >= 0x20 && r != 0x7f);

/// O que uma tecla de um teclado físico ligado ao tablet manda à máquina.
/// [character] é o que a tecla escreveria; [mods] as teclas seguradas
/// (ctrl, alt, shift, win). Lista vazia = a tecla não é para a máquina.
///
///   Enter, setas, F5…        -> a tecla, com as seguradas (Shift+Tab)
///   Ctrl/Alt/Win + letra     -> o atalho (Ctrl+C)
///   o resto que escreve      -> o carácter, tal como o teclado o dá (A, ç, €)
List<Json> hardwareKeyEvents(LogicalKeyboardKey key, String? character, Set<String> mods) {
  final strong = mods.contains('ctrl') || mods.contains('alt') || mods.contains('win');
  final name = _named[key];
  if (name != null && (name != 'Space' || strong)) return [keyEvent(name, mods)];
  final label = key.keyLabel;
  if (strong) {
    // AltGr chega como Alt, mas escreve outro carácter (€, @): é texto.
    final altGr = mods.contains('alt') && !mods.contains('ctrl') && !mods.contains('win');
    if (altGr && _printable(character) && character!.toLowerCase() != label.toLowerCase()) {
      return [
        {'type': 'text', 'text': character}
      ];
    }
    return isShortcutKey(label) ? [keyEvent(label.toLowerCase(), mods)] : const [];
  }
  if (!_printable(character)) return const [];
  return [
    {'type': 'text', 'text': character}
  ];
}

/// A roda de um rato ligado ao tablet: o que o Flutter dá por dente (para
/// baixo é positivo) nas unidades da máquina (para cima é positivo).
int mouseWheelDelta(double scrollDy) => (-scrollDy * 1.2).round().clamp(-_maxWheel, _maxWheel);

/// O botão do rato carregado, pelo nome que a máquina conhece.
String mouseButtonName(int buttons) {
  if (buttons & kSecondaryMouseButton != 0) return 'right';
  if (buttons & kMiddleMouseButton != 0) return 'middle';
  return 'left';
}
