// As máquinas do hub na app: de que máquina são as conversas, os pedidos «a
// partir de» uma máquina, a troca de instância para chegar a outra, e o que
// aparece no ecrã.
import 'dart:async';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/core/device.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/chat_store.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/conversations.dart';
import 'package:compilot_mobile/ui/machines.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'chat_view_test.dart' show settle, submit;
import 'fake_hub.dart';
import 'shots_helpers.dart';

const instA = 'instancia-a-0001';
const instB = 'instancia-b-0002';

Json als({bool online = true, String share = 'write'}) => {
      'id': 'maq-als-0001',
      'name': 'ALS EUPTFWW069',
      'host': 'EUPTFWW069',
      'kind': 'desktop',
      'share': share,
      'instance': instA,
      if (online) 'online': true,
      'seen': online ? '0001-01-01T00:00:00Z' : DateTime.now().toUtc().subtract(const Duration(hours: 2)).toIso8601String(),
    };

Json ws({bool online = true}) => {
      'id': 'maq-ws-00001',
      'name': 'WS WSPTLWLB4M2W273',
      'kind': 'desktop',
      'share': 'read',
      'instance': instB,
      'visible': true,
      if (online) 'online': true,
      'seen': '0001-01-01T00:00:00Z',
    };

Json phoneSelf() => {
      'id': 'app-0001',
      'name': 'App móvel',
      'kind': 'mobile',
      'instance': instA,
      'online': true,
      'self': true,
      'seen': '0001-01-01T00:00:00Z',
    };

/// Um hub que conhece máquinas, com um projeto e três conversas: uma da ALS,
/// uma anterior às máquinas e uma só do hub.
FakeHub machineHub(List<Json> machines, {List<Json>? sessions}) {
  final hub = FakeHub()
    ..on('hub.info', (p, _) => {
          'version': 't',
          'features': <String>['attach.watch', 'machines']
        })
    ..on('project.list', (p, _) => [
          {'id': 'p1', 'name': 'GEL'}
        ])
    ..on(
        'session.list',
        (p, _) =>
            sessions ??
            [
              {'id': 's-als', 'project': 'p1', 'title': '[ALS] Corrigir o build', 'machine': 'maq-als-0001'},
              {'id': 's-antiga', 'project': 'p1', 'title': 'Conversa antiga'},
              {'id': 's-hub', 'project': 'p1', 'title': 'Ideias soltas', 'machine': 'hub'},
            ])
    ..on('session.history', (p, _) => <dynamic>[])
    ..on('ui.machine', (p, _) => {'ok': true});
  current[hub] = machines;
  return hub;
}

final current = <FakeHub, List<Json>>{};

/// A app aberta num hub com máquinas. [configs] recebe a configuração com que
/// o núcleo arrancou de cada vez.
Future<AppState> openWithMachines(FakeHub hub, {Profile? profile, List<Json>? configs, Device? device}) async {
  final settings = AppSettings(prefs: MemoryStore(), secrets: MemoryStore());
  await settings.load();
  final app = AppState(
      settings: settings,
      device: device,
      startCore: (cfg) async {
        configs?.add(Map<String, dynamic>.from(cfg));
        return hub;
      });
  final p = profile ?? Profile(id: 'x', mode: 'direct', hubAddr: 'h:1', instance: instA);
  await settings.putProfile(p);
  await app.open(p, password: 'pw');
  await pump(10);
  return app;
}

void main() {
  setUpAll(loadFonts);

  // machine.watch envia a lista das máquinas agora e de cada vez que muda;
  // pushers[hub] é como o teste a muda.
  FakeHub hubWith(List<Json> machines, {List<Json>? sessions}) {
    final hub = machineHub(machines, sessions: sessions);
    final live = <void Function(dynamic)>[];
    hub.onRaw('machine.watch', (p, emit) {
      live.add(emit);
      emit(current[hub]);
      return Completer<dynamic>().future;
    });
    pushers[hub] = (list) {
      current[hub] = list;
      for (final e in live) {
        e(list);
      }
    };
    return hub;
  }

  test('com uma só máquina na instância, as conversas antigas são dela; as do hub ficam à parte', () async {
    final hub = hubWith([als(), phoneSelf()]);
    final app = await openWithMachines(hub);
    expect(app.machineId, 'maq-als-0001', reason: 'a única máquina da instância fica escolhida');
    expect(app.currentMachine!.online, true);
    expect(app.currentSessions.map((s) => s.id), ['s-als', 's-antiga']);

    await app.selectMachine(null);
    expect(app.machineId, hubMachine);
    expect(app.currentSessions.map((s) => s.id), ['s-hub']);
    expect(app.profile!.lastMachine, hubMachine);
    await app.close();
  });

  test('com duas máquinas na instância, uma conversa antiga não é de nenhuma', () async {
    final hub = hubWith([
      als(),
      {'id': 'maq-pc2-0001', 'name': 'PC2', 'kind': 'desktop', 'instance': instA, 'seen': '0001-01-01T00:00:00Z'},
    ]);
    final app = await openWithMachines(hub);
    expect(app.machineId, 'maq-als-0001', reason: 'das duas, a que está ligada');
    expect(app.currentSessions.map((s) => s.id), ['s-als']);
    await app.selectMachine(null);
    expect(app.currentSessions.map((s) => s.id), ['s-antiga', 's-hub']);
    await app.close();
  });

  test('o pedido leva a máquina da conversa, e escrita só em «Bypass»', () async {
    final hub = hubWith([als(), phoneSelf()])
      ..on('chat.send', (p, emit) {
        emit({
          'type': 'compilot_session',
          'session_id': 's-als',
          'turn': 't1',
          'machine': {'id': 'maq-als-0001', 'name': 'ALS EUPTFWW069', 'state': 'online', 'write': true}
        });
        return {'session_id': 's-als', 'text': 'ok', 'is_error': false};
      });
    final app = await openWithMachines(hub);
    final chat = app.chats.forSession(app.session('s-als')!);
    expect(chat.machine, 'maq-als-0001');
    app.chats.send(chat, 'corrige');
    await pump(10);
    var sent = hub.sent('chat.send').last;
    expect(sent['machine'], 'maq-als-0001');
    expect(sent['machine_write'], true);
    expect(chat.via!.online, true);
    expect(turnMachineNotice(chat.via, askedWrite: chat.askedWrite), isNull);

    for (final mode in ['readonly', 'plan']) {
      app.settings.options.mode = mode;
      app.chats.send(chat, 'vê');
      await pump(10);
      sent = hub.sent('chat.send').last;
      expect(sent['machine'], 'maq-als-0001');
      expect(sent.containsKey('machine_write'), false, reason: '$mode não pede escrita');
    }

    app.settings.options.mode = 'bypassPermissions';

    // Uma conversa antiga, sem máquina, é pedida «a partir da» única da instância.
    final old = app.chats.forSession(app.session('s-antiga')!);
    app.chats.send(old, 'continua');
    await pump(10);
    expect(hub.sent('chat.send').last['machine'], 'maq-als-0001');

    // Uma conversa nova nas do hub fica marcada como só do hub, sem escrita.
    await app.selectMachine(null);
    final fresh = app.chats.newChat('p1');
    expect(fresh.machine, hubMachine);
    app.chats.send(fresh, 'ideia');
    await pump(10);
    sent = hub.sent('chat.send').last;
    expect(sent['machine'], hubMachine);
    expect(sent.containsKey('machine_write'), false);
    await app.close();
  });

  test('num hub que não conhece máquinas nada muda: sem filtro e sem "machine" no pedido', () async {
    final hub = FakeHub()
      ..on('session.list', (p, _) => [
            {'id': 's1', 'project': 'p1', 'title': 'Uma'}
          ])
      ..on('session.history', (p, _) => <dynamic>[])
      ..on('chat.send', (p, emit) => {'session_id': 's1', 'text': 'ok', 'is_error': false});
    final app = await openApp(hub);
    expect(app.byMachine, false);
    expect(app.currentSessions.length, 1);
    final chat = app.chats.forSession(app.session('s1')!);
    expect(chat.machine, '');
    app.chats.send(chat, 'olá');
    await pump(10);
    expect(hub.sent('chat.send').single.containsKey('machine'), false);
    expect(hub.sent('machine.watch'), isEmpty);
    await app.close();
  });

  test('o aviso do pedido diz porque ficou sem a máquina', () {
    const name = 'ALS';
    expect(turnMachineNotice(const TurnMachine(id: 'm', name: name, state: 'offline'), askedWrite: true),
        contains('estava offline'));
    expect(
        turnMachineNotice(const TurnMachine(id: 'm', name: name, state: 'offline'), askedWrite: true, online: false),
        isNull);
    expect(turnMachineNotice(const TurnMachine(id: 'm', name: name, state: 'denied'), askedWrite: false),
        contains('não aceita pedidos'));
    expect(turnMachineNotice(const TurnMachine(id: 'm', name: name, state: 'online'), askedWrite: true),
        contains('só aceita leitura'));
    expect(turnMachineNotice(const TurnMachine(id: 'm', name: name, state: 'online'), askedWrite: false), isNull);
    expect(turnMachineNotice(const TurnMachine(id: 'm', name: name, state: 'online', write: true), askedWrite: true),
        isNull);
    expect(turnMachineNotice(null, askedWrite: true), isNull);
  });

  group('o hub reiniciou a meio de um pedido que usava a máquina', () {
    const off = {'connected': false, 'target': 'teste', 'reconnecting': true, 'attempts': 1};
    const on = {'connected': true, 'target': 'teste'};

    /// O primeiro envio começa com as ferramentas da ALS e a ligação cai; o
    /// hub, reiniciado, já não o tem. A app volta antes da máquina.
    Future<(FakeHub, AppState, Chat)> cut() async {
      final hub = hubWith([als(), phoneSelf()]);
      hub.on('hub.info', (p, _) => {
            'version': 't',
            'features': <String>['attach.watch', 'machines', 'turn.lookup']
          });
      var sends = 0;
      hub.on('chat.send', (p, emit) async {
        if (++sends == 1) {
          emit({
            'type': 'compilot_session',
            'session_id': 's1',
            'turn': 't1',
            'machine': {'id': 'maq-als-0001', 'name': 'ALS EUPTFWW069', 'state': 'online', 'write': true}
          });
          emit(delta('a meio'));
          hub.event('link.status', off);
          throw AgentException('ligação fechada');
        }
        emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't2'});
        return {'session_id': 's1', 'text': 'resto', 'is_error': false};
      });
      hub.on('chat.attach', (p, _) => {'state': 'none', 'last': 'interrupted', 'session': 's1'});
      hub.on('session.history', (p, _) => [
            {'role': 'user', 'text': 'arruma a casa'},
            {'role': 'assistant', 'text': 'já arrumei a sala'},
          ]);
      final app = await openWithMachines(hub);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'arruma a casa');
      await pump(20);
      // O hub voltou, a ALS ainda não.
      current[hub] = [als(online: false), phoneSelf()];
      hub.event('link.status', on);
      await pump(20);
      return (hub, app, chat);
    }

    test('o «continua» automático espera pela máquina e só segue com ela de volta', () async {
      final (hub, app, chat) = await cut();
      expect(hub.sent('chat.send').length, 1, reason: 'sem a máquina corria sem os ficheiros dela');
      expect(chat.busy, true);
      expect(chat.msgs.last.note, noteWaitMachine('ALS EUPTFWW069'));
      expect(chat.msgs[chat.msgs.length - 2].text, continuePrompt);

      pushers[hub]!([als(), phoneSelf()]);
      await pump(20);
      final again = hub.sent('chat.send').last;
      expect(hub.sent('chat.send').length, 2);
      expect(again['prompt'], continuePrompt);
      expect(again['machine'], 'maq-als-0001');
      expect(chat.busy, false);
      expect(chat.msgs.last.text, 'resto');
      expect(chat.msgs.last.note, '');
      await app.close();
    });

    test('parar durante a espera: o pedido fica interrompido, sem ir ao hub', () async {
      final (hub, app, chat) = await cut();
      await app.chats.cancel(chat);
      await pump(10);
      expect(chat.busy, false);
      expect(chat.msgs.last.error, errInterrupted);
      expect(hub.sent('chat.cancel'), isEmpty, reason: 'parar a espera não é um pedido ao hub');
      expect(hub.sent('chat.send').length, 1);
      await app.close();
    });

    test('o prazo da espera acaba: fica o erro que explica o que fazer', () async {
      final hub = hubWith([als(), phoneSelf()]);
      hub.on('hub.info', (p, _) => {
            'version': 't',
            'features': <String>['attach.watch', 'machines', 'turn.lookup']
          });
      hub.on('chat.send', (p, emit) async {
        emit({
          'type': 'compilot_session',
          'session_id': 's1',
          'turn': 't1',
          'machine': {'id': 'maq-als-0001', 'name': 'ALS EUPTFWW069', 'state': 'online', 'write': true}
        });
        hub.event('link.status', off);
        throw AgentException('ligação fechada');
      });
      hub.on('chat.attach', (p, _) => {'state': 'none', 'last': 'interrupted', 'session': 's1'});
      hub.on('session.history', (p, _) => [
            {'role': 'user', 'text': 'arruma a casa'},
          ]);
      final app = await openWithMachines(hub);
      app.chats.machineWait = const Duration(milliseconds: 60);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'arruma a casa');
      await pump(20);
      current[hub] = [als(online: false), phoneSelf()];
      hub.event('link.status', on);
      await pump(20);
      expect(chat.busy, true);
      await Future<void>.delayed(const Duration(milliseconds: 120));
      await pump(10);
      expect(chat.busy, false);
      expect(chat.msgs.last.error, errMachineAway('ALS EUPTFWW069'));
      expect(hub.sent('chat.send').length, 1);
      await app.close();
    });

    test('o pedido já corria sem a máquina (estava offline): continua sem esperar por ela', () async {
      final hub = hubWith([als(online: false), phoneSelf()]);
      hub.on('hub.info', (p, _) => {
            'version': 't',
            'features': <String>['attach.watch', 'machines', 'turn.lookup']
          });
      var sends = 0;
      hub.on('chat.send', (p, emit) async {
        if (++sends == 1) {
          emit({
            'type': 'compilot_session',
            'session_id': 's1',
            'turn': 't1',
            'machine': {'id': 'maq-als-0001', 'name': 'ALS EUPTFWW069', 'state': 'offline'}
          });
          hub.event('link.status', off);
          throw AgentException('ligação fechada');
        }
        return {'session_id': 's1', 'text': 'resto', 'is_error': false};
      });
      hub.on('chat.attach', (p, _) => {'state': 'none', 'last': 'interrupted', 'session': 's1'});
      hub.on('session.history', (p, _) => [
            {'role': 'user', 'text': 'arruma a casa'},
          ]);
      final app = await openWithMachines(hub);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'arruma a casa');
      await pump(20);
      hub.event('link.status', on);
      await pump(30);
      expect(hub.sent('chat.send').length, 2);
      expect(chat.busy, false);
      expect(chat.msgs.last.text, 'resto');
      await app.close();
    });

    test('a máquina já está de volta quando a app liga: continua logo', () async {
      final hub = hubWith([als(), phoneSelf()]);
      hub.on('hub.info', (p, _) => {
            'version': 't',
            'features': <String>['attach.watch', 'machines', 'turn.lookup']
          });
      var sends = 0;
      hub.on('chat.send', (p, emit) async {
        if (++sends == 1) {
          emit({
            'type': 'compilot_session',
            'session_id': 's1',
            'turn': 't1',
            'machine': {'id': 'maq-als-0001', 'name': 'ALS EUPTFWW069', 'state': 'online', 'write': true}
          });
          hub.event('link.status', off);
          throw AgentException('ligação fechada');
        }
        return {'session_id': 's1', 'text': 'resto', 'is_error': false};
      });
      hub.on('chat.attach', (p, _) => {'state': 'none', 'last': 'interrupted', 'session': 's1'});
      hub.on('session.history', (p, _) => [
            {'role': 'user', 'text': 'arruma a casa'},
          ]);
      final app = await openWithMachines(hub);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'arruma a casa');
      await pump(20);
      hub.event('link.status', on);
      await pump(30);
      expect(hub.sent('chat.send').length, 2);
      expect(chat.busy, false);
      expect(chat.msgs.last.text, 'resto');
      await app.close();
    });
  });

  test('escolher uma máquina de outra instância volta a ligar com a instância dela', () async {
    final hub = hubWith([als(), ws(), phoneSelf()]);
    final configs = <Json>[];
    final app = await openWithMachines(hub, configs: configs);
    expect(configs.single['instance'], instA);
    expect(configs.single['machine_id'], app.settings.deviceId);
    expect(configs.single['machine_name'], 'App móvel');
    final other = app.desktops.firstWhere((m) => m.instance == instB);
    // Enquanto a app está na instância A, a WS não é uma máquina «daqui».
    expect(app.machine('maq-als-0001'), isNotNull);
    expect(app.machine('maq-ws-00001'), isNull);

    final seen = <bool>[];
    app.addListener(() => seen.add(app.switching));
    await app.selectMachine(other);
    await pump(10);
    expect(seen.contains(true), true, reason: 'a moldura fica enquanto a ligação troca');
    expect(app.switching, false);
    expect(configs.length, 2);
    expect(configs.last['instance'], instB);
    expect(configs.last['password'], 'pw', reason: 'a password é a da ligação, não se volta a pedir');
    expect(app.instance, instB);
    expect(app.machineId, 'maq-ws-00001');
    expect(app.started, true);
    // Fica guardado: da próxima vez abre logo nessa máquina.
    final saved = app.settings.profiles.single;
    expect(saved.lastMachine, 'maq-ws-00001');
    expect(saved.lastInstance, instB);
    expect(saved.instance, instA, reason: 'a instância do perfil não muda');
    expect(saved.coreConfig(password: 'x')['instance'], instB);
    await app.close();
  });

  test('a ligação: automático dá as duas rotas ao núcleo; sem instância não se apresenta', () {
    final auto = Profile(id: 'a', mode: 'auto', hubAddr: ' 192.168.1.20:5600 ', relayUrl: 'wss://r:8443', relayRoom: 's');
    final c = auto.coreConfig(password: 'pw', relayToken: 'tok', deviceId: 'app-1234', deviceName: 'Tablet');
    expect(c['hub'], '192.168.1.20:5600');
    expect(c['relay'], 'wss://r:8443');
    expect(c['relay_room'], 's');
    expect(c['relay_token'], 'tok');
    expect(c.containsKey('instance'), false);
    expect(c.containsKey('machine_id'), false, reason: 'sem instância o hub não regista o dispositivo');
    expect(auto.usesDirect && auto.usesRelay, true);
    expect(auto.target, ' 192.168.1.20:5600 , senão wss://r:8443');

    final direct = Profile(id: 'b', mode: 'direct', hubAddr: 'h:1', relayUrl: 'wss://fica-de-fora', instance: instA);
    final d = direct.coreConfig(password: 'pw', relayToken: 'tok', deviceId: 'app-1234', deviceName: ' ');
    expect(d['hub'], 'h:1');
    expect(d.containsKey('relay'), false);
    expect(d.containsKey('relay_token'), false);
    expect(d['machine_id'], 'app-1234');
    expect(d.containsKey('machine_name'), false);

    final relay = Profile(id: 'c', hubAddr: 'fica-de-fora:1', relayUrl: 'wss://r');
    final r = relay.coreConfig(password: 'pw', instance: instB, deviceId: 'app-1234', deviceName: 'X');
    expect(r.containsKey('hub'), false);
    expect(r['relay'], 'wss://r');
    expect(r['instance'], instB);
    expect(r['machine_name'], 'X');
    // Um perfil guardado antes de haver «auto» continua a ser de relay.
    expect(Profile.fromJson({'id': 'z', 'mode': 'qualquer'}).mode, 'relay');
    expect(Profile.fromJson(auto.toJson()).mode, 'auto');
    expect(Profile.create().mode, 'auto');
  });

  test('o id do dispositivo nasce uma vez e fica guardado', () async {
    final prefs = MemoryStore();
    final a = AppSettings(prefs: prefs, secrets: MemoryStore());
    await a.load();
    expect(RegExp(r'^[A-Za-z0-9-]{8,64}$').hasMatch(a.deviceId), true);
    expect(a.deviceLabel, 'App móvel');
    a.deviceName = '  Tablet da sala ';
    await a.save();
    final b = AppSettings(prefs: prefs, secrets: MemoryStore());
    await b.load();
    expect(b.deviceId, a.deviceId);
    expect(b.deviceLabel, 'Tablet da sala');
  });

  testWidgets('máquina registada só pelo ecrã: não se escolhe para conversar, e as conversas dela passam ao hub',
      (tester) async {
    setSurface(tester, tablet);
    final hub = hubWith([
      {...als(online: false, share: ''), 'screen_server': true, 'screen_only': true},
      ws(),
      phoneSelf(),
    ]);
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    expect(app.desktops.map((m) => m.id), contains('maq-als-0001'), reason: 'a página «Remote» continua a vê-la');
    expect(app.chatDesktops.map((m) => m.id), ['maq-ws-00001']);
    expect(app.machineId, hubMachine);
    await tester.pumpWidget(host(app, Scaffold(body: ConversationList(selected: null, onOpen: (_) {}))));
    await settle(tester);
    expect(find.text('[ALS] Corrigir o build'), findsOneWidget, reason: 'a conversa não se perde');

    await tester.tap(find.text('conversas sem máquina'));
    await tester.pumpAndSettle();
    expect(find.text('ALS EUPTFWW069'), findsNothing);
    expect(find.text('WS WSPTLWLB4M2W273'), findsOneWidget);

    // O COMPILOT dela liga-se a este hub: volta a ser uma máquina como as outras.
    await tester.runAsync(() async {
      pushers[hub]!([als(), ws(), phoneSelf()]);
      await pump(5);
    });
    expect(app.chatDesktops.map((m) => m.id), contains('maq-als-0001'));
  });

  testWidgets('máquina só com o controller-server ligado: «só ecrã», e não «offline»', (tester) async {
    setSurface(tester, tablet);
    final hub = hubWith([
      {...als(online: false), 'screen_server': true},
      ws(online: false),
      phoneSelf(),
    ]);
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    await tester.pumpWidget(host(
        app,
        Scaffold(
          body: Column(children: [
            const MachineLine(machineId: 'maq-als-0001'),
            Expanded(child: ConversationList(selected: null, onOpen: (_) {})),
          ]),
        )));
    await settle(tester);
    expect(find.text('só ecrã'), findsOneWidget);
    expect(find.textContaining('offline'), findsNothing);
    expect(find.textContaining('só ecrã · sem os ficheiros dela', findRichText: true), findsOneWidget);

    await tester.tap(find.text('só ecrã'));
    await tester.pumpAndSettle();
    expect(find.text('só ecrã · pelo servidor · COMPILOT não ligado a este hub'), findsOneWidget);
    // Uma máquina sem servidor nenhum continua offline.
    expect(find.textContaining('offline · só leitura'), findsOneWidget);
  });

  testWidgets('a lista mostra a máquina e o estado, e a folha deixa trocar', (tester) async {
    setSurface(tester, phone);
    final hub = hubWith([als(), ws(online: false), phoneSelf()]);
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    await tester.pumpWidget(host(app, Scaffold(body: ConversationList(selected: null, onOpen: (_) {}))));
    await settle(tester);

    expect(find.text('ALS EUPTFWW069'), findsOneWidget);
    expect(find.text('online'), findsOneWidget);
    expect(find.text('[ALS] Corrigir o build'), findsOneWidget);
    expect(find.text('Conversa antiga'), findsOneWidget);
    expect(find.text('Ideias soltas'), findsNothing, reason: 'é só do hub');

    // A máquina desliga-se: a barra muda sozinha.
    await tester.runAsync(() async {
      pushers[hub]!([als(online: false), ws(online: false), phoneSelf()]);
      await pump(5);
    });
    await tester.pump();
    expect(find.text('online'), findsNothing);
    expect(find.text('offline · há 2 h'), findsOneWidget);

    await tester.tap(find.text('ALS EUPTFWW069'));
    await tester.pumpAndSettle();
    expect(find.text('WS WSPTLWLB4M2W273'), findsOneWidget);
    expect(find.textContaining('outra instância'), findsOneWidget);
    expect(find.textContaining('lê e altera ficheiros'), findsOneWidget);
    expect(find.text('App móvel (este)'), findsOneWidget);
    await tester.tap(find.text('Hub'));
    await tester.pumpAndSettle();
    expect(app.machineId, hubMachine);
    expect(find.text('Ideias soltas'), findsOneWidget);
    expect(find.text('[ALS] Corrigir o build'), findsNothing);
    expect(find.text('conversas sem máquina'), findsOneWidget);
    await tester.runAsync(app.close);
  });

  testWidgets('a conversa diz se a máquina está online e porque um pedido ficou sem ela', (tester) async {
    setSurface(tester, phone);
    final hub = hubWith([als(share: 'read'), phoneSelf()])
      ..on('chat.send', (p, emit) {
        emit({
          'type': 'compilot_session',
          'session_id': 's-als',
          'turn': 't1',
          'machine': {'id': 'maq-als-0001', 'name': 'ALS EUPTFWW069', 'state': 'offline', 'write': false}
        });
        return {'session_id': 's-als', 'text': 'ok', 'is_error': false};
      });
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    final chat = app.chats.forSession(app.session('s-als')!);
    await tester.pumpWidget(host(app, Scaffold(body: ChatView(chat: chat, onOpen: (_) {}, onClose: () {}))));
    await settle(tester);
    expect(find.textContaining('online · só leitura', findRichText: true), findsOneWidget);

    await tester.runAsync(() async {
      pushers[hub]!([als(online: false), phoneSelf()]);
      await pump(5);
    });
    await tester.pump();
    expect(find.textContaining('offline · sem os ficheiros dela', findRichText: true), findsOneWidget);

    // Enquanto continuar offline, a linha da máquina já o diz: sem aviso repetido.
    await submit(tester, 'continua');
    expect(find.textContaining('estava offline'), findsNothing);

    // Quando volta, fica dito que o último pedido correu sem ela.
    await tester.runAsync(() async {
      pushers[hub]!([als(share: 'read'), phoneSelf()]);
      await pump(5);
    });
    await tester.pump();
    expect(find.textContaining('online · só leitura', findRichText: true), findsOneWidget);
    expect(find.textContaining('estava offline no último pedido: correu sem os ficheiros dela'), findsOneWidget);
    await tester.runAsync(app.close);
  });
}

final pushers = <FakeHub, void Function(List<Json>)>{};
