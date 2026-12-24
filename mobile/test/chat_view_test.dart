// A conversa no ecrã: comandos do compositor, opções, fila, bifurcar e o
// controlo remoto (que nunca se liga por cima de um que já está ligado).
import 'dart:async';

import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/chat_store.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/chat/composer.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';
import 'shots_helpers.dart';

/// Deixa a app assentar. Alterna o tempo verdadeiro com o do teste: o que a
/// app espera de futuros criados ao ligar (fora do relógio do teste) só anda
/// no tempo verdadeiro.
Future<void> settle(WidgetTester tester) async {
  for (var round = 0; round < 3; round++) {
    await tester.runAsync(() => pump(10));
    for (var i = 0; i < 4; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }
  }
}

/// Abre a conversa [sid] do hub de demonstração num ecrã de telemóvel.
Future<(AppState, Chat, List<Chat>)> openChat(WidgetTester tester, FakeHub hub, String sid) async {
  setSurface(tester, phone);
  final app = (await tester.runAsync(() => openApp(hub)))!;
  final chat = app.chats.forSession(app.session(sid)!);
  final opened = <Chat>[];
  await tester.pumpWidget(host(app, Scaffold(body: ChatView(chat: chat, onOpen: opened.add, onClose: () {}))));
  await settle(tester);
  return (app, chat, opened);
}

Future<void> submit(WidgetTester tester, String text) async {
  await tester.enterText(find.byType(TextField), text);
  await tester.pump();
  await tester.tap(find.byIcon(Icons.arrow_upward));
  await settle(tester);
}

void main() {
  setUpAll(loadFonts);

  testWidgets('comandos: /model, /effort e /plan mudam as opções e não vão para o hub', (tester) async {
    final hub = demoHub()..on('chat.send', (p, emit) => {'session_id': 's1', 'text': 'ok', 'is_error': false});
    final (app, _, _) = await openChat(tester, hub, 's1');

    await submit(tester, '/model opus');
    await submit(tester, '/effort high');
    await submit(tester, '/plan');
    expect(hub.sent('chat.send'), isEmpty);
    expect(app.settings.options.model, 'opus');
    expect(app.settings.options.effort, 'high');
    expect(app.settings.options.mode, 'plan');
    expect(find.text('Plan · opus · high'), findsOneWidget);

    await submit(tester, '/effort enorme');
    expect(app.settings.options.effort, 'high', reason: 'um esforço que não existe não entra');
    expect(find.textContaining('Esforço inválido'), findsOneWidget);
    await tester.pump(const Duration(seconds: 7)); // o aviso de erro sai sozinho ao fim de 6 s
    await tester.pumpAndSettle();

    // O pedido seguinte leva as escolhas.
    await submit(tester, 'planeia isto');
    final sent = hub.sent('chat.send').single;
    expect(sent['mode'], 'plan');
    expect(sent['model'], 'opus');
    expect(sent['effort'], 'high');

    // Um comando que não é da app segue para o modelo tal como está.
    await submit(tester, '/compact');
    expect(hub.sent('chat.send').last['prompt'], '/compact');
  });

  testWidgets('só leitura: o pedido lê a memória mas não a altera', (tester) async {
    final hub = demoHub()..on('chat.send', (p, emit) => {'session_id': 's1', 'text': 'ok', 'is_error': false});
    await openChat(tester, hub, 's1');
    await submit(tester, '/readonly');
    await submit(tester, 'o que sabes?');
    final sent = hub.sent('chat.send').single;
    expect(sent['memory'], 'read');
    expect(sent['mode'], 'bypassPermissions');
  });

  testWidgets('/new e bifurcar abrem outra conversa; a bifurcação diz que a original fica', (tester) async {
    final hub = demoHub();
    final (_, chat, opened) = await openChat(tester, hub, 's1');
    await submit(tester, '/new');
    expect(opened.single.isNew, true);
    expect(opened.single.forkOf, '');

    await tester.tap(find.byTooltip('Mais'));
    await settle(tester);
    await tester.tap(find.text('Bifurcar'));
    await settle(tester);
    expect(opened.last.forkOf, chat.key);
    expect(opened.last.isNew, true);
  });

  testWidgets('opções: folha com modo, modelo e esforço; com o Codex ligado mostra o motor', (tester) async {
    final hub = demoHub();
    final (app, _, _) = await openChat(tester, hub, 's1');
    await tester.tap(find.byIcon(Icons.tune));
    await settle(tester);
    expect(find.text('Motor (fixo nesta conversa)'), findsOneWidget);
    await tester.tap(find.widgetWithText(ChoiceChip, 'Só leitura'));
    await settle(tester);
    await tester.tap(find.widgetWithText(ChoiceChip, 'sonnet'));
    await settle(tester);
    expect(app.settings.options.mode, 'readonly');
    expect(app.settings.options.model, 'sonnet');
    expect(optionsSummary(app.settings.options, codex: false), 'Só leitura · sonnet');
  });

  testWidgets('Codex: sem controlo remoto nem bifurcar, e o que se escreve a meio fica na fila', (tester) async {
    final hub = demoHub();
    final end = Completer<void>();
    hub.on('chat.send', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's4', 'turn': 't9'});
      await end.future;
      return {'session_id': 's4', 'text': 'feito', 'is_error': false};
    });
    final (_, chat, opened) = await openChat(tester, hub, 's4');
    expect(find.textContaining('Esta conversa é com o Codex CLI'), findsOneWidget);
    expect(find.byTooltip('Ligar o controlo remoto (claude.ai)'), findsNothing);
    await submit(tester, '/fork');
    expect(opened, isEmpty, reason: 'o Codex não bifurca');
    expect(find.text('Esta conversa não pode ser bifurcada agora.'), findsOneWidget);
    await tester.pump(const Duration(seconds: 7)); // o aviso sai sozinho
    await tester.pumpAndSettle();

    await submit(tester, 'primeiro');
    await submit(tester, 'segundo');
    await submit(tester, 'terceiro');
    expect(hub.sent('chat.send').length, 1);
    expect(hub.sent('chat.inject'), isEmpty, reason: 'o Codex não aceita mensagens a meio');
    expect(find.text('A seguir'), findsOneWidget);
    expect(find.text('Na fila'), findsOneWidget);

    await tester.tap(find.byTooltip('Tirar da fila').first);
    await settle(tester);
    expect(chat.queue.single.prompt, 'terceiro');
    end.complete();
    await settle(tester);
  });

  testWidgets('controlo remoto: liga com as opções, mostra o aviso e desliga com confirmação', (tester) async {
    final hub = demoHub();
    final watch = Completer<dynamic>();
    hub.on('remote.set', (p, _) => {'url': p['enabled'] == true ? 'https://claude.ai/code/session_x' : ''});
    hub.on('remote.watch', (p, emit) => watch.future);
    final (_, chat, _) = await openChat(tester, hub, 's1');

    await tester.tap(find.byTooltip('Ligar o controlo remoto (claude.ai)'));
    await settle(tester);
    expect(hub.sent('remote.set').single, {'session': 's1', 'enabled': true, 'mode': 'bypassPermissions'});
    expect(chat.remoteUrl, 'https://claude.ai/code/session_x');
    expect(find.textContaining('Controlo remoto ligado: a conversa está aberta no claude.ai.'), findsOneWidget);
    expect(hub.sent('remote.watch').single, {'session': 's1'});

    await tester.tap(find.byTooltip('Desligar o controlo remoto'));
    await settle(tester);
    expect(find.text('Desligar o controlo remoto?'), findsOneWidget);
    await tester.tap(find.widgetWithText(FilledButton, 'Desligar'));
    await settle(tester);
    expect(hub.sent('remote.set').last, {'session': 's1', 'enabled': false});
    expect(chat.remoteUrl, '');
  });

  testWidgets('controlo remoto a meio de um pedido: fica marcado, desmarca-se e liga no fim', (tester) async {
    ChatStore.laterLook = const Duration(milliseconds: 10);
    addTearDown(() => ChatStore.laterLook = const Duration(seconds: 2));
    final hub = demoHub();
    final end = Completer<void>();
    Map<String, dynamic>? later;
    var live = false;
    hub.on('hub.info', (p, _) => {'version': 't', 'features': <String>['attach.watch', 'remote.later']});
    hub.on('chat.send', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't9'});
      await end.future;
      return {'session_id': 's1', 'text': 'feito', 'is_error': false};
    });
    hub.on('remote.set', (p, _) {
      later = p['enabled'] == true ? {} : null;
      return p['enabled'] == true ? {'enabled': false, 'later': true} : {'enabled': false};
    });
    hub.on('remote.watch', (p, emit) => Completer<dynamic>().future);
    final (app, chat, _) = await openChat(tester, hub, 's1');
    final project = chat.project;
    hub.on('session.list', (p, _) => [
          {
            'id': 's1',
            'project': project,
            'title': 'Conversa',
            if (later != null) 'remote_later': later,
            if (live) 'remote': {'url': 'https://claude.ai/code/session_x'},
          }
        ]);
    await submit(tester, 'trabalho longo');
    expect(chat.busy, isTrue);

    await tester.tap(find.byTooltip('Ligar o controlo remoto quando o pedido acabar'));
    await settle(tester);
    expect(hub.sent('remote.set').single['when_done'], true);
    expect(chat.remoteLater, isTrue);
    expect(chat.remoteUrl, '');
    expect(find.textContaining('liga-se sozinho quando este pedido acabar'), findsOneWidget);

    await tester.tap(find.byTooltip('Já não ligar o controlo remoto no fim do pedido'));
    await settle(tester);
    expect(hub.sent('remote.set').last, {'session': 's1', 'enabled': false});
    expect(chat.remoteLater, isFalse);

    await tester.tap(find.byTooltip('Ligar o controlo remoto quando o pedido acabar'));
    await settle(tester);
    end.complete();
    await tester.pump(const Duration(milliseconds: 5));
    expect(chat.remoteUrl, '');
    live = true;
    later = null;
    for (var i = 0; i < 10; i++) {
      await tester.pump(const Duration(milliseconds: 20));
    }
    expect(chat.remoteUrl, 'https://claude.ai/code/session_x');
    expect(chat.remoteLater, isFalse);
    expect(find.byTooltip('Desligar o controlo remoto'), findsOneWidget);

    // Não ligou: a conversa diz porquê.
    chat.remoteUrl = '';
    live = false;
    later = {'error': 'sem sessão no claude.ai'};
    await app.refreshSessions(project);
    await settle(tester);
    expect(find.textContaining('não ligou: sem sessão no claude.ai'), findsOneWidget);
  });

  testWidgets('controlo remoto a meio de um pedido: num hub antigo o botão espera', (tester) async {
    final hub = demoHub();
    final end = Completer<void>();
    hub.on('chat.send', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't9'});
      await end.future;
      return {'session_id': 's1', 'text': 'feito', 'is_error': false};
    });
    await openChat(tester, hub, 's1');
    await submit(tester, 'trabalho longo');
    await tester.tap(find.byTooltip('Ligar o controlo remoto (claude.ai)'), warnIfMissed: false);
    await settle(tester);
    expect(hub.sent('remote.set'), isEmpty);
    end.complete();
    await settle(tester);
  });

  // Sem a máquina, o processo vivo ficava com as ferramentas do tablet: nenhumas.
  testWidgets('controlo remoto: leva a máquina da conversa, com escrita só no modo que a tem', (tester) async {
    final hub = demoHub();
    hub.on('hub.info', (p, _) => {'version': 't', 'features': <String>['attach.watch', 'machines']});
    hub.on('remote.set', (p, _) => {'url': p['enabled'] == true ? 'https://claude.ai/code/session_x' : ''});
    hub.on('remote.watch', (p, emit) => Completer<dynamic>().future);
    final (app, chat, _) = await openChat(tester, hub, 's1');
    chat.machine = 'maq-ws-00001';
    await app.chats.toggleRemote(chat);
    await settle(tester);
    expect(hub.sent('remote.set').last,
        {'session': 's1', 'enabled': true, 'mode': 'bypassPermissions', 'machine': 'maq-ws-00001', 'machine_write': true});

    await app.chats.toggleRemote(chat);
    app.settings.options.mode = 'readonly';
    await app.chats.toggleRemote(chat);
    await settle(tester);
    expect(hub.sent('remote.set').last,
        {'session': 's1', 'enabled': true, 'mode': 'bypassPermissions', 'memory': 'read', 'machine': 'maq-ws-00001'});
  });

  testWidgets('controlo remoto já ligado noutro dispositivo: aparece ligado e nunca se volta a ligar', (tester) async {
    final hub = demoHub();
    hub.on('remote.set', (p, _) => fail('remote.set não pode ser chamado: ${p['enabled']}'));
    hub.on('remote.watch', (p, emit) => Completer<dynamic>().future);
    // s3 já vem do hub com o controlo remoto ligado.
    final (_, chat, _) = await openChat(tester, hub, 's3');
    expect(chat.remoteUrl, 'https://claude.ai/code/session_abc');
    expect(find.byTooltip('Desligar o controlo remoto'), findsOneWidget);
    expect(hub.sent('remote.watch').single, {'session': 's3'});
  });

  // Abrir uma conversa em controlo remoto com um pedido a correr: o aviso de
  // «ocupada» chega antes do histórico, e as mensagens anteriores não se perdem.
  testWidgets('controlo remoto com um pedido a correr: as mensagens anteriores aparecem na mesma', (tester) async {
    final hub = demoHub();
    final history = Completer<dynamic>();
    hub.on('session.history', (p, _) => history.future);
    hub.on('remote.set', (p, _) => fail('remote.set não pode ser chamado'));
    hub.on('remote.watch', (p, emit) {
      emit({'type': 'compilot_remote', 'state': 'on', 'url': 'https://claude.ai/code/session_abc', 'busy': true});
      emit(delta('a meio da resposta'));
      return Completer<dynamic>().future;
    });
    final (_, chat, _) = await openChat(tester, hub, 's3');
    expect(chat.busy, true);
    expect(chat.msgs.map((m) => m.text).toList(), ['a meio da resposta']);

    history.complete([
      {'role': 'user', 'text': 'pergunta antiga'},
      {'role': 'assistant', 'text': 'resposta antiga'},
      {'role': 'user', 'text': 'pergunta em curso'},
    ]);
    await settle(tester);
    expect(chat.msgs.map((m) => m.text).toList(),
        ['pergunta antiga', 'resposta antiga', 'pergunta em curso', 'a meio da resposta']);
    expect(find.text('resposta antiga'), findsOneWidget);
    expect(chat.busy, true, reason: 'o pedido continua a ser acompanhado');
    expect(hub.sent('session.history').length, 1);
  });

  // O mesmo com um pedido escrito no claude.ai enquanto o histórico vinha a
  // caminho: se o hub já o incluiu, não aparece duas vezes.
  testWidgets('controlo remoto: um pedido que chega com o histórico a caminho não aparece a dobrar', (tester) async {
    final hub = demoHub();
    final history = Completer<dynamic>();
    void Function(Map<String, dynamic>)? send;
    hub.on('session.history', (p, _) => history.future);
    hub.on('remote.watch', (p, emit) {
      send = emit;
      return Completer<dynamic>().future;
    });
    final (_, chat, _) = await openChat(tester, hub, 's3');
    send!({
      'type': 'user',
      'isReplay': true,
      'message': {
        'role': 'user',
        'content': [
          {'type': 'text', 'text': 'continua'}
        ]
      }
    });
    send!(delta('a continuar'));
    await settle(tester);
    expect(chat.msgs.map((m) => m.text).toList(), ['continua', 'a continuar']);

    history.complete([
      {'role': 'user', 'text': 'continua'},
      {'role': 'assistant', 'text': 'feito o primeiro passo'},
      {'role': 'user', 'text': 'continua'},
      {'role': 'assistant', 'text': 'a cont'},
    ]);
    await settle(tester);
    expect(chat.msgs.map((m) => m.text).toList(), ['continua', 'feito o primeiro passo', 'continua', 'a continuar']);
  });

  // Escrever logo ao abrir, antes de o histórico chegar: o que veio antes entra por cima.
  testWidgets('um pedido feito antes de o histórico chegar não o deita fora', (tester) async {
    final hub = demoHub();
    final history = Completer<dynamic>();
    final answer = Completer<dynamic>();
    hub.on('session.history', (p, _) => history.future);
    hub.on('chat.send', (p, emit) {
      emit(delta('a pensar'));
      return answer.future;
    });
    final (_, chat, _) = await openChat(tester, hub, 's1');
    await submit(tester, 'e agora?');
    expect(chat.msgs.map((m) => m.text).toList(), ['e agora?', 'a pensar']);
    history.complete([
      {'role': 'user', 'text': 'primeira pergunta'},
      {'role': 'assistant', 'text': 'primeira resposta'},
    ]);
    await settle(tester);
    expect(chat.msgs.map((m) => m.text).toList(), ['primeira pergunta', 'primeira resposta', 'e agora?', 'a pensar']);
    answer.complete({'session_id': 's1', 'text': 'a pensar', 'is_error': false});
    await settle(tester);
    expect(chat.msgs.map((m) => m.text).toList(), ['primeira pergunta', 'primeira resposta', 'e agora?', 'a pensar']);
    expect(hub.sent('session.history').length, 1, reason: 'o histórico já entrou: não se lê outra vez no fim');
  });

  // O pedido escrito no claude.ai ainda não está no histórico que o hub deu:
  // a última pergunta de lá é outra, e fica.
  testWidgets('controlo remoto: o histórico que ainda não tem o pedido em curso entra inteiro', (tester) async {
    final hub = demoHub();
    final history = Completer<dynamic>();
    void Function(Map<String, dynamic>)? send;
    hub.on('session.history', (p, _) => history.future);
    hub.on('remote.watch', (p, emit) {
      send = emit;
      return Completer<dynamic>().future;
    });
    final (_, chat, _) = await openChat(tester, hub, 's3');
    send!({
      'type': 'user',
      'isReplay': true,
      'message': {
        'role': 'user',
        'content': [
          {'type': 'text', 'text': 'e agora o segundo passo'}
        ]
      }
    });
    await settle(tester);
    history.complete([
      {'role': 'user', 'text': 'faz o primeiro passo'},
      {'role': 'assistant', 'text': 'feito'},
    ]);
    await settle(tester);
    expect(chat.msgs.where((m) => !m.isEmpty).map((m) => m.text).toList(),
        ['faz o primeiro passo', 'feito', 'e agora o segundo passo', '']);
  });

  // A pergunta feita aqui pode ser igual à última do histórico («continua»):
  // essa já lá estava, não é a deste pedido.
  testWidgets('um pedido igual à última pergunta do histórico não corta o histórico', (tester) async {
    final hub = demoHub();
    final history = Completer<dynamic>();
    hub.on('session.history', (p, _) => history.future);
    hub.on('chat.send', (p, emit) {
      emit(delta('a continuar'));
      return Completer<dynamic>().future;
    });
    final (_, chat, _) = await openChat(tester, hub, 's1');
    await submit(tester, 'continua');
    history.complete([
      {'role': 'user', 'text': 'continua'},
      {'role': 'assistant', 'text': 'feito o primeiro passo'},
      {'role': 'user', 'text': 'continua'},
    ]);
    await settle(tester);
    expect(chat.msgs.map((m) => m.text).toList(),
        ['continua', 'feito o primeiro passo', 'continua', 'continua', 'a continuar']);
  });

  // O histórico falhou com um pedido do controlo remoto a correr: «Recarregar»
  // vai buscá-lo sem tirar do ecrã o que está a chegar; depois de lido, com o
  // pedido a correr, não se pede outra vez.
  testWidgets('histórico falhado a meio de um pedido: recarregar põe o que faltava por cima', (tester) async {
    final hub = demoHub();
    var fail = true;
    hub.on('session.history', (p, _) {
      if (fail) throw AgentException('sem rede');
      return [
        {'role': 'user', 'text': 'pergunta antiga'},
        {'role': 'assistant', 'text': 'resposta antiga'},
      ];
    });
    hub.on('remote.watch', (p, emit) {
      emit({'type': 'compilot_remote', 'state': 'on', 'url': 'https://claude.ai/code/session_abc', 'busy': true});
      emit(delta('a meio'));
      return Completer<dynamic>().future;
    });
    final (app, chat, _) = await openChat(tester, hub, 's3');
    expect(chat.msgs.map((m) => m.text).toList(), ['a meio']);
    expect(chat.historyRead, false);

    fail = false;
    await tester.runAsync(() => app.chats.loadHistory(chat));
    await settle(tester);
    expect(chat.msgs.map((m) => m.text).toList(), ['pergunta antiga', 'resposta antiga', 'a meio']);
    expect(chat.busy, true);
    expect(chat.historyRead, true);
    final asked = hub.sent('session.history').length;
    await tester.runAsync(() => app.chats.loadHistory(chat));
    expect(hub.sent('session.history').length, asked, reason: 'com o pedido a correr e o histórico lido, fica como está');
    expect(chat.msgs.length, 3);
  });

  testWidgets('controlo remoto ligado há segundos noutro dispositivo: a app pergunta primeiro e só acompanha',
      (tester) async {
    final hub = demoHub();
    final sessions = hub.handlers['session.list']!;
    var remoteElsewhere = false;
    hub.on('session.list', (p, emit) async {
      final list = await sessions(p, emit) as List?;
      if (list == null || !remoteElsewhere) return list;
      return [
        for (final s in list)
          if ((s as Map)['id'] == 's1') {...s, 'remote': {'url': 'https://claude.ai/code/do_pc'}} else s,
      ];
    });
    hub.on('remote.set', (p, _) => fail('ia relançar o processo do computador'));
    hub.on('remote.watch', (p, emit) => Completer<dynamic>().future);
    final (_, chat, _) = await openChat(tester, hub, 's1');
    expect(chat.remoteUrl, '');

    remoteElsewhere = true; // o computador ligou-o; a lista da app ainda não sabe
    await tester.tap(find.byTooltip('Ligar o controlo remoto (claude.ai)'));
    await settle(tester);
    expect(chat.remoteUrl, 'https://claude.ai/code/do_pc');
    expect(hub.sent('remote.watch').single, {'session': 's1'});
    expect(find.textContaining('já estava ligado noutro dispositivo'), findsOneWidget);
  });

  testWidgets('abrir uma conversa pergunta ao hub: um pedido acabado de começar noutro dispositivo é só acompanhado',
      (tester) async {
    final hub = demoHub();
    final sessions = hub.handlers['session.list']!;
    var running = false;
    hub.on('session.list', (p, emit) async {
      final list = await sessions(p, emit) as List?;
      if (list == null || !running) return list;
      return [
        for (final s in list)
          if ((s as Map)['id'] == 's1')
            {...s, 'running': {'turn': 't-pc', 'prompt': 'do computador', 'started': '2026-12-20T10:00:00Z'}}
          else
            s,
      ];
    });
    hub.on('chat.attach', (p, emit) {
      emit(delta('a trabalhar'));
      return Completer<dynamic>().future;
    });
    setSurface(tester, phone);
    final app = (await tester.runAsync(() => openApp(hub)))!;
    final chat = app.chats.forSession(app.session('s1')!);
    running = true; // começou no computador depois de a app ter lido a lista
    await tester.pumpWidget(host(app, Scaffold(body: ChatView(chat: chat, onOpen: (_) {}, onClose: () {}))));
    await settle(tester);

    expect(hub.sent('chat.attach').single, {'session': 's1', 'turn': 't-pc', 'from': 0, 'watch': true});
    expect(find.text('A acompanhar um pedido feito noutro dispositivo.'), findsOneWidget);
    expect(chat.msgs.last.text, 'a trabalhar');
    expect(chat.msgs[chat.msgs.length - 2].text, 'do computador');
    expect(hub.sent('chat.send'), isEmpty);
  });

  testWidgets('cabeçalho: uso das contas e da conversa, e o coworking com quem está ligado', (tester) async {
    final hub = demoHub();
    await openChat(tester, hub, 's1');
    expect(find.text('Claude 5 h 42% · semana 17%', findRichText: true), findsOneWidget);
    expect(find.textContaining('Conversa 45k / 200k (23%)'), findsOneWidget);
    expect(find.byTooltip('Coworking'), findsOneWidget);
    expect(find.descendant(of: find.byType(Badge), matching: find.text('1')), findsOneWidget);
  });
}
