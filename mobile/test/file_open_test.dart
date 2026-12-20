// Abrir noutra app um ficheiro da lista de uma conversa (um PDF, um Excel, o
// que o visualizador não mostra): a app descarrega-o inteiro do hub, aos
// blocos, para uma pasta sua, e entrega-o ao sistema.
import 'dart:convert';
import 'dart:io';

import 'package:compilot_mobile/api/file_fetch.dart';
import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/core/device.dart';
import 'package:compilot_mobile/ui/chat/file_view.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';
import 'shots_helpers.dart';

const _path = r'C:\git\OracleERP\docs\Relatório final.pdf';
const _file = ConversationFile(path: _path, machine: 'compilot', host: 'EUPTFWW069', action: 'created', count: 1);

Json _raw(List<int> bytes, {int offset = 0, bool eof = true, String kind = 'raw'}) => {
      'kind': kind,
      if (bytes.isNotEmpty) 'data': base64Encode(bytes),
      'offset': offset,
      'eof': eof,
      'max': 100 << 20,
      'from': 'ALS EUPTFWW069',
    };

FakeHub _hub({bool raw = true}) => demoHub()
  ..on('hub.info', (p, _) => {
        'version': 't',
        'features': ['attach.watch', 'machines', 'files.read', if (raw) 'files.raw']
      });

/// Um «PDF» em três blocos: o hub serve o que lhe pedem a partir do offset.
final _pdf = [
  ...'%PDF-1.7\n'.codeUnits,
  0,
  255,
  1,
  2,
  ...List<int>.generate(300, (i) => i % 251),
];

void _serve(FakeHub hub, List<int> bytes, {int block = 128}) {
  hub.on('session.file', (p, _) {
    if (p['raw'] != true) return _raw([], kind: 'binary');
    final off = p['offset'] as int;
    final end = off + block > bytes.length ? bytes.length : off + block;
    return _raw(bytes.sublist(off, end), offset: off, eof: end == bytes.length);
  });
}

FakeDevice _device() {
  final dir = Directory.systemTemp.createTempSync('compilot-abrir-');
  addTearDown(() => dir.deleteSync(recursive: true));
  return FakeDevice(dir);
}

/// Deixa correr o que depende do disco (que não anda com o relógio falso dos
/// testes de widgets) até [done] ou até desistir.
Future<void> _io(WidgetTester tester, bool Function() done) async {
  for (var i = 0; i < 100 && !done(); i++) {
    await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 20)));
    await tester.pump(const Duration(milliseconds: 50));
  }
  await tester.pump(const Duration(milliseconds: 300));
}

Future<void> _settle(WidgetTester tester) async {
  for (var round = 0; round < 3; round++) {
    await tester.runAsync(() => pump(10));
    for (var i = 0; i < 4; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }
  }
}

Future<void> _openPage(WidgetTester tester, FakeHub hub, FakeDevice dev) async {
  setSurface(tester, phone);
  final app = (await tester.runAsync(() => openApp(hub, device: dev)))!;
  await tester.pumpWidget(host(app, const FileViewPage(session: 's1', file: _file, where: 'em ALS EUPTFWW069')));
  await _settle(tester);
}

void main() {
  setUpAll(loadFonts);

  test('safeFileName: só o nome, sem o que um sistema de ficheiros não aceita', () {
    expect(safeFileName(r'C:\a\b\Relatório final.pdf'), 'Relatório final.pdf');
    expect(safeFileName('/home/x/dados.xlsx'), 'dados.xlsx');
    expect(safeFileName('a<b>c:d"e|f?g*.txt'), 'a_b_c_d_e_f_g_.txt');
    expect(safeFileName('..'), 'ficheiro');
    expect(safeFileName('.env'), 'env');
    expect(safeFileName(''), 'ficheiro');
    expect(safeFileName('dir/'), 'ficheiro');
    expect(safeFileName('a\u0001b'), 'a_b');
    final long = '${'x' * 200}.pdf';
    expect(safeFileName(long).length, 120);
    expect(safeFileName(long), endsWith('.pdf'), reason: 'a extensão é o que diz que app o abre');
  });

  test('NoDevice: diz que não sabe, sem rebentar', () async {
    final d = NoDevice()..onNetwork = () {};
    await expectLater(d.newFile('a.pdf'), throwsA(isA<DeviceException>()));
    await expectLater(d.open(File('a.pdf')), throwsA(isA<DeviceException>()));
    expect(DeviceException('x').toString(), 'x');
  });

  group('fetchSessionFile', () {
    late FakeDevice dev;
    late FakeHub hub;
    setUp(() {
      dev = _device();
      hub = _hub();
    });

    test('vem aos blocos, cada um a partir de onde o anterior acabou, e fica igual', () async {
      _serve(hub, _pdf);
      final app = await openApp(hub, device: dev);
      final seen = <int>[];
      final out = await fetchSessionFile(app.api!, dev, 's1', _file, onProgress: seen.add);
      expect(out.path, endsWith('Relatório final.pdf'));
      expect(out.readAsBytesSync(), _pdf);
      final asked = hub.sent('session.file');
      expect(asked.map((p) => p['offset']), [0, 128, 256]);
      expect(asked.first, {'session': 's1', 'path': _path, 'machine': 'compilot', 'host': 'EUPTFWW069', 'offset': 0, 'raw': true});
      expect(seen, [128, 256, _pdf.length]);
    });

    test('um ficheiro vazio também se descarrega', () async {
      _serve(hub, const []);
      final app = await openApp(hub, device: dev);
      final out = await fetchSessionFile(app.api!, dev, 's1', _file);
      expect(out.existsSync(), true);
      expect(out.lengthSync(), 0);
      expect(hub.sent('session.file').length, 1);
    });

    Future<void> fails(Object Function(Json p) answer, Matcher error) async {
      hub.on('session.file', (p, _) {
        final a = answer(p);
        if (a is Exception) throw a;
        return a;
      });
      final app = await openApp(hub, device: dev);
      await expectLater(fetchSessionFile(app.api!, dev, 's1', _file), throwsA(error));
      expect(dev.dir.listSync(), isEmpty, reason: 'não fica meio ficheiro para trás');
    }

    Matcher says(String text) => predicate<Object>((e) => e.toString().contains(text), 'diz «$text»');

    test('o ficheiro já não existe', () => fails((p) => _raw([], kind: 'missing'), says('já não existe')));

    test('hub que responde como se fosse para ver: não guarda um ficheiro errado',
        () => fails((p) => _raw('texto'.codeUnits, kind: 'text'), says('não deixa descarregar')));

    test('o hub responde com outra parte do ficheiro',
        () => fails((p) => _raw([1, 2, 3], offset: 7, eof: false), says('outra parte')));

    test('um bloco vazio que não é o fim não fica à espera para sempre',
        () => fails((p) => p['offset'] == 0 ? _raw([1, 2], eof: false) : _raw([], offset: 2, eof: false), says('a meio')));

    test('falha a meio: o erro do hub passa e o bocado descarregado é apagado',
        () => fails(
            (p) => p['offset'] == 0 ? _raw([1, 2], eof: false) : AgentException('a máquina «ALS» está offline'),
            says('está offline')));

    test('cancelar a meio para de pedir e apaga o que já tinha', () async {
      _serve(hub, _pdf);
      final app = await openApp(hub, device: dev);
      var blocks = 0;
      await expectLater(
          fetchSessionFile(app.api!, dev, 's1', _file, onProgress: (_) => blocks++, cancelled: () => blocks >= 1),
          throwsA(isA<FetchCancelled>()));
      expect(hub.sent('session.file').length, 1);
      expect(dev.dir.listSync(), isEmpty);
    });
  });

  testWidgets('o que não é texto: «Abrir noutra app» descarrega e entrega ao sistema', (tester) async {
    final dev = _device();
    final hub = _hub();
    _serve(hub, _pdf);
    await _openPage(tester, hub, dev);
    expect(find.text('Não é um ficheiro de texto: não se pode mostrar aqui, mas podes abri-lo noutra app.'), findsOneWidget);

    await tester.tap(find.widgetWithText(FilledButton, 'Abrir noutra app'));
    await tester.pump();
    expect(find.text('A descarregar'), findsOneWidget);
    await _io(tester, () => dev.opened.isNotEmpty);

    expect(dev.opened.single.path, endsWith('Relatório final.pdf'));
    expect(dev.opened.single.readAsBytesSync(), _pdf);
    expect(find.text('A descarregar'), findsNothing, reason: 'o aviso fecha quando acaba');
    expect(tester.takeException(), isNull);
  });

  testWidgets('um ficheiro de texto também se pode abrir noutra app, pelo botão do cabeçalho', (tester) async {
    final dev = _device();
    final hub = _hub();
    final text = utf8.encode('linha um\nlinha dois\n');
    hub.on('session.file', (p, _) => p['raw'] == true ? _raw(text) : _raw(text, kind: 'text'));
    await _openPage(tester, hub, dev);
    expect(find.text('linha um'), findsOneWidget);

    await tester.tap(find.byTooltip('Abrir noutra app'));
    await tester.pump();
    await _io(tester, () => dev.opened.isNotEmpty);
    expect(dev.opened.single.readAsBytesSync(), text);
  });

  testWidgets('hub que não sabe mandar o ficheiro inteiro: não oferece o que não faz', (tester) async {
    final dev = _device();
    final hub = _hub(raw: false);
    hub.on('session.file', (p, _) => _raw([], kind: 'binary'));
    await _openPage(tester, hub, dev);
    expect(find.text('Não é um ficheiro de texto: não se pode mostrar aqui.'), findsOneWidget);
    expect(find.text('Abrir noutra app'), findsNothing);
    expect(find.byTooltip('Abrir noutra app'), findsNothing);
    expect(find.byTooltip('Mais'), findsOneWidget);
  });

  testWidgets('um ficheiro que já não existe não se oferece para abrir', (tester) async {
    final dev = _device();
    final hub = _hub();
    hub.on('session.file', (p, _) => _raw([], kind: 'missing'));
    await _openPage(tester, hub, dev);
    expect(find.text('O ficheiro já não existe nessa máquina.'), findsOneWidget);
    expect(find.byTooltip('Abrir noutra app'), findsNothing);
  });

  testWidgets('falha a descarregar: o aviso fecha e o erro aparece', (tester) async {
    final dev = _device();
    final hub = _hub();
    hub.on('session.file', (p, _) {
      if (p['raw'] != true) return _raw([], kind: 'binary');
      throw AgentException('o ficheiro é grande demais para descarregar (máximo 100 MB)');
    });
    await _openPage(tester, hub, dev);
    await tester.tap(find.widgetWithText(FilledButton, 'Abrir noutra app'));
    await tester.pump();
    await _io(tester, () => find.text('A descarregar').evaluate().isEmpty);
    expect(find.text('o ficheiro é grande demais para descarregar (máximo 100 MB)'), findsOneWidget);
    expect(dev.opened, isEmpty);
    expect(dev.dir.listSync(), isEmpty);
  });

  testWidgets('nenhuma app abre este tipo de ficheiro: diz-se isso', (tester) async {
    final dev = _device()..openError = DeviceException('Não há nenhuma app neste aparelho que abra este tipo de ficheiro.');
    final hub = _hub();
    _serve(hub, _pdf);
    await _openPage(tester, hub, dev);
    await tester.tap(find.widgetWithText(FilledButton, 'Abrir noutra app'));
    await tester.pump();
    await _io(tester, () => find.text('A descarregar').evaluate().isEmpty);
    expect(find.text('Não há nenhuma app neste aparelho que abra este tipo de ficheiro.'), findsOneWidget);
  });

  testWidgets('«Cancelar» a meio para o descarregamento e não abre nada', (tester) async {
    final dev = _device();
    final hub = _hub();
    _serve(hub, List<int>.filled(128 * 40, 7));
    await _openPage(tester, hub, dev);
    await tester.tap(find.widgetWithText(FilledButton, 'Abrir noutra app'));
    await tester.pump();
    await tester.tap(find.widgetWithText(TextButton, 'Cancelar'));
    await _io(tester, () => find.text('A descarregar').evaluate().isEmpty);
    expect(find.text('A descarregar'), findsNothing);
    expect(dev.opened, isEmpty);
    expect(hub.sent('session.file').where((p) => p['raw'] == true).length, lessThan(40));
    expect(dev.dir.listSync(), isEmpty);
    expect(tester.takeException(), isNull);
  });
}
