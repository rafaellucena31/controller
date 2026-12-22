// O teclado físico na conversa: uma letra carregada fora da caixa vai para
// ela, Shift+Tab passa o foco entre a caixa e as mensagens, e nas mensagens
// as setas, PgUp, PgDn, Home e End rolam.
import 'package:compilot_mobile/ui/chat/chat_keys.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/chat/composer.dart';
import 'package:compilot_mobile/ui/common.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'chat_view_test.dart' show openChat, settle;
import 'fake_hub.dart';
import 'shots_helpers.dart';

final _field = find.descendant(of: find.byType(Composer), matching: find.byType(TextField));

String _box(WidgetTester tester) => tester.widget<TextField>(_field).controller!.text;

bool _inBox(WidgetTester tester) => FocusManager.instance.primaryFocus == tester.widget<TextField>(_field).focusNode;

bool _inMessages() => FocusManager.instance.primaryFocus?.debugLabel == 'mensagens';

double _offset(WidgetTester tester) => tester.widget<ListView>(find.byType(ListView)).controller!.offset;

const _hint = '↑ ↓ PgUp PgDn rolam · Shift+Tab volta à caixa';

/// Uma conversa comprida, que dá para rolar.
FakeHub _long() => demoHub()
  ..on('session.history', (p, _) => [
        for (var i = 0; i < 60; i++)
          {'role': i.isEven ? 'user' : 'assistant', 'text': 'Mensagem $i com algum texto para ocupar uma linha.'},
      ]);

Future<void> _shiftTab(WidgetTester tester) async {
  await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
  await tester.sendKeyEvent(LogicalKeyboardKey.tab);
  await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
  await tester.pump();
}

Future<void> _press(WidgetTester tester, LogicalKeyboardKey key, {String? character}) async {
  await tester.sendKeyEvent(key, character: character);
  await tester.pump();
}

KeyEvent _down(String? ch) => KeyDownEvent(
    physicalKey: PhysicalKeyboardKey.keyA, logicalKey: LogicalKeyboardKey.keyA, character: ch, timeStamp: Duration.zero);

void main() {
  setUpAll(loadFonts);

  group('as contas', () {
    double? to(LogicalKeyboardKey k, double pixels) =>
        scrollTarget(k, pixels: pixels, viewport: 400, min: 0, max: 1000);

    test('as setas rolam uma linha; para cima é para trás na conversa (lista de baixo para cima)', () {
      expect(to(LogicalKeyboardKey.arrowUp, 100), 100 + scrollLine);
      expect(to(LogicalKeyboardKey.arrowDown, 100), 100 - scrollLine);
    });

    test('PgUp e PgDn rolam a parte da altura à vista; Home e End vão às pontas', () {
      expect(to(LogicalKeyboardKey.pageUp, 100), 100 + 400 * scrollPage);
      expect(to(LogicalKeyboardKey.pageDown, 500), 500 - 400 * scrollPage);
      expect(to(LogicalKeyboardKey.home, 100), 1000);
      expect(to(LogicalKeyboardKey.end, 600), 0);
    });

    test('não passa das pontas', () {
      expect(to(LogicalKeyboardKey.arrowDown, 10), 0);
      expect(to(LogicalKeyboardKey.pageUp, 900), 1000);
    });

    test('outras teclas não rolam', () {
      expect(to(LogicalKeyboardKey.keyA, 100), isNull);
      expect(to(LogicalKeyboardKey.arrowLeft, 100), isNull);
    });

    test('escrevem as letras, os símbolos e o espaço, também os do AltGr', () {
      String? typed(KeyEvent ev, {bool ctrl = false, bool leftAlt = false, bool meta = false}) =>
          typedText(ev, ctrl: ctrl, leftAlt: leftAlt, meta: meta);
      expect(typed(_down('a')), 'a');
      expect(typed(_down('ç')), 'ç');
      expect(typed(_down(' ')), ' ');
      expect(typed(_down('@')), '@', reason: 'AltGr é o Alt da direita');
      expect(
          typed(const KeyRepeatEvent(
              physicalKey: PhysicalKeyboardKey.keyA,
              logicalKey: LogicalKeyboardKey.keyA,
              character: 'a',
              timeStamp: Duration.zero)),
          'a');
    });

    test('não escrevem: soltar, sem carácter, controlo, e atalhos com Ctrl, Alt da esquerda ou ⌘', () {
      String? typed(KeyEvent ev, {bool ctrl = false, bool leftAlt = false, bool meta = false}) =>
          typedText(ev, ctrl: ctrl, leftAlt: leftAlt, meta: meta);
      expect(
          typed(const KeyUpEvent(
              physicalKey: PhysicalKeyboardKey.keyA, logicalKey: LogicalKeyboardKey.keyA, timeStamp: Duration.zero)),
          isNull);
      expect(typed(_down(null)), isNull);
      expect(typed(_down('')), isNull);
      for (final c in ['\n', '\r', '\t', '\x1b', '\x7f', '\x08']) {
        expect(typed(_down(c)), isNull, reason: 'carácter ${c.codeUnitAt(0)}');
      }
      expect(typed(_down('c'), ctrl: true), isNull);
      expect(typed(_down('c'), leftAlt: true), isNull);
      expect(typed(_down('c'), meta: true), isNull);
    });
  });

  testWidgets('Shift+Tab passa da caixa para as mensagens, as teclas rolam, e Shift+Tab volta', (tester) async {
    await openChat(tester, _long(), 's1');
    await tester.tap(_field);
    await tester.pump();
    expect(_inBox(tester), true);
    expect(find.text(_hint), findsNothing);

    await _shiftTab(tester);
    expect(_inMessages(), true);
    expect(find.text(_hint), findsOneWidget, reason: 'diz que teclas servem ali');
    expect(_offset(tester), 0, reason: 'a conversa abre no fim');

    await _press(tester, LogicalKeyboardKey.arrowUp);
    expect(_offset(tester), scrollLine);
    await _press(tester, LogicalKeyboardKey.arrowUp);
    expect(_offset(tester), 2 * scrollLine);
    await _press(tester, LogicalKeyboardKey.arrowDown);
    expect(_offset(tester), scrollLine);

    final pos = tester.widget<ListView>(find.byType(ListView)).controller!.position;
    await _press(tester, LogicalKeyboardKey.pageUp);
    expect(_offset(tester), closeTo(scrollLine + pos.viewportDimension * scrollPage, 0.01));
    await _press(tester, LogicalKeyboardKey.home);
    for (var i = 0; i < 6; i++) {
      await tester.pump(const Duration(milliseconds: 200));
    }
    expect(_offset(tester), closeTo(pos.maxScrollExtent, 0.5), reason: 'chega mesmo ao princípio, que só se conhece lá');
    expect(pos.maxScrollExtent, greaterThan(1000), reason: 'a conversa é comprida');
    await _press(tester, LogicalKeyboardKey.end);
    expect(_offset(tester), 0);

    // Com Shift as setas são da seleção do texto: não rolam.
    await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
    await tester.sendKeyEvent(LogicalKeyboardKey.arrowUp);
    await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
    await tester.pump();
    expect(_offset(tester), 0);
    expect(_inMessages(), true);

    await _shiftTab(tester);
    expect(_inBox(tester), true);
    expect(find.text(_hint), findsNothing);
    expect(_offset(tester), 0);
  });

  testWidgets('a lista das teclas some ao fim de 2 s e volta a cada entrada nas mensagens', (tester) async {
    await openChat(tester, _long(), 's1');
    await tester.tap(_field);
    await tester.pump();
    await _shiftTab(tester);
    await tester.pump(const Duration(milliseconds: 1500));
    expect(find.text(_hint), findsOneWidget);

    // Rolar não a prolonga: é quando se lê que ela tapa o texto.
    await _press(tester, LogicalKeyboardKey.arrowUp);
    await tester.pump(const Duration(milliseconds: 600));
    expect(find.text(_hint), findsNothing);
    expect(_inMessages(), true, reason: 'o foco continua nas mensagens');
    await _press(tester, LogicalKeyboardKey.arrowUp);
    expect(find.text(_hint), findsNothing);
    expect(_offset(tester), 2 * scrollLine);

    await _shiftTab(tester);
    await _shiftTab(tester);
    expect(find.text(_hint), findsOneWidget);
  });

  testWidgets('nas mensagens, uma letra volta à caixa e fica escrita onde estava o cursor', (tester) async {
    await openChat(tester, _long(), 's1');
    await tester.enterText(_field, 'ol');
    await tester.pump();
    await _shiftTab(tester);
    await _press(tester, LogicalKeyboardKey.arrowUp);
    expect(_inMessages(), true);

    await _press(tester, LogicalKeyboardKey.keyA, character: 'á');
    expect(_inBox(tester), true);
    expect(_box(tester), 'olá');
    expect(tester.widget<TextField>(_field).controller!.selection, const TextSelection.collapsed(offset: 3));
    expect(_offset(tester), scrollLine, reason: 'escrever não mexe na conversa');
  });

  testWidgets('com o foco em lado nenhum, uma letra vai para a caixa', (tester) async {
    await openChat(tester, _long(), 's1');
    await tester.tap(_field);
    await tester.pump();
    FocusManager.instance.primaryFocus!.unfocus();
    await tester.pump();
    expect(_inBox(tester), false);

    await _press(tester, LogicalKeyboardKey.keyX, character: 'x');
    expect(_inBox(tester), true);
    expect(_box(tester), 'x');
    // Na caixa, o que se escreve é do teclado do sistema: a conversa não o apanha.
    await _press(tester, LogicalKeyboardKey.keyY, character: 'y');
    expect(_box(tester), 'x');
  });

  testWidgets('atalhos com Ctrl não escrevem na caixa', (tester) async {
    await openChat(tester, _long(), 's1');
    await tester.tap(_field);
    await tester.pump();
    await _shiftTab(tester);
    expect(_inMessages(), true);
    await tester.sendKeyDownEvent(LogicalKeyboardKey.controlLeft);
    await tester.sendKeyEvent(LogicalKeyboardKey.keyC, character: 'c');
    await tester.sendKeyUpEvent(LogicalKeyboardKey.controlLeft);
    await tester.pump();
    expect(_box(tester), '');
    expect(_inMessages(), true);
  });

  testWidgets('com outra página por cima, as letras não vão para a caixa da conversa', (tester) async {
    await openChat(tester, _long(), 's1');
    Navigator.of(tester.element(find.byType(ChatView)))
        .push(MaterialPageRoute<void>(builder: (_) => const Scaffold(body: Text('por cima'))));
    await tester.pumpAndSettle();
    await _press(tester, LogicalKeyboardKey.keyX, character: 'x');
    Navigator.of(tester.element(find.text('por cima'))).pop();
    await tester.pumpAndSettle();
    expect(_box(tester), '');
  });

  testWidgets('com o foco noutra caixa de texto (a pesquisa), as letras ficam nela', (tester) async {
    await openChat(tester, _long(), 's1');
    setSurface(tester, tablet);
    final view = tester.widget<ChatView>(find.byType(ChatView));
    final app = AppScope.read(tester.element(find.byType(ChatView)));
    await tester.pumpWidget(host(
        app,
        Scaffold(
          body: Row(children: [
            const SizedBox(width: 300, child: TextField(key: ValueKey('pesquisa'))),
            Expanded(child: ChatView(chat: view.chat, onOpen: (_) {}, onClose: () {})),
          ]),
        )));
    await settle(tester);
    await tester.tap(find.byKey(const ValueKey('pesquisa')));
    await tester.pump();
    await _press(tester, LogicalKeyboardKey.keyX, character: 'x');
    expect(_box(tester), '');
    expect(_inBox(tester), false);
  });
}
