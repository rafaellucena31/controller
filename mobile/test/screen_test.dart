// O ecrã de uma máquina na app: as contas (onde fica a imagem, que ponto do
// ecrã está debaixo do dedo, a fila dos eventos), a página (imagens, gestos,
// teclado, erros) e por onde se entra.
import 'dart:async';
import 'dart:convert';
import 'dart:ui' as ui;

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/machines.dart';
import 'package:compilot_mobile/ui/screen/screen_page.dart';
import 'package:compilot_mobile/ui/screen/screen_view.dart';
import 'package:flutter/gestures.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'chat_view_test.dart' show settle;
import 'fake_hub.dart';
import 'machines_test.dart' show als, current, instA, machineHub, openWithMachines, phoneSelf, ws;
import 'shots_helpers.dart';

/// Um PNG de 1×1, válido (a página desenha o que vier; a máquina manda JPEG).
const _png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==';

const _screen = Size(1920, 1080);

Json _pc({bool online = true, bool screen = true}) => {...als(online: online), 'screen': screen};

Json _frame(int sum, {bool changed = true}) => {
      'changed': changed,
      'sum': sum,
      if (changed) ...{'width': 1600, 'height': 900, 'screen_w': 1920, 'screen_h': 1080, 'data': _png},
    };

/// Um hub que mostra o ecrã da ALS. A primeira imagem vem logo; as seguintes
/// ficam à espera em [waiting], como no hub quando o ecrã não muda.
class _Rig {
  final FakeHub hub;
  final waiting = <Completer<dynamic>>[];
  int starts = 0;
  Object? startError;

  _Rig({bool feature = true, List<Json>? machines}) : hub = machineHub(machines ?? [_pc(), phoneSelf()]) {
    hub.on('hub.info', (p, _) => {
          'version': 't',
          'features': <String>['attach.watch', 'machines', if (feature) 'screen']
        });
    hub.onRaw('machine.watch', (p, emit) {
      emit(current[hub]);
      return Completer<dynamic>().future;
    });
    hub.on('screen.start', (p, _) {
      final e = startError;
      if (e != null) throw e;
      starts++;
      return {'session': 's$starts', 'screen_w': 1920, 'screen_h': 1080};
    });
    hub.on('screen.frame', (p, _) {
      if (p['have'] == null) return _frame(7);
      final c = Completer<dynamic>();
      waiting.add(c);
      return c.future;
    });
    hub.on('screen.input', (p, _) => {'sent': (p['events'] as List).length});
    hub.on('screen.stop', (p, _) => {'stopped': true});
  }

  /// Os eventos de rato e teclado que seguiram, por ordem.
  List<Json> get events => [
        for (final r in hub.sent('screen.input'))
          for (final e in r['events'] as List) asJson(e)
      ];

  Future<AppState> open(WidgetTester tester, {Size size = const Size(1000, 700)}) async {
    setSurface(tester, size);
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    await tester.pumpWidget(host(app, ScreenPage(app: app, machine: app.machine('maq-als-0001')!)));
    await settle(tester);
    return app;
  }
}

final _touch = find.byKey(const ValueKey('screen-touch'));
final _image = find.byKey(const ValueKey('screen-frame'));

/// O ponto do ecrã da máquina debaixo de [global], pelo sítio onde a imagem está desenhada.
Offset _remote(WidgetTester tester, Offset global) {
  final r = tester.getRect(_image);
  return Offset((global.dx - r.left) / r.width, (global.dy - r.top) / r.height);
}

void _near(dynamic got, double want) => expect(got as double, closeTo(want, 0.002));

/// Retângulos, pontos e tamanhos iguais a menos de arredondamentos.
Matcher _rect(Rect r) => rectMoreOrLessEquals(r, epsilon: 1e-6);
Matcher _point(Offset o) => offsetMoreOrLessEquals(o, epsilon: 1e-9);
void _size(Size got, Size want) {
  expect(got.width, closeTo(want.width, 1e-6));
  expect(got.height, closeTo(want.height, 1e-6));
}

/// Um PNG liso, do tamanho e da cor dados.
Future<Uint8List> _solid(int w, int h, Color color) async {
  final recorder = ui.PictureRecorder();
  Canvas(recorder).drawRect(Rect.fromLTWH(0, 0, w.toDouble(), h.toDouble()), Paint()..color = color);
  final picture = recorder.endRecording();
  final image = await picture.toImage(w, h);
  final data = await image.toByteData(format: ui.ImageByteFormat.png);
  picture.dispose();
  image.dispose();
  return data!.buffer.asUint8List();
}

void main() {
  setUpAll(loadFonts);

  group('contas', () {
    test('a imagem encaixa na área, centrada, e nunca se deforma', () {
      // Área mais larga do que o ecrã: faixas dos lados.
      var v = ScreenView.fit(const Size(1000, 400), _screen);
      expect(v.rect.height, 400);
      expect(v.rect.width, closeTo(711.11, 0.01));
      expect(v.rect.left, closeTo(144.44, 0.01));
      expect(v.rect.top, 0);
      // Área mais alta: faixas em cima e em baixo.
      v = ScreenView.fit(const Size(1000, 644), _screen);
      expect(v.rect, _rect(const Rect.fromLTWH(0, 40.75, 1000, 562.5)));
      expect(v.zoom, 1);
      // Um ecrã ao alto numa área deitada.
      v = ScreenView.fit(const Size(800, 400), const Size(1080, 1920));
      expect(v.rect, _rect(const Rect.fromLTWH(287.5, 0, 225, 400)));
      // Sem tamanho ainda não há imagem nem pontos.
      v = ScreenView.fit(const Size(800, 400), Size.zero);
      expect((v.valid, v.rect.isEmpty, v.toRemote(const Offset(10, 10))), (false, true, null));
      expect(ScreenView.fit(Size.zero, _screen).valid, false);
    });

    test('o dedo aponta para o mesmo sítio do ecrã da máquina', () {
      final v = ScreenView.fit(const Size(1000, 644), _screen);
      expect(v.toRemote(const Offset(500, 322)), _point(const Offset(0.5, 0.5)));
      expect(v.toRemote(const Offset(0, 40.76)), _point(const Offset(0, 0.01 / 562.5)));
      expect(v.toRemote(const Offset(250, 40.75 + 562.5 * 0.75)), _point(const Offset(0.25, 0.75)));
      // Nas faixas pretas não há ecrã…
      expect(v.toRemote(const Offset(500, 20)), null);
      expect(v.toRemote(const Offset(500, 620)), null);
      // …a não ser a meio de um arrasto, que para na borda.
      expect(v.toRemote(const Offset(500, 20), clampOutside: true), _point(const Offset(0.5, 0)));
      expect(v.toRemote(const Offset(1500, 700), clampOutside: true), _point(const Offset(1, 1)));
      expect(v.toRemote(const Offset(-50, 322), clampOutside: true), _point(const Offset(0, 0.5)));
    });

    test('aproximar deixa debaixo dos dedos o que lá estava, e a vista não sai da imagem', () {
      final fit = ScreenView.fit(const Size(1000, 644), _screen);
      const focal = Offset(750, 200);
      final before = fit.toRemote(focal)!;
      final v = fit.zoomAt(focal, 2);
      expect(v.zoom, 2);
      _size(v.rect.size, const Size(2000, 1125));
      final after = v.toRemote(focal)!;
      expect(after.dx, closeTo(before.dx, 1e-9));
      expect(after.dy, closeTo(before.dy, 1e-9));
      // Os limites: nem mais pequeno do que a área, nem sem fim.
      expect(fit.zoomAt(focal, 0.2).rect, _rect(fit.rect));
      expect(fit.zoomAt(focal, 100).zoom, ScreenView.maxZoom);
      expect(fit.zoomAt(focal, 0).rect, fit.rect);
      expect(fit.zoomAt(focal, -3).rect, fit.rect);
      // Um fator sem sentido não mexe na vista (não a repõe).
      expect(v.zoomAt(focal, 0).rect, v.rect);
      expect(v.zoomAt(focal, -3).rect, v.rect);
      // Arrastar a vista: até à borda da imagem, não mais.
      expect(v.panBy(const Offset(5000, 5000)).rect.topLeft, _point(Offset.zero));
      expect(v.panBy(const Offset(-5000, -5000)).rect.bottomRight, offsetMoreOrLessEquals(const Offset(1000, 644), epsilon: 1e-6));
      expect(v.panBy(const Offset(-10, -20)).rect.topLeft, _point(v.rect.topLeft + const Offset(-10, -20)));
      // Com zoom 1 não há para onde ir.
      expect(fit.panBy(const Offset(300, 300)).rect, _rect(fit.rect));
      // Com pouco zoom a imagem ainda é mais baixa do que a área: fica centrada nesse eixo.
      final little = fit.zoomAt(const Offset(500, 0), 1.1);
      expect(little.rect.height, closeTo(618.75, 1e-9));
      expect(little.rect.top, closeTo((644 - 618.75) / 2, 1e-9));
    });

    test('a área muda (o teclado abre, a app roda) e continua-se a ver o mesmo sítio', () {
      final v = ScreenView.fit(const Size(1000, 644), _screen).zoomAt(const Offset(800, 500), 3);
      final center = v.toRemote(const Offset(500, 322))!;
      final small = v.resized(const Size(800, 500), _screen);
      expect(small.zoom, 3);
      final now = small.toRemote(const Offset(400, 250))!;
      expect(now.dx, closeTo(center.dx, 1e-9));
      expect(now.dy, closeTo(center.dy, 1e-9));
      expect(identical(v.resized(const Size(1000, 644), _screen), v), true);
      // Se o que se via já não cabe ao centro (a área ficou muito mais baixa), para na borda da imagem.
      final low = v.resized(const Size(1000, 300), _screen);
      expect(low.rect.left, closeTo(-600, 1e-6));
      expect(low.rect.right, closeTo(1000, 1e-6));
      // Com a imagem inteira à vista, continua inteira.
      final fit = ScreenView.fit(const Size(1000, 644), _screen).resized(const Size(600, 900), _screen);
      expect(fit.rect, _rect(const Rect.fromLTWH(0, 281.25, 600, 337.5)));
      // Outro ecrã (mudou a resolução da máquina).
      expect(ScreenView.fit(const Size(1000, 644), _screen).resized(const Size(1000, 644), const Size(1000, 1000)).rect,
          _rect(const Rect.fromLTWH(178, 0, 644, 644)));
    });

    test('os eventos têm os nomes e os campos que a máquina espera', () {
      const n = Offset(0.25, 0.75);
      expect(moveEvent(n), {'type': 'move', 'x': 0.25, 'y': 0.75});
      expect(clickEvent(n), {'type': 'click', 'x': 0.25, 'y': 0.75, 'button': 'left'});
      expect(clickEvent(n, button: 'right'), {'type': 'click', 'x': 0.25, 'y': 0.75, 'button': 'right'});
      expect(doubleEvent(n), {'type': 'double', 'x': 0.25, 'y': 0.75, 'button': 'left'});
      expect(downEvent(n), {'type': 'down', 'x': 0.25, 'y': 0.75, 'button': 'left'});
      expect(upEvent(n), {'type': 'up', 'x': 0.25, 'y': 0.75, 'button': 'left'});
      expect(downEvent(n, button: 'right')['button'], 'right');
      expect(upEvent(n, button: 'middle')['button'], 'middle');
      expect(wheelEvent(n, -360), {'type': 'wheel', 'x': 0.25, 'y': 0.75, 'delta': -360});
      expect(keyEvent('Escape'), {'type': 'key', 'key': 'Escape'});
      // As teclas seguradas vão sempre pela mesma ordem.
      expect(keyEvent('Delete', {'alt', 'ctrl'}), {
        'type': 'key',
        'key': 'Delete',
        'mods': ['ctrl', 'alt']
      });
      expect(keyEvent('d', ['win', 'shift', 'nada'])['mods'], ['shift', 'win']);
    });

    test('o que se escreve: texto, atalho ou texto com Enter', () {
      expect(typedEvents('olá mundo'), [
        {'type': 'text', 'text': 'olá mundo'}
      ]);
      expect(typedEvents('dir', enter: true), [
        {'type': 'text', 'text': 'dir'},
        {'type': 'key', 'key': 'Enter'}
      ]);
      expect(typedEvents('', enter: true), [
        {'type': 'key', 'key': 'Enter'}
      ]);
      expect(typedEvents(''), isEmpty);
      // Com uma tecla segurada, uma letra ou um dígito é um atalho.
      expect(typedEvents('v', mods: {'ctrl'}), [
        {
          'type': 'key',
          'key': 'v',
          'mods': ['ctrl']
        }
      ]);
      expect(typedEvents('7', mods: {'alt'})[0]['key'], '7');
      expect(typedEvents('Z', mods: {'ctrl', 'shift'})[0]['mods'], ['ctrl', 'shift']);
      // Mais do que isso (ou outro carácter) é texto, mesmo com a tecla segurada.
      expect(typedEvents('vv', mods: {'ctrl'}), [
        {'type': 'text', 'text': 'vv'}
      ]);
      expect(typedEvents('é', mods: {'ctrl'})[0]['type'], 'text');
      expect(typedEvents('-', mods: {'ctrl'})[0]['type'], 'text');
      // Sem tecla segurada uma letra é só uma letra.
      expect(typedEvents('v')[0], {'type': 'text', 'text': 'v'});
      // Um texto comprido vai em pedaços que a máquina aceita, sem partir um emoji.
      final long = typedEvents('😀' * (maxScreenText + 1) + 'fim');
      expect(long.length, 2);
      expect((long[0]['text'] as String).runes.length, maxScreenText);
      expect(long[1]['text'], '😀fim');
      expect(typedEvents('a' * maxScreenText).length, 1);
    });

    test('a fila junta movimentos e roda, e mantém a ordem do resto', () {
      final q = ScreenInputQueue();
      expect(q.isEmpty, true);
      expect(q.take(), isEmpty);
      q.addAll([downEvent(Offset.zero), moveEvent(const Offset(0.1, 0.1)), moveEvent(const Offset(0.2, 0.2))]);
      q.add(moveEvent(const Offset(0.3, 0.3)));
      q.add(upEvent(const Offset(0.3, 0.3)));
      expect(q.length, 3);
      expect(q.take().map((e) => '${e['type']}@${e['x']}').toList(), ['down@0.0', 'move@0.3', 'up@0.3']);
      expect(q.isEmpty, true);

      // A roda soma-se no último sítio; se der zero, sai.
      q.add(wheelEvent(const Offset(0.5, 0.5), -120));
      q.add(wheelEvent(const Offset(0.6, 0.6), -240));
      expect(q.take(), [
        {'type': 'wheel', 'x': 0.6, 'y': 0.6, 'delta': -360}
      ]);
      q.add(wheelEvent(const Offset(0.5, 0.5), 120));
      q.add(wheelEvent(const Offset(0.5, 0.5), -120));
      expect(q.isEmpty, true);
      q.add(wheelEvent(Offset.zero, 9000));
      q.add(wheelEvent(Offset.zero, 9000));
      expect(q.take()[0]['delta'], 12000);
      q.add(wheelEvent(Offset.zero, -9000));
      q.add(wheelEvent(Offset.zero, -9000));
      expect(q.take()[0]['delta'], -12000);

      // Cliques e teclas nunca se juntam; um movimento depois de um clique fica.
      q.addAll([
        clickEvent(Offset.zero),
        clickEvent(Offset.zero),
        moveEvent(Offset.zero),
        wheelEvent(Offset.zero, 5),
        moveEvent(Offset.zero)
      ]);
      q.addAll(typedEvents('aa', enter: true));
      q.add(keyEvent('Enter'));
      expect(q.take().map((e) => e['type']).toList(), ['click', 'click', 'move', 'wheel', 'move', 'text', 'key', 'key']);

      // Um pedido leva no máximo o que a máquina aceita; o resto vai no seguinte.
      for (var i = 0; i < maxScreenEvents + 5; i++) {
        q.add(clickEvent(Offset(i / 1000, 0)));
      }
      expect(q.take().length, maxScreenEvents);
      expect((q.length, q.take().length, q.isEmpty), (5, 5, true));
      q.add(clickEvent(Offset.zero));
      q.clear();
      expect(q.isEmpty, true);
    });

    test('a roda: os pontos do dedo dão unidades inteiras, sem perder restos', () {
      // 40 pontos de dedo são um dente (120); menos do que isso junta-se.
      final w = WheelMeter();
      expect(w.add(39), 0);
      expect(w.add(1), 120);
      expect(w.add(30), 0);
      expect(w.add(60), 240, reason: '90 pontos: dois dentes, e sobram 10');
      expect(w.add(30), 120, reason: 'os 10 que sobraram contam');
      // Para o outro lado desconta primeiro o que estava junto.
      expect(w.add(20), 0);
      expect(w.add(-50), 0);
      expect(w.add(-10), -120);
      w.reset();
      expect(w.add(39), 0);
      w.reset();
      expect(w.add(39), 0, reason: 'o resto de um gesto não passa para o seguinte');
      expect(w.add(100000), 12000);
      // Dedo para baixo = roda para cima.
      expect(WheelMeter().add(40), 120);
      expect(WheelMeter().add(-40), -120);
      expect((wheelPerPoint, wheelNotch), (3, 120));
    });

    test('ao vivo: o que mudou na caixa vira teclas', () {
      expect(liveTyping('', 'a'), [
        {'type': 'text', 'text': 'a'}
      ]);
      expect(liveTyping('ol', 'olá!'), [
        {'type': 'text', 'text': 'á!'}
      ]);
      expect(liveTyping('abc', 'abc'), isEmpty);
      expect(liveTyping('abc', 'a'), [keyEvent('Backspace'), keyEvent('Backspace')]);
      expect(liveTyping('abc', ''), [keyEvent('Backspace'), keyEvent('Backspace'), keyEvent('Backspace')]);
      // Uma emenda a meio: apaga até lá e volta a escrever o resto.
      expect(liveTyping('casa', 'cosa'), [
        keyEvent('Backspace'),
        keyEvent('Backspace'),
        keyEvent('Backspace'),
        {'type': 'text', 'text': 'osa'}
      ]);
      // Um emoji é um carácter: apaga-se com uma tecla.
      expect(liveTyping('a😀', 'a'), [keyEvent('Backspace')]);
      expect(liveTyping('😀', '😀😀'), [
        {'type': 'text', 'text': '😀'}
      ]);
      expect((isShortcutKey('v'), isShortcutKey('V'), isShortcutKey('7')), (true, true, true));
      expect((isShortcutKey(''), isShortcutKey('vv'), isShortcutKey('é'), isShortcutKey(' ')), (false, false, false, false));
    });

    test('uma tecla de um teclado físico: tecla com nome, atalho ou carácter', () {
      Json text(String t) => {'type': 'text', 'text': t};
      // O que escreve segue como o teclado o dá, maiúsculas e acentos incluídos.
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyA, 'a', {}), [text('a')]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyA, 'A', {'shift'}), [text('A')]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.semicolon, 'ç', {}), [text('ç')]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.space, ' ', {}), [text(' ')]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.space, ' ', {'shift'}), [text(' ')]);
      // As teclas com nome, com as seguradas.
      expect(hardwareKeyEvents(LogicalKeyboardKey.enter, '\n', {}), [keyEvent('Enter')]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.numpadEnter, null, {}), [keyEvent('Enter')]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.tab, '\t', {'shift'}), [
        keyEvent('Tab', ['shift'])
      ]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.delete, null, {'ctrl', 'alt'}), [
        keyEvent('Delete', ['ctrl', 'alt'])
      ]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.space, ' ', {'ctrl'}), [
        keyEvent('Space', ['ctrl'])
      ]);
      for (final (key, name) in [
        (LogicalKeyboardKey.escape, 'Escape'),
        (LogicalKeyboardKey.backspace, 'Backspace'),
        (LogicalKeyboardKey.arrowLeft, 'ArrowLeft'),
        (LogicalKeyboardKey.arrowRight, 'ArrowRight'),
        (LogicalKeyboardKey.arrowUp, 'ArrowUp'),
        (LogicalKeyboardKey.arrowDown, 'ArrowDown'),
        (LogicalKeyboardKey.home, 'Home'),
        (LogicalKeyboardKey.end, 'End'),
        (LogicalKeyboardKey.pageUp, 'PageUp'),
        (LogicalKeyboardKey.pageDown, 'PageDown'),
        (LogicalKeyboardKey.f1, 'F1'),
        (LogicalKeyboardKey.f12, 'F12'),
      ]) {
        expect(hardwareKeyEvents(key, null, {}), [keyEvent(name)], reason: name);
      }
      // Ctrl, Alt ou Win com uma letra ou um dígito: o atalho, em minúscula.
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyC, 'c', {'ctrl'}), [
        keyEvent('c', ['ctrl'])
      ]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyZ, 'Z', {'ctrl', 'shift'}), [
        keyEvent('z', ['ctrl', 'shift'])
      ]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyD, null, {'win'}), [
        keyEvent('d', ['win'])
      ]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.digit4, '4', {'alt'}), [
        keyEvent('4', ['alt'])
      ]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyE, 'e', {'alt'}), [
        keyEvent('e', ['alt'])
      ]);
      // AltGr chega como Alt mas escreve outro carácter: é texto.
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyE, '€', {'alt'}), [text('€')]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.digit2, '@', {'alt'}), [text('@')]);
      // Com Ctrl já não é AltGr a escrever: é o atalho.
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyE, '€', {'ctrl', 'alt'}), [
        keyEvent('e', ['ctrl', 'alt'])
      ]);
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyE, '€', {'alt', 'win'}), [
        keyEvent('e', ['alt', 'win'])
      ]);
      // O que não é para a máquina: as próprias teclas seguradas, teclas sem carácter, atalhos sem letra.
      expect(hardwareKeyEvents(LogicalKeyboardKey.controlLeft, null, {'ctrl'}), isEmpty);
      expect(hardwareKeyEvents(LogicalKeyboardKey.shiftLeft, null, {'shift'}), isEmpty);
      expect(hardwareKeyEvents(LogicalKeyboardKey.audioVolumeUp, null, {}), isEmpty);
      expect(hardwareKeyEvents(LogicalKeyboardKey.goBack, '', {}), isEmpty);
      expect(hardwareKeyEvents(LogicalKeyboardKey.comma, ',', {'ctrl'}), isEmpty);
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyA, '\u0001', {}), isEmpty, reason: 'um carácter de controlo');
      expect(hardwareKeyEvents(LogicalKeyboardKey.keyA, '\u007f', {}), isEmpty);
    });

    test('um rato físico: a roda e os botões', () {
      expect(mouseWheelDelta(100), -120);
      expect(mouseWheelDelta(-100), 120);
      expect(mouseWheelDelta(50), -60);
      expect(mouseWheelDelta(0), 0);
      expect(mouseWheelDelta(0.3), 0);
      expect(mouseWheelDelta(1e9), -12000);
      expect(mouseWheelDelta(-1e9), 12000);
      expect(mouseButtonName(kPrimaryMouseButton), 'left');
      expect(mouseButtonName(kSecondaryMouseButton), 'right');
      expect(mouseButtonName(kMiddleMouseButton), 'middle');
      expect(mouseButtonName(0), 'left');
      expect(mouseButtonName(kPrimaryMouseButton | kSecondaryMouseButton), 'right');
      expect(mouseButtonName(kPrimaryMouseButton | kMiddleMouseButton), 'middle');
    });

    test('o que vem do hub', () {
      expect(Machine.fromJson(_pc()).screen, true);
      expect(Machine.fromJson(_pc(screen: false)).screen, false);
      expect(Machine.fromJson(als()).screen, false);
      expect(Machine.fromJson({...als(), 'screen': 'true'}).screen, false);
      expect(const HubInfo(features: ['machines', 'screen']).screen, true);
      expect(const HubInfo(features: ['machines']).screen, false);
      final s = ScreenStart.fromJson({'session': 'abc', 'screen_w': 2560, 'screen_h': 1440});
      expect((s.session, s.screenW, s.screenH), ('abc', 2560, 1440));
      final f = ScreenFrame.fromJson(_frame(4000000000));
      expect((f.changed, f.sum, f.width, f.height, f.screenW, f.screenH), (true, 4000000000, 1600, 900, 1920, 1080));
      expect(f.data, base64Decode(_png));
      final same = ScreenFrame.fromJson(_frame(9, changed: false));
      expect((same.changed, same.sum, same.data.isEmpty), (false, 9, true));
      expect(ScreenFrame.fromJson({'changed': true, 'data': '%%%'}).data.isEmpty, true);
      expect(ScreenFrame.fromJson({}).changed, false);
    });
  });

  group('página', () {
    testWidgets('abre a sessão, mostra a imagem e pede a seguinte só com o que já tem', (tester) async {
      final rig = _Rig();
      await rig.open(tester);
      expect(rig.hub.sent('screen.start'), [
        {'machine': 'maq-als-0001'}
      ]);
      expect(find.text('ALS EUPTFWW069'), findsOneWidget);
      expect(find.text('1920 × 1080 · um dedo desloca'), findsOneWidget);
      expect(_image, findsOneWidget);
      // 1000 × 700 menos a barra de cima (56): a imagem encaixada e centrada.
      expect(tester.getRect(_touch), const Rect.fromLTWH(0, 56, 1000, 644));
      expect(tester.getRect(_image), _rect(const Rect.fromLTWH(0, 56 + 40.75, 1000, 562.5)));

      final frames = rig.hub.sent('screen.frame');
      expect(frames.length, 2);
      expect(frames[0], {'machine': 'maq-als-0001', 'session': 's1', 'side': 1600, 'quality': 60, 'wait_ms': 1500, 'patch': true});
      expect(frames[1]['have'], 7);
      expect(rig.waiting.length, 1, reason: 'um pedido de cada vez');

      // O ecrã não mudou: volta a pedir com o mesmo resumo. Mudou: passa a ter o novo.
      rig.waiting.removeLast().complete(_frame(7, changed: false));
      await settle(tester);
      expect(rig.hub.sent('screen.frame').last['have'], 7);
      rig.waiting.removeLast().complete(_frame(8));
      await settle(tester);
      expect(rig.hub.sent('screen.frame').last['have'], 8);
      expect(rig.hub.sent('screen.frame').length, 4);

      // «Mais nitidez» vale a partir do pedido seguinte.
      await tester.tap(find.byTooltip('Mais'));
      await settle(tester);
      await tester.tap(find.text('Mais nitidez (mais lento)'));
      await settle(tester);
      rig.waiting.removeLast().complete(_frame(8, changed: false));
      await settle(tester);
      final sharp = rig.hub.sent('screen.frame').last;
      expect((sharp['side'], sharp['quality']), (2560, 80));

      // Sair da página acaba a sessão na máquina.
      await tester.pumpWidget(const SizedBox());
      await settle(tester);
      expect(rig.hub.sent('screen.stop'), [
        {'machine': 'maq-als-0001', 'session': 's1'}
      ]);
      rig.waiting.removeLast().complete(_frame(9));
      await settle(tester);
      expect(rig.hub.sent('screen.frame').length, 5, reason: 'depois de sair não pede mais imagens');
    });

    testWidgets('um bocado é desenhado por cima da imagem que já lá está; se não assenta, pede-se a inteira', (tester) async {
      final rig = _Rig();
      final red = (await tester.runAsync(() => _solid(64, 48, const Color(0xFFFF0000))))!;
      final blue = (await tester.runAsync(() => _solid(16, 16, const Color(0xFF0000FF))))!;
      final green = (await tester.runAsync(() => _solid(64, 48, const Color(0xFF00FF00))))!;
      Json full(int sum, Uint8List png) =>
          {'changed': true, 'sum': sum, 'width': 64, 'height': 48, 'screen_w': 1920, 'screen_h': 1080, 'waited_ms': 0, 'data': base64Encode(png)};
      Json piece(int sum, {int width = 64, int x = 16}) => {
            ...full(sum, blue),
            'width': width,
            'patch': true,
            'x': x,
            'y': 16,
            'w': 16,
            'h': 16,
          };
      rig.hub.on('screen.frame', (p, _) {
        if (p['have'] == null) return full(p['side'] == 1600 ? 1 : 99, rig.hub.sent('screen.frame').length > 2 ? green : red);
        final c = Completer<dynamic>();
        rig.waiting.add(c);
        return c.future;
      });
      await rig.open(tester);
      expect(tester.widget(_image), isA<Image>(), reason: 'sem bocados desenha-se a imagem como veio');

      // As imagens abrem-se fora do relógio dos testes.
      Future<void> draw() async {
        for (var i = 0; i < 6; i++) {
          await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 30)));
          await tester.pump(const Duration(milliseconds: 20));
        }
      }

      Future<List<int>> pixel(int x, int y) async {
        final image = tester.widget<RawImage>(_image).image!;
        final data = (await tester.runAsync(() => image.toByteData()))!;
        final i = (y * image.width + x) * 4;
        return [data.getUint8(i), data.getUint8(i + 1), data.getUint8(i + 2)];
      }

      rig.waiting.removeLast().complete(piece(2));
      await draw();
      expect(tester.widget(_image), isA<RawImage>());
      final composed = tester.widget<RawImage>(_image).image!;
      expect((composed.width, composed.height), (64, 48));
      expect(await pixel(0, 0), [255, 0, 0]);
      expect(await pixel(16, 16), [0, 0, 255]);
      expect(await pixel(31, 31), [0, 0, 255]);
      expect(await pixel(32, 32), [255, 0, 0]);
      expect(await pixel(15, 20), [255, 0, 0]);
      expect(rig.hub.sent('screen.frame').last['have'], 2, reason: 'passa a ter a imagem nova');
      // A imagem continua no mesmo sítio do ecrã.
      expect(tester.getRect(_image), _rect(const Rect.fromLTWH(0, 56 + 40.75, 1000, 562.5)));

      // Um segundo bocado assenta no resultado do primeiro.
      rig.waiting.removeLast().complete(piece(3, x: 40));
      await draw();
      expect(await pixel(16, 16), [0, 0, 255]);
      expect(await pixel(40, 16), [0, 0, 255]);
      expect(await pixel(36, 16), [255, 0, 0]);
      expect(rig.hub.sent('screen.frame').last['have'], 3);

      // Um bocado de uma imagem de outro tamanho, ou que sai dela: não se desenha, e pede-se a inteira.
      rig.waiting.removeLast().complete(piece(4, width: 80));
      await draw();
      // (o pedido sem «have» trouxe logo a inteira, verde, e o seguinte já a tem)
      expect(rig.hub.sent('screen.frame').where((f) => f['have'] == 4), isEmpty);
      expect(await pixel(16, 16), [0, 255, 0]);
      expect(await pixel(0, 0), [0, 255, 0]);
      expect(rig.hub.sent('screen.frame').last['have'], 1);
      rig.waiting.removeLast().complete(piece(5, x: 56));
      await draw();
      expect(rig.hub.sent('screen.frame').where((f) => f['have'] == 5), isEmpty, reason: 'o bocado saía da imagem');

      await tester.pumpWidget(const SizedBox());
      await settle(tester);
    });

    testWidgets('toque, dois toques e toque longo viram cliques no sítio certo', (tester) async {
      final rig = _Rig();
      await rig.open(tester);
      final r = tester.getRect(_image);

      await tester.tapAt(r.center);
      await tester.pump(const Duration(milliseconds: 350));
      await settle(tester);
      expect(rig.events, [
        {'type': 'click', 'x': 0.5, 'y': 0.5, 'button': 'left'}
      ]);
      expect(rig.hub.sent('screen.input').single, {
        'machine': 'maq-als-0001',
        'session': 's1',
        'events': [
          {'type': 'click', 'x': 0.5, 'y': 0.5, 'button': 'left'}
        ]
      });

      final at = r.topLeft + Offset(r.width * 0.25, r.height * 0.8);
      await tester.tapAt(at);
      await tester.pump(const Duration(milliseconds: 80));
      await tester.tapAt(at + const Offset(6, -4));
      await tester.pump(const Duration(milliseconds: 350));
      await settle(tester);
      expect(rig.events.length, 2, reason: 'dois toques são um duplo clique, não três cliques');
      expect(rig.events[1]['type'], 'double');
      final second = _remote(tester, at + const Offset(6, -4));
      _near(rig.events[1]['x'], second.dx);
      _near(rig.events[1]['y'], second.dy);

      final corner = r.bottomRight - const Offset(1, 1);
      await tester.longPressAt(corner);
      await settle(tester);
      expect(rig.events.length, 3);
      expect((rig.events[2]['type'], rig.events[2]['button']), ('click', 'right'));
      _near(rig.events[2]['x'], 1 - 1 / r.width);
      _near(rig.events[2]['y'], 1 - 1 / r.height);

      // Nas faixas pretas não há ecrã: nada segue.
      await tester.tapAt(Offset(r.center.dx, r.top - 20));
      await tester.pump(const Duration(milliseconds: 350));
      await tester.longPressAt(Offset(r.center.dx, r.bottom + 20));
      await settle(tester);
      expect(rig.events.length, 3);
    });

    testWidgets('um dedo desloca; com «Arrastar» ligado arrasta com o botão do rato', (tester) async {
      final rig = _Rig();
      await rig.open(tester);
      final r = tester.getRect(_image);

      // Dedo para cima: a página sobe = roda para baixo, no sítio onde o dedo pousou.
      await tester.dragFrom(r.center, const Offset(0, -140));
      await settle(tester);
      var ev = rig.events;
      expect(ev, isNotEmpty);
      expect(ev.every((e) => e['type'] == 'wheel' && e['x'] == 0.5 && e['y'] == 0.5), true, reason: '$ev');
      final total = ev.fold<int>(0, (a, e) => a + (e['delta'] as int));
      expect(ev.every((e) => (e['delta'] as int) % 120 == 0), true, reason: 'dentes inteiros: $ev');
      expect(total, lessThanOrEqualTo(-240));
      expect(total, greaterThanOrEqualTo(-360), reason: '140 pontos a 3 por ponto, menos o arranque do gesto');
      // Um arrasto curto não chega a um dente da roda: nada segue (uma roda de zero seria recusada).
      final short = ev.length;
      await tester.dragFrom(r.center, const Offset(0, -24));
      await settle(tester);
      expect(rig.events.length, short);
      expect(find.byType(AlertDialog), findsNothing);
      // Para baixo: roda para cima.
      final before = ev.length;
      await tester.dragFrom(r.center, const Offset(0, 100));
      await settle(tester);
      ev = rig.events.sublist(before);
      expect(ev.fold<int>(0, (a, e) => a + (e['delta'] as int)), greaterThanOrEqualTo(120));

      // «Arrastar»: carrega onde o dedo pousa, anda com ele e larga onde ele sai.
      await tester.tap(find.byTooltip('Arrastar: desligado (um dedo desloca)'));
      await settle(tester);
      expect(find.text('1920 × 1080 · um dedo arrasta o rato'), findsOneWidget);
      final from = r.topLeft + Offset(r.width * 0.2, r.height * 0.2);
      final start = rig.events.length;
      final g = await tester.startGesture(from);
      await tester.pump(const Duration(milliseconds: 20));
      await g.moveBy(const Offset(60, 0));
      await tester.pump(const Duration(milliseconds: 20));
      await g.moveBy(const Offset(140, 90));
      await tester.pump(const Duration(milliseconds: 20));
      // Fora da imagem o rato para na borda.
      await g.moveTo(Offset(r.left + r.width * 0.4, r.bottom + 30));
      await tester.pump(const Duration(milliseconds: 20));
      await g.up();
      await settle(tester);
      ev = rig.events.sublist(start);
      expect(ev.first['type'], 'down');
      expect(ev.last['type'], 'up');
      expect(ev.sublist(1, ev.length - 1).every((e) => e['type'] == 'move'), true, reason: '$ev');
      expect(ev.length, greaterThanOrEqualTo(3));
      expect(ev.where((e) => e['type'] == 'wheel'), isEmpty);
      _near(ev.last['x'], 0.4);
      expect(ev.last['y'], 1.0);
      expect((ev[ev.length - 2]['x'], ev[ev.length - 2]['y']), (ev.last['x'], ev.last['y']), reason: 'larga onde o rato ficou');
      // O arrasto parte de onde o dedo pousou, não de onde o gesto foi reconhecido (uns pontos depois).
      _near(ev.first['x'], 0.2);
      _near(ev.first['y'], 0.2);

      // Desligado outra vez, volta a deslocar.
      await tester.tap(find.byTooltip('Arrastar: ligado (um dedo arrasta o rato)'));
      await settle(tester);
      final n = rig.events.length;
      await tester.dragFrom(r.center, const Offset(0, -100));
      await settle(tester);
      expect(rig.events.sublist(n).every((e) => e['type'] == 'wheel'), true);
    });

    testWidgets('dois dedos aproximam a vista sem mexer na máquina, e o toque continua certo', (tester) async {
      final rig = _Rig();
      await rig.open(tester);
      final r = tester.getRect(_image);
      final a = await tester.startGesture(r.center - const Offset(40, 0), pointer: 1);
      final b = await tester.startGesture(r.center + const Offset(40, 0), pointer: 2);
      await tester.pump(const Duration(milliseconds: 20));
      for (var i = 0; i < 5; i++) {
        await a.moveBy(const Offset(-24, 0));
        await b.moveBy(const Offset(24, 0));
        await tester.pump(const Duration(milliseconds: 20));
      }
      // A imagem cresce com a distância entre os dedos, passo a passo (não a dobrar de cada vez).
      final w5 = tester.getRect(_image).width;
      await a.moveBy(const Offset(-32, 0));
      await b.moveBy(const Offset(32, 0));
      await tester.pump(const Duration(milliseconds: 20));
      final w6 = tester.getRect(_image).width;
      expect(w6 / w5, closeTo((80 + 6 * 48 + 16) / (80 + 5 * 48), 0.01));
      // Larga-se um dedo: o que fica no ecrã não desloca a página nem arrasta o rato da máquina.
      await a.up();
      await tester.pump(const Duration(milliseconds: 20));
      for (var i = 0; i < 4; i++) {
        await b.moveBy(const Offset(0, 60));
        await tester.pump(const Duration(milliseconds: 20));
      }
      await b.up();
      await settle(tester);
      expect(rig.hub.sent('screen.input'), isEmpty);
      final big = tester.getRect(_image);
      expect(big.width, greaterThan(r.width * 2));
      expect(big.width / big.height, closeTo(16 / 9, 0.001));
      expect(big.center.dx, closeTo(r.center.dx, 2), reason: 'o meio continua no meio');

      // O toque cai no ponto do ecrã que está debaixo do dedo na vista aproximada.
      final at = tester.getRect(_touch).topLeft + const Offset(300, 200);
      final want = _remote(tester, at);
      await tester.tapAt(at);
      await tester.pump(const Duration(milliseconds: 350));
      await settle(tester);
      expect(rig.events.length, 1);
      _near(rig.events[0]['x'], want.dx);
      _near(rig.events[0]['y'], want.dy);
      expect(want.dx, isNot(closeTo(0.3, 0.05)), reason: 'com zoom o ponto é outro');

      // «Ver o ecrã inteiro» repõe.
      await tester.tap(find.byTooltip('Mais'));
      await settle(tester);
      await tester.tap(find.text('Ver o ecrã inteiro'));
      await settle(tester);
      expect(tester.getRect(_image), _rect(r));

      // Com «Arrastar» ligado, dois dedos continuam a ser só da vista: o rato da máquina não carrega.
      await tester.tap(find.byTooltip('Arrastar: desligado (um dedo desloca)'));
      await settle(tester);
      final n = rig.events.length;
      final c = await tester.startGesture(r.center - const Offset(40, 0), pointer: 3);
      final d = await tester.startGesture(r.center + const Offset(40, 0), pointer: 4);
      await tester.pump(const Duration(milliseconds: 20));
      for (var i = 0; i < 3; i++) {
        await c.moveBy(const Offset(-24, 0));
        await d.moveBy(const Offset(24, 0));
        await tester.pump(const Duration(milliseconds: 20));
      }
      await c.up();
      await d.moveBy(const Offset(0, 50));
      await tester.pump(const Duration(milliseconds: 20));
      await d.up();
      await settle(tester);
      expect(rig.events.length, n);
      // E a seguir um dedo volta a arrastar.
      final g = await tester.startGesture(tester.getRect(_image).center);
      await tester.pump(const Duration(milliseconds: 20));
      await g.moveBy(const Offset(60, 0));
      await tester.pump(const Duration(milliseconds: 20));
      await g.up();
      await settle(tester);
      expect(rig.events.sublist(n).first['type'], 'down');
      expect(rig.events.last['type'], 'up');
    });

    testWidgets('um rato ligado ao tablet mexe, carrega, larga e roda diretamente', (tester) async {
      final rig = _Rig();
      await rig.open(tester);
      final r = tester.getRect(_image);
      Offset at(double x, double y) => r.topLeft + Offset(r.width * x, r.height * y);
      String shape(Json e) =>
          '${e['type']} ${(e['x'] as double).toStringAsFixed(2)} ${(e['y'] as double).toStringAsFixed(2)}${e['button'] == null ? '' : ' ${e['button']}'}';

      final mouse = await tester.createGesture(kind: PointerDeviceKind.mouse);
      addTearDown(mouse.removePointer);
      await mouse.addPointer(location: at(0.1, 0.1));
      await mouse.moveTo(at(0.3, 0.4));
      await settle(tester);
      expect(rig.events.map(shape).last, 'move 0.30 0.40');
      expect(rig.events.every((e) => e['type'] == 'move'), true);

      // Carregar e largar no mesmo sítio é um clique; a máquina vê as duas metades.
      var n = rig.events.length;
      await mouse.down(at(0.3, 0.4));
      await settle(tester);
      await mouse.up();
      await settle(tester);
      expect(rig.events.sublist(n).map(shape).toList(), ['down 0.30 0.40 left', 'up 0.30 0.40 left']);
      expect(find.byType(AlertDialog), findsNothing);

      // Arrastar: carrega, anda (fora da imagem para na borda) e larga.
      n = rig.events.length;
      await mouse.down(at(0.2, 0.2));
      await settle(tester);
      await mouse.moveTo(at(0.6, 0.5));
      await settle(tester);
      await mouse.moveTo(Offset(at(0.7, 0).dx, r.bottom + 40));
      await settle(tester);
      await mouse.up();
      await settle(tester);
      expect(rig.events.sublist(n).map(shape).toList(),
          ['down 0.20 0.20 left', 'move 0.60 0.50', 'move 0.70 1.00', 'up 0.70 1.00 left']);

      // O botão direito e o do meio.
      n = rig.events.length;
      await mouse.moveTo(at(0.5, 0.5));
      final right = await tester.createGesture(kind: PointerDeviceKind.mouse, buttons: kSecondaryMouseButton, pointer: 91);
      await right.down(at(0.5, 0.5));
      await right.up();
      final middle = await tester.createGesture(kind: PointerDeviceKind.mouse, buttons: kMiddleMouseButton, pointer: 92);
      await middle.down(at(0.5, 0.5));
      await middle.up();
      await settle(tester);
      expect(rig.events.sublist(n).where((e) => e['type'] != 'move').map(shape).toList(),
          ['down 0.50 0.50 right', 'up 0.50 0.50 right', 'down 0.50 0.50 middle', 'up 0.50 0.50 middle']);

      // A roda: para baixo no rato = para baixo na máquina (negativo).
      n = rig.events.length;
      final wheel = TestPointer(93, PointerDeviceKind.mouse)..hover(at(0.5, 0.5));
      await tester.sendEventToBinding(wheel.scroll(const Offset(0, 100)));
      await settle(tester);
      await tester.sendEventToBinding(wheel.scroll(const Offset(0, -50)));
      await settle(tester);
      final wheels = rig.events.sublist(n).where((e) => e['type'] == 'wheel').toList();
      expect(wheels.map((e) => e['delta']).toList(), [-120, 60]);
      expect(wheels.map(shape).toSet(), {'wheel 0.50 0.50'});
      // Um nada de roda não chega a ser um evento (uma roda de zero seria recusada).
      final quiet = rig.events.length;
      await tester.sendEventToBinding(wheel.scroll(const Offset(0, 0.3)));
      await settle(tester);
      expect(rig.events.length, quiet);

      // Fora da imagem, sem botão carregado, o rato não mexe o da máquina.
      n = rig.events.length;
      await mouse.moveTo(Offset(r.center.dx, r.top - 20));
      await mouse.down(Offset(r.center.dx, r.top - 20));
      await mouse.up();
      await settle(tester);
      expect(rig.events.length, n);
      // O rato não faz os gestos dos dedos: nem roda por arrastar, nem cliques a dobrar.
      expect(rig.events.where((e) => e['type'] == 'click' || e['type'] == 'double'), isEmpty);
    });

    testWidgets('um teclado ligado ao tablet escreve e faz atalhos diretamente', (tester) async {
      final rig = _Rig();
      await rig.open(tester);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA, character: 'a');
      await tester.sendKeyEvent(LogicalKeyboardKey.enter);
      await tester.sendKeyEvent(LogicalKeyboardKey.f5);
      await tester.sendKeyEvent(LogicalKeyboardKey.arrowDown);
      await settle(tester);
      expect(rig.events, [
        {'type': 'text', 'text': 'a'},
        {'type': 'key', 'key': 'Enter'},
        {'type': 'key', 'key': 'F5'},
        {'type': 'key', 'key': 'ArrowDown'},
      ]);

      // Ctrl+C: a tecla segurada não manda nada sozinha; com a letra é o atalho.
      var n = rig.events.length;
      await tester.sendKeyDownEvent(LogicalKeyboardKey.controlLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyC, character: 'c');
      await tester.sendKeyUpEvent(LogicalKeyboardKey.controlLeft);
      await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyB, character: 'B');
      await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
      await settle(tester);
      expect(rig.events.sublist(n), [
        {
          'type': 'key',
          'key': 'c',
          'mods': ['ctrl']
        },
        {
          'type': 'key',
          'key': 'Tab',
          'mods': ['shift']
        },
        {'type': 'text', 'text': 'B'},
      ]);
      // Alt+Tab e Win+D.
      n = rig.events.length;
      await tester.sendKeyDownEvent(LogicalKeyboardKey.altLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.sendKeyUpEvent(LogicalKeyboardKey.altLeft);
      await tester.sendKeyDownEvent(LogicalKeyboardKey.metaLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyD, character: 'd');
      await tester.sendKeyUpEvent(LogicalKeyboardKey.metaLeft);
      await settle(tester);
      expect(rig.events.sublist(n), [
        {
          'type': 'key',
          'key': 'Tab',
          'mods': ['alt']
        },
        {
          'type': 'key',
          'key': 'd',
          'mods': ['win']
        },
      ]);

      // Uma tecla segurada no ecrã junta-se à do teclado físico, e larga-se depois.
      n = rig.events.length;
      await tester.tap(find.byTooltip('Teclado'));
      await settle(tester);
      await tester.tap(find.text('Alt'));
      await settle(tester);
      await tester.sendKeyEvent(LogicalKeyboardKey.f4);
      await tester.sendKeyEvent(LogicalKeyboardKey.f4);
      await settle(tester);
      expect(rig.events.sublist(n), [
        {
          'type': 'key',
          'key': 'F4',
          'mods': ['alt']
        },
        {'type': 'key', 'key': 'F4'},
      ]);

      // Com a caixa de texto em foco é ela que escreve: a tecla não segue duas vezes.
      n = rig.events.length;
      await tester.tap(find.byKey(const ValueKey('screen-text')));
      await settle(tester);
      await tester.sendKeyEvent(LogicalKeyboardKey.f5);
      await settle(tester);
      expect(rig.events.length, n);
      // Fechado o teclado do ecrã, o físico volta a ir direto.
      await tester.tap(find.byTooltip('Esconder o teclado'));
      await settle(tester);
      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await settle(tester);
      expect(rig.events.sublist(n), [
        {'type': 'key', 'key': 'Escape'}
      ]);
    });

    testWidgets('ao vivo: cada letra segue logo, apagar apaga, e o enviar do teclado é o Enter', (tester) async {
      final rig = _Rig();
      await rig.open(tester);
      await tester.tap(find.byTooltip('Teclado'));
      await settle(tester);
      final field = find.byKey(const ValueKey('screen-text'));
      expect(find.text('Escrever: segue logo para a máquina'), findsOneWidget);
      expect(find.text('Enviar'), findsNothing, reason: 'ao vivo não há linha para mandar');

      await tester.enterText(field, 'o');
      await tester.enterText(field, 'ol');
      await tester.enterText(field, 'olá');
      await settle(tester);
      expect(rig.events.map((e) => e['text']).join(), 'olá');
      // Apagar duas letras e escrever outra.
      var n = rig.events.length;
      await tester.enterText(field, 'o');
      await tester.enterText(field, 'oi');
      await settle(tester);
      expect(rig.events.sublist(n), [
        {'type': 'key', 'key': 'Backspace'},
        {'type': 'key', 'key': 'Backspace'},
        {'type': 'text', 'text': 'i'},
      ]);
      // O «enviar» do teclado do tablet é o Enter, e a caixa recomeça.
      n = rig.events.length;
      await tester.testTextInput.receiveAction(TextInputAction.send);
      await settle(tester);
      expect(rig.events.sublist(n), [
        {'type': 'key', 'key': 'Enter'}
      ]);
      expect(tester.widget<TextField>(field).controller!.text, '');
      n = rig.events.length;
      await tester.enterText(field, 'x');
      await settle(tester);
      expect(rig.events.sublist(n), [
        {'type': 'text', 'text': 'x'}
      ], reason: 'não apaga o que já seguiu antes do Enter');

      // Com Ctrl segurada, a letra é o atalho e não fica na caixa.
      await tester.tap(find.text('Ctrl'));
      await settle(tester);
      await tester.enterText(field, 'xv');
      await settle(tester);
      expect(rig.events.last, {
        'type': 'key',
        'key': 'v',
        'mods': ['ctrl']
      });
      expect(tester.widget<TextField>(field).controller!.text, 'x');
      n = rig.events.length;
      await tester.enterText(field, 'xy');
      await settle(tester);
      expect(rig.events.sublist(n), [
        {'type': 'text', 'text': 'y'}
      ], reason: 'a letra do atalho não ficou na conta do que já seguiu');
      // Uma letra que não faz atalho (é) segue como texto, e a tecla segurada larga-se.
      n = rig.events.length;
      await tester.tap(find.text('Ctrl'));
      await settle(tester);
      await tester.enterText(field, 'xyé');
      await settle(tester);
      expect(rig.events.sublist(n), [
        {'type': 'text', 'text': 'é'}
      ]);
      expect(tester.widget<TextField>(field).controller!.text, 'xyé');
      expect(find.text('Uma letra para o atalho (ex.: v)'), findsNothing);

      // Desligar «Ao vivo» limpa a caixa (o que lá estava já seguiu) e traz a linha com «Enviar».
      n = rig.events.length;
      await tester.tap(find.text('Ao vivo'));
      await settle(tester);
      expect(tester.widget<TextField>(field).controller!.text, '');
      expect(find.text('Enviar'), findsOneWidget);
      await tester.enterText(field, 'linha');
      await settle(tester);
      expect(rig.events.length, n, reason: 'sem «Ao vivo» nada segue até mandar');
      await tester.tap(find.text('Ao vivo'));
      await settle(tester);
      expect(rig.events.length, n);
      expect(tester.widget<TextField>(field).controller!.text, '');
      // Ligado outra vez, recomeça do zero: não apaga o que seguiu antes.
      await tester.enterText(field, 'z');
      await settle(tester);
      expect(rig.events.sublist(n), [
        {'type': 'text', 'text': 'z'}
      ]);
    });

    testWidgets('o teclado: texto, Enter, teclas e atalhos', (tester) async {
      final rig = _Rig();
      await rig.open(tester);
      expect(find.byKey(const ValueKey('screen-text')), findsNothing);
      await tester.tap(find.byTooltip('Teclado'));
      await settle(tester);
      final field = find.byKey(const ValueKey('screen-text'));
      // O que se escreve pode ser uma password: sem correção nem sugestões.
      final tf = tester.widget<TextField>(field);
      expect((tf.autocorrect, tf.enableSuggestions, tf.obscureText), (false, false, false));
      // A imagem encolhe para dar lugar ao teclado, sem se deformar.
      final r = tester.getRect(_image);
      expect(r.width / r.height, closeTo(16 / 9, 0.001));
      expect(r.bottom, lessThanOrEqualTo(tester.getRect(field).top));

      // Este teste é o da linha com «Enviar»: sem «Ao vivo».
      await tester.tap(find.text('Ao vivo'));
      await settle(tester);

      await tester.enterText(field, 'rafael@exemplo.pt');
      await tester.tap(find.text('Enviar'));
      await settle(tester);
      expect(rig.events, [
        {'type': 'text', 'text': 'rafael@exemplo.pt'}
      ]);
      expect(tester.widget<TextField>(field).controller!.text, '', reason: 'o que seguiu não fica na caixa');

      await tester.enterText(field, 'segredo');
      await tester.tap(find.text('Enviar + Enter'));
      await settle(tester);
      expect(rig.events.sublist(1), [
        {'type': 'text', 'text': 'segredo'},
        {'type': 'key', 'key': 'Enter'}
      ]);
      // Sem texto, «Enviar» não manda nada e «Enviar + Enter» é só o Enter.
      await tester.tap(find.text('Enviar'));
      await tester.tap(find.text('Enviar + Enter'));
      await settle(tester);
      expect(rig.events.sublist(3), [
        {'type': 'key', 'key': 'Enter'}
      ]);
      // O «enviar» do teclado do tablet manda o texto, sem Enter.
      await tester.enterText(field, 'abc');
      await tester.testTextInput.receiveAction(TextInputAction.send);
      await settle(tester);
      expect(rig.events.sublist(4), [
        {'type': 'text', 'text': 'abc'}
      ]);

      // As teclas que o tablet não tem.
      await tester.tap(find.text('Esc'));
      await tester.tap(find.text('Tab'));
      await tester.tap(find.text('⌫'));
      await tester.tap(find.text('←'));
      await settle(tester);
      expect(rig.events.sublist(5).map((e) => e['key']).toList(), ['Escape', 'Tab', 'Backspace', 'ArrowLeft']);
      expect(rig.events.sublist(5).every((e) => e['type'] == 'key' && !e.containsKey('mods')), true);

      // Ctrl fica segurada até à tecla seguinte: Ctrl e «v» cola; depois já não está.
      await tester.tap(find.text('Ctrl'));
      await settle(tester);
      expect(find.text('Uma letra para o atalho (ex.: v)'), findsOneWidget);
      // «Enviar» sem nada escrito não gasta a tecla segurada.
      await tester.tap(find.text('Enviar'));
      await settle(tester);
      expect(find.text('Uma letra para o atalho (ex.: v)'), findsOneWidget);
      await tester.enterText(field, 'v');
      await tester.tap(find.text('Enviar'));
      await settle(tester);
      expect(rig.events.last, {
        'type': 'key',
        'key': 'v',
        'mods': ['ctrl']
      });
      await tester.enterText(field, 'v');
      await tester.tap(find.text('Enviar'));
      await settle(tester);
      expect(rig.events.last, {'type': 'text', 'text': 'v'});
      // Duas seguradas e uma tecla da linha; tocar outra vez larga.
      await tester.tap(find.text('Shift'));
      await tester.tap(find.text('Alt'));
      await tester.tap(find.text('Ctrl'));
      await tester.tap(find.text('Alt'));
      await settle(tester);
      await tester.tap(find.text('Del'));
      await settle(tester);
      expect(rig.events.last, {
        'type': 'key',
        'key': 'Delete',
        'mods': ['ctrl', 'shift']
      });
      await tester.tap(find.text('Enter'));
      await settle(tester);
      expect(rig.events.last, {'type': 'key', 'key': 'Enter'});

      // Esconder o que se escreve.
      await tester.tap(find.byTooltip('Esconder o que escrevo (passwords)'));
      await settle(tester);
      expect(tester.widget<TextField>(field).obscureText, true);
      await tester.tap(find.byTooltip('Mostrar o que escrevo'));
      await settle(tester);
      expect(tester.widget<TextField>(field).obscureText, false);

      await tester.tap(find.byTooltip('Esconder o teclado'));
      await settle(tester);
      expect(field, findsNothing);
    });

    testWidgets('a máquina recusa, ou acaba a sessão: diz porquê e deixa tentar outra vez', (tester) async {
      final rig = _Rig()
        ..startError = AgentException(
            'essa máquina não deixa ver o ecrã a partir de outros dispositivos (liga-se nas Definições do COMPILOT dela, em «Esta máquina»)');
      await rig.open(tester);
      expect(find.textContaining('não deixa ver o ecrã'), findsOneWidget);
      expect(find.text('parado'), findsOneWidget);
      expect(_touch, findsNothing);
      expect(rig.hub.sent('screen.frame'), isEmpty);

      rig.startError = null;
      await tester.tap(find.text('Tentar outra vez'));
      await settle(tester);
      expect(find.textContaining('não deixa ver o ecrã'), findsNothing);
      expect(_image, findsOneWidget);
      expect(rig.starts, 1);

      // «Parar» no aviso da máquina: o pedido de imagem à espera falha.
      rig.waiting.removeLast().completeError(AgentException('a partilha do ecrã foi parada nessa máquina'));
      await settle(tester);
      expect(find.text('a partilha do ecrã foi parada nessa máquina'), findsOneWidget);
      expect(_touch, findsNothing, reason: 'sem sessão não há toques');
      expect(_image, findsOneWidget, reason: 'a última imagem fica, apagada');
      final frames = rig.hub.sent('screen.frame').length;
      await tester.pump(const Duration(seconds: 5));
      expect(rig.hub.sent('screen.frame').length, frames, reason: 'não insiste sozinha');
      expect(rig.hub.sent('screen.stop'), isEmpty, reason: 'a sessão já acabou do lado de lá');

      // Outra vez: sessão nova.
      await tester.tap(find.text('Tentar outra vez'));
      await settle(tester);
      expect(rig.starts, 2);
      expect(rig.hub.sent('screen.frame').last['session'], 's2');
      expect(_touch, findsOneWidget);

      // O rato falha (uma janela de administrador à frente): avisa e continua a ver.
      rig.hub.on('screen.input', (p, _) => throw AgentException('o Windows não aceitou o rato ou o teclado'));
      await tester.tapAt(tester.getRect(_image).center);
      await tester.pump(const Duration(milliseconds: 350));
      await settle(tester);
      expect(find.text('o Windows não aceitou o rato ou o teclado'), findsOneWidget);
      expect(_touch, findsOneWidget);
    });

    testWidgets('com a app em segundo plano a sessão para, e recomeça ao voltar', (tester) async {
      final rig = _Rig();
      await rig.open(tester);
      // Só perder o foco (a cortina das notificações, um diálogo do sistema) não para nem recomeça nada.
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
      await settle(tester);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
      await settle(tester);
      expect(rig.hub.sent('screen.stop'), isEmpty);
      expect(rig.starts, 1);

      // Deixou de se ver (outra app à frente): para logo, sem esperar que o sistema a suspenda.
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
      await settle(tester);
      expect(rig.hub.sent('screen.stop'), [
        {'machine': 'maq-als-0001', 'session': 's1'}
      ]);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
      await settle(tester);
      expect(rig.hub.sent('screen.stop').length, 1);
      // (Em segundo plano a app não desenha: o que se vê só se confirma ao voltar.)
      // O pedido de imagem que ficou da sessão parada já não conta nem puxa outro.
      final asked = rig.hub.sent('screen.frame').length;
      rig.waiting.first.complete(_frame(99));
      await settle(tester);
      expect(rig.hub.sent('screen.frame').length, asked);

      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
      await settle(tester);
      expect(rig.starts, 2);
      expect(find.text('A partilha do ecrã está parada.'), findsNothing);
      expect(_touch, findsOneWidget);
      expect(rig.hub.sent('screen.frame').length, asked + 1);
      expect(rig.hub.sent('screen.frame').last, containsPair('session', 's2'));
      expect(rig.hub.sent('screen.frame').where((f) => f['have'] == 99), isEmpty);

      // Um erro não se apaga por a app voltar: é a pessoa que tenta outra vez.
      rig.waiting.last.completeError(AgentException('a sessão do ecrã acabou por falta de uso'));
      await settle(tester);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
      await settle(tester);
      expect(rig.starts, 2);
      expect(find.text('a sessão do ecrã acabou por falta de uso'), findsOneWidget);
    });

    testWidgets('rato e teclado seguem um pedido de cada vez, e o que ficou para trás não segue depois de um erro',
        (tester) async {
      final rig = _Rig();
      final gates = <Completer<dynamic>>[];
      rig.hub.on('screen.input', (p, _) {
        final c = Completer<dynamic>();
        gates.add(c);
        return c.future;
      });
      await rig.open(tester);
      await tester.tap(find.byTooltip('Teclado'));
      await settle(tester);
      List<List<String>> sent() => [
            for (final r in rig.hub.sent('screen.input')) [for (final e in r['events'] as List) '${asJson(e)['key']}']
          ];

      // Com a rede lenta: o segundo e o terceiro esperam pelo primeiro e seguem juntos, por ordem.
      await tester.tap(find.text('Esc'));
      await settle(tester);
      await tester.tap(find.text('Tab'));
      await tester.tap(find.text('Del'));
      await settle(tester);
      expect(sent(), [
        ['Escape']
      ]);
      gates[0].complete({'sent': 1});
      await settle(tester);
      expect(sent(), [
        ['Escape'],
        ['Tab', 'Delete']
      ]);

      // O pedido falha com outros à espera: esses não seguem mais tarde, fora de tempo.
      await tester.tap(find.text('Home'));
      await tester.tap(find.text('End'));
      await settle(tester);
      gates[1].completeError(AgentException('o Windows não aceitou o rato ou o teclado'));
      await settle(tester);
      expect(find.text('o Windows não aceitou o rato ou o teclado'), findsOneWidget);
      await tester.tap(find.text('↑'));
      await settle(tester);
      expect(sent().last, ['ArrowUp']);
      expect(sent().length, 3);

      // A sessão acaba com teclas à espera: na sessão seguinte não aparecem.
      await tester.tap(find.text('PgUp'));
      await tester.tap(find.text('PgDn'));
      await settle(tester);
      rig.waiting.removeLast().completeError(AgentException('a partilha do ecrã foi parada nessa máquina'));
      await settle(tester);
      gates[2].complete({'sent': 1});
      await settle(tester);
      expect(sent().length, 3);
      await tester.tap(find.text('Tentar outra vez'));
      await settle(tester);
      expect(rig.starts, 2);
      await tester.tap(find.text('Enter'));
      await settle(tester);
      expect(sent().last, ['Enter']);
      expect(rig.hub.sent('screen.input').last['session'], 's2');
      expect(sent().length, 4);
    });

    testWidgets('fechar a página antes de a sessão abrir não a deixa aberta', (tester) async {
      final rig = _Rig();
      final gate = Completer<dynamic>();
      rig.hub.on('screen.start', (p, _) => gate.future);
      setSurface(tester, const Size(1000, 700));
      final app = (await tester.runAsync(() => openWithMachines(rig.hub)))!;
      await tester.pumpWidget(host(app, ScreenPage(app: app, machine: app.machine('maq-als-0001')!)));
      await settle(tester);
      expect(find.text('a ligar…'), findsOneWidget);
      await tester.pumpWidget(const SizedBox());
      gate.complete({'session': 'tardia', 'screen_w': 1920, 'screen_h': 1080});
      await settle(tester);
      expect(rig.hub.sent('screen.stop'), [
        {'machine': 'maq-als-0001', 'session': 'tardia'}
      ]);
      expect(rig.hub.sent('screen.frame'), isEmpty);
    });
  });

  group('entrada', () {
    test('só se vê o ecrã de uma máquina ligada, desta instância, que deixe, num hub que saiba', () async {
      Future<bool> can(Json m, {bool feature = true}) async {
        final rig = _Rig(feature: feature, machines: [m, phoneSelf()]);
        final app = await openWithMachines(rig.hub);
        final ok = canSeeScreen(app, app.machines!.firstWhere((x) => x.id == m['id']));
        await app.close();
        return ok;
      }

      expect(await can(_pc()), true);
      expect(await can(_pc(), feature: false), false, reason: 'hub antigo');
      expect(await can(_pc(screen: false)), false, reason: 'a máquina não deixa');
      expect(await can(_pc(online: false)), false, reason: 'offline');
      expect(await can({...ws(), 'screen': true}), false, reason: 'outra instância');
      expect(await can({..._pc(), 'self': true}), false, reason: 'este dispositivo');
      expect(await can({..._pc(), 'kind': 'mobile'}), false, reason: 'um telemóvel');
      expect(instA, 'instancia-a-0001');
    });

    testWidgets('a folha das máquinas e o cabeçalho da conversa têm «Ver o ecrã»', (tester) async {
      setSurface(tester, const Size(1000, 700));
      final rig = _Rig(machines: [
        _pc(),
        {..._pc(screen: false), 'id': 'maq-sem-00001', 'name': 'Sem ecrã'},
        phoneSelf()
      ]);
      final app = (await tester.runAsync(() => openWithMachines(rig.hub)))!;
      await tester.runAsync(() => app.selectMachine(app.machine('maq-als-0001')));
      final chat = app.chats.forSession(app.session('s-als')!);
      await tester.pumpWidget(host(
          app,
          Scaffold(
              body: Column(children: [
            const MachineBar(),
            Expanded(child: ChatView(chat: chat, onOpen: (_) {}, onClose: () {})),
          ]))));
      await settle(tester);

      // No cabeçalho da conversa da ALS.
      final inChat = find.byTooltip('Ver o ecrã de «ALS EUPTFWW069»');
      expect(inChat, findsOneWidget);

      // Na folha: só a máquina que deixa tem o botão.
      await tester.tap(find.text('Máquinas'));
      await settle(tester);
      expect(find.byTooltip('Ver o ecrã de «ALS EUPTFWW069»'), findsNWidgets(2));
      expect(find.byTooltip('Ver o ecrã de «Sem ecrã»'), findsNothing);
      await tester.tap(find.byTooltip('Ver o ecrã de «ALS EUPTFWW069»').last);
      await settle(tester);
      expect(find.byType(ScreenPage), findsOneWidget);
      expect(find.text('Hub'), findsNothing, reason: 'a folha fechou-se');
      expect(rig.hub.sent('screen.start'), [
        {'machine': 'maq-als-0001'}
      ]);

      // Voltar atrás acaba a sessão e mostra a conversa outra vez.
      await tester.pageBack();
      await settle(tester);
      expect(find.byType(ScreenPage), findsNothing);
      expect(rig.hub.sent('screen.stop').length, 1);

      // E pelo cabeçalho da conversa.
      await tester.tap(inChat);
      await settle(tester);
      expect(find.byType(ScreenPage), findsOneWidget);
      expect(rig.starts, 2);
    });

    testWidgets('o cabeçalho de uma conversa numa máquina que não deixa ver o ecrã não tem o botão', (tester) async {
      setSurface(tester, const Size(1000, 700));
      final rig = _Rig(machines: [_pc(screen: false), phoneSelf()]);
      final app = (await tester.runAsync(() => openWithMachines(rig.hub)))!;
      await tester.runAsync(() => app.selectMachine(app.machine('maq-als-0001')));
      final chat = app.chats.forSession(app.session('s-als')!);
      await tester.pumpWidget(host(app, Scaffold(body: ChatView(chat: chat, onOpen: (_) {}, onClose: () {}))));
      await settle(tester);
      expect(find.byType(MachineLine), findsOneWidget);
      expect(find.textContaining('ALS EUPTFWW069', findRichText: true), findsWidgets);
      expect(find.byTooltip('Ver o ecrã de «ALS EUPTFWW069»'), findsNothing);
    });
  });
}
