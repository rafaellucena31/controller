// Trabalhar em duas máquinas ao mesmo tempo (duas empresas, cada uma com a sua
// instância): cada máquina lembra-se da conversa que tinha aberta, volta-se à
// anterior com um toque, e um pedido que acabe na que não está à vista dá um
// aviso.
import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/device.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/machines.dart';
import 'package:compilot_mobile/ui/shell.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'chat_view_test.dart' show settle;
import 'fake_hub.dart';
import 'shots_helpers.dart';

const instA = 'instancia-a-0001';
const instB = 'instancia-b-0002';
const alsId = 'maq-als-0001';
const wsId = 'maq-ws-00001';
const devId = 'maq-dev-0001';
const alsName = 'ALS EUPTFWW069';
const wsName = 'WS WSPTLWLB4M2W273';

Json machine(String id, String name, String inst, {int busy = 0}) => {
      'id': id,
      'name': name,
      'kind': 'desktop',
      'share': 'write',
      'instance': inst,
      'visible': true,
      'online': true,
      'seen': '0001-01-01T00:00:00Z',
      if (busy > 0) 'busy': busy,
    };

List<Json> both({int als = 0, int ws = 0}) =>
    [machine(alsId, alsName, instA, busy: als), machine(wsId, wsName, instB, busy: ws)];

Future<void> shot(WidgetTester tester, String name) async {
  if (Platform.environment['COMPILOT_SHOTS'] != '1') return;
  await expectLater(find.byType(MaterialApp), matchesGoldenFile('../build/shots/$name.png'));
}

/// Dois hubs de faz-de-conta, um por instância (é o mesmo hub visto por cada
/// uma), com a mesma lista de máquinas, que o teste muda com [push].
class TwoCompanies {
  final a = FakeHub();
  final b = FakeHub();
  final configs = <Json>[];
  final store = MemoryStore();
  late final AppSettings settings = AppSettings(prefs: store, secrets: MemoryStore());
  List<Json> machines;

  /// A lista das máquinas só sai com o primeiro [push] (um hub lento).
  bool hold = false;
  final _live = <void Function(dynamic)>[];

  TwoCompanies({List<Json>? machines, List<Json>? sessionsA}) : machines = machines ?? both() {
    for (final hub in [a, b]) {
      hub
        ..on('hub.info', (p, _) => {
              'version': 't',
              'features': <String>['attach.watch', 'machines']
            })
        ..on('session.history', (p, _) => <dynamic>[])
        ..on('session.files', (p, _) => <dynamic>[])
        ..on('ui.machine', (p, _) => {'ok': true})
        ..onRaw('machine.watch', (p, emit) {
          _live.add(emit);
          if (!hold) emit(this.machines);
          return Completer<dynamic>().future;
        });
    }
    a
      ..on('project.list', (p, _) => [
            {'id': 'p1', 'name': 'GEL'},
            {'id': 'p2', 'name': 'Oracle'},
          ])
      ..on(
          'session.list',
          (p, _) => (sessionsA ??
                  [
                    {'id': 'a1', 'project': 'p1', 'title': '[ALS] Corrigir o build', 'machine': alsId},
                    {'id': 'a2', 'project': 'p2', 'title': '[ALS] Faturas', 'machine': alsId},
                  ])
              .where((s) => s['project'] == p['project'])
              .toList());
    b
      ..on('project.list', (p, _) => [
            {'id': 'q1', 'name': 'Whitestar'},
          ])
      ..on('session.list', (p, _) => [
            {'id': 'b1', 'project': 'q1', 'title': '[WS] Migração', 'machine': wsId},
          ]);
  }

  /// O hub passa a dizer isto das máquinas, a quem as acompanha.
  Future<void> push(List<Json> list) async {
    machines = list;
    for (final e in _live.toList()) {
      e(list);
    }
    await pump(5);
  }

  Future<AppState> open({Profile? profile, Device? device}) async {
    await settings.load();
    final app = AppState(
        settings: settings,
        device: device,
        startCore: (cfg) async {
          configs.add(Map<String, dynamic>.from(cfg));
          return cfg['instance'] == instB ? b : a;
        });
    final p = profile ?? Profile(id: 'x', mode: 'direct', hubAddr: 'h:1', instance: instA);
    await settings.putProfile(p);
    await app.open(p, password: 'pw');
    await pump(10);
    return app;
  }
}

Machine byId(AppState app, String id) => app.desktops.firstWhere((m) => m.id == id);

/// Deixa andar a app, o tempo verdadeiro (ligar a outra instância) e o do teste.
Future<void> breathe(WidgetTester tester) async {
  await tester.runAsync(() => pump(20));
  await settle(tester);
}

void main() {
  setUpAll(loadFonts);

  test('o perfil guarda a máquina anterior e onde se estava em cada uma', () {
    final p = Profile(id: 'x', mode: 'auto', hubAddr: 'h:1', relayUrl: 'wss://r')
      ..prevMachine = alsId
      ..prevInstance = instA;
    p.places[Profile.placeKey(instA, alsId)] = const Place(project: 'p2', session: 'a2');
    p.places[Profile.placeKey(instB, wsId)] = const Place(project: 'q1');
    final back = Profile.fromJson(jsonDecode(jsonEncode(p.toJson())) as Map<String, dynamic>);
    expect(back.prevMachine, alsId);
    expect(back.prevInstance, instA);
    expect(back.places.keys, ['$instA|$alsId', '$instB|$wsId']);
    expect(back.places['$instA|$alsId']!.project, 'p2');
    expect(back.places['$instA|$alsId']!.session, 'a2');
    expect(back.places['$instB|$wsId']!.session, '');
    // Um perfil de antes disto, ou com lixo, abre na mesma.
    final old = Profile.fromJson({'id': 'y', 'places': 'x'});
    expect(old.places, isEmpty);
    expect(old.prevMachine, '');
    expect(Profile.fromJson({'id': 'z', 'places': {'k': 3}}).places, isEmpty);
    expect(old.toJson().containsKey('places'), false);
    expect(old.toJson().containsKey('prev_machine'), false);
  });

  test('trocar de máquina e voltar: cada uma fica com o seu projeto e a sua conversa', () async {
    final t = TwoCompanies();
    final app = await t.open();
    expect(app.machineId, alsId);
    expect(app.previousMachine, isNull);
    expect(app.reopen, isNull);
    app.selectProject('p2');
    app.notePlace('a2'); // a moldura diz que conversa está aberta
    await pump(5);

    await app.selectMachine(byId(app, wsId));
    await pump(10);
    expect(app.instance, instB);
    expect(app.machineId, wsId);
    expect(app.currentProject, 'q1');
    expect(app.reopen, '', reason: 'nunca se esteve na WS: fica sem conversa aberta');
    expect(app.previousMachine?.id, alsId);
    // Enquanto a moldura não trata disso, nada se guarda por cima.
    app.notePlace('a2');
    expect(app.profile!.places['$instB|$wsId'], isNull);
    app.reopen = null;
    app.notePlace('b1');

    await app.selectMachine(app.previousMachine);
    await pump(10);
    expect(app.instance, instA);
    expect(app.machineId, alsId);
    expect(app.currentProject, 'p2', reason: 'volta ao projeto em que se estava na ALS');
    expect(app.reopen, 'a2');
    expect(app.session('a2'), isNotNull);
    expect(app.previousMachine?.id, wsId);
    app.reopen = null;

    // Fica guardado no dispositivo.
    final saved = AppSettings(prefs: t.store, secrets: MemoryStore());
    await saved.load();
    final p = saved.profiles.single;
    expect(p.places['$instA|$alsId']!.session, 'a2');
    expect(p.places['$instB|$wsId']!.project, 'q1');
    expect(p.places['$instB|$wsId']!.session, 'b1');
    expect(p.prevMachine, wsId);
    expect(p.prevInstance, instB);
    expect(p.lastMachine, alsId);

    // Escolher a máquina em que já se está não mexe em nada.
    await app.selectMachine(byId(app, alsId));
    expect(app.reopen, isNull);
    expect(app.previousMachine?.id, wsId);
    expect(t.configs.length, 3);
    await app.close();
  });

  test('ao abrir a app volta-se ao projeto e à conversa da última máquina', () async {
    final t = TwoCompanies();
    final p = Profile(id: 'x', mode: 'direct', hubAddr: 'h:1', instance: instA, lastMachine: alsId, lastInstance: instA);
    p.places['$instA|$alsId'] = const Place(project: 'p2', session: 'a2');
    final app = await t.open(profile: p);
    expect(app.currentProject, 'p2');
    expect(app.reopen, 'a2');
    // Até ela se reabrir, o sítio guardado não se perde.
    app.notePlace('');
    expect(p.places['$instA|$alsId']!.session, 'a2');
    await app.close();
    expect(app.reopen, isNull);

    // Sem conversa guardada (só o projeto), não há nada por reabrir.
    p.places['$instA|$alsId'] = const Place(project: 'p2');
    final again = await t.open(profile: p);
    expect(again.currentProject, 'p2');
    expect(again.reopen, isNull);
    await again.close();
  });

  testWidgets('tablet: a app abre na conversa em que se estava; escolher outra entretanto ganha', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies(sessionsA: [
      {'id': 'a1', 'project': 'p1', 'title': '[ALS] Corrigir o build', 'machine': alsId},
      {'id': 'a3', 'project': 'p1', 'title': '[ALS] Outra', 'machine': alsId},
    ]);
    final p = Profile(id: 'x', mode: 'direct', hubAddr: 'h:1', instance: instA, lastMachine: alsId, lastInstance: instA);
    p.places['$instA|$alsId'] = const Place(project: 'p1', session: 'a1');
    final app = (await tester.runAsync(() => t.open(profile: p)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'a1');
    expect(app.reopen, isNull);

    // Com uma conversa por reabrir, quem toca noutra fica nessa.
    app.reopen = 'a1';
    await tester.tap(find.text('[ALS] Outra'));
    await breathe(tester);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'a3');
    expect(app.reopen, isNull);
    expect(p.places['$instA|$alsId']!.session, 'a3');
    await tester.runAsync(app.close);
  });

  test('a conversa guardada já não existe (ou o projeto dela): a máquina abre sem conversa', () async {
    final t = TwoCompanies();
    final p = Profile(id: 'x', mode: 'direct', hubAddr: 'h:1', instance: instA, lastMachine: alsId, lastInstance: instA);
    p.places['$instB|$wsId'] = const Place(project: 'q1', session: 'apagada');
    final app = await t.open(profile: p);
    await app.selectMachine(byId(app, wsId));
    await pump(10);
    expect(app.currentProject, 'q1');
    expect(app.reopen, '');
    app.reopen = null;

    p.places['$instA|$alsId'] = const Place(project: 'projeto-apagado', session: 'a1');
    await app.selectMachine(byId(app, alsId));
    await pump(10);
    expect(app.currentProject, 'p1', reason: 'o primeiro projeto, como sempre');
    expect(app.reopen, '');
    await app.close();
  });

  test('não conseguir chegar à outra instância não deixa uma conversa por reabrir', () async {
    final t = TwoCompanies();
    final p = Profile(id: 'x', mode: 'direct', hubAddr: 'h:1', instance: instA);
    p.places['$instB|$wsId'] = const Place(project: 'q1', session: 'b1');
    final app = await t.open(profile: p);
    t.b.on('link.connect', (p, _) => throw Exception('sem rede'));
    await expectLater(app.selectMachine(byId(app, wsId)), throwsA(anything));
    expect(app.reopen, isNull);
    expect(app.switching, false);
    await app.close();
  });

  test('um pedido que acaba noutra máquina avisa; na que se está a ver não', () async {
    final t = TwoCompanies();
    final app = await t.open();
    final done = <String>[];
    app.onMachineDone = (m) => done.add('${m.name}:${m.busy}');

    await t.push(both(als: 1, ws: 2));
    expect(byId(app, wsId).busy, 2);
    expect(done, isEmpty, reason: 'começar não avisa');
    await t.push(both(als: 0, ws: 1));
    expect(done, ['$wsName:1'], reason: 'a ALS é a que se está a ver: só a WS avisa');
    await t.push(both(als: 0, ws: 1));
    expect(done.length, 1, reason: 'sem mudança não repete');
    await t.push(both(als: 1, ws: 0));
    expect(done, ['$wsName:1', '$wsName:0']);

    // Deixa-se um pedido a correr na ALS e vai-se para a WS: a conta da ALS
    // vem com a ligação nova, e o aviso sai quando ela desce.
    done.clear();
    await app.selectMachine(byId(app, wsId));
    await pump(10);
    expect(done, isEmpty);
    expect(byId(app, alsId).busy, 1);
    await t.push(both(als: 0, ws: 0));
    expect(done, ['$alsName:0']);

    // A ligação cai: as máquinas ficam como desligadas, sem aviso nenhum.
    done.clear();
    await t.push(both(als: 1));
    t.b.event('link.status', {'connected': false, 'reconnecting': true});
    await pump(5);
    expect(byId(app, alsId).online, false);
    expect(byId(app, alsId).busy, 1, reason: 'a conta fica a última que se viu');
    expect(done, isEmpty);
    await app.close();
  });

  test('um hub que não diz os pedidos a correr não avisa de nada', () async {
    final t = TwoCompanies();
    final app = await t.open();
    final done = <Machine>[];
    app.onMachineDone = done.add;
    await t.push(both());
    await t.push([machine(alsId, alsName, instA)]);
    await t.push(both());
    expect(done, isEmpty);
    expect(byId(app, wsId).busy, 0);
    await app.close();
  });

  test('uma conversa aberta antes de a lista das máquinas chegar fica a saber de que máquina é', () async {
    final t = TwoCompanies()..hold = true;
    final app = await t.open();
    expect(app.machines, isNull);
    final chat = app.chats.forSession(app.session('a1')!);
    final fresh = app.chats.newChat('p1');
    expect(chat.machine, '', reason: 'ainda não se sabe');
    expect(fresh.machine, '');
    await t.push(both());
    expect(app.machineId, alsId);
    expect(chat.machine, alsId, reason: 'sem isto os pedidos dela iam sem a máquina');
    expect(fresh.machine, alsId);
    await app.close();
  });

  testWidgets('tablet: cada máquina reabre a sua conversa, e volta-se à anterior com um toque', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final app = (await tester.runAsync(t.open))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    expect(find.byTooltip('Voltar a $wsName'), findsNothing, reason: 'ainda não se esteve noutra máquina');
    final barHeight = tester.getSize(find.byType(MachineBar)).height;

    await tester.tap(find.text('[ALS] Corrigir o build'));
    await breathe(tester);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'a1');

    // Vai-se para a WS pela folha das máquinas: a conversa da ALS sai do ecrã.
    await tester.tap(find.text('Máquinas'));
    await tester.pumpAndSettle();
    await tester.tap(find.text(wsName));
    await breathe(tester);
    expect(app.instance, instB);
    expect(find.byType(ChatView), findsNothing);
    expect(find.text('Escolhe uma conversa, ou começa uma nova.'), findsOneWidget);
    expect(find.text('[WS] Migração'), findsOneWidget);
    expect(find.text('[ALS] Corrigir o build'), findsNothing);

    await tester.tap(find.text('[WS] Migração'));
    await breathe(tester);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'b1');
    // O botão de voltar está na barra da lista e na linha da máquina da conversa.
    expect(find.byTooltip('Voltar a $alsName'), findsNWidgets(2));
    await shot(tester, 'tablet_duas_maquinas');

    // Um toque: volta-se à ALS com a conversa que lá estava aberta.
    await tester.tap(find.byTooltip('Voltar a $alsName').first);
    await breathe(tester);
    expect(app.instance, instA);
    expect(app.machineId, alsId);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'a1');
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.machine, alsId);
    expect(find.text('[WS] Migração'), findsNothing);
    // A barra das máquinas não cresce por ter o botão de voltar.
    expect(tester.getSize(find.byType(MachineBar)).height, barHeight);

    // E outro: de volta à WS, na conversa dela. Com a lista escondida, o
    // botão da linha da máquina continua lá.
    await tester.tap(find.byTooltip('Esconder a lista de conversas'));
    await breathe(tester);
    expect(find.byTooltip('Voltar a $wsName'), findsOneWidget);
    await tester.tap(find.byTooltip('Voltar a $wsName'));
    await breathe(tester);
    expect(app.instance, instB);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'b1');
    expect(app.profile!.places['$instA|$alsId']!.session, 'a1');
    expect(app.profile!.places['$instB|$wsId']!.session, 'b1');

    await tester.runAsync(app.close);
  });

  testWidgets('telemóvel: o botão de voltar no ecrã da conversa leva à outra máquina', (tester) async {
    setSurface(tester, phone);
    final t = TwoCompanies();
    final app = (await tester.runAsync(t.open))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.tap(find.text('Máquinas'));
    await tester.pumpAndSettle();
    await tester.tap(find.text(wsName));
    await breathe(tester);
    await tester.tap(find.text('[WS] Migração'));
    await tester.pumpAndSettle();
    await breathe(tester);
    expect(find.byType(ChatView), findsOneWidget);

    // Na ALS não havia conversa aberta: sai-se do ecrã da conversa para a lista dela.
    await tester.tap(find.byTooltip('Voltar a $alsName'));
    await breathe(tester);
    await tester.pumpAndSettle();
    expect(app.machineId, alsId);
    expect(find.byType(ChatView), findsNothing);
    expect(find.text('[ALS] Corrigir o build'), findsOneWidget);

    // A WS ficou com a conversa aberta: voltar lá reabre-a.
    await tester.tap(find.byTooltip('Voltar a $wsName'));
    await breathe(tester);
    await tester.pumpAndSettle();
    expect(app.instance, instB);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'b1');
    await tester.runAsync(app.close);
  });

  testWidgets('o aviso de um pedido que acabou noutra empresa leva lá, à conversa que estava aberta', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final app = (await tester.runAsync(t.open))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.tap(find.text('[ALS] Corrigir o build'));
    await breathe(tester);

    // Deixa-se um pedido a correr na ALS e vai-se trabalhar para a WS.
    await tester.runAsync(() => t.push(both(als: 1)));
    await tester.tap(find.text('Máquinas'));
    await tester.pumpAndSettle();
    expect(find.textContaining('1 pedido a correr'), findsOneWidget);
    await tester.tap(find.text(wsName));
    await breathe(tester);
    expect(app.instance, instB);
    // O botão de voltar diz que a ALS ainda trabalha.
    expect(find.byTooltip('Voltar a $alsName (1 pedido a correr)'), findsOneWidget);
    expect(find.textContaining('Um pedido acabou'), findsNothing);

    await tester.runAsync(() => t.push(both()));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 800));
    expect(find.text('Um pedido acabou em «$alsName».'), findsOneWidget);
    expect(find.byTooltip('Voltar a $alsName'), findsOneWidget);
    await shot(tester, 'tablet_aviso_outra_maquina');

    await tester.tap(find.text('Ir'));
    await breathe(tester);
    expect(app.instance, instA);
    expect(app.machineId, alsId);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'a1');
    await tester.runAsync(app.close);
  });

  testWidgets('com as notificações desligadas não há aviso; com vários pedidos diz quantos ficam', (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies();
    final app = (await tester.runAsync(t.open))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);

    await tester.runAsync(() => t.push(both(ws: 3)));
    await tester.runAsync(() => t.push(both(ws: 2)));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 800));
    expect(find.text('Um pedido acabou em «$wsName». Ainda tem 2 a correr.'), findsOneWidget);
    // O aviso sai sozinho.
    await tester.pump(const Duration(seconds: 9));
    await tester.pump(const Duration(seconds: 1));
    expect(find.textContaining('Um pedido acabou'), findsNothing);

    app.settings.notify = false;
    await tester.runAsync(() => t.push(both(ws: 1)));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 800));
    expect(find.textContaining('Um pedido acabou'), findsNothing);
    await tester.runAsync(app.close);
  });

  testWidgets('duas máquinas na mesma instância: o aviso do pedido diz a máquina e «Abrir» leva lá', (tester) async {
    setSurface(tester, tablet);
    final same = [machine(alsId, alsName, instA), machine(devId, 'DEV Portátil', instA)];
    List<Json> list({int als = 0}) => [machine(alsId, alsName, instA, busy: als), same[1]];
    final t = TwoCompanies(machines: same, sessionsA: [
      {'id': 'a1', 'project': 'p1', 'title': '[ALS] Corrigir o build', 'machine': alsId},
      {'id': 'd1', 'project': 'p2', 'title': '[DEV] Rascunho', 'machine': devId},
    ]);
    final reply = Completer<Json>();
    t.a.on('chat.send', (p, emit) => reply.future);
    final app = (await tester.runAsync(t.open))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.tap(find.text('[ALS] Corrigir o build'));
    await breathe(tester);
    await tester.enterText(find.byType(TextField).last, 'corre os testes');
    await tester.pump();
    await tester.tap(find.byIcon(Icons.arrow_upward));
    await breathe(tester);
    await tester.runAsync(() => t.push(list(als: 1)));

    // Vai-se para a outra máquina (a mesma instância: a ligação não muda).
    await tester.tap(find.text('Máquinas'));
    // Há um pedido a correr (um indicador a rodar): não se espera que tudo pare.
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 500));
    await tester.tap(find.text('DEV Portátil'));
    await breathe(tester);
    expect(app.machineId, devId);
    expect(t.configs.length, 1);
    expect(find.byType(ChatView), findsNothing, reason: 'a conversa aberta era da ALS');

    // O pedido acaba: um só aviso, o que diz a conversa e a máquina.
    reply.complete({'session_id': 'a1', 'text': 'feito', 'is_error': false});
    await breathe(tester);
    await tester.runAsync(() => t.push(list()));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 800));
    expect(find.text('Pedido concluído em «[ALS] Corrigir o build» ($alsName).'), findsOneWidget);
    expect(find.textContaining('Um pedido acabou'), findsNothing);

    await tester.tap(find.text('Abrir'));
    await breathe(tester);
    expect(app.machineId, alsId);
    expect(app.currentProject, 'p1');
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'a1');
    await tester.runAsync(app.close);
  });
}
