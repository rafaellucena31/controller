// O ecrã inteiro (Definições, e sempre na página do ecrã de uma máquina), as
// sugestões do teclado, e a caixa das mensagens que fica vazia depois de
// enviar mesmo quando o teclado lhe devolve o texto.
import 'dart:async';
import 'dart:io';

import 'package:compilot_mobile/core/device.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/chat/composer.dart';
import 'package:compilot_mobile/ui/screen/remote_screen.dart';
import 'package:compilot_mobile/ui/screen/screen_page.dart';
import 'package:compilot_mobile/ui/settings/settings_sections.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'chat_view_test.dart' show openChat, settle;
import 'fake_hub.dart';
import 'machines_test.dart' show als, current, machineHub, openWithMachines, phoneSelf;
import 'shots_helpers.dart';

const _png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==';

FakeDevice _device() => FakeDevice(Directory.systemTemp);

/// O texto que está na caixa das mensagens.
String _box(WidgetTester tester) =>
    tester.widget<TextField>(find.descendant(of: find.byType(Composer), matching: find.byType(TextField))).controller!.text;

/// O teclado devolve à caixa [text], com a última palavra ainda em composição.
Future<void> _echo(WidgetTester tester, String text) async {
  final start = text.lastIndexOf(' ') + 1;
  tester.testTextInput.updateEditingValue(TextEditingValue(
    text: text,
    selection: TextSelection.collapsed(offset: text.length),
    composing: TextRange(start: start, end: text.length),
  ));
  await tester.pump();
  await tester.pump();
}

Future<void> _type(WidgetTester tester, String text) async {
  await tester.enterText(find.descendant(of: find.byType(Composer), matching: find.byType(TextField)), text);
  await tester.pump();
}

void main() {
  setUpAll(loadFonts);

  test('as duas opções guardam-se; por omissão, sem ecrã inteiro e com sugestões', () async {
    final store = MemoryStore();
    final s = AppSettings(prefs: store, secrets: MemoryStore());
    await s.load();
    expect(s.fullScreen, false);
    expect(s.keyboardSuggestions, true);
    s
      ..fullScreen = true
      ..keyboardSuggestions = false;
    await s.save();
    final back = AppSettings(prefs: store, secrets: MemoryStore());
    await back.load();
    expect(back.fullScreen, true);
    expect(back.keyboardSuggestions, false);
  });

  test('o ecrã inteiro só se pede ao aparelho quando muda', () {
    final dev = _device();
    final fs = FullScreen(dev);
    expect(fs.on, false);
    fs.setting = false;
    expect(dev.fullScreens, isEmpty, reason: 'a app abre com as barras à vista');

    fs.enter(); // a página do ecrã de uma máquina
    expect(dev.fullScreens, [true]);
    fs.setting = true;
    fs.leave();
    expect(dev.fullScreens, [true], reason: 'a opção continua a querê-lo');
    fs.setting = false;
    expect(dev.fullScreens, [true, false]);
    fs.leave(); // uma saída a mais não deixa a conta negativa
    fs.enter();
    expect(dev.fullScreens, [true, false, true]);
    fs.enter();
    fs.leave();
    expect(fs.on, true, reason: 'ainda há uma página aberta');
    fs.leave();
    expect(dev.fullScreens, [true, false, true, false]);
  });

  test('a app abre já em ecrã inteiro se a opção estiver ligada', () async {
    final s = AppSettings(prefs: MemoryStore(), secrets: MemoryStore())..fullScreen = true;
    final dev = _device();
    final app = AppState(settings: s, startCore: (_) async => FakeHub(), device: dev);
    expect(app.fullScreen.on, true);
    expect(dev.fullScreens, [true]);
    expect(AppState(settings: AppSettings(prefs: MemoryStore(), secrets: MemoryStore()), device: dev).fullScreen.on,
        false);
    expect(dev.fullScreens, [true]);
  });

  testWidgets('Definições: «Ecrã inteiro» esconde as barras já, e «Sugestões do teclado» guarda-se', (tester) async {
    setSurface(tester, phone);
    final dev = _device();
    final app = (await tester.runAsync(() => openApp(demoHub(), device: dev)))!;
    await tester.pumpWidget(host(app, const Scaffold(body: SingleChildScrollView(child: LookSection()))));
    await settle(tester);

    await tester.tap(find.text('Ecrã inteiro'));
    await settle(tester);
    expect(app.settings.fullScreen, true);
    expect(dev.fullScreens, [true]);
    await tester.tap(find.text('Ecrã inteiro'));
    await settle(tester);
    expect(app.settings.fullScreen, false);
    expect(dev.fullScreens, [true, false]);

    await tester.tap(find.text('Sugestões do teclado'));
    await settle(tester);
    expect(app.settings.keyboardSuggestions, false);
    final saved = (await tester.runAsync(() => app.settings.prefs.read('compilot.settings')))!;
    expect(saved, contains('"keyboardSuggestions":false'));
    expect(saved, contains('"fullScreen":false'));
  });

  testWidgets('o ecrã de uma máquina abre em ecrã inteiro e, ao fechar, as barras voltam', (tester) async {
    setSurface(tester, tablet);
    final hub = machineHub([
      {...als(), 'screen': true},
      phoneSelf(),
    ])
      ..on('hub.info', (p, _) => {
            'version': 't',
            'features': <String>['attach.watch', 'machines', 'screen']
          })
      ..on('screen.start', (p, _) => {'session': 'e1', 'screen_w': 1920, 'screen_h': 1080})
      ..on(
          'screen.frame',
          (p, _) => p['have'] == null
              ? {'changed': true, 'sum': 7, 'width': 1600, 'height': 900, 'screen_w': 1920, 'screen_h': 1080, 'data': _png}
              : Completer<dynamic>().future)
      ..on('screen.stop', (p, _) => {'stopped': true});
    hub.onRaw('machine.watch', (p, emit) {
      emit(current[hub]);
      return Completer<dynamic>().future;
    });
    final dev = _device();
    final app = (await tester.runAsync(() => openWithMachines(hub, device: dev)))!;
    await tester.pumpWidget(host(app, const RemoteScreen()));
    await settle(tester);
    expect(dev.fullScreens, isEmpty);

    await tester.tap(find.widgetWithText(FilledButton, 'Abrir'));
    await settle(tester);
    expect(find.byType(ScreenPage), findsOneWidget);
    expect(dev.fullScreens, [true]);

    await tester.pageBack();
    await settle(tester);
    expect(find.byType(ScreenPage), findsNothing);
    expect(dev.fullScreens, [true, false]);

    // Com a opção ligada, fechar o ecrã da máquina não traz as barras de volta.
    app.fullScreen.setting = true;
    await tester.tap(find.widgetWithText(FilledButton, 'Abrir'));
    await settle(tester);
    await tester.pageBack();
    await settle(tester);
    expect(dev.fullScreens, [true, false, true]);
  });

  testWidgets('a caixa das mensagens pede (ou não) sugestões e correção ao teclado', (tester) async {
    final hub = demoHub();
    final (app, _, _) = await openChat(tester, hub, 's1');
    await tester.tap(find.descendant(of: find.byType(Composer), matching: find.byType(TextField)));
    await tester.pump();
    expect(tester.testTextInput.setClientArgs!['enableSuggestions'], true);
    expect(tester.testTextInput.setClientArgs!['autocorrect'], true);

    // Muda-se nas Definições, noutra área: ao voltar, a caixa ganha o foco de novo.
    app.settings.keyboardSuggestions = false;
    FocusManager.instance.primaryFocus?.unfocus();
    app.touch();
    await settle(tester);
    await tester.tap(find.descendant(of: find.byType(Composer), matching: find.byType(TextField)));
    await tester.pump();
    expect(tester.testTextInput.setClientArgs!['enableSuggestions'], false);
    expect(tester.testTextInput.setClientArgs!['autocorrect'], false);
    expect(
        tester.widget<TextField>(find.descendant(of: find.byType(Composer), matching: find.byType(TextField))).autocorrect,
        false);
  });

  group('Enter com o teclado físico', () {
    testWidgets('envia, e o texto que o teclado devolve à caixa logo a seguir apaga-se', (tester) async {
      final hub = demoHub()..on('chat.send', (p, emit) => {'session_id': 's1', 'text': 'ok', 'is_error': false});
      await openChat(tester, hub, 's1');
      await _type(tester, 'faz isto agora');
      await tester.sendKeyEvent(LogicalKeyboardKey.enter);
      await settle(tester);
      expect(hub.sent('chat.send').single['prompt'], 'faz isto agora');
      expect(_box(tester), '');

      // O Teclado Samsung acaba a palavra em composição e devolve o texto todo.
      await _echo(tester, 'faz isto agora');
      expect(_box(tester), '');
      // Com a mudança de linha do Enter também.
      await _echo(tester, 'faz isto agora\n');
      expect(_box(tester), '');
      expect(hub.sent('chat.send').length, 1, reason: 'o regresso não volta a enviar');
    });

    testWidgets('um comando da app também deixa a caixa vazia', (tester) async {
      final hub = demoHub();
      final (app, _, _) = await openChat(tester, hub, 's1');
      await _type(tester, '/effort high');
      await tester.sendKeyEvent(LogicalKeyboardKey.enter);
      await settle(tester);
      expect(app.settings.options.effort, 'high');
      await _echo(tester, '/effort high');
      expect(_box(tester), '');
    });

    testWidgets('o que se escreve a seguir fica; e depois de um instante, o mesmo texto também', (tester) async {
      final hub = demoHub()..on('chat.send', (p, emit) => {'session_id': 's1', 'text': 'ok', 'is_error': false});
      await openChat(tester, hub, 's1');
      await _type(tester, 'primeira');
      await tester.sendKeyEvent(LogicalKeyboardKey.enter);
      await settle(tester);
      await _echo(tester, 'segunda');
      expect(_box(tester), 'segunda', reason: 'é outra coisa: não se apaga');

      await _type(tester, '');
      await tester.runAsync(() => Future<void>.delayed(sentEcho + const Duration(milliseconds: 100)));
      await _echo(tester, 'primeira');
      expect(_box(tester), 'primeira', reason: 'passado o instante, é alguém a escrever o mesmo outra vez');
    });

    testWidgets('Shift+Enter muda de linha e não envia', (tester) async {
      final hub = demoHub()..on('chat.send', (p, emit) => fail('não era para enviar'));
      await openChat(tester, hub, 's1');
      await _type(tester, 'uma');
      await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.enter);
      await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
      await settle(tester);
      expect(hub.sent('chat.send'), isEmpty);
      expect(_box(tester), startsWith('uma'));
    });
  });
}
