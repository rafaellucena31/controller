// A área «Ajuda»: fica na calha logo abaixo de «Definições» e explica como
// acertar o teclado físico no Android, com botões que abrem o ecrã certo.
import 'dart:io';

import 'package:compilot_mobile/core/device.dart';
import 'package:compilot_mobile/ui/help/help_screen.dart';
import 'package:compilot_mobile/ui/settings/settings_screen.dart';
import 'package:compilot_mobile/ui/shell.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'chat_view_test.dart' show settle;
import 'fake_hub.dart';
import 'machines_test.dart' show als, machineHub, openWithMachines, phoneSelf;
import 'multi_machine_test.dart' show shot;
import 'shots_helpers.dart';

Finder _button(String label) => find.widgetWithText(FilledButton, label);

void main() {
  setUpAll(loadFonts);

  testWidgets('tablet: «Ajuda» fica na calha logo abaixo de «Definições» e mostra o teclado físico', (tester) async {
    setSurface(tester, tablet);
    final device = FakeDevice(Directory.systemTemp);
    final app = (await tester.runAsync(() => openWithMachines(machineHub([als(), phoneSelf()]), device: device)))!;
    await tester.pumpWidget(host(app, const Shell()));
    await settle(tester);

    final rail = tester.widget<NavigationRail>(find.byType(NavigationRail));
    expect(rail.destinations.map((d) => (d.label as Text).data).toList(),
        ['Conversas', 'Memória', 'Coworking', 'Concluídas', 'Remote', 'Definições', 'Ajuda']);
    expect(tester.getCenter(find.text('Ajuda')).dy, greaterThan(tester.getCenter(find.text('Definições')).dy));
    expect(find.byType(HelpScreen), findsNothing);

    await tester.tap(find.text('Ajuda'));
    await settle(tester);
    expect(find.byType(HelpScreen), findsOneWidget);
    expect(find.text('TECLADO FÍSICO NO ANDROID'), findsOneWidget);
    expect(find.text('Acentos, ? e ~ trocados'), findsOneWidget);
    expect(find.text('Barra em baixo ao escrever'), findsOneWidget);
    expect(find.textContaining('Configurações → Gerenciamento geral → Teclado físico.'), findsOneWidget);
    expect(find.textContaining('«Exibir barra de ferramentas com teclado físico»'), findsOneWidget);
    await shot(tester, 'tablet_help');

    // Cada botão abre o seu ecrã das definições do aparelho.
    await tester.tap(_button('Abrir «Teclado físico»'));
    await settle(tester);
    expect(device.screens, [SystemScreen.physicalKeyboard]);
    await tester.tap(_button('Abrir «Teclado Samsung»'));
    await settle(tester);
    expect(device.screens, [SystemScreen.physicalKeyboard, SystemScreen.keyboard]);
    expect(find.byType(SnackBar), findsNothing);

    // «Definições» continua a abrir as definições.
    await tester.tap(find.text('Definições'));
    await settle(tester);
    expect(find.byType(SettingsScreen), findsOneWidget);
    expect(find.byType(HelpScreen), findsNothing);
    await tester.runAsync(app.close);
  });

  testWidgets('telemóvel: «Ajuda» está na barra de baixo e cabe', (tester) async {
    setSurface(tester, phone);
    final app = (await tester.runAsync(() => openWithMachines(machineHub([als(), phoneSelf()]))))!;
    await tester.pumpWidget(host(app, const Shell()));
    await settle(tester);

    final bar = tester.widget<NavigationBar>(find.byType(NavigationBar));
    expect(bar.destinations.map((d) => (d as NavigationDestination).label).toList(),
        ['Conversas', 'Memória', 'Coworking', 'Concluídas', 'Remote', 'Definições', 'Ajuda']);
    await tester.tap(find.text('Ajuda'));
    await settle(tester);
    expect(find.byType(HelpScreen), findsOneWidget);
    await tester.scrollUntilVisible(_button('Abrir «Teclado Samsung»'), 200);
    expect(tester.takeException(), isNull, reason: 'cabe num telemóvel');
    await shot(tester, 'phone_help');
    await tester.runAsync(app.close);
  });

  testWidgets('um aparelho que não abre o ecrã diz porquê', (tester) async {
    setSurface(tester, tablet);
    final device = FakeDevice(Directory.systemTemp)
      ..screenError = DeviceException('Este aparelho não tem esse ecrã nas definições: procura-o à mão.');
    final app = (await tester.runAsync(() => openWithMachines(machineHub([als(), phoneSelf()]), device: device)))!;
    await tester.pumpWidget(host(app, const Scaffold(body: HelpScreen())));
    await settle(tester);

    await tester.tap(_button('Abrir «Teclado físico»'));
    await settle(tester);
    expect(device.screens, isEmpty);
    expect(find.text('Este aparelho não tem esse ecrã nas definições: procura-o à mão.'), findsOneWidget);
    await tester.runAsync(app.close);
  });

  test('sem o canal do Android, abrir um ecrã das definições dá um erro que se mostra', () async {
    await expectLater(NoDevice().openSystemScreen(SystemScreen.keyboard), throwsA(isA<DeviceException>()));
  });
}
