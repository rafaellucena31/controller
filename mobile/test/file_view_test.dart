// Ver o conteúdo de um ficheiro da lista de uma conversa: o texto, os blocos,
// e o que se diz quando não dá para o mostrar.
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:compilot_mobile/api/file_text.dart';
import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/chat/file_view.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'cowork_helpers.dart' show captureClipboard;
import 'fake_hub.dart';
import 'shots_helpers.dart';

Future<void> settle(WidgetTester tester) async {
  for (var round = 0; round < 3; round++) {
    await tester.runAsync(() => pump(10));
    for (var i = 0; i < 4; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }
  }
}

Future<void> shot(WidgetTester tester, String name) async {
  if (Platform.environment['COMPILOT_SHOTS'] != '1') return;
  await expectLater(find.byType(MaterialApp), matchesGoldenFile('../build/shots/$name.png'));
}

const _path = r'C:\git\OracleERP\Ui\src\components\billing\InvoiceList.vue';
const _file = ConversationFile(path: _path, machine: 'compilot', host: 'EUPTFWW069', action: 'modified', count: 3);
const _max = 4 << 20;

Json _chunk(List<int> bytes, {int offset = 0, bool eof = true, String kind = 'text', String encoding = '', int max = _max}) => {
      'kind': kind,
      if (encoding.isNotEmpty) 'encoding': encoding,
      if (bytes.isNotEmpty) 'data': base64Encode(bytes),
      'offset': offset,
      'eof': eof,
      'max': max,
      'from': 'ALS EUPTFWW069',
    };

FakeHub _hub() => demoHub()
  ..on('hub.info', (p, _) => {'version': 't', 'features': <String>['attach.watch', 'machines', 'files.read']});

Future<void> _openPage(WidgetTester tester, FakeHub hub) async {
  final app = (await tester.runAsync(() => openApp(hub)))!;
  await tester.pumpWidget(host(app, const FileViewPage(session: 's1', file: _file, where: 'em ALS EUPTFWW069')));
  await settle(tester);
}

void main() {
  setUpAll(loadFonts);

  test('decodeFileText: UTF-8, com e sem marca, e o último carácter a meio de um bloco', () {
    Uint8List b(List<int> v) => Uint8List.fromList(v);
    expect(decodeFileText(b(utf8.encode('olá, ação')), '', complete: true), 'olá, ação');
    expect(decodeFileText(b([0xEF, 0xBB, 0xBF, ...utf8.encode('com marca')]), '', complete: true), 'com marca');
    expect(decodeFileText(b([]), '', complete: true), '');

    // «é» são dois bytes, «€» três e «😀» quatro: cortados a meio, ficam para depois.
    for (final ch in ['é', '€', '😀']) {
      final all = utf8.encode('ab$ch');
      for (var cut = 3; cut < all.length; cut++) {
        expect(decodeFileText(b(all.sublist(0, cut)), '', complete: false), 'ab', reason: '$ch cortado em $cut');
      }
      expect(decodeFileText(b(all), '', complete: false), 'ab$ch', reason: '$ch inteiro');
    }
    // Só bytes de continuação: não é UTF-8, não se corta nada.
    expect(decodeFileText(b([0x61, 0x80, 0x80, 0x80, 0x80]), '', complete: false).length, 5);
  });

  test('decodeFileText: o que não é UTF-8 lê-se um byte por letra', () {
    final ansi = Uint8List.fromList([0x61, 0xE7, 0xE3, 0x6F]); // «ação» em Latin-1
    expect(decodeFileText(ansi, '', complete: true), 'ação');
    expect(decodeFileText(ansi, '', complete: false), 'ação');
    // Acabado numa letra com acento: num ficheiro inteiro não é um carácter a
    // meio, é a última letra.
    final end = Uint8List.fromList([0x6E, 0xE3]); // «nã»
    expect(decodeFileText(end, '', complete: true), 'nã');
    expect(decodeFileText(end, '', complete: false), 'n', reason: 'a meio, pode ser o princípio de um carácter');
  });

  test('decodeFileText: UTF-16 com a marca, nas duas ordens', () {
    final le = Uint8List.fromList([0xFF, 0xFE, 0x53, 0x00, 0xE7, 0x00, 0x3D, 0xD8, 0x00, 0xDE]);
    expect(decodeFileText(le, 'utf-16le', complete: true), 'Sç😀');
    final be = Uint8List.fromList([0xFE, 0xFF, 0x00, 0x53, 0x00, 0xE7]);
    expect(decodeFileText(be, 'utf-16be', complete: true), 'Sç');
    // Um byte solto, ou meio par, no fim de um bloco fica para o seguinte.
    expect(decodeFileText(Uint8List.sublistView(le, 0, 5), 'utf-16le', complete: false), 'S');
    expect(decodeFileText(Uint8List.sublistView(le, 0, 8), 'utf-16le', complete: false), 'Sç');
  });

  test('fileLines: fins de linha de Windows e de Unix, sem linha a mais no fim', () {
    expect(fileLines(''), isEmpty);
    expect(fileLines('a'), ['a']);
    expect(fileLines('a\nb\n'), ['a', 'b']);
    expect(fileLines('a\r\n\r\nb\r\n'), ['a', '', 'b']);
    expect(fileLines('a\n\n'), ['a', '']);
  });

  test('fmtBytes e FileChunk.fromJson', () {
    expect(fmtBytes(0), '0 B');
    expect(fmtBytes(1023), '1023 B');
    expect(fmtBytes(1024), '1 KB');
    expect(fmtBytes(3482), '3,4 KB');
    expect(fmtBytes(256 * 1024), '256 KB');
    expect(fmtBytes((1 << 20) - 1), '1024 KB');
    expect(fmtBytes(1 << 20), '1 MB');
    expect(fmtBytes(4 << 20), '4 MB');
    expect(fmtBytes((2.5 * 1024 * 1024).round()), '2,5 MB');

    final c = FileChunk.fromJson(_chunk(utf8.encode('x'), offset: 7, eof: false, encoding: 'utf-16le'));
    expect((c.kind, c.encoding, c.offset, c.eof, c.max, c.from), ('text', 'utf-16le', 7, false, _max, 'ALS EUPTFWW069'));
    expect(c.data, [0x78]);
    final bare = FileChunk.fromJson({'kind': 'missing', 'eof': true});
    expect((bare.kind, bare.eof), ('missing', true));
    expect(bare.data, isEmpty);
    expect(FileChunk.fromJson({'kind': 'text', 'data': '***'}).data, isEmpty);

    expect(const HubInfo(features: ['files.read']).filesRead, true);
    expect(const HubInfo(features: ['machines']).filesRead, false);
  });

  testWidgets('tocar num ficheiro da lista abre o conteúdo, lido pelo hub na máquina dele', (tester) async {
    setSurface(tester, phone);
    final copied = captureClipboard(tester);
    const content = '<template>\r\n\t<div class="lista">ação</div>\r\n\r\n</template>\r\n';
    final hub = _hub()
      ..on('session.files', (p, _) => [
            {'path': _path, 'machine': 'compilot', 'host': 'EUPTFWW069', 'action': 'modified', 'count': 3, 'engine': 'claude'},
          ])
      ..on('session.file', (p, _) => _chunk(utf8.encode(content)));
    hub.onRaw('machine.watch', (p, emit) async {
      emit([
        {'id': 'm-als', 'name': 'ALS EUPTFWW069', 'host': 'euptfww069', 'kind': 'desktop', 'share': 'read', 'online': true},
      ]);
      return Future<dynamic>.delayed(const Duration(days: 1));
    });
    final app = (await tester.runAsync(() => openApp(hub)))!;
    final chat = app.chats.forSession(app.session('s1')!);
    await tester.pumpWidget(host(app, Scaffold(body: ChatView(chat: chat, onOpen: (_) {}, onClose: () {}))));
    await settle(tester);

    await tester.tap(find.byTooltip('Ficheiros alterados nesta conversa'));
    await settle(tester);
    expect(find.text('Toca num ficheiro para ver o conteúdo.'), findsOneWidget);
    // Com o conteúdo à distância de um toque, o caminho copia-se no botão da linha.
    await tester.tap(find.byTooltip('Copiar o caminho'));
    await tester.pump();
    expect(copied, [_path]);
    expect(find.text('caminho copiado'), findsOneWidget);
    await tester.pump(const Duration(seconds: 3));

    await tester.tap(find.text('InvoiceList.vue'));
    await settle(tester);
    expect(hub.sent('session.file'), [
      {'session': 's1', 'path': _path, 'machine': 'compilot', 'host': 'EUPTFWW069', 'offset': 0}
    ]);
    expect(copied, hasLength(1), reason: 'tocar já não copia o caminho');
    expect(find.byType(FileViewPage), findsOneWidget);
    expect(find.text(r'em ALS EUPTFWW069 · C:\git\OracleERP\Ui\src\components\billing'), findsOneWidget);
    expect(find.text('<template>'), findsOneWidget);
    expect(find.text('    <div class="lista">ação</div>'), findsOneWidget, reason: 'a tabulação vira espaços');
    expect(find.text('</template>'), findsOneWidget);
    for (final n in ['1', '2', '3', '4']) {
      expect(find.text(n), findsOneWidget, reason: 'número da linha $n');
    }
    expect(find.text('5'), findsNothing);
    expect(utf8.encode(content).length, 61);
    expect(find.text('Fim do ficheiro · 4 linhas · 61 B'), findsOneWidget);
    await shot(tester, 'phone_file_view');

    await tester.tap(find.byTooltip('Copiar o conteúdo'));
    await tester.pump();
    expect(copied.last, content);
    await tester.tap(find.byTooltip('Mais'));
    await settle(tester);
    await tester.tap(find.text('Copiar o caminho'));
    await settle(tester);
    expect(copied.last, _path);

    // Voltar deixa a lista como estava.
    await tester.pageBack();
    await settle(tester);
    expect(find.byType(FileViewPage), findsNothing);
    expect(find.text('FICHEIROS DESTA CONVERSA'), findsOneWidget);
  });

  testWidgets('num hub que não sabe dar o conteúdo, tocar continua a copiar o caminho', (tester) async {
    setSurface(tester, phone);
    final copied = captureClipboard(tester);
    final hub = demoHub()
      ..on('session.files', (p, _) => [
            {'path': _path, 'machine': 'compilot', 'host': 'EUPTFWW069', 'action': 'modified', 'count': 1},
          ]);
    final app = (await tester.runAsync(() => openApp(hub)))!;
    final chat = app.chats.forSession(app.session('s1')!);
    await tester.pumpWidget(host(app, Scaffold(body: ChatView(chat: chat, onOpen: (_) {}, onClose: () {}))));
    await settle(tester);
    await tester.tap(find.byTooltip('Ficheiros alterados nesta conversa'));
    await settle(tester);
    expect(find.text('Toca num ficheiro para copiar o caminho.'), findsOneWidget);
    expect(find.byTooltip('Copiar o caminho'), findsNothing);
    await tester.tap(find.text('InvoiceList.vue'));
    await settle(tester);
    expect(copied, [_path]);
    expect(find.byType(FileViewPage), findsNothing);
    expect(hub.sent('session.file'), isEmpty);
  });

  testWidgets('um ficheiro grande vem aos blocos: «Carregar mais» pede o seguinte', (tester) async {
    setSurface(tester, tablet);
    // «é» fica cortado entre os dois blocos.
    final all = utf8.encode('primeira linha\nsegunda com é no fim do bloco\nterceira\n');
    final cut = all.indexOf(0xC3) + 1;
    final hub = _hub()
      ..on('session.file', (p, _) {
        final off = p['offset'] as int;
        return off == 0 ? _chunk(all.sublist(0, cut), eof: false) : _chunk(all.sublist(off), offset: off);
      });
    await _openPage(tester, hub);
    expect(find.text('primeira linha'), findsOneWidget);
    expect(find.text('segunda com '), findsOneWidget, reason: 'o carácter a meio espera pelo resto');
    expect(find.text('Carregar mais (já tem $cut B)'), findsOneWidget);
    expect(find.textContaining('Fim do ficheiro'), findsNothing);

    await tester.tap(find.textContaining('Carregar mais'));
    await settle(tester);
    expect(hub.sent('session.file').map((p) => p['offset']), [0, cut]);
    expect(find.text('segunda com é no fim do bloco'), findsOneWidget);
    expect(find.text('terceira'), findsOneWidget);
    expect(find.textContaining('Carregar mais'), findsNothing);
    expect(find.text('Fim do ficheiro · 3 linhas · ${all.length} B'), findsOneWidget);
    await shot(tester, 'tablet_file_view');

    // «Atualizar» recomeça do princípio.
    await tester.tap(find.byTooltip('Mais'));
    await settle(tester);
    await tester.tap(find.text('Atualizar'));
    await settle(tester);
    expect(hub.sent('session.file').map((p) => p['offset']), [0, cut, 0]);
    expect(find.text('segunda com '), findsOneWidget);
    expect(find.text('terceira'), findsNothing);
  });

  testWidgets('chegado ao limite do hub, diz que o ficheiro é maior', (tester) async {
    setSurface(tester, phone);
    final hub = _hub()..on('session.file', (p, _) => _chunk(utf8.encode('0123456789\n'), eof: false, max: 11));
    await _openPage(tester, hub);
    expect(find.text('0123456789'), findsOneWidget);
    expect(find.text('O ficheiro é maior: aqui só se veem os primeiros 11 B.'), findsOneWidget);
    expect(find.textContaining('Carregar mais'), findsNothing);
  });

  testWidgets('sem quebra de linhas, o texto desliza de lado', (tester) async {
    setSurface(tester, phone);
    final long = 'x' * 400;
    final hub = _hub()..on('session.file', (p, _) => _chunk(utf8.encode('curta\n$long\n')));
    await _openPage(tester, hub);
    bool sideways() => tester
        .widgetList<SingleChildScrollView>(find.byType(SingleChildScrollView))
        .any((s) => s.scrollDirection == Axis.horizontal);
    expect(sideways(), false);
    expect(tester.widget<Text>(find.text(long)).softWrap, true);

    await tester.tap(find.byTooltip('Não quebrar as linhas'));
    await settle(tester);
    expect(sideways(), true);
    expect(tester.widget<Text>(find.text(long)).softWrap, false);
    expect(tester.getSize(find.text(long)).width, greaterThan(phone.width), reason: 'a linha comprida cabe inteira');

    await tester.tap(find.byTooltip('Quebrar as linhas'));
    await settle(tester);
    expect(sideways(), false);
  });

  testWidgets('UTF-16: o hub diz a codificação e a app lê-a', (tester) async {
    setSurface(tester, phone);
    // Só o primeiro bloco traz a codificação: vale para os seguintes.
    final hub = _hub()
      ..on('session.file', (p, _) {
        final off = p['offset'] as int;
        return off == 0
            ? _chunk([0xFF, 0xFE, 0x53, 0x00, 0x51, 0x00], encoding: 'utf-16le', eof: false)
            : _chunk([0x4C, 0x00], offset: off);
      });
    await _openPage(tester, hub);
    expect(find.text('SQ'), findsOneWidget);
    await tester.tap(find.textContaining('Carregar mais'));
    await settle(tester);
    expect(find.text('SQL'), findsOneWidget);
  });

  testWidgets('o que não é texto, o que já não existe e o ficheiro vazio dizem-se por extenso', (tester) async {
    setSurface(tester, phone);
    var answer = _chunk([], kind: 'binary');
    final hub = _hub()..on('session.file', (p, _) => answer);
    await _openPage(tester, hub);
    expect(find.text('Não é um ficheiro de texto: não se pode mostrar aqui.'), findsOneWidget);
    expect(find.byTooltip('Copiar o conteúdo'), findsNothing);
    expect(find.byTooltip('Não quebrar as linhas'), findsNothing);

    Future<void> reload() async {
      await tester.tap(find.byTooltip('Mais'));
      await settle(tester);
      await tester.tap(find.text('Atualizar'));
      await settle(tester);
    }

    answer = _chunk([], kind: 'missing');
    await reload();
    expect(find.text('O ficheiro já não existe nessa máquina.'), findsOneWidget);

    answer = _chunk([]);
    await reload();
    expect(find.text('O ficheiro está vazio.'), findsOneWidget);

    answer = _chunk([], kind: 'pdf');
    await reload();
    expect(find.textContaining('esta versão da app não conhece (pdf)'), findsOneWidget);
  });

  testWidgets('máquina offline: mostra o motivo e deixa tentar outra vez', (tester) async {
    setSurface(tester, phone);
    var online = false;
    final hub = _hub()
      ..on('session.file', (p, _) {
        if (!online) throw AgentException('a máquina «ALS EUPTFWW069» está offline: o ficheiro só se lê com o COMPILOT dela ligado ao hub');
        return _chunk(utf8.encode('já cá está\n'));
      });
    await _openPage(tester, hub);
    expect(find.textContaining('a máquina «ALS EUPTFWW069» está offline'), findsOneWidget);
    expect(find.byType(CircularProgressIndicator), findsNothing);

    online = true;
    await tester.tap(find.text('Tentar outra vez'));
    await settle(tester);
    expect(find.text('já cá está'), findsOneWidget);
    expect(find.textContaining('offline'), findsNothing);
  });

  testWidgets('falha a meio: o que já chegou fica à vista, com o erro no fim', (tester) async {
    setSurface(tester, phone);
    var fail = true;
    final hub = _hub()
      ..on('session.file', (p, _) {
        final off = p['offset'] as int;
        if (off == 0) return _chunk(utf8.encode('parte um\n'), eof: false);
        if (fail) throw AgentException('a máquina «ALS EUPTFWW069» está offline');
        return _chunk(utf8.encode('parte dois\n'), offset: off);
      });
    await _openPage(tester, hub);
    await tester.tap(find.textContaining('Carregar mais'));
    await settle(tester);
    expect(find.text('parte um'), findsOneWidget);
    expect(find.text('a máquina «ALS EUPTFWW069» está offline'), findsOneWidget);

    fail = false;
    await tester.tap(find.text('Tentar outra vez'));
    await settle(tester);
    expect(hub.sent('session.file').map((p) => p['offset']), [0, 9, 9]);
    expect(find.text('parte um'), findsOneWidget);
    expect(find.text('parte dois'), findsOneWidget);
    expect(find.textContaining('offline'), findsNothing);
  });
}
