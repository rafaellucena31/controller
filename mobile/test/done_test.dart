// A área «Concluídas»: as respostas por ver das duas empresas, com o princípio
// da resposta, uma caixa para continuar dali e «Abrir»; a notificação do
// sistema e o som; a conta que desce ao abrir a conversa ou ao responder-lhe.
import 'dart:async';
import 'dart:io';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/done/done_panel.dart';
import 'package:compilot_mobile/ui/shell.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';
import 'multi_machine_test.dart' hide main;
import 'shots_helpers.dart';

/// O turn.watch dos dois hubs de faz-de-conta: a mesma lista para as duas
/// ligações (é o mesmo hub), que o teste muda com [push].
class Feed {
  final _emit = <FakeHub, void Function(dynamic)>{};
  List<Json> list = [];

  Feed(TwoCompanies t) {
    for (final hub in [t.a, t.b]) {
      hub
        ..on('hub.info', (p, _) => {
              'version': 't',
              'features': <String>['attach.watch', 'machines', 'turn.done']
            })
        ..onRaw('turn.watch', (p, emit) {
          _emit[hub] = emit;
          emit(list);
          return Completer<dynamic>().future;
        });
    }
  }

  Future<void> push(List<Json> l) async {
    list = l;
    for (final e in _emit.values.toList()) {
      e(l);
    }
    await pump(5);
  }
}

Json done(
  String inst,
  String session, {
  String project = 'q1',
  String projectName = 'Whitestar',
  String machine = wsId,
  String title = '[WS] Migração',
  String turn = 't1',
  DateTime? ended,
  bool error = false,
  String summary = 'Criei a migração 0042 e corri os testes.',
  String question = 'Faço o commit?',
}) =>
    {
      'instance': inst,
      'project': project,
      'project_name': projectName,
      'session': session,
      'turn': turn,
      'machine': machine,
      'title': title,
      'ended': (ended ?? DateTime.now()).toUtc().toIso8601String(),
      if (error) 'error': true,
      'summary': summary,
      'question': question,
    };

FakeDevice device() => FakeDevice(Directory.systemTemp);

/// Deixa aparecer o aviso (SnackBar) sem esperar que tudo pare.
Future<void> notice(WidgetTester tester) async {
  await tester.pump();
  await tester.pump(const Duration(milliseconds: 800));
}

Finder inPanel(Finder f) => find.descendant(of: find.byType(DonePanel), matching: f);

void main() {
  setUpAll(loadFonts);

  test('um pedido que acaba na outra empresa fica por ver; o mesmo pedido não conta duas vezes', () async {
    final t = TwoCompanies();
    final f = Feed(t);
    final app = await t.open(device: device());
    final told = <String>[];
    app.done.onDone = (d, here) => told.add('${d.session}:${d.turn}:$here');
    expect(app.profile!.doneSince, isNotEmpty, reason: 'a primeira lista marca desde quando se conta');

    await f.push([done(instB, 'b1')]);
    expect(app.profile!.unseen, contains('b1'));
    expect(told, ['b1:t1:false']);
    final it = app.done.items.single;
    expect([it.title, it.instance, it.project, it.projectName, it.machine, it.summary, it.question],
        ['[WS] Migração', instB, 'q1', 'Whitestar', wsId, 'Criei a migração 0042 e corri os testes.', 'Faço o commit?']);

    // A mesma lista outra vez: nada de novo. Um pedido novo na mesma conversa: outra vez.
    await f.push([done(instB, 'b1')]);
    expect(told.length, 1);
    await f.push([done(instB, 'b1', turn: 't2')]);
    expect(told, ['b1:t1:false', 'b1:t2:false']);
    expect(app.done.count, 1);

    // Um pedido que acabou antes de a app começar a contar não fica por ver.
    await f.push([
      done(instB, 'b1', turn: 't2'),
      done(instA, 'a2', project: 'p2', machine: alsId, title: '[ALS] Faturas', turn: 'x',
          ended: DateTime.now().subtract(const Duration(hours: 2))),
    ]);
    expect(app.profile!.unseen, isNot(contains('a2')));
    expect(told.length, 2);

    // Um desta instância usa o título da lista dela (o do hub pode estar atrasado).
    await f.push([done(instA, 'a1', project: 'p1', machine: alsId, title: 'velho', turn: 'y')]);
    expect(told.last, 'a1:y:true');
    final a1 = app.done.items.firstWhere((x) => x.session == 'a1');
    expect([a1.title, a1.instance, a1.projectName, a1.machine], ['[ALS] Corrigir o build', instA, 'GEL', alsId]);
    expect(app.done.count, 2);

    // Guarda-se no perfil: a app fechada e aberta outra vez lembra-se.
    final saved = Profile.fromJson(app.profile!.toJson());
    expect(saved.done['b1']!.turn, 't2');
    expect(saved.done['b1']!.question, 'Faço o commit?');
    expect(saved.doneSince, app.profile!.doneSince);

    // Marcar tudo como visto.
    app.done.seeAll();
    expect(app.done.count, 0);
    expect(app.profile!.unseen, isEmpty);
    await app.close();
  });

  test('a conversa no ecrã, com a app à frente, não fica por ver; com a app atrás, fica', () async {
    final t = TwoCompanies();
    final f = Feed(t);
    final app = await t.open(device: device());
    final told = <String>[];
    app.done.onDone = (d, here) => told.add(d.session);
    final chat = app.chats.forSession(app.session('a1')!);
    await app.chats.show(chat);
    await f.push([done(instA, 'a1', project: 'p1', machine: alsId)]);
    expect(app.profile!.unseen, isEmpty);
    expect(told, isEmpty);

    app.chats.foreground = false;
    await f.push([done(instA, 'a1', project: 'p1', machine: alsId, turn: 't2')]);
    expect(app.profile!.unseen, {'a1'});
    expect(told, ['a1']);
    // A app volta à frente com a conversa aberta: vista.
    app.chats.foreground = true;
    expect(app.profile!.unseen, isEmpty);
    await app.close();
  });

  test('uma conversa da outra empresa que se viu a correr não volta a ficar por ver ao voltar lá', () async {
    final t = TwoCompanies();
    final f = Feed(t);
    final app = await t.open(device: device());
    app.profile!.awaiting.add('b1'); // viu-se a correr quando se estava na WS
    await f.push([done(instB, 'b1')]);
    expect(app.profile!.awaiting, isEmpty);
    app.done.seeAll();
    await app.selectMachine(byId(app, wsId));
    await pump(10);
    expect(app.profile!.unseen, isEmpty);
    await app.close();
  });

  testWidgets('tablet: «Concluídas» na calha com a conta; o cartão da outra empresa responde-se dali', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final f = Feed(t);
    final dev = device();
    final sent = <Json>[];
    t.a.on('chat.send', (p, emit) {
      sent.add(p);
      emit({'type': 'compilot_session', 'session_id': p['session']});
      return Completer<dynamic>().future; // o pedido continua no hub
    });
    final app = (await tester.runAsync(() => t.open(device: dev)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    expect(dev.asked, 1, reason: 'pede licença para notificações ao abrir');
    final rail = find.byType(NavigationRail);
    expect(find.descendant(of: rail, matching: find.byType(Badge)), findsNothing);
    final labels = [for (final w in tester.widgetList<NavigationRail>(rail).single.destinations) (w.label as Text).data];
    expect(labels, ['Conversas', 'Memória', 'Coworking', 'Concluídas', 'Remote', 'Definições', 'Ajuda']);

    await tester.runAsync(() => f.push([done(instB, 'b1')]));
    await notice(tester);
    // Com a app à frente: o som e o aviso na app, com «Abrir»; sem notificação do sistema.
    expect(dev.noticeLog, isEmpty);
    expect(dev.sounds, 1);
    expect(find.text('Pedido concluído em «[WS] Migração» ($wsName).'), findsOneWidget);
    final badge = tester.widget<Badge>(find.descendant(of: rail, matching: find.byType(Badge)));
    expect((badge.label! as Text).data, '1');
    expect(tester.getCenter(find.descendant(of: rail, matching: find.byType(Badge))).dy,
        greaterThan(tester.getCenter(find.text('Coworking')).dy));

    await tester.tap(find.text('Concluídas'));
    await notice(tester);
    expect(inPanel(find.text('[WS] Migração')), findsOneWidget);
    expect(inPanel(find.text('$wsName · Whitestar')), findsOneWidget);
    expect(inPanel(find.text('Criei a migração 0042 e corri os testes.')), findsOneWidget);
    expect(inPanel(find.text('Faço o commit?')), findsOneWidget);
    expect(app.instance, instA, reason: 'abrir o painel não muda de empresa');
    await shot(tester, 'tablet_concluidas');

    // Responde-se dali: Enter no teclado físico envia.
    await tester.enterText(inPanel(find.byType(TextField)), 'sim, faz o commit');
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await breathe(tester);
    expect(sent, hasLength(1));
    expect(sent.single, allOf(containsPair('instance', instB), containsPair('session', 'b1'), containsPair('project', 'q1'),
        containsPair('prompt', 'sim, faz o commit'), containsPair('machine', wsId), containsPair('machine_write', true),
        containsPair('detach', true)));
    expect(app.instance, instA, reason: 'responder não muda de empresa');
    expect(app.done.count, 0);
    expect(app.profile!.unseen, isEmpty);
    expect(dev.cancelled, isEmpty, reason: 'com a app à frente não houve notificação');
    expect(inPanel(find.textContaining('Nada por ver.')), findsOneWidget);
    expect(find.descendant(of: rail, matching: find.byType(Badge)), findsNothing);

    // O pedido acaba com a app atrás: o cartão volta, com a resposta nova, e
    // vai a notificação do sistema (com som).
    app.chats.foreground = false;
    await tester.runAsync(() => f.push([done(instB, 'b1', turn: 't2', summary: 'Commit feito.', question: '')]));
    await notice(tester);
    expect(dev.notices['b1'], ('[WS] Migração', 'Concluído · $wsName', 'Commit feito.'));
    expect(dev.sounds, 1, reason: 'o som é o da notificação');
    app.chats.foreground = true;
    await notice(tester);
    expect(inPanel(find.text('Commit feito.')), findsOneWidget);
    await tester.runAsync(app.close);
  });

  testWidgets('uma resposta que o hub recusa fica no cartão, com o erro', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final f = Feed(t);
    t.a.on('chat.send', (p, emit) => throw Exception('esta ligação não pode fazer pedidos nessa instância'));
    final app = (await tester.runAsync(() => t.open(device: device())))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.runAsync(() => f.push([done(instB, 'b1')]));
    await tester.tap(find.text('Concluídas'));
    await notice(tester);
    await tester.enterText(inPanel(find.byType(TextField)), 'e agora?');
    await tester.tap(inPanel(find.byTooltip('Enviar')));
    await breathe(tester);
    expect(inPanel(find.text('esta ligação não pode fazer pedidos nessa instância')), findsOneWidget);
    expect(app.done.count, 1, reason: 'continua por ver');
    expect(tester.widget<TextField>(inPanel(find.byType(TextField))).controller!.text, 'e agora?');
    await tester.runAsync(app.close);
  });

  testWidgets('«Abrir» num cartão da outra empresa leva lá e abre a conversa; a conta desce', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final f = Feed(t);
    final dev = device();
    final app = (await tester.runAsync(() => t.open(device: dev)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    app.chats.foreground = false; // acabou com a app atrás: há notificação
    await tester.runAsync(() => f.push([done(instB, 'b1')]));
    await notice(tester);
    expect(dev.notices, contains('b1'));
    app.chats.foreground = true;
    await tester.tap(find.text('Concluídas'));
    await notice(tester);
    await tester.tap(inPanel(find.text('Abrir')));
    await breathe(tester);
    expect(app.instance, instB);
    expect(app.machineId, wsId);
    expect(find.byType(DonePanel), findsNothing);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'b1');
    expect(app.profile!.unseen, isEmpty);
    expect(app.done.count, 0);
    expect(dev.cancelled, contains('b1'));
    await tester.runAsync(app.close);
  });

  testWidgets('um cartão desta empresa: a resposta vai pela fila da conversa; abri-la à mão também a tira', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final f = Feed(t);
    final sent = <Json>[];
    t.a.on('chat.send', (p, emit) {
      sent.add(p);
      return Completer<dynamic>().future;
    });
    final app = (await tester.runAsync(() => t.open(device: device())))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.runAsync(() => f.push([
          done(instA, 'a2', project: 'p2', projectName: 'Oracle', machine: alsId, title: '[ALS] Faturas'),
          done(instA, 'a1', project: 'p1', projectName: 'GEL', machine: alsId, title: '[ALS] Corrigir o build'),
        ]));
    await notice(tester);
    expect(app.done.count, 2);
    // Na máquina à vista não há aviso na app: o ponto na lista e a conta chegam.
    expect(find.textContaining('Pedido concluído em'), findsNothing);

    await tester.tap(find.text('Concluídas'));
    await notice(tester);
    expect(inPanel(find.text('$alsName · Oracle')), findsOneWidget);
    final box = find.ancestor(of: inPanel(find.text('[ALS] Faturas')), matching: find.byType(DoneCard));
    await tester.enterText(find.descendant(of: box, matching: find.byType(TextField)), 'manda a fatura');
    await tester.tap(find.descendant(of: box, matching: find.byTooltip('Enviar')));
    await breathe(tester);
    expect(sent.single['session'], 'a2');
    expect(sent.single.containsKey('instance'), false, reason: 'desta instância: pela fila da conversa');
    expect(app.chats.byKey('a2')!.busy, true);
    expect(app.done.count, 1);

    // A outra abre-se à mão, pela lista: sai também.
    Navigator.of(tester.element(find.byType(DonePanel))).pop();
    await notice(tester);
    await tester.tap(find.text('[ALS] Corrigir o build'));
    await breathe(tester);
    expect(app.done.count, 0);
    await tester.runAsync(app.close);
  });

  testWidgets('tocar na notificação abre a conversa, também com a app a arrancar por ela', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final f = Feed(t);
    final dev = device();
    final app = (await tester.runAsync(() => t.open(device: dev)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.runAsync(() => f.push([done(instB, 'b1')]));
    await notice(tester);
    dev.noticeTap!('b1');
    await breathe(tester);
    expect(app.instance, instB);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'b1');
    await tester.runAsync(app.close);

    // A app abriu pela notificação: a conversa dela abre-se logo que se possa.
    final t2 = TwoCompanies();
    Feed(t2);
    final dev2 = device()..launchNotice = 'a2';
    final app2 = (await tester.runAsync(() => t2.open(device: dev2)))!;
    await tester.pumpWidget(host(app2, const Shell()));
    await breathe(tester);
    await breathe(tester);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'a2');
    expect(app2.currentProject, 'p2');
    await tester.runAsync(app2.close);
  });

  testWidgets('um pedido feito aqui, com a conversa à vista: toca o som; sem notificação nem aviso', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final f = Feed(t);
    final dev = device();
    final reply = Completer<Json>();
    t.a.on('chat.send', (p, emit) => reply.future);
    final app = (await tester.runAsync(() => t.open(device: dev)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.tap(find.text('[ALS] Corrigir o build'));
    await breathe(tester);
    await tester.enterText(find.byType(TextField).last, 'corre os testes');
    await tester.pump();
    await tester.tap(find.byIcon(Icons.arrow_upward));
    await breathe(tester);
    reply.complete({'session_id': 'a1', 'text': 'feito', 'is_error': false});
    await breathe(tester);
    await tester.runAsync(() => f.push([done(instA, 'a1', project: 'p1', machine: alsId)]));
    await notice(tester);
    expect(dev.sounds, 1);
    expect(dev.noticeLog, isEmpty);
    expect(app.done.count, 0);
    expect(find.textContaining('Pedido concluído'), findsNothing);
    await tester.runAsync(app.close);
  });

  testWidgets('um pedido feito aqui que acaba fora de vista, com a app à frente: som, aviso e conta; sem notificação', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final f = Feed(t);
    final dev = device();
    final reply = Completer<Json>();
    t.a.on('chat.send', (p, emit) => reply.future);
    final app = (await tester.runAsync(() => t.open(device: dev)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.tap(find.text('[ALS] Corrigir o build'));
    await breathe(tester);
    await tester.enterText(find.byType(TextField).last, 'corre os testes');
    await tester.pump();
    await tester.tap(find.byIcon(Icons.arrow_upward));
    await breathe(tester);
    await tester.tap(find.text('Memória'));
    await notice(tester);
    reply.complete({'session_id': 'a1', 'text': 'feito', 'is_error': false});
    await breathe(tester);
    await tester.runAsync(() => f.push([done(instA, 'a1', project: 'p1', machine: alsId)]));
    await notice(tester);
    expect(dev.sounds, 1);
    expect(dev.noticeLog, isEmpty);
    expect(app.done.count, 1);
    expect(find.text('Pedido concluído em «[ALS] Corrigir o build».'), findsOneWidget);
    await tester.runAsync(app.close);
  });

  testWidgets('um hub sem turn.watch: o pedido feito aqui que acaba fora de vista dá a notificação daqui', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final dev = device();
    final reply = Completer<Json>();
    t.a.on('chat.send', (p, emit) => reply.future);
    final app = (await tester.runAsync(() => t.open(device: dev)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.tap(find.text('[ALS] Corrigir o build'));
    await breathe(tester);
    await tester.enterText(find.byType(TextField).last, 'corre os testes');
    await tester.pump();
    await tester.tap(find.byIcon(Icons.arrow_upward));
    await breathe(tester);
    await tester.tap(find.text('Memória'));
    await notice(tester);
    app.chats.foreground = false;
    reply.complete({'session_id': 'a1', 'text': 'feito', 'is_error': false});
    await breathe(tester);
    expect(dev.notices['a1'], ('[ALS] Corrigir o build', 'Concluído', ''));
    expect(app.done.count, 1);
    await tester.runAsync(app.close);
  });

  testWidgets('telemóvel: «Concluídas» na barra de baixo abre uma folha', (tester) async {
    setSurface(tester, phone);
    final t = TwoCompanies();
    final f = Feed(t);
    final app = (await tester.runAsync(() => t.open(device: device())))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.runAsync(() => f.push([
          done(instB, 'b1'),
          done(instA, 'a2', project: 'p2', projectName: 'Oracle', machine: alsId, title: '[ALS] Faturas', error: true,
              summary: 'O build falhou: falta a referência ao Oracle.Client.', question: ''),
        ]));
    await notice(tester);
    expect(tester.takeException(), isNull);
    await tester.tap(find.descendant(of: find.byType(NavigationBar), matching: find.text('Concluídas')));
    await notice(tester);
    expect(find.byType(BottomSheet), findsOneWidget);
    expect(inPanel(find.text('Acabou com erro · $alsName · Oracle')), findsOneWidget);
    await shot(tester, 'telemovel_concluidas');
    await tester.tap(inPanel(find.byTooltip('Fechar')));
    await notice(tester);
    expect(find.byType(DonePanel), findsNothing);
    await tester.runAsync(app.close);
  });
}
