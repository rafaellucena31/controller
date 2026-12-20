// A conversa no ecrã: comandos do compositor, opções, fila, bifurcar e o
// controlo remoto (que nunca se liga por cima de um que já está ligado).
import 'dart:async';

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
    expect(find.text('Claude 42%'), findsOneWidget);
    expect(find.textContaining('Conversa 45k / 200k (23%)'), findsOneWidget);
    expect(find.byTooltip('Coworking'), findsOneWidget);
    expect(find.descendant(of: find.byType(Badge), matching: find.text('1')), findsOneWidget);
  });
}
