import 'package:compilot_mobile/ui/screen/screen_pace.dart';
import 'package:flutter_test/flutter_test.dart';

Duration ms(int n) => Duration(milliseconds: n);

void main() {
  test('rede boa: fica sempre no topo', () {
    final p = ScreenPace();
    expect(p.ask, (side: 1600, quality: 60));
    for (var i = 0; i < 20; i++) {
      p.changed(net: ms(90), full: true);
    }
    expect((p.ask.side, p.level, p.reduced), (1600, 0, false));
    expect(p.still(), false, reason: 'a imagem já é a nítida');
  });

  test('uma máquina que não diz quanto esperou não ajusta nada', () {
    final p = ScreenPace();
    for (var i = 0; i < 20; i++) {
      p.changed(net: null, full: true);
    }
    expect((p.ask.side, p.reduced), (1600, false));
  });

  test('os bocados não contam: só as imagens inteiras medem a rede', () {
    final p = ScreenPace();
    for (var i = 0; i < 20; i++) {
      p.changed(net: ms(900), full: false);
    }
    expect((p.ask.side, p.reduced), (1600, false));
  });

  test('rede lenta: desce um nível de cada vez, depois de algumas imagens', () {
    final p = ScreenPace();
    p.changed(net: ms(600), full: true);
    p.changed(net: ms(600), full: true);
    expect(p.ask.side, 1600, reason: 'duas imagens lentas ainda não chegam');
    p.changed(net: ms(600), full: true);
    expect((p.ask, p.reduced), ((side: 1280, quality: 50), true));
    for (var i = 0; i < ScreenPace.samples; i++) {
      p.changed(net: ms(500), full: true);
    }
    expect(p.ask, (side: 960, quality: 45));
    // Já está no mais leve: não há para onde descer.
    for (var i = 0; i < 10; i++) {
      p.changed(net: ms(900), full: true);
    }
    expect(p.ask.side, 960);
  });

  test('um soluço da rede não baixa a imagem', () {
    final p = ScreenPace();
    p.changed(net: ms(100), full: true);
    p.changed(net: ms(900), full: true);
    p.changed(net: ms(100), full: true);
    p.changed(net: ms(100), full: true);
    expect(p.ask.side, 1600);
  });

  test('o ecrã pára: pede-se uma nítida, e fica-se no topo enquanto só vêm bocados', () {
    final p = ScreenPace();
    for (var i = 0; i < 3; i++) {
      p.changed(net: ms(600), full: true);
    }
    expect(p.ask.side, 1280);
    expect(p.still(), true, reason: 'a imagem que se vê é reduzida');
    expect((p.ask.side, p.reduced), (1600, false));
    expect(p.still(), false, reason: 'só se pede a nítida uma vez');
    for (var i = 0; i < 10; i++) {
      p.changed(net: ms(40), full: false);
    }
    expect(p.ask.side, 1600);
    // O ecrã volta a mudar todo e a rede continua lenta: uma imagem chega para voltar ao nível leve.
    p.changed(net: ms(600), full: true);
    expect((p.ask.side, p.reduced), (1280, true));
  });

  test('a rede melhora: volta a subir, até ao topo', () {
    final p = ScreenPace();
    for (var i = 0; i < 6; i++) {
      p.changed(net: ms(600), full: true);
    }
    expect(p.ask.side, 960);
    for (var i = 0; i < ScreenPace.samples; i++) {
      p.changed(net: ms(100), full: true);
    }
    expect(p.ask.side, 1280);
    for (var i = 0; i < ScreenPace.samples; i++) {
      p.changed(net: ms(100), full: true);
    }
    expect((p.ask.side, p.level, p.reduced), (1600, 0, false));
  });

  test('entre lento e rápido não se mexe', () {
    final p = ScreenPace();
    for (var i = 0; i < 3; i++) {
      p.changed(net: ms(600), full: true);
    }
    expect(p.ask.side, 1280);
    for (var i = 0; i < 20; i++) {
      p.changed(net: ms(250), full: true);
    }
    expect(p.ask.side, 1280);
  });
}
