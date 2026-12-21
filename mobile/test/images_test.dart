// Imagens na conversa: o modelo mostra um ficheiro da máquina ou um print do
// ecrã dela; a app recebe a referência (no pedido em curso e no histórico),
// vai buscar os bytes ao hub e mostra-a.
import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:compilot_mobile/api/image_fetch.dart';
import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/state/chat_model.dart';
import 'package:compilot_mobile/ui/chat/image_view.dart';
import 'package:compilot_mobile/ui/chat/messages.dart';
import 'package:compilot_mobile/ui/theme.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';
import 'shots_helpers.dart';

/// Um PNG de 1×1, válido.
final _png = base64Decode('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==');

const _ref = {
  'id': '0123456789abcdef-00112233445566778899aabbccddeeff',
  'name': 'screenshot-20261221-005501.png',
  'media_type': 'image/png',
  'size': 68,
  'width': 1920,
  'height': 1200,
  'time': '2026-12-21T00:55:01.123456789Z',
  'host': 'EUPTFWW069',
};

Json _event([Json ref = _ref]) => {'type': 'compilot_image', 'image': ref, 'tool_use_id': 'toolu_1'};

/// Serve [bytes] aos blocos de [block] bytes, como o hub.
void _serve(FakeHub hub, Uint8List bytes, {int block = 1 << 20}) {
  hub.on('image.get', (p, _) {
    final off = p['offset'] as int;
    final end = (off + block).clamp(0, bytes.length);
    return {'id': p['id'], 'offset': off, 'size': bytes.length, 'data': base64Encode(bytes.sublist(off, end)), 'eof': end >= bytes.length};
  });
}

Future<void> _settle(WidgetTester tester) async {
  for (var round = 0; round < 3; round++) {
    await tester.runAsync(() => pump(10));
    for (var i = 0; i < 4; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }
  }
}

void main() {
  setUpAll(loadFonts);

  test('o evento compilot_image põe a imagem na resposta, uma só vez', () {
    final reply = ChatMsg.reply();
    final agents = AgentBook();
    applyClaudeEvent(reply, delta('Vou tirar um print.'), agents);
    applyClaudeEvent(reply, _event(), agents);
    // Ao retomar um pedido o hub repete os eventos.
    applyClaudeEvent(reply, _event(), agents);
    applyClaudeEvent(reply, delta('Aqui está.'), agents);

    expect(reply.parts.map((p) => p.runtimeType).toList(), [TextPart, ImagePart, TextPart]);
    final img = (reply.parts[1] as ImagePart).image;
    expect(img.id, _ref['id']);
    expect(img.name, 'screenshot-20261221-005501.png');
    expect(img.mediaType, 'image/png');
    expect((img.size, img.width, img.height), (68, 1920, 1200));
    expect(img.host, 'EUPTFWW069');
    expect(img.time!.toUtc(), DateTime.utc(2026, 12, 21, 0, 55, 1, 123, 456));
    expect(img.aspect, 1.6);
    // O texto da resposta não muda com a imagem no meio.
    expect(reply.text, 'Vou tirar um print.Aqui está.');

    // Outra imagem entra; um evento sem id não.
    applyClaudeEvent(reply, _event({..._ref, 'id': 'outra'}), agents);
    applyClaudeEvent(reply, _event({'name': 'sem id'}), agents);
    applyClaudeEvent(reply, {'type': 'compilot_image'}, agents);
    expect(reply.parts.whereType<ImagePart>().map((p) => p.image.id), [_ref['id'], 'outra']);
  });

  test('uma imagem sem dimensões fica com a proporção de um ecrã', () {
    expect(ChatImage.fromJson({'id': 'x'}).aspect, 1.6);
    expect(ChatImage.fromJson({'id': 'x', 'width': 300, 'height': 600}).aspect, 0.5);
    expect(ChatImage.fromJson({'id': 'x', 'width': 300}).aspect, 1.6);
  });

  test('histórico: as imagens ficam antes do texto da resposta', () {
    final m = HistoryMessage.fromJson({
      'role': 'assistant',
      'text': 'Aqui está.',
      'time': '2026-12-21T00:56:00Z',
      'images': [_ref, {'name': 'sem id'}],
    });
    expect(m.images.map((i) => i.id), [_ref['id'], '']);
    final msg = fromHistory(m);
    expect(msg.parts.map((p) => p.runtimeType).toList(), [ImagePart, TextPart]);
    expect(msg.text, 'Aqui está.');
    expect(msg.isEmpty, false);

    // Um hub anterior não manda o campo.
    final old = fromHistory(HistoryMessage.fromJson({'role': 'assistant', 'text': 'olá'}));
    expect(old.parts.map((p) => p.runtimeType).toList(), [TextPart]);
    expect(HistoryMessage.fromJson({'role': 'user', 'text': 'x'}).images, isEmpty);
  });

  test('fetchImage junta os blocos pela ordem', () async {
    final bytes = Uint8List.fromList(List.generate(2500, (i) => i % 251));
    final hub = FakeHub();
    _serve(hub, bytes, block: 1000);
    final app = await openApp(hub);
    expect(await fetchImage(app.api!, 'abc'), bytes);
    expect(hub.sent('image.get').map((p) => p['offset']), [0, 1000, 2000]);
    expect(hub.sent('image.get').every((p) => p['id'] == 'abc'), true);
  });

  test('fetchImage recusa respostas que não fazem uma imagem', () async {
    final hub = FakeHub();
    final app = await openApp(hub);
    Future<String> failure() async {
      try {
        await fetchImage(app.api!, 'abc');
        return 'passou';
      } on AgentException catch (e) {
        return e.message;
      }
    }

    hub.on('image.get', (p, _) => {'offset': 7, 'data': base64Encode([1, 2, 3]), 'eof': true});
    expect(await failure(), 'O hub respondeu com outra parte da imagem.');
    hub.on('image.get', (p, _) => {'offset': p['offset'], 'data': '', 'eof': false});
    expect(await failure(), 'O hub deixou de mandar a imagem a meio.');
    hub.on('image.get', (p, _) => {'offset': 0, 'data': '', 'eof': true});
    expect(await failure(), 'A imagem veio vazia.');
    hub.on('image.get', (p, _) => throw AgentException('imagem desconhecida'));
    expect(await failure(), 'imagem desconhecida');
  });

  test('ChatImages: um descarregamento por imagem, os erros não ficam, e as mais antigas saem', () async {
    final hub = FakeHub();
    final app = await openApp(hub);
    final api = app.api!;
    ChatImage img(String id) => ChatImage(id: id);
    final cache = ChatImages(maxBytes: 250);
    _serve(hub, Uint8List(100));

    // Dois pedidos ao mesmo tempo: um só descarregamento.
    final both = await Future.wait([cache.get(api, img('a')), cache.get(api, img('a'))]);
    expect(identical(both[0], both[1]), true);
    expect(hub.sent('image.get').length, 1);
    expect(cache.peek(img('a')), same(both[0]));
    await cache.get(api, img('a'));
    expect(hub.sent('image.get').length, 1);

    // Um erro não fica guardado.
    hub.on('image.get', (p, _) => throw AgentException('sem ligação'));
    await expectLater(cache.get(api, img('b')), throwsA(isA<AgentException>()));
    expect(cache.peek(img('b')), isNull);
    _serve(hub, Uint8List(100));
    expect((await cache.get(api, img('b'))).length, 100);

    // «a» foi usada agora; com a terceira passa-se do limite e sai a «b».
    cache.peek(img('a'));
    await cache.get(api, img('c'));
    expect(cache.peek(img('b')), isNull);
    expect(cache.peek(img('a')), isNotNull);
    expect(cache.peek(img('c')), isNotNull);

    // Uma imagem maior do que o limite fica na mesma: é a que se está a ver.
    _serve(hub, Uint8List(900));
    await cache.get(api, img('grande'));
    expect(cache.peek(img('grande'))!.length, 900);
    expect(cache.peek(img('a')), isNull);

    cache.clear();
    expect(cache.peek(img('grande')), isNull);
  });

  test('do pedido à conversa: a imagem chega no meio da resposta', () async {
    final hub = FakeHub();
    hub.on('chat.send', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't1', 'remote_tools': 9});
      emit(delta('Vou tirar. '));
      emit(_event());
      emit(delta('Aqui está.'));
      return {'session_id': 's1', 'text': 'Vou tirar. Aqui está.', 'is_error': false};
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'tira um print');
    await pump(10);
    final reply = chat.msgs.last;
    expect(reply.parts.map((p) => p.runtimeType).toList(), [TextPart, ImagePart, TextPart]);
    expect(reply.streaming, false);
  });

  testWidgets('a imagem aparece na conversa e abre em ecrã inteiro', (tester) async {
    tester.view.physicalSize = const Size(1000, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final hub = demoHub();
    _serve(hub, _png);
    final dir = Directory.systemTemp.createTempSync('compilot-img');
    addTearDown(() => dir.deleteSync(recursive: true));
    final device = FakeDevice(dir);
    final app = (await tester.runAsync(() => openApp(hub, device: device)))!;
    final msg = ChatMsg('assistant', parts: [TextPart('Aqui está o ecrã da ALS.'), ImagePart(ChatImage.fromJson(_ref))]);
    await tester.pumpWidget(host(app, Scaffold(body: SingleChildScrollView(child: MessageView(msg: msg, agents: AgentBook())))));
    // Antes de os bytes chegarem: o espaço já está reservado e há um indicador.
    expect(find.byType(CircularProgressIndicator), findsOneWidget);
    expect(find.byType(Image), findsNothing);
    final reserved = tester.getSize(find.byType(ImageTile));
    await _settle(tester);

    expect(find.byType(Image), findsOneWidget);
    expect(find.byType(CircularProgressIndicator), findsNothing);
    expect(find.text('screenshot-20261221-005501.png · 1920 × 1200 · EUPTFWW069'), findsOneWidget);
    expect(tester.getSize(find.byType(ImageTile)), reserved, reason: 'a conversa não salta quando a imagem chega');
    // Cabe na largura e mantém a proporção de 1920×1200.
    final box = tester.getSize(find.byType(Image));
    expect(box.width, lessThanOrEqualTo(1000));
    expect(box.width / box.height, closeTo(1.6, 0.01));
    expect(hub.sent('image.get').single['id'], _ref['id']);

    await tester.tap(find.byType(Image));
    await tester.pumpAndSettle();
    expect(find.byType(ImagePage), findsOneWidget);
    expect(find.text('screenshot-20261221-005501.png'), findsOneWidget);
    expect(find.textContaining('1920 × 1200'), findsOneWidget);
    expect(find.byType(InteractiveViewer), findsOneWidget);

    await tester.tap(find.byTooltip('Abrir noutra app'));
    // Escrever o ficheiro é disco a sério: precisa de tempo real.
    // (Cada passo no disco acaba em tempo real e continua no relógio do teste.)
    for (var i = 0; i < 100 && device.opened.isEmpty; i++) {
      await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 30)));
      await tester.pump();
    }
    await _settle(tester);
    expect(device.opened.single.path.endsWith('screenshot-20261221-005501.png'), true);
    expect(device.opened.single.readAsBytesSync(), _png);

    // Voltar e desenhar outra vez: já não se pede ao hub.
    await tester.pageBack();
    await tester.pumpAndSettle();
    await tester.pumpWidget(host(app, Scaffold(body: MessageView(msg: msg, agents: AgentBook(), key: UniqueKey()))));
    await _settle(tester);
    expect(find.byType(Image), findsOneWidget);
    expect(hub.sent('image.get').length, 1);
  });

  testWidgets('se o hub não a der, diz porquê e deixa tentar outra vez', (tester) async {
    final hub = demoHub()..on('image.get', (p, _) => throw AgentException('imagem desconhecida'));
    final app = (await tester.runAsync(() => openApp(hub)))!;
    final msg = ChatMsg('assistant', parts: [ImagePart(ChatImage.fromJson(_ref))]);
    await tester.pumpWidget(host(app, Scaffold(body: MessageView(msg: msg, agents: AgentBook()))));
    await _settle(tester);
    expect(find.text('imagem desconhecida'), findsOneWidget);
    expect(find.byType(Image), findsNothing);
    // Sem a imagem, tocar não abre nada.
    await tester.tap(find.text('imagem desconhecida'));
    await tester.pumpAndSettle();
    expect(find.byType(ImagePage), findsNothing);

    // Ao tentar outra vez, o erro sai logo e volta o indicador, até os bytes chegarem.
    final gate = Completer<void>();
    hub.on('image.get', (p, _) async {
      await gate.future;
      return {'id': p['id'], 'offset': 0, 'size': _png.length, 'data': base64Encode(_png), 'eof': true};
    });
    await tester.tap(find.text('Tentar outra vez'));
    await tester.pump();
    expect(find.text('imagem desconhecida'), findsNothing);
    expect(find.text('Tentar outra vez'), findsNothing);
    expect(find.byType(CircularProgressIndicator), findsOneWidget);
    gate.complete();
    await _settle(tester);
    expect(find.byType(Image), findsOneWidget);
    expect(find.text('imagem desconhecida'), findsNothing);
    expect(find.byType(CircularProgressIndicator), findsNothing);
  });

  testWidgets('uma imagem pequena não é esticada, e sem ligação a app diz porquê', (tester) async {
    tester.view.physicalSize = const Size(1000, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final hub = demoHub();
    _serve(hub, _png);
    final app = (await tester.runAsync(() => openApp(hub)))!;
    final small = ChatImage.fromJson({..._ref, 'name': 'logo.png', 'width': 256, 'height': 128});
    await tester.pumpWidget(host(app, Scaffold(body: SingleChildScrollView(child: ImageTile(small)))));
    await _settle(tester);
    expect(tester.getSize(find.byType(Image)), const Size(256, 128));
    // Uma muito pequena não fica um ponto: tem uma largura mínima para se lhe tocar.
    final tiny = ChatImage.fromJson({..._ref, 'id': 'outra', 'width': 16, 'height': 16});
    await tester.pumpWidget(host(app, Scaffold(body: SingleChildScrollView(child: ImageTile(tiny, key: UniqueKey())))));
    await _settle(tester);
    expect(tester.getSize(find.byType(Image)), const Size(120, 120));
    // Uma muito alta não passa de meio ecrã.
    final tall = ChatImage.fromJson({..._ref, 'id': 'alta', 'width': 1000, 'height': 4000});
    await tester.pumpWidget(host(app, Scaffold(body: SingleChildScrollView(child: ImageTile(tall, key: UniqueKey())))));
    await _settle(tester);
    expect(tester.getSize(find.byType(Image)), const Size(130, 520));
    // Uma muito larga não passa de 640, mesmo com mais espaço.
    final wide = ChatImage.fromJson({..._ref, 'id': 'larga', 'width': 3200, 'height': 800});
    await tester.pumpWidget(host(app, Scaffold(body: SingleChildScrollView(child: ImageTile(wide, key: UniqueKey())))));
    await _settle(tester);
    expect(tester.getSize(find.byType(Image)), const Size(640, 160));

    // Fora da app ligada (sem hub) não há de onde a ir buscar.
    await tester.pumpWidget(MaterialApp(theme: buildTheme(Brightness.dark), home: Scaffold(body: ImageTile(small, key: UniqueKey()))));
    await tester.pump();
    await tester.pump();
    expect(find.text('Sem ligação ao hub.'), findsOneWidget);
    expect(find.byType(CircularProgressIndicator), findsNothing);
  });

  testWidgets('enquanto o modelo escreve, a imagem não ganha o cursor de espera', (tester) async {
    final hub = demoHub();
    _serve(hub, _png);
    final app = (await tester.runAsync(() => openApp(hub)))!;
    final msg = ChatMsg.reply()..parts.add(ImagePart(ChatImage.fromJson(_ref)));
    await tester.pumpWidget(host(app, Scaffold(body: MessageView(msg: msg, agents: AgentBook()))));
    await _settle(tester);
    expect(find.byType(Image), findsOneWidget);
    expect(find.text('▍'), findsNothing);
  });
}
