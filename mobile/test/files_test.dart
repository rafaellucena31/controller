// Os ficheiros em que uma conversa mexeu: o modelo, o botão no cabeçalho e a
// folha com a lista.
import 'dart:io';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/chat/files_sheet.dart';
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

String _ago(Duration d) => DateTime.now().toUtc().subtract(d).toIso8601String();

List<Json> _files() => [
      {
        'path': r'C:\git\OracleERP\Ui\src\components\billing\InvoiceList.vue',
        'machine': 'compilot',
        'host': 'EUPTFWW069',
        'action': 'modified',
        'first': _ago(const Duration(hours: 2)),
        'last': _ago(const Duration(minutes: 5)),
        'count': 3,
        'engine': 'claude',
      },
      {
        'path': r'C:\git\OracleERP\Ui\src\_tests\components\billing\InvoiceList.spec.ts',
        'machine': 'compilot',
        'host': 'EUPTFWW069',
        'action': 'created',
        'first': _ago(const Duration(hours: 1)),
        'last': _ago(const Duration(hours: 1)),
        'count': 1,
        'engine': 'claude',
      },
      {
        'path': '/srv/hub/projetos/p1/notas.md',
        'machine': 'hub',
        'host': 'RAFAELDELL',
        'action': 'deleted',
        'last': _ago(const Duration(days: 2)),
        'count': 1,
        'engine': 'agent',
      },
    ];

void main() {
  setUpAll(loadFonts);

  test('ConversationFile: nome e pasta, com barras de Windows e de Unix', () {
    final w = ConversationFile.fromJson(_files()[0]);
    expect(w.name, 'InvoiceList.vue');
    expect(w.dir, r'C:\git\OracleERP\Ui\src\components\billing');
    expect(w.action, 'modified');
    expect(w.count, 3);
    expect(w.onHub, false);

    final u = ConversationFile.fromJson(_files()[2]);
    expect(u.name, 'notas.md');
    expect(u.dir, '/srv/hub/projetos/p1');
    expect(u.onHub, true);

    // Sem pasta, e com uma ação que a app não conhece.
    final bare = ConversationFile.fromJson({'path': 'README.md', 'action': 'renamed'});
    expect(bare.name, 'README.md');
    expect(bare.dir, '');
    expect(bare.action, 'modified');
    expect(ConversationFile.fromJson({'path': '/raiz.txt'}).dir, '');
  });

  test('countFiles conta por ação', () {
    final list = _files().map(ConversationFile.fromJson).toList();
    expect(countFiles(list, 'all'), 3);
    expect(countFiles(list, 'created'), 1);
    expect(countFiles(list, 'modified'), 1);
    expect(countFiles(list, 'deleted'), 1);
  });

  testWidgets('sem ficheiros (ou num hub sem o método) não há botão; o menu continua a ter a entrada', (tester) async {
    setSurface(tester, phone);
    final hub = demoHub(); // não responde a session.files
    final app = (await tester.runAsync(() => openApp(hub)))!;
    final chat = app.chats.forSession(app.session('s1')!);
    await tester.pumpWidget(host(app, Scaffold(body: ChatView(chat: chat, onOpen: (_) {}, onClose: () {}))));
    await settle(tester);
    expect(hub.sent('session.files'), isNotEmpty, reason: 'pergunta ao abrir a conversa');
    expect(chat.files, isNull);
    expect(find.byTooltip('Ficheiros alterados nesta conversa'), findsNothing);

    await tester.tap(find.byTooltip('Mais'));
    await settle(tester);
    expect(find.text('Ficheiros'), findsOneWidget);
  });

  testWidgets('o cabeçalho mostra quantos ficheiros; a folha lista-os, filtra e copia o caminho', (tester) async {
    setSurface(tester, tablet);
    tester.view.padding = const FakeViewPadding(bottom: 96); // 48 lógicos: a barra do sistema
    tester.view.viewPadding = const FakeViewPadding(bottom: 96);
    final copied = captureClipboard(tester);
    final hub = demoHub()..on('session.files', (p, _) => p['session'] == 's1' ? _files() : <Json>[]);
    hub.onRaw('machine.watch', (p, emit) async {
      emit([
        {'id': 'm-als', 'name': 'ALS EUPTFWW069', 'host': 'euptfww069', 'kind': 'desktop', 'share': 'write', 'online': true},
      ]);
      return Future<dynamic>.delayed(const Duration(days: 1));
    });
    hub.on('hub.info', (p, _) => {'version': 't', 'features': <String>['attach.watch', 'machines']});
    final app = (await tester.runAsync(() => openApp(hub)))!;
    final chat = app.chats.forSession(app.session('s1')!);
    await tester.pumpWidget(host(app, Scaffold(body: ChatView(chat: chat, onOpen: (_) {}, onClose: () {}))));
    await settle(tester);

    expect(chat.files, hasLength(3));
    final button = find.byTooltip('Ficheiros alterados nesta conversa');
    expect(button, findsOneWidget);
    expect(find.descendant(of: button, matching: find.text('3')), findsOneWidget);

    await tester.tap(button);
    await settle(tester);
    expect(find.text('FICHEIROS DESTA CONVERSA'), findsOneWidget);
    expect(find.text('InvoiceList.vue'), findsOneWidget);
    expect(find.text('InvoiceList.spec.ts'), findsOneWidget);
    expect(find.text('notas.md'), findsOneWidget);
    expect(find.text('alterado'), findsOneWidget);
    expect(find.text('criado'), findsOneWidget);
    expect(find.text('apagado'), findsOneWidget);
    // A máquina aparece pelo nome que tem na app; o hub pelo nome na rede.
    expect(find.textContaining('em ALS EUPTFWW069 · 3 vezes · 5 min'), findsOneWidget);
    expect(find.textContaining('no hub (RAFAELDELL)'), findsOneWidget);
    expect(find.text(r'C:\git\OracleERP\Ui\src\components\billing'), findsOneWidget);
    expect(find.text('Todos (3)'), findsOneWidget);
    await shot(tester, 'tablet_files');
    // O fim da lista fica acima da barra do sistema (a taskbar do tablet).
    final list = tester.widget<ListView>(
        find.ancestor(of: find.text('FICHEIROS DESTA CONVERSA'), matching: find.byType(ListView)));
    expect((list.padding! as EdgeInsets).bottom, 16 + 48);

    await tester.tap(find.text('Criados (1)'));
    await settle(tester);
    expect(find.text('InvoiceList.spec.ts'), findsOneWidget);
    expect(find.text('InvoiceList.vue'), findsNothing);
    expect(find.text('notas.md'), findsNothing);

    await tester.tap(find.text('InvoiceList.spec.ts'));
    await tester.pump();
    expect(copied, [r'C:\git\OracleERP\Ui\src\_tests\components\billing\InvoiceList.spec.ts']);
    expect(find.text('caminho copiado'), findsOneWidget);
    await tester.pump(const Duration(seconds: 3));
    expect(find.text('caminho copiado'), findsNothing);
    expect(find.text('criado'), findsOneWidget);
  });

  testWidgets('folha sem ficheiros diz que a conversa ainda não mexeu em nenhum', (tester) async {
    setSurface(tester, phone);
    final hub = demoHub()..on('session.files', (p, _) => <Json>[]);
    final app = (await tester.runAsync(() => openApp(hub)))!;
    final chat = app.chats.forSession(app.session('s1')!);
    await tester.pumpWidget(host(app, Scaffold(body: ChatView(chat: chat, onOpen: (_) {}, onClose: () {}))));
    await settle(tester);
    expect(chat.files, isEmpty);
    expect(find.byTooltip('Ficheiros alterados nesta conversa'), findsNothing);

    await tester.tap(find.byTooltip('Mais'));
    await settle(tester);
    await tester.tap(find.text('Ficheiros'));
    await settle(tester);
    expect(find.text('Esta conversa ainda não criou nem alterou ficheiros.'), findsOneWidget);
  });

  testWidgets('depois de um pedido, a lista de ficheiros volta a ser lida', (tester) async {
    setSurface(tester, phone);
    var n = 0;
    final hub = demoHub()
      ..on('session.files', (p, _) => _files().take(++n > 1 ? 3 : 1).toList())
      ..on('chat.send', (p, emit) => {'session_id': 's1', 'text': 'feito', 'is_error': false});
    final app = (await tester.runAsync(() => openApp(hub)))!;
    final chat = app.chats.forSession(app.session('s1')!);
    await tester.pumpWidget(host(app, Scaffold(body: ChatView(chat: chat, onOpen: (_) {}, onClose: () {}))));
    await settle(tester);
    final button = find.byTooltip('Ficheiros alterados nesta conversa');
    expect(find.descendant(of: button, matching: find.text('1')), findsOneWidget);

    await tester.enterText(find.byType(TextField), 'altera mais dois');
    await tester.pump();
    await tester.tap(find.byIcon(Icons.arrow_upward));
    await settle(tester);
    expect(find.descendant(of: button, matching: find.text('3')), findsOneWidget);
  });
}
