// Vários hubs ligados ao mesmo tempo: ligar e desligar cada um sem mexer nos
// outros, passar de um para outro, e as «Concluídas» e os avisos de todos.
import 'dart:async';
import 'dart:io';

import 'package:compilot_mobile/main.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/hubs.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/connect_screen.dart';
import 'package:compilot_mobile/ui/done/done_panel.dart';
import 'package:compilot_mobile/ui/machines.dart';
import 'package:compilot_mobile/ui/shell.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'app_ui_test.dart' show settle, shot;
import 'fake_hub.dart';
import 'shots_helpers.dart';

const _pc = 'maquina-pc-0001', _mac = 'maquina-mac-0001';
const _instPc = 'instancia-pc-0001', _instMac = 'instancia-mac-0001';

/// Um hub com uma máquina, um projeto e duas conversas.
class _Hub extends FakeHub {
  final String tag, machine, inst;
  void Function(dynamic)? _done;

  _Hub(this.tag, this.machine, this.inst) {
    on('hub.info', (p, _) => {
          'version': 't',
          'features': <String>['attach.watch', 'machines', 'turn.done']
        });
    on('project.list', (p, _) => [
          {'id': '$tag-p', 'name': 'Projeto $tag'}
        ]);
    on('session.list', (p, _) => [
          {'id': '$tag-1', 'project': '$tag-p', 'title': 'Conversa $tag 1', 'machine': machine},
          {'id': '$tag-2', 'project': '$tag-p', 'title': 'Conversa $tag 2', 'machine': machine},
        ]);
    on('session.history', (p, _) => <dynamic>[]);
    on('session.files', (p, _) => <dynamic>[]);
    on('ui.machine', (p, _) => {'ok': true});
    onRaw('machine.watch', (p, emit) {
      emit([
        {'id': machine, 'name': 'Máquina $tag', 'kind': 'desktop', 'instance': inst, 'online': true, 'share': 'write'}
      ]);
      return Completer<dynamic>().future;
    });
    onRaw('turn.watch', (p, emit) {
      _done = emit;
      emit(<dynamic>[]);
      return Completer<dynamic>().future;
    });
  }

  /// Um pedido desta conversa acabou agora.
  Future<void> finish(String session) async {
    _done!([
      {
        'instance': inst,
        'project': '$tag-p',
        'project_name': 'Projeto $tag',
        'session': session,
        'turn': 't1',
        'machine': machine,
        'title': 'Conversa $session',
        'ended': DateTime.now().toUtc().toIso8601String(),
        'summary': 'Feito em $tag.',
      }
    ]);
    await pump(5);
  }
}

class _Two {
  final pc = _Hub('PC', _pc, _instPc), mac = _Hub('Mac', _mac, _instMac);
  final prefs = MemoryStore(), secrets = MemoryStore();
  final device = FakeDevice(Directory.systemTemp);
  final starts = <String>[];
  late final AppSettings settings = AppSettings(prefs: prefs, secrets: secrets);
  late final pPc =
      Profile(id: 'pc', name: 'Casa', mode: 'direct', hubAddr: 'pc:5600', instance: _instPc, remember: true);
  late final pMac =
      Profile(id: 'mac', name: 'Mac', mode: 'direct', hubAddr: 'mac:5600', instance: _instMac, remember: true);

  AppState make([AppSettings? s]) => AppState(
      settings: s ?? settings,
      device: device,
      startCore: (cfg) async {
        starts.add('${cfg['label'] ?? ''}@${cfg['hub']}');
        return cfg['hub'] == 'mac:5600' ? mac : pc;
      });

  Future<HubSet> open({bool both = true}) async {
    await settings.putProfile(pPc, password: 'pw-pc');
    await settings.putProfile(pMac, password: 'pw-mac');
    final hubs = make().hubs;
    await hubs.connect(pPc, password: 'pw-pc');
    if (both) await hubs.connect(pMac, password: 'pw-mac');
    await pump(10);
    return hubs;
  }
}

List<String> _names(HubSet h) => [for (final a in h.apps) a.profile!.name];

Future<void> _breathe(WidgetTester tester) async {
  await tester.runAsync(() => pump(20));
  await settle(tester);
}

/// Fecha tudo, para o teste não deixar temporizadores pendentes.
Future<void> _end(WidgetTester tester, HubSet hubs) async {
  await tester.pumpWidget(const SizedBox());
  await tester.pump(const Duration(seconds: 10));
}

void main() {
  setUpAll(loadFonts);

  test('ligar um segundo hub não mexe no primeiro, e cada um tem as suas conversas', () async {
    final t = _Two();
    final h = await t.open();
    expect(_names(h), ['Casa', 'Mac']);
    expect(h.several, true);
    expect(h.current.profile!.id, 'pc', reason: 'ligar outro não muda o que está à vista');
    expect(t.settings.lastProfile, 'pc');
    expect(t.pc.closed, false);
    expect(h.of('pc')!.projects.single.id, 'PC-p');
    expect(h.of('mac')!.projects.single.id, 'Mac-p');
    // Com vários, cada linha do registo do núcleo diz de que hub é.
    expect(t.starts, ['Casa@pc:5600', 'Mac@mac:5600']);
    // Ligar outra vez o que já está ligado não cria outro.
    await h.connect(t.pMac, password: 'pw-mac');
    expect(h.apps.length, 2);
    h.dispose();
  });

  test('desligar um hub deixa o outro como estava; o que está à vista passa a app para o que fica', () async {
    final t = _Two();
    final h = await t.open();
    await h.disconnect(t.pMac);
    expect(_names(h), ['Casa']);
    expect(t.mac.closed, true);
    expect(t.pc.closed, false);
    expect(h.current.connected, true);

    t.mac.closed = false;
    await h.connect(t.pMac, password: 'pw-mac');
    await h.disconnect(t.pPc);
    expect(_names(h), ['Mac']);
    expect(h.current.profile!.id, 'mac');
    expect(h.back, isNull);

    // O último: fica o ecrã de ligação, e dá para voltar a ligar.
    await h.disconnect(t.pMac);
    expect(h.apps, isEmpty);
    expect(h.current.started, false);
    await h.connect(t.pPc, password: 'pw-pc');
    expect(h.current.profile!.id, 'pc');
    h.dispose();
  });

  test('um hub que não responde na primeira vez dá erro e não desliga nem tapa o outro', () async {
    final t = _Two();
    t.mac.on('link.connect', (p, _) => throw Exception('chave errada'));
    final h = await t.open(both: false);
    await expectLater(h.connect(t.pMac, password: 'má'), throwsA(anything));
    expect(_names(h), ['Casa']);
    expect(h.current.connected, true);
    expect(h.isTrying('mac'), false);
    expect(t.mac.closed, true);
    expect(t.pMac.on, isNot(true));
    h.dispose();
  });

  test('desligar um hub a meio de o ligar não deixa erros soltos', () async {
    final t = _Two();
    final slow = Completer<dynamic>();
    t.mac.on('project.list', (p, _) => slow.future);
    final h = await t.open();
    await h.disconnect(t.pMac);
    slow.completeError(Exception('A ligação ao núcleo fechou.'));
    await pump(5);
    expect(_names(h), ['Casa']);
    h.dispose();
  });

  test('o núcleo de um hub que morre só tira esse', () async {
    final t = _Two();
    final h = await t.open();
    t.pc.die();
    await pump();
    expect(_names(h), ['Mac']);
    expect(h.current.profile!.id, 'mac');
    h.dispose();
  });

  test('ao abrir voltam a ligar-se os que ficaram ligados, com o que estava à vista primeiro', () async {
    final t = _Two();
    final h = await t.open();
    h.select(h.of('mac')!);
    await pump();
    h.dispose();

    Future<HubSet> again() async {
      final s = AppSettings(prefs: t.prefs, secrets: t.secrets);
      await s.load();
      final x = t.make(s).hubs;
      await x.autoConnect();
      await pump(10);
      return x;
    }

    var b = await again();
    expect(_names(b), ['Casa', 'Mac']);
    expect(b.current.profile!.id, 'mac');
    await b.disconnect(b.settings.profile('mac')!);
    await pump();
    b.dispose();

    // O que se desligou à mão fica desligado.
    b = await again();
    expect(_names(b), ['Casa']);
    b.dispose();
  });

  test('um perfil de antes de haver vários hubs: só liga sozinho o último usado', () async {
    final t = _Two();
    await t.settings.putProfile(t.pPc, password: 'a');
    await t.settings.putProfile(t.pMac, password: 'b');
    t.settings.lastProfile = 'mac';
    expect(t.pMac.toJson().containsKey('on'), false);
    final h = t.make().hubs;
    await h.autoConnect();
    await pump(10);
    expect(_names(h), ['Mac']);
    h.dispose();
  });

  test('mudar o endereço de um hub ligado recomeça só esse, e fica ligado', () async {
    final t = _Two();
    final h = await t.open();
    final mac = h.of('mac')!;
    t.starts.clear();
    await mac.restart();
    await pump(10);
    expect(t.starts, ['Mac@mac:5600']);
    expect(h.of('mac'), mac);
    expect(mac.connected, true);
    expect(h.current.profile!.id, 'pc');
    h.dispose();
  });

  test('a rede do aparelho mudou: confirma-se a ligação de todos', () async {
    final t = _Two();
    for (final x in [t.pc, t.mac]) {
      x.on('link.check', (p, _) => {'connected': true, 'target': 't'});
    }
    final h = await t.open();
    t.device.network();
    await pump();
    expect(t.pc.sent('link.check').length, 1);
    expect(t.mac.sent('link.check').length, 1);
    h.dispose();
  });

  testWidgets('concluídas: a conta e os cartões são dos dois hubs, e abrir passa para o hub da conversa', (tester) async {
    setSurface(tester, tablet);
    final t = _Two();
    final h = (await tester.runAsync(() => t.open()))!;
    await tester.pumpWidget(CompilotApp(state: h.current));
    await _breathe(tester);
    expect(find.text('Conversa PC 1'), findsOneWidget);
    expect(find.text('Casa · Máquina PC'), findsOneWidget);

    await tester.runAsync(() => t.pc.finish('PC-2'));
    await tester.runAsync(() => t.mac.finish('Mac-2'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 800));
    // O aviso diz de que hub é.
    expect(find.text('Pedido concluído em «Conversa Mac-2» (Mac · Máquina Mac).'), findsOneWidget);
    expect(find.descendant(of: find.byType(NavigationRail), matching: find.text('2')), findsOneWidget);

    await tester.tap(find.text('Concluídas'));
    await settle(tester);
    Finder inPanel(Finder f) => find.descendant(of: find.byType(DonePanel), matching: f);
    expect(inPanel(find.byType(DoneCard)), findsNWidgets(2));
    expect(inPanel(find.text('Mac · Máquina Mac · Projeto Mac')), findsOneWidget);
    expect(inPanel(find.text('Casa · Máquina PC · Projeto PC')), findsOneWidget);
    await shot(tester, 'tablet_hubs_concluidas');

    // Responder pelo cartão vai para o hub dele, sem mudar o que está à vista.
    final sent = Completer<dynamic>();
    t.mac.on('chat.send', (p, emit) {
      emit({'type': 'compilot_session', 'session_id': 'Mac-2'});
      return sent.future;
    });
    final card = find.ancestor(of: find.text('Feito em Mac.'), matching: find.byType(DoneCard));
    await tester.enterText(find.descendant(of: card, matching: find.byType(TextField)), 'continua');
    await tester.tap(find.descendant(of: card, matching: find.byTooltip('Enviar')));
    await _breathe(tester);
    expect(t.mac.sent('chat.send').single['prompt'], 'continua');
    expect(t.pc.sent('chat.send'), isEmpty);
    expect(h.current.profile!.id, 'pc');
    expect(inPanel(find.byType(DoneCard)), findsOneWidget);
    sent.complete({'session_id': 'Mac-2', 'text': 'ok', 'is_error': false});
    await _breathe(tester);

    // «Abrir» num cartão do outro hub: a app passa para ele, com a conversa aberta.
    final again = find.ancestor(of: find.textContaining('Conversa Mac 2'), matching: find.byType(DoneCard));
    await tester.tap(find.descendant(of: again, matching: find.text('Abrir')));
    await _breathe(tester);
    expect(h.current.profile!.id, 'mac');
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'Mac-2');
    expect(find.text('Conversa Mac 1'), findsOneWidget);
    expect(find.text('Conversa PC 1'), findsNothing);
    expect(h.of('mac')!.done.count, 0);
    expect(h.of('pc')!.done.count, 1, reason: 'a do outro hub continua por ver');
    await _end(tester, h);
  });

  testWidgets('telemóvel: trocar de hub na folha das máquinas, e voltar com um toque à conversa que lá estava',
      (tester) async {
    setSurface(tester, phone);
    final t = _Two();
    final h = (await tester.runAsync(() => t.open()))!;
    await tester.pumpWidget(CompilotApp(state: h.current));
    await _breathe(tester);
    await tester.tap(find.text('Conversa PC 1'));
    await _breathe(tester);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'PC-1');
    await tester.binding.handlePopRoute();
    await settle(tester);

    await tester.tap(find.byType(MachineBar));
    await settle(tester);
    expect(find.text('Ligar ou desligar hubs'), findsOneWidget);
    await shot(tester, 'phone_hubs_maquinas');
    await tester.tap(find.text('Máquina Mac'));
    await _breathe(tester);
    expect(h.current.profile!.id, 'mac');
    expect(find.text('Conversa Mac 1'), findsOneWidget);
    await tester.tap(find.text('Conversa Mac 1'));
    await _breathe(tester);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'Mac-1');

    // De dentro da conversa: a página dela sai com o hub.
    await tester.tap(find.byTooltip('Voltar a Casa · Máquina PC'));
    await _breathe(tester);
    expect(h.current.profile!.id, 'pc');
    expect(find.byType(ChatView), findsNothing, reason: 'em Casa não se tinha deixado nenhuma aberta');
    expect(find.text('Conversa PC 1'), findsOneWidget);

    await tester.tap(find.byTooltip('Voltar a Mac · Máquina Mac'));
    await _breathe(tester);
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'Mac-1');
    await _end(tester, h);
  });

  testWidgets('definições: o interruptor liga e desliga cada hub, e fica-se na lista', (tester) async {
    setSurface(tester, tablet);
    final t = _Two();
    final h = (await tester.runAsync(() => t.open(both: false)))!;
    await tester.pumpWidget(CompilotApp(state: h.current));
    await _breathe(tester);
    expect(find.textContaining('Casa · '), findsNothing, reason: 'com um só hub não se diz qual é');
    await tester.tap(find.text('Definições'));
    await settle(tester);
    expect(find.byTooltip('Desligar «Casa»'), findsOneWidget);

    await tester.tap(find.descendant(of: find.byTooltip('Ligar «Mac»'), matching: find.byType(Switch)));
    await _breathe(tester);
    expect(_names(h), ['Casa', 'Mac']);
    expect(h.current.profile!.id, 'pc');
    expect(find.textContaining('ligado, à vista'), findsOneWidget);
    await shot(tester, 'tablet_hubs_definicoes');

    // Desligar o que está à vista: a app passa para o outro, ainda nas Definições.
    await tester.tap(find.descendant(of: find.byTooltip('Desligar «Casa»'), matching: find.byType(Switch)));
    await _breathe(tester);
    expect(_names(h), ['Mac']);
    expect(find.byType(HubList), findsOneWidget);
    expect(find.byTooltip('Ligar «Casa»'), findsOneWidget);

    // Com um pedido a correr, pergunta antes.
    final mac = h.current;
    final sent = Completer<dynamic>();
    t.mac.on('chat.send', (p, _) => sent.future);
    mac.chats.send(mac.chats.forSession(mac.session('Mac-1')!), 'faz');
    await tester.pump();
    await tester.tap(find.descendant(of: find.byTooltip('Desligar «Mac»'), matching: find.byType(Switch)));
    await settle(tester);
    expect(find.text('Desligar «Mac»?'), findsOneWidget);
    await tester.tap(find.text('Cancelar'));
    await settle(tester);
    expect(_names(h), ['Mac']);

    await tester.tap(find.descendant(of: find.byTooltip('Desligar «Mac»'), matching: find.byType(Switch)));
    await settle(tester);
    await tester.tap(find.widgetWithText(FilledButton, 'Desligar'));
    await _breathe(tester);
    expect(h.apps, isEmpty);
    expect(find.byType(ConnectScreen), findsOneWidget);
    expect(find.byType(Shell), findsNothing);
    await _end(tester, h);
  });

  testWidgets('tocar numa notificação de outro hub abre a conversa nele', (tester) async {
    setSurface(tester, tablet);
    final t = _Two();
    final h = (await tester.runAsync(() => t.open()))!;
    await tester.pumpWidget(CompilotApp(state: h.current));
    await _breathe(tester);
    h.foreground = false;
    await tester.runAsync(() => t.mac.finish('Mac-2'));
    await tester.pump();
    expect(t.device.notices['Mac-2']?.$2, 'Concluído · Mac · Máquina Mac');
    h.foreground = true;
    t.device.noticeTap!('Mac-2');
    await _breathe(tester);
    expect(h.current.profile!.id, 'mac');
    expect(tester.widget<ChatView>(find.byType(ChatView)).chat.key, 'Mac-2');
    await _end(tester, h);
  });
}
