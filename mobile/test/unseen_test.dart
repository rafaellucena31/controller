// Respostas por ver: a conversa cujo pedido acabou sem estar no ecrã fica com
// um ponto verde, que sobe ao projeto e à área das conversas, e sai quando a
// conversa se abre.
import 'dart:async';

import 'package:compilot_mobile/main.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/chat_store.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/conversations.dart';
import 'package:compilot_mobile/ui/shell.dart';
import 'package:compilot_mobile/ui/theme.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'chat_view_test.dart' show settle;
import 'fake_hub.dart';
import 'multi_machine_test.dart' show shot;
import 'shots_helpers.dart';

/// Dois projetos, com uma conversa em cada um; [running] diz quais correm.
FakeHub _hub({Set<String>? running}) {
  final run = running ?? <String>{};
  return FakeHub()
    ..on('project.list', (p, _) => [
          {'id': 'p1', 'name': 'Controller'},
          {'id': 'p2', 'name': 'ArchiPAD'},
        ])
    ..on('session.list', (p, _) => [
          for (final (id, project, title) in [('s1', 'p1', 'Relay'), ('s2', 'p1', 'Testes'), ('s9', 'p2', 'Plantas')])
            if (project == p['project'])
              {
                'id': id,
                'project': project,
                'title': title,
                if (run.contains(id)) 'running': {'turn': 't-$id', 'prompt': 'trabalho'}
              }
        ])
    ..on('session.history', (p, _) => <dynamic>[]);
}

/// Um pedido que só acaba quando o teste quiser.
Completer<dynamic> _slowSend(FakeHub hub) {
  final done = Completer<dynamic>();
  hub.on('chat.send', (p, emit) {
    emit(delta('a pensar'));
    return done.future;
  });
  return done;
}

const _answer = {'session_id': 's1', 'text': 'feito', 'is_error': false};

void main() {
  setUpAll(loadFonts);

  test('o pedido acaba com a conversa fora do ecrã: fica por ver, e sobe ao projeto', () async {
    final hub = _hub();
    final done = _slowSend(hub);
    final app = await openApp(hub);
    final chat = app.chats.forSession(app.session('s1')!);
    app.chats.send(chat, 'faz isto');
    await pump();
    expect(app.chats.isUnseen('s1'), false, reason: 'ainda está a correr');

    done.complete(_answer);
    await pump(10);
    expect(chat.busy, false);
    expect(app.chats.isUnseen('s1'), true);
    expect(app.chats.isUnseen('s2'), false);
    expect(app.chats.unseenIn('p1'), 1);
    expect(app.chats.unseenIn('p2'), 0);
    expect(app.chats.unseenCount, 1);
    // Guardado com a ligação: sobrevive a fechar a app.
    expect(app.profile!.toJson()['unseen'], ['s1']);

    // Abrir a conversa é vê-la.
    var told = 0;
    app.addListener(() => told++);
    await app.chats.show(chat);
    expect(app.chats.isUnseen('s1'), false);
    expect(app.chats.unseenCount, 0);
    expect(told, greaterThan(0), reason: 'a lista tem de se redesenhar');
    expect(app.profile!.toJson().containsKey('unseen'), false);
  });

  test('com a conversa no ecrã e a app à frente, a resposta está vista; com a app atrás, não', () async {
    final hub = _hub();
    var done = _slowSend(hub);
    final app = await openApp(hub);
    final chat = app.chats.forSession(app.session('s1')!);
    await app.chats.show(chat);
    app.chats.send(chat, 'um');
    await pump();
    done.complete(_answer);
    await pump(10);
    expect(app.chats.isUnseen('s1'), false);

    // O tablet com o ecrã desligado: a conversa está aberta mas ninguém a vê.
    done = _slowSend(hub);
    app.chats.send(chat, 'dois');
    await pump();
    app.chats.foreground = false;
    done.complete(_answer);
    await pump(10);
    expect(app.chats.isUnseen('s1'), true);
    app.chats.foreground = true; // voltou-se à app, com a conversa à frente
    expect(app.chats.isUnseen('s1'), false);

    // Com a app atrás, abrir (a app reabre a conversa sozinha) não é ver.
    app.chats.hide(chat);
    done = _slowSend(hub);
    app.chats.send(chat, 'três');
    await pump();
    app.chats.foreground = false;
    done.complete(_answer);
    await pump(10);
    await app.chats.show(chat);
    expect(app.chats.isUnseen('s1'), true);
    app.chats.foreground = true;
    expect(app.chats.isUnseen('s1'), false);
  });

  test('pedido feito noutro dispositivo: viu-se a correr na lista e, quando acaba, fica por ver', () async {
    final running = {'s9'};
    final hub = _hub(running: running);
    final app = await openApp(hub);
    expect(app.chats.unseenCount, 0);
    expect(app.profile!.awaiting, {'s9'});

    await app.refreshSessions('p2');
    expect(app.chats.isUnseen('s9'), false, reason: 'continua a correr');

    running.clear();
    var told = 0;
    app.addListener(() => told++);
    await app.refreshSessions('p2');
    expect(app.chats.isUnseen('s9'), true);
    expect(app.chats.unseenIn('p2'), 1);
    expect(app.profile!.awaiting, isEmpty);
    expect(told, greaterThanOrEqualTo(2), reason: 'a lista chegou, e depois a marca');

    // Uma conversa que nunca se viu a correr não ganha marca só por estar na lista.
    await app.refreshSessions('p1');
    expect(app.chats.unseenIn('p1'), 0);
    // E a mesma lista outra vez não a marca de novo depois de vista.
    await app.chats.show(app.chats.forSession(app.session('s9')!));
    await app.refreshSessions('p2');
    expect(app.chats.isUnseen('s9'), false);
  });

  test('a app esteve fechada enquanto o pedido corria: ao voltar, a resposta está por ver', () async {
    final store = MemoryStore();
    final profile = Profile(id: 'x', mode: 'direct', hubAddr: 'h:1', awaiting: {'s2'}, unseen: {'s9'});
    final back = Profile.fromJson(profile.toJson());
    expect(back.awaiting, {'s2'});
    expect(back.unseen, {'s9'});

    final hub = _hub();
    final settings = AppSettings(prefs: store, secrets: MemoryStore());
    final app = AppState(settings: settings, startCore: (_) async => hub);
    await app.open(back, password: 'pw');
    await pump(10);
    expect(app.chats.isUnseen('s2'), true, reason: 'corria quando a app fechou, e já não corre');
    expect(app.chats.isUnseen('s9'), true, reason: 'já estava por ver');
    expect(app.chats.unseenCount, 2);
  });

  test('a conversa a correr que a app acompanha não fica por ver antes de acabar', () async {
    final running = {'s1'};
    final hub = _hub(running: running);
    final done = _slowSend(hub);
    final app = await openApp(hub);
    final chat = app.chats.forSession(app.session('s2')!);
    app.chats.send(chat, 'faz');
    await pump();
    expect(chat.busy, true);
    // A lista ainda não diz que corre (o hub atrasou-se): não é o fim do pedido.
    app.profile!.awaiting.add('s2');
    await app.refreshSessions('p1');
    expect(app.chats.isUnseen('s2'), false);
    done.complete({'session_id': 's2', 'text': 'feito', 'is_error': false});
    await pump(10);
    expect(app.chats.isUnseen('s2'), true);
  });

  test('a conversa que estava aberta quando o pedido de outro lado acabou está vista', () async {
    final hub = _hub();
    final app = await openApp(hub);
    final chat = app.chats.forSession(app.session('s1')!);
    await app.chats.show(chat);
    app.profile!.awaiting.add('s1'); // viu-se a correr, e a app não o acompanhou
    await app.refreshSessions('p1');
    expect(app.chats.isUnseen('s1'), false);
    expect(app.profile!.awaiting, isEmpty);
  });

  testWidgets('a app atrás (ou o ecrã desligado) deixa de contar como «à frente»', (tester) async {
    final hub = _hub();
    final app = (await tester.runAsync(() => openApp(hub)))!;
    await tester.pumpWidget(CompilotApp(state: app));
    await settle(tester);
    expect(app.chats.foreground, true);
    for (final s in [AppLifecycleState.inactive, AppLifecycleState.hidden, AppLifecycleState.paused]) {
      tester.binding.handleAppLifecycleStateChanged(s);
      expect(app.chats.foreground, false, reason: '$s');
    }
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    expect(app.chats.foreground, true);
    await settle(tester);
  });

  test('apagar a conversa tira a marca; e não se guardam marcas sem fim', () async {
    final hub = _hub()..on('session.delete', (p, _) => {'ok': true});
    final app = await openApp(hub);
    app.profile!.unseen.addAll({'s1', 's9'});
    app.profile!.awaiting.add('s1');
    await app.deleteSession(app.session('s1')!);
    expect(app.profile!.unseen, {'s9'});
    expect(app.profile!.awaiting, isEmpty);

    // Conversas apagadas noutro dispositivo nunca se abrem: as mais antigas saem.
    app.profile!.unseen
      ..clear()
      ..addAll([for (var i = 0; i < ChatStore.unseenCap; i++) 'velha-$i']);
    final done = _slowSend(hub);
    final chat = app.chats.forSession(app.session('s2')!);
    app.chats.send(chat, 'faz');
    await pump();
    done.complete({'session_id': 's2', 'text': 'feito', 'is_error': false});
    await pump(10);
    expect(app.profile!.unseen.length, ChatStore.unseenCap);
    expect(app.profile!.unseen.contains('velha-0'), false);
    expect(app.profile!.unseen.contains('velha-1'), true);
    expect(app.chats.isUnseen('s2'), true);
  });

  test('«1 resposta por ver», «3 respostas por ver»', () {
    expect(unseenText(1), '1 resposta por ver');
    expect(unseenText(3), '3 respostas por ver');
  });

  testWidgets('tablet: ponto verde na conversa, conta na calha, e sai ao abrir', (tester) async {
    setSurface(tester, tablet);
    final hub = _hub();
    final app = (await tester.runAsync(() => openApp(hub)))!;
    app.profile!.unseen.add('s2');
    await tester.pumpWidget(host(app, const Shell()));
    await settle(tester);

    final dot = find.byTooltip('Resposta por ver');
    expect(dot, findsOneWidget);
    // O ponto está na linha da conversa certa, antes do título, e é verde.
    final row = find.ancestor(of: find.text('Testes'), matching: find.byType(ListTile));
    expect(find.descendant(of: row, matching: dot), findsOneWidget);
    expect(tester.getCenter(dot).dx, lessThan(tester.getTopLeft(find.text('Testes')).dx));
    final box = tester.widget<Container>(find.descendant(of: dot, matching: find.byType(Container)));
    expect((box.decoration! as BoxDecoration).color, Palette.of(tester.element(dot)).ok);
    expect(tester.widget<Text>(find.text('Testes')).style?.fontWeight, FontWeight.w600);
    expect(tester.widget<Text>(find.text('Relay')).style?.fontWeight, isNull);

    // Na calha, «Concluídas» leva a conta, a verde.
    final rail = find.byType(NavigationRail);
    final badge = tester.widget<Badge>(find.descendant(of: rail, matching: find.byType(Badge)).first);
    expect((badge.label! as Text).data, '1');
    expect(badge.backgroundColor, (box.decoration! as BoxDecoration).color);
    // Nada por ver noutros projetos: o cabeçalho do projeto não leva ponto.
    expect(find.byTooltip('Há respostas por ver noutros projetos'), findsNothing);
    await shot(tester, 'tablet_unseen');

    await tester.tap(find.text('Testes'));
    await settle(tester);
    expect(find.byType(ChatView), findsOneWidget);
    expect(dot, findsNothing);
    expect(find.descendant(of: rail, matching: find.byType(Badge)), findsNothing);
    expect(app.profile!.unseen, isEmpty);
  });

  testWidgets('a resposta por ver noutro projeto sobe ao cabeçalho e à folha dos projetos', (tester) async {
    setSurface(tester, phone);
    final hub = _hub();
    final app = (await tester.runAsync(() => openApp(hub)))!;
    app.profile!.unseen.addAll({'s9'});
    await tester.pumpWidget(host(app, const Shell()));
    await settle(tester);
    expect(app.currentProject, 'p1');
    expect(find.byTooltip('Resposta por ver'), findsNothing, reason: 'nenhuma das conversas à vista');
    final up = find.byTooltip('Há respostas por ver noutros projetos');
    expect(up, findsOneWidget);
    final count = tester.widget<Badge>(find.descendant(of: up, matching: find.byType(Badge)));
    expect((count.label! as Text).data, '1');
    expect(count.backgroundColor, Palette.of(tester.element(up)).ok);
    // No telemóvel é a barra de baixo («Concluídas») que leva a conta.
    final bar = find.byType(NavigationBar);
    final total = tester.widget<Badge>(find.descendant(of: bar, matching: find.byType(Badge)).first);
    expect((total.label! as Text).data, '1');
    expect(total.backgroundColor, Palette.of(tester.element(up)).ok);

    await tester.tap(find.text('Controller'));
    await tester.pumpAndSettle();
    final other = find.ancestor(of: find.text('ArchiPAD'), matching: find.byType(ListTile));
    expect(find.descendant(of: other, matching: find.byTooltip('Resposta por ver')), findsOneWidget);
    expect(find.textContaining('1 resposta por ver', findRichText: true), findsOneWidget);
    expect(find.textContaining('respostas por ver', findRichText: true), findsNothing, reason: 'só no projeto que as tem');
    await shot(tester, 'phone_unseen_projects');
    final mine = find.ancestor(of: find.text('Controller').last, matching: find.byType(ListTile));
    expect(find.descendant(of: mine, matching: find.byTooltip('Resposta por ver')), findsNothing);

    // Escolher o projeto mostra a conversa com o ponto; o do cabeçalho sai.
    await tester.tap(find.text('ArchiPAD'));
    await settle(tester);
    expect(find.byTooltip('Há respostas por ver noutros projetos'), findsNothing);
    final row = find.ancestor(of: find.text('Plantas'), matching: find.byType(ListTile));
    expect(find.descendant(of: row, matching: find.byTooltip('Resposta por ver')), findsOneWidget);
  });
}
