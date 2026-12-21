// A interface principal: ligação, lista de conversas, conversa e as duas
// disposições (telemóvel e tablet). Com COMPILOT_SHOTS=1 grava capturas em
// build/shots (correr com `flutter test --update-goldens test/app_ui_test.dart`).
import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/chat/composer.dart';
import 'package:compilot_mobile/ui/connect_screen.dart';
import 'package:compilot_mobile/ui/conversations.dart';
import 'package:compilot_mobile/ui/shell.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';
import 'shots_helpers.dart';

final shots = Platform.environment['COMPILOT_SHOTS'] == '1';

Future<void> shot(WidgetTester tester, String name) async {
  if (!shots) return;
  await expectLater(find.byType(MaterialApp), matchesGoldenFile('../build/shots/$name.png'));
}

/// Deixa passar o tempo sem esperar por animações infinitas (indicadores a rodar).
Future<void> settle(WidgetTester tester) async {
  for (var i = 0; i < 8; i++) {
    await tester.pump(const Duration(milliseconds: 100));
  }
}

void main() {
  setUpAll(loadFonts);

  testWidgets('ecrã de ligação: sem perfis mostra o formulário e valida', (tester) async {
    setSurface(tester, phone);
    final settings = AppSettings(prefs: MemoryStore(), secrets: MemoryStore());
    final hub = FakeHub();
    final app = AppState(settings: settings, startCore: (_) async => hub);
    await tester.pumpWidget(host(app, const ConnectScreen()));
    await settle(tester);
    expect(find.text('Nova ligação'), findsOneWidget);
    await shot(tester, 'phone_connect');

    await tester.ensureVisible(find.text('Guardar e ligar'));
    await tester.tap(find.text('Guardar e ligar'));
    await settle(tester);
    expect(find.textContaining('wss://'), findsWidgets);
    expect(app.started, false);

    // Uma ligação nova é «Automático»: pede o hub da rede local e o relay.
    await tester.enterText(find.widgetWithText(TextField, 'Relay'), 'wss://relay.exemplo:8443');
    await tester.enterText(find.widgetWithText(TextField, 'Password do link'), 'segredo');
    await tester.ensureVisible(find.text('Guardar e ligar'));
    await tester.tap(find.text('Guardar e ligar'));
    await settle(tester);
    expect(find.textContaining('host:porta'), findsWidgets);
    expect(app.started, false);
    await tester.enterText(find.widgetWithText(TextField, 'Hub na rede local'), '192.168.1.20:5600');
    await tester.ensureVisible(find.text('Guardar e ligar'));
    await tester.tap(find.text('Guardar e ligar'));
    await settle(tester);
    expect(app.started, true);
    expect(app.connected, true);
    expect(settings.profiles.single.relayUrl, 'wss://relay.exemplo:8443');
    expect(settings.profiles.single.mode, 'auto');
    // O núcleo recebe as duas rotas: tenta a rede local e depois o relay.
    final cfg = settings.profiles.single.coreConfig(password: 'x');
    expect(cfg['hub'], '192.168.1.20:5600');
    expect(cfg['relay'], 'wss://relay.exemplo:8443');
    // Sem «guardar», a password não fica no dispositivo.
    expect((settings.secrets as MemoryStore).data, isEmpty);
    await app.close(); // para o temporizador das conversas, que o teste não deixa pendente
  });

  testWidgets('alterar uma ligação: token e password em branco mantêm os guardados', (tester) async {
    setSurface(tester, tablet);
    final secrets = MemoryStore();
    final settings = AppSettings(prefs: MemoryStore(), secrets: secrets)..autoConnect = false;
    final prof = Profile(id: 'p1', mode: 'auto', hubAddr: 'hub.local:5600', relayUrl: 'wss://antigo.exemplo:8443')
      ..remember = true;
    await tester.runAsync(() => settings.putProfile(prof, password: 'segredo', relayToken: 'tok-antigo'));
    final app = AppState(settings: settings, startCore: (_) async => FakeHub());
    await tester.pumpWidget(host(app, const ConnectScreen()));
    await settle(tester);

    Future<void> edit() async {
      await tester.tap(find.byTooltip('Opções'));
      await settle(tester);
      await tester.tap(find.text('Alterar'));
      await settle(tester);
    }

    // Só muda o endereço do relay: os dois segredos ficam como estavam.
    await edit();
    await tester.enterText(find.widgetWithText(TextField, 'Relay'), 'wss://novo.exemplo:8443');
    await tester.ensureVisible(find.text('Guardar'));
    await tester.tap(find.text('Guardar'));
    await tester.runAsync(() => pump(10));
    await settle(tester);
    expect(settings.profiles.single.relayUrl, 'wss://novo.exemplo:8443');
    expect(secrets.data['tok.p1'], 'tok-antigo');
    expect(secrets.data['pw.p1'], 'segredo');
    expect(app.started, false, reason: 'sem password escrita, guardar não liga');

    // Com um token novo escrito, é esse que fica.
    await edit();
    await tester.enterText(find.widgetWithText(TextField, 'Token do relay'), 'tok-novo');
    await tester.ensureVisible(find.text('Guardar'));
    await tester.tap(find.text('Guardar'));
    await tester.runAsync(() => pump(10));
    await settle(tester);
    expect(secrets.data['tok.p1'], 'tok-novo');
    expect(secrets.data['pw.p1'], 'segredo');
  });

  testWidgets('password errada aparece no ecrã de ligação e a app não avança', (tester) async {
    setSurface(tester, phone);
    final settings = AppSettings(prefs: MemoryStore(), secrets: MemoryStore());
    await settings.putProfile(Profile(id: 'a', name: 'Casa', mode: 'direct', hubAddr: 'hub:5600'));
    final hub = FakeHub()
      ..on('link.connect', (p, _) => throw Exception('autenticação no hub falhou: chave errada'));
    final app = AppState(settings: settings, startCore: (_) async => hub);
    await tester.pumpWidget(host(app, const ConnectScreen()));
    await settle(tester);
    await tester.tap(find.text('Casa'));
    await settle(tester);
    await tester.enterText(find.byType(TextField).last, 'errada');
    await tester.tap(find.text('Ligar'));
    await settle(tester);
    expect(find.textContaining('autenticação no hub falhou'), findsOneWidget);
    expect(app.started, false);
    expect(hub.closed, true, reason: 'o núcleo parou em vez de ficar a tentar');
  });

  testWidgets('liga sozinho ao abrir, mas não ao voltar ao ecrã de ligação', (tester) async {
    setSurface(tester, phone);
    final settings = AppSettings(prefs: MemoryStore(), secrets: MemoryStore());
    final p = Profile.create()
      ..mode = 'direct'
      ..hubAddr = '192.168.1.20:5600'
      ..remember = true;
    await settings.putProfile(p, password: 'segredo');
    settings.lastProfile = p.id;
    final app = AppState(settings: settings, startCore: (_) async => FakeHub());
    await tester.pumpWidget(host(app, const ConnectScreen(key: ValueKey('a'))));
    await settle(tester);
    expect(app.started, true);

    // «Mudar de ligação» fecha o núcleo e o ecrã de ligação é montado de novo.
    await app.close();
    await tester.pumpWidget(host(app, const ConnectScreen(key: ValueKey('b'))));
    await settle(tester);
    expect(app.started, false);
    expect(find.text('192.168.1.20:5600'), findsWidgets);
  });

  testWidgets('telemóvel: lista de conversas com os estados, e abre a conversa', (tester) async {
    setSurface(tester, phone);
    final hub = demoHub();
    hub.on('chat.attach', (p, emit) => Completer<dynamic>().future);
    final app = await tester.runAsync(() => openApp(hub));
    await tester.pumpWidget(host(app!, const Shell()));
    await settle(tester);

    expect(find.text('Controller'), findsOneWidget);
    expect(find.text('Rever o aperto de mão do relay'), findsOneWidget);
    expect(find.text('a correr'), findsOneWidget);
    expect(find.text('remoto'), findsOneWidget);
    expect(find.text('Codex'), findsOneWidget);
    expect(find.text('1 ligado'), findsOneWidget);
    expect(find.byType(NavigationBar), findsOneWidget);
    expect(find.byType(NavigationRail), findsNothing);
    await shot(tester, 'phone_list');

    await tester.tap(find.text('Rever o aperto de mão do relay'));
    await tester.runAsync(() => pump(10));
    await settle(tester);
    expect(find.byType(ChatView), findsOneWidget);
    expect(find.text('Faz o ponto 2.'), findsOneWidget);
    expect(find.textContaining('Conversa 45k / 200k (23%)'), findsOneWidget);
    expect(find.text('Claude 5 h 42% · semana 17%', findRichText: true), findsOneWidget);
    // No telemóvel a conversa já ocupa o ecrã todo: não há lista para esconder.
    expect(find.byTooltip('Esconder a lista de conversas'), findsNothing);
    await shot(tester, 'phone_chat');
  });

  testWidgets('tablet: calha, lista e conversa lado a lado', (tester) async {
    setSurface(tester, tablet);
    final hub = demoHub();
    final app = await tester.runAsync(() => openApp(hub));
    await tester.pumpWidget(host(app!, const Shell()));
    await settle(tester);
    expect(find.byType(NavigationRail), findsOneWidget);
    expect(find.byType(NavigationBar), findsNothing);
    expect(find.text('Escolhe uma conversa, ou começa uma nova.'), findsOneWidget);

    await tester.tap(find.text('Rever o aperto de mão do relay'));
    await tester.runAsync(() => pump(10));
    await settle(tester);
    // A lista continua à vista ao lado da conversa.
    expect(find.byType(ConversationList), findsOneWidget);
    expect(find.byType(ChatView), findsOneWidget);
    expect(find.text('Faz o ponto 2.'), findsOneWidget);
    await shot(tester, 'tablet_chat');
  });

  testWidgets('tablet: o botão do cabeçalho esconde e volta a mostrar a lista de conversas', (tester) async {
    setSurface(tester, tablet);
    final hub = demoHub();
    final store = MemoryStore();
    final settings = AppSettings(prefs: store, secrets: MemoryStore());
    final app = await tester.runAsync(() => openApp(hub, settings: settings));
    await tester.pumpWidget(host(app!, const Shell()));
    await settle(tester);
    // Sem conversa aberta não há botão: é pela lista que se escolhe uma.
    expect(find.byTooltip('Esconder a lista de conversas'), findsNothing);

    await tester.tap(find.text('Rever o aperto de mão do relay'));
    await tester.runAsync(() => pump(10));
    await settle(tester);
    final beside = tester.getSize(find.byType(ChatView)).width;

    await tester.tap(find.byTooltip('Esconder a lista de conversas'));
    await settle(tester);
    // A lista sai da vista (continua montada) e a conversa fica com o espaço dela.
    expect(find.byType(ConversationList), findsNothing);
    expect(find.byType(ConversationList, skipOffstage: false), findsOneWidget);
    expect(find.byType(VerticalDivider), findsOneWidget, reason: 'só o da calha');
    expect(tester.getSize(find.byType(ChatView)).width, beside + 341);
    expect(find.text('Faz o ponto 2.'), findsOneWidget);
    expect(find.byTooltip('Esconder a lista de conversas'), findsNothing);
    await shot(tester, 'tablet_chat_sem_lista');

    // A escolha fica guardada para a próxima vez.
    expect(settings.listHidden, true);
    expect((jsonDecode(store.data['compilot.settings']!) as Map)['listHidden'], true);
    final again = AppSettings(prefs: store, secrets: MemoryStore());
    await tester.runAsync(again.load);
    expect(again.listHidden, true);

    await tester.tap(find.byTooltip('Mostrar a lista de conversas'));
    await settle(tester);
    expect(find.byType(ConversationList), findsOneWidget);
    expect(find.byType(VerticalDivider), findsNWidgets(2));
    expect(tester.getSize(find.byType(ChatView)).width, beside);
    expect(settings.listHidden, false);
    expect((jsonDecode(store.data['compilot.settings']!) as Map)['listHidden'], false);
  });

  testWidgets('tablet: com a lista escondida, sem conversa aberta ela aparece na mesma', (tester) async {
    setSurface(tester, tablet);
    final hub = demoHub();
    final settings = AppSettings(prefs: MemoryStore(), secrets: MemoryStore())..listHidden = true;
    final app = await tester.runAsync(() => openApp(hub, settings: settings));
    await tester.pumpWidget(host(app!, const Shell()));
    await settle(tester);
    expect(find.byType(ConversationList), findsOneWidget);
    expect(find.text('Escolhe uma conversa, ou começa uma nova.'), findsOneWidget);

    // Ao abrir uma conversa, a lista esconde-se como ficou escolhido.
    await tester.tap(find.text('Rever o aperto de mão do relay'));
    await tester.runAsync(() => pump(10));
    await settle(tester);
    expect(find.byType(ConversationList), findsNothing);
    expect(find.byType(ChatView), findsOneWidget);
    expect(find.byTooltip('Mostrar a lista de conversas'), findsOneWidget);
  });

  testWidgets('enviar um pedido: aparece a transmitir, com ferramenta, e fecha', (tester) async {
    setSurface(tester, phone);
    final hub = demoHub();
    final end = Completer<void>();
    hub.on('chat.send', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't1'});
      emit({
        'type': 'assistant',
        'message': {
          'content': [
            {'type': 'tool_use', 'id': 'x1', 'name': 'mcp__remote__run', 'input': {'command': 'go test ./...'}}
          ]
        }
      });
      emit(delta('Os testes **passaram**.'));
      await end.future;
      return {'session_id': 's1', 'text': 'Os testes passaram.', 'is_error': false};
    });
    final app = await tester.runAsync(() => openApp(hub));
    await tester.pumpWidget(host(app!, const Shell()));
    await settle(tester);
    await tester.tap(find.text('Rever o aperto de mão do relay'));
    await tester.runAsync(() => pump(10));
    await settle(tester);

    await tester.enterText(find.byType(TextField), 'corre os testes');
    await tester.pump();
    await tester.tap(find.byTooltip('Enviar'));
    await tester.runAsync(() => pump(10));
    await settle(tester);
    expect(hub.sent('chat.send').single['prompt'], 'corre os testes');
    expect(hub.sent('chat.send').single['session'], 's1');
    expect(find.text('corre os testes'), findsOneWidget);
    expect(find.text('run'), findsOneWidget);
    expect(find.text('go test ./...'), findsOneWidget);
    expect(find.byTooltip('Parar o pedido'), findsOneWidget);
    await shot(tester, 'phone_streaming');

    end.complete();
    await tester.runAsync(() => pump(10));
    await settle(tester);
    expect(find.byTooltip('Parar o pedido'), findsNothing);
  });

  testWidgets('sem ligação: a faixa explica, e o que se escreve fica na fila até ela voltar', (tester) async {
    setSurface(tester, phone);
    final hub = demoHub();
    final app = (await tester.runAsync(() => openApp(hub)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await settle(tester);
    hub.event('link.status',
        {'connected': false, 'target': 't', 'reconnecting': true, 'attempts': 2, 'last_error': 'dial tcp: timeout'});
    await settle(tester);
    expect(find.textContaining('A ligação caiu. A app está a tentar de novo sozinha (2).'), findsOneWidget);
    expect(find.textContaining('dial tcp: timeout'), findsOneWidget);
    await shot(tester, 'phone_offline');

    // Numa conversa, o compositor continua a aceitar texto: fica na fila.
    final chat = app.chats.newChat('p1');
    await tester.pumpWidget(
        host(app, Scaffold(body: Composer(chat: chat, onNew: () {}, onFork: null, onArtifact: (_) {}))));
    await settle(tester);
    expect(find.text('Sem ligação: o que escreveres segue quando ela voltar…'), findsOneWidget);
    expect(tester.widget<IconButton>(find.widgetWithIcon(IconButton, Icons.attach_file)).onPressed, isNull,
        reason: 'anexar precisa do hub');
    await tester.enterText(find.byType(TextField), 'para quando voltar');
    await tester.pump();
    await tester.tap(find.byTooltip('Pôr na fila: segue quando a ligação voltar'));
    await settle(tester);
    expect(chat.queue.single.prompt, 'para quando voltar');
    expect(hub.sent('chat.send'), isEmpty);
    expect(tester.takeException(), isNull);
  });
}
