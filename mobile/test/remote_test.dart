// A área «Remote»: as máquinas do hub, se estão ligadas, e o botão que abre o
// ecrã de cada uma. Fica na calha abaixo de «Concluídas» (que está logo abaixo de «Coworking»).
import 'dart:async';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/chat/chat_view.dart';
import 'package:compilot_mobile/ui/machines.dart';
import 'package:compilot_mobile/ui/screen/remote_screen.dart';
import 'package:compilot_mobile/ui/screen/screen_page.dart';
import 'package:compilot_mobile/ui/settings/settings_screen.dart';
import 'package:compilot_mobile/ui/shell.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'chat_view_test.dart' show settle;
import 'fake_hub.dart';
import 'machines_test.dart' show als, current, machineHub, openWithMachines, phoneSelf;
import 'multi_machine_test.dart'
    show TwoCompanies, alsId, alsName, breathe, instA, instB, machine, shot, wsId, wsName;
import 'shots_helpers.dart';

const _png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==';

/// O hub passa a mostrar ecrãs: a primeira imagem vem logo, as seguintes esperam.
void _screens(FakeHub hub, {bool feature = true, String? own}) {
  hub
    ..on('hub.info', (p, _) => {
          'version': 't',
          if (own != null) 'hostname': own,
          'features': <String>['attach.watch', 'machines', if (feature) 'screen', if (own != null) 'screen.hub']
        })
    ..on('screen.start', (p, _) => {'session': 'e1', 'screen_w': 1920, 'screen_h': 1080})
    ..on(
        'screen.frame',
        (p, _) => p['have'] == null
            ? {'changed': true, 'sum': 7, 'width': 1600, 'height': 900, 'screen_w': 1920, 'screen_h': 1080, 'data': _png}
            : Completer<dynamic>().future)
    ..on('screen.input', (p, _) => {'sent': 0})
    ..on('screen.stop', (p, _) => {'stopped': true});
}

/// Um hub com três máquinas da mesma instância: uma que deixa ver o ecrã,
/// uma que não deixa e uma desligada.
FakeHub _three({bool feature = true}) {
  final hub = machineHub([
    {...als(), 'screen': true},
    {...als(), 'id': 'maq-sem-0002', 'name': 'Portátil'},
    {...als(online: false), 'id': 'maq-off-0003', 'name': 'Servidor', 'screen': true},
    phoneSelf(),
  ]);
  _screens(hub, feature: feature);
  hub.onRaw('machine.watch', (p, emit) {
    emit(current[hub]);
    return Completer<dynamic>().future;
  });
  return hub;
}

/// O botão «Abrir» da máquina [name].
Finder _openOf(String name) {
  final tile = find.ancestor(of: find.text(name), matching: find.byType(Row)).first;
  return find.descendant(of: tile, matching: find.widgetWithText(FilledButton, 'Abrir'));
}

bool _enabled(WidgetTester tester, Finder button) => tester.widget<FilledButton>(button).onPressed != null;

void main() {
  setUpAll(loadFonts);

  testWidgets('tablet: «Remote» fica na calha abaixo de «Concluídas», e mostra as máquinas e o estado',
      (tester) async {
    setSurface(tester, tablet);
    final hub = _three();
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await settle(tester);

    final rail = tester.widget<NavigationRail>(find.byType(NavigationRail));
    expect(rail.destinations.map((d) => (d.label as Text).data).toList(),
        ['Conversas', 'Memória', 'Coworking', 'Concluídas', 'Remote', 'Definições', 'Ajuda']);
    // Por baixo, no ecrã, e não só na lista.
    expect(tester.getCenter(find.text('Remote')).dy, greaterThan(tester.getCenter(find.text('Concluídas')).dy));
    expect(tester.getCenter(find.text('Remote')).dy, lessThan(tester.getCenter(find.text('Definições')).dy));
    expect(find.byType(RemoteScreen), findsNothing);

    await tester.tap(find.text('Remote'));
    await settle(tester);
    expect(find.byType(RemoteScreen), findsOneWidget);
    expect(find.byType(ChatView), findsNothing);

    // As três máquinas (o telemóvel não é uma máquina a que se aceda), com o estado.
    expect(find.text('ALS EUPTFWW069'), findsOneWidget);
    expect(find.text('Portátil'), findsOneWidget);
    expect(find.text('Servidor'), findsOneWidget);
    expect(find.text('App móvel'), findsNothing);
    expect(find.text('online', findRichText: true), findsNWidgets(2));
    expect(find.textContaining('offline · há 2 h', findRichText: true), findsOneWidget);
    expect(find.textContaining('outra instância', findRichText: true), findsNothing);

    // Só a que está ligada e deixa ver o ecrã se pode abrir; as outras dizem porquê.
    expect(_enabled(tester, _openOf('ALS EUPTFWW069')), true);
    expect(_enabled(tester, _openOf('Portátil')), false);
    expect(_enabled(tester, _openOf('Servidor')), false);
    expect(find.textContaining('Não deixa ver o ecrã'), findsOneWidget);
    expect(find.textContaining('Desligada do hub'), findsNothing, reason: '«offline» já o diz');
    expect(find.text(''), findsNothing, reason: 'quem se pode abrir não leva linha de explicação');
    expect(tester.widgetList<MachineDot>(find.byType(MachineDot)).map((d) => d.online).toList(), [true, true, false]);
    await shot(tester, 'tablet_remote');

    await tester.tap(_openOf('ALS EUPTFWW069'));
    await settle(tester);
    expect(find.byType(ScreenPage), findsOneWidget);
    expect(tester.widget<ScreenPage>(find.byType(ScreenPage)).machine.id, 'maq-als-0001');
    expect(hub.sent('screen.start').single, {'machine': 'maq-als-0001'});

    // Ao fechar o ecrã volta-se a «Remote».
    await tester.pageBack();
    await settle(tester);
    expect(find.byType(RemoteScreen), findsOneWidget);
  });

  testWidgets('telemóvel: «Remote» está na barra de baixo, e «Definições» continua a abrir as definições',
      (tester) async {
    setSurface(tester, phone);
    final hub = _three();
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await settle(tester);

    final bar = tester.widget<NavigationBar>(find.byType(NavigationBar));
    expect(bar.destinations.map((d) => (d as NavigationDestination).label).toList(),
        ['Conversas', 'Memória', 'Coworking', 'Concluídas', 'Remote', 'Definições', 'Ajuda']);
    await tester.tap(find.text('Remote'));
    await settle(tester);
    expect(find.byType(RemoteScreen), findsOneWidget);
    expect(_enabled(tester, _openOf('ALS EUPTFWW069')), true);
    expect(tester.takeException(), isNull, reason: 'cabe num telemóvel');
    await shot(tester, 'phone_remote');

    await tester.tap(find.text('Definições'));
    await settle(tester);
    expect(find.byType(SettingsScreen), findsOneWidget);
    expect(find.byType(RemoteScreen), findsNothing);
  });

  testWidgets('hub antigo, sem ecrãs: as máquinas aparecem mas nenhuma se abre, e diz-se porquê', (tester) async {
    setSurface(tester, tablet);
    final hub = _three(feature: false);
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    await tester.pumpWidget(host(app, const RemoteScreen()));
    await settle(tester);
    expect(_enabled(tester, _openOf('ALS EUPTFWW069')), false);
    expect(_enabled(tester, _openOf('Servidor')), false);
    expect(find.textContaining('falta atualizá-lo'), findsNWidgets(3));

    // A ligação cai: as máquinas que se conheciam continuam na lista, como desligadas.
    hub.event('link.status', {'connected': false, 'target': 'teste'});
    await settle(tester);
    expect(find.text('Sem ligação ao hub.'), findsNothing);
    expect(find.text('ALS EUPTFWW069'), findsOneWidget);
    expect(tester.widgetList<MachineDot>(find.byType(MachineDot)).map((d) => d.online).toList(), [false, false, false]);
    expect(_enabled(tester, _openOf('ALS EUPTFWW069')), false);
  });

  testWidgets('sem máquinas, e sem ligação: diz o que se passa', (tester) async {
    setSurface(tester, tablet);
    final hub = machineHub([phoneSelf()]);
    _screens(hub);
    hub.onRaw('machine.watch', (p, emit) {
      emit(current[hub]);
      return Completer<dynamic>().future;
    });
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    await tester.pumpWidget(host(app, const RemoteScreen()));
    await settle(tester);
    expect(find.textContaining('Ainda nenhum COMPILOT se apresentou a este hub'), findsOneWidget);
    expect(find.text('Abrir'), findsNothing);
    expect(find.text('Sem ligação ao hub.'), findsNothing);

    // Sem ligação e sem nunca ter sabido de máquinas.
    await tester.runAsync(app.close);
    await settle(tester);
    expect(find.text('Sem ligação ao hub.'), findsOneWidget);
  });

  testWidgets('hub sem lista de máquinas: diz que não há', (tester) async {
    setSurface(tester, tablet);
    final hub = machineHub([{...als(), 'screen': true}])
      ..on('hub.info', (p, _) => {
            'version': 'antigo',
            'features': <String>['attach.watch']
          });
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    await tester.pumpWidget(host(app, const RemoteScreen()));
    await settle(tester);
    expect(find.text('Este hub não tem lista de máquinas.'), findsOneWidget);
    expect(find.text('Abrir'), findsNothing);
  });

  testWidgets('máquina de outra instância: «Abrir» leva a app para lá e abre o ecrã, sem reabrir a conversa de lá',
      (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies(machines: [
      {...machine(alsId, alsName, instA), 'screen': true},
      {...machine(wsId, wsName, instB), 'screen': true},
    ]);
    _screens(t.a);
    _screens(t.b);
    final app = (await tester.runAsync(t.open))!;
    // Na WS estava-se numa conversa: quem vem abrir o ecrã não a quer por cima.
    app.profile!.places['$instB|$wsId'] = const Place(project: 'q1', session: 'b1');
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    await tester.tap(find.text('Remote'));
    await breathe(tester);

    expect(find.textContaining('outra instância', findRichText: true), findsOneWidget);
    expect(_enabled(tester, _openOf(wsName)), true);
    expect(_enabled(tester, _openOf(alsName)), true);

    await tester.tap(_openOf(wsName));
    await breathe(tester);
    await breathe(tester);

    expect(app.instance, instB);
    expect(find.byType(ScreenPage), findsOneWidget);
    expect(tester.widget<ScreenPage>(find.byType(ScreenPage)).machine.id, wsId);
    expect(t.b.sent('screen.start').single, {'machine': wsId});
    expect(t.a.sent('screen.start'), isEmpty, reason: 'o hub só passa o ecrã dentro da instância da máquina');
    expect(app.reopen, isNull);

    await tester.pageBack();
    await breathe(tester);
    expect(find.byType(RemoteScreen), findsOneWidget, reason: 'continua-se em «Remote»');
    expect(find.byType(ChatView), findsNothing);
    expect(find.text('A abrir…'), findsNothing);
    // Agora a WS é desta instância, e a ALS é que é da outra.
    expect(_enabled(tester, _openOf(alsName)), true);

    await tester.runAsync(app.close);
  });

  testWidgets('máquina registada só pelo ecrã: abre-se em «Remote» e, no fim, volta-se à máquina de antes',
      (tester) async {
    setSurface(tester, tablet);
    final t = TwoCompanies(machines: [
      {...machine(alsId, alsName, instA), 'screen': true},
      {...machine(wsId, wsName, instB), 'online': false, 'share': '', 'screen_server': true, 'screen_only': true},
    ]);
    _screens(t.a);
    _screens(t.b);
    final app = (await tester.runAsync(t.open))!;
    await tester.pumpWidget(host(app, const Shell()));
    await breathe(tester);
    expect(app.machineId, alsId);
    await tester.tap(find.text('Remote'));
    await breathe(tester);
    await tester.tap(_openOf(wsName));
    await breathe(tester);
    await breathe(tester);
    expect(t.b.sent('screen.start').single, {'machine': wsId});
    expect(app.instance, instB);

    await tester.pageBack();
    await breathe(tester);
    await breathe(tester);
    expect(app.instance, instA);
    expect(app.machineId, alsId);
    expect(app.previousMachine, isNull, reason: 'não é um sítio aonde voltar');
    expect(find.byType(RemoteScreen), findsOneWidget);
    await tester.runAsync(app.close);
  });

  /// Um hub que mostra o ecrã da máquina dele ([own]), com estas máquinas.
  Future<(FakeHub, AppState)> ownScreen(WidgetTester tester, String own, List<Json> machines) async {
    setSurface(tester, tablet);
    final hub = machineHub([...machines, phoneSelf()]);
    _screens(hub, own: own);
    hub.onRaw('machine.watch', (p, emit) {
      emit(current[hub]);
      return Completer<dynamic>().future;
    });
    return (hub, (await tester.runAsync(() => openWithMachines(hub)))!);
  }

  testWidgets('hub com --screen e sem COMPILOT: a máquina do hub aparece e abre-se pelo hub', (tester) async {
    final (hub, app) = await ownScreen(tester, 'OS-G0VDC54', []);
    await tester.pumpWidget(host(app, const RemoteScreen()));
    await settle(tester);
    expect(find.textContaining('Ainda nenhum COMPILOT'), findsNothing);
    expect(find.text('OS-G0VDC54'), findsOneWidget);
    expect(find.textContaining('online · pelo hub', findRichText: true), findsOneWidget);
    await tester.tap(_openOf('OS-G0VDC54'));
    await settle(tester);
    expect(hub.sent('screen.start').single, {'machine': 'hub'});
    await tester.pageBack();
    await settle(tester);
    expect(hub.sent('screen.stop').single, {'machine': 'hub', 'session': 'e1'});

    // Sem ligação ao hub não se abre.
    hub.event('link.status', {'connected': false, 'target': 'teste'});
    await settle(tester);
    expect(_enabled(tester, _openOf('OS-G0VDC54')), false);
  });

  testWidgets('COMPILOT e hub na mesma máquina: uma só linha, sempre pelo hub', (tester) async {
    // O COMPILOT dela está fechado, noutra instância e com a opção desligada: não conta.
    final (hub, app) = await ownScreen(tester, 'euptfww069.empresa.pt', [
      {...als(online: false), 'instance': instB, 'visible': true},
      {...als(), 'id': 'maq-longe-0002', 'name': 'Longe', 'host': 'LONGE', 'screen': true},
    ]);
    await tester.pumpWidget(host(app, const RemoteScreen()));
    await settle(tester);
    expect(find.text('Abrir'), findsNWidgets(2));
    expect(find.text('ALS EUPTFWW069'), findsOneWidget);
    expect(find.textContaining('pelo hub', findRichText: true), findsOneWidget);
    expect(find.textContaining('outra instância', findRichText: true), findsNothing);
    final before = app.instance;
    await tester.tap(_openOf('ALS EUPTFWW069'));
    await settle(tester);
    expect(hub.sent('screen.start').single, {'machine': 'hub'});
    expect(app.instance, before, reason: 'o ecrã do hub não é de instância nenhuma');
    await tester.pageBack();
    await settle(tester);
    // A outra máquina continua a abrir-se pelo COMPILOT dela.
    await tester.tap(_openOf('Longe'));
    await settle(tester);
    expect(hub.sent('screen.start').last, {'machine': 'maq-longe-0002'});
  });

  testWidgets('COMPILOT fechado e controller-server a mostrar o ecrã: abre-se na mesma', (tester) async {
    setSurface(tester, tablet);
    final hub = machineHub([
      {...als(online: false), 'screen_server': true},
      phoneSelf(),
    ]);
    _screens(hub);
    hub.onRaw('machine.watch', (p, emit) {
      emit(current[hub]);
      return Completer<dynamic>().future;
    });
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    await tester.pumpWidget(host(app, const RemoteScreen()));
    await settle(tester);
    expect(find.text('online · pelo servidor · COMPILOT não ligado a este hub', findRichText: true), findsOneWidget);
    expect(canSeeScreen(app, app.desktops.single), true);
    await tester.tap(_openOf('ALS EUPTFWW069'));
    await settle(tester);
    expect(hub.sent('screen.start').single, {'machine': 'maq-als-0001'});
    await tester.pageBack();
    await settle(tester);

    // Sem ligação ao hub não se abre.
    hub.event('link.status', {'connected': false, 'target': 'teste'});
    await settle(tester);
    expect(_enabled(tester, _openOf('ALS EUPTFWW069')), false);
  });

  testWidgets('a ligar: vê-se que está a ligar, e o erro só aparece se a ligação não vier', (tester) async {
    setSurface(tester, tablet);
    final hub = _three();
    final app = (await tester.runAsync(() => openWithMachines(hub)))!;
    final m = app.desktops.firstWhere((x) => x.id == 'maq-als-0001');
    hub.event('link.status', {'connected': false, 'target': 'teste'});
    final wait = ScreenPage.linkWait;
    ScreenPage.linkWait = const Duration(seconds: 5);
    addTearDown(() => ScreenPage.linkWait = wait);

    final ready = Completer<void>();
    await tester.pumpWidget(host(app, ScreenPage(app: app, machine: m, prepare: () => ready.future)));
    await tester.pump(const Duration(milliseconds: 300));
    expect(find.text('A ligar a «ALS EUPTFWW069»…'), findsOneWidget);
    expect(find.text('Tentar outra vez'), findsNothing);
    ready.complete();
    await tester.pump(const Duration(seconds: 2));
    expect(find.text('A ligar a «ALS EUPTFWW069»…'), findsOneWidget, reason: 'ainda à espera da ligação');
    expect(hub.sent('screen.start'), isEmpty);

    // Não veio: agora sim, o erro. E «Tentar outra vez» com ligação abre.
    await tester.pump(const Duration(seconds: 6));
    expect(find.text('Sem ligação ao hub.'), findsOneWidget);
    hub.event('link.status', {'connected': true, 'target': 'teste'});
    await settle(tester);
    await tester.tap(find.text('Tentar outra vez'));
    await settle(tester);
    expect(hub.sent('screen.start').single, {'machine': 'maq-als-0001'});
    expect(find.text('Sem ligação ao hub.'), findsNothing);
    await tester.pumpWidget(const SizedBox());
    await tester.runAsync(app.close);
    await settle(tester);
  });

  testWidgets('conversa do hub e folha das máquinas: o botão do ecrã da máquina do hub', (tester) async {
    final (hub, app) = await ownScreen(tester, 'OS-G0VDC54', []);
    await tester.pumpWidget(host(app, const Scaffold(body: Column(children: [MachineLine(machineId: 'hub'), MachineBar()]))));
    await settle(tester);
    await tester.tap(find.byTooltip('Ver o ecrã de «OS-G0VDC54»'));
    await settle(tester);
    expect(hub.sent('screen.start').single, {'machine': 'hub'});
    await tester.pageBack();
    await settle(tester);
    await tester.tap(find.text('Máquinas'));
    await settle(tester);
    await tester.tap(find.byTooltip('Ver o ecrã de «OS-G0VDC54»').last);
    await settle(tester);
    expect(hub.sent('screen.start').length, 2);
    expect(hub.sent('screen.start').last, {'machine': 'hub'});
  });

  test('porque é que uma máquina não se abre', () async {
    final hub = _three();
    final app = await openWithMachines(hub);
    Machine m(String id) => app.desktops.firstWhere((x) => x.id == id);
    expect(remoteBlocked(app, m('maq-als-0001')), '');
    expect(remoteBlocked(app, m('maq-sem-0002')), contains('Não deixa ver o ecrã'));
    expect(remoteBlocked(app, m('maq-off-0003')), contains('Desligada do hub'));

    final old = await openWithMachines(_three(feature: false));
    expect(remoteBlocked(old, old.desktops.first), contains('falta atualizá-lo'));
  });
}
