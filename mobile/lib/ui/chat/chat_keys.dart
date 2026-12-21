// O teclado físico na conversa: as teclas que rolam as mensagens e as que
// escrevem na caixa. A conversa (chat_view.dart) usa-as com o foco nela e
// quando nenhum outro widget usou a tecla (o foco num botão, em lado nenhum).
//
//   caixa ──Shift+Tab──▶ conversa: ↑ ↓ PgUp PgDn Home End rolam
//     ▲                    │
//     └── Shift+Tab, ou uma letra (que fica escrita na caixa)

import 'package:flutter/services.dart';

/// Quanto rola uma seta.
const scrollLine = 64.0;

/// A parte da altura à vista que PgUp e PgDn rolam: fica uma tira do que já
/// se via, para não se perder o fio.
const scrollPage = 0.85;

/// Para onde [key] leva uma lista de baixo para cima (`reverse: true`: 0 é o
/// fim da conversa, [max] o princípio do que está carregado), ou null se a
/// tecla não rola.
double? scrollTarget(LogicalKeyboardKey key,
    {required double pixels, required double viewport, required double min, required double max}) {
  final page = viewport * scrollPage;
  final double? to = switch (key) {
    LogicalKeyboardKey.arrowUp => pixels + scrollLine,
    LogicalKeyboardKey.arrowDown => pixels - scrollLine,
    LogicalKeyboardKey.pageUp => pixels + page,
    LogicalKeyboardKey.pageDown => pixels - page,
    LogicalKeyboardKey.home => max,
    LogicalKeyboardKey.end => min,
    _ => null,
  };
  return to?.clamp(min, max);
}

/// O texto que a tecla escreve (uma letra, um número, um símbolo, o espaço),
/// ou null: soltar, Enter, Tab, Esc e os atalhos com Ctrl, Alt ou ⌘. O AltGr
/// (o Alt da direita) escreve: é o que dá o @ e o € num teclado português.
String? typedText(KeyEvent ev, {required bool ctrl, required bool leftAlt, required bool meta}) {
  if (ev is KeyUpEvent || ctrl || leftAlt || meta) return null;
  final ch = ev.character;
  if (ch == null || ch.isEmpty) return null;
  if (ch.runes.any((r) => r < 0x20 || r == 0x7f)) return null;
  return ch;
}

/// Shift+Tab a ser carregado: passa o foco entre a caixa e a conversa.
bool isShiftTab(KeyEvent ev) =>
    ev is KeyDownEvent && ev.logicalKey == LogicalKeyboardKey.tab && HardwareKeyboard.instance.isShiftPressed;
