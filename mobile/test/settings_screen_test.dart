import 'dart:async';
import 'dart:convert';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/memory/memory_auto_page.dart';
import 'package:compilot_mobile/ui/memory/memory_relay_page.dart';
import 'package:compilot_mobile/ui/settings/settings_screen.dart';
import 'package:compilot_mobile/ui/settings/settings_sections.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'cowork_helpers.dart';
import 'fake_hub.dart';

/// Uma app ligada, com as preferências num armazém que o teste pode ler.
Future<(AppState, MemoryStore)> _app(WidgetTester tester, FakeHub hub, {void Function(AppSettings)? setup}) async {
  final store = MemoryStore();
  final settings = AppSettings(prefs: store, secrets: MemoryStore());
  setup?.call(settings);
  final app = await openIn(tester, hub, settings: settings);
  return (app, store);
}

/// O que ficou guardado no dispositivo.
Json _stored(MemoryStore store) => asJson(jsonDecode(store.data['compilot.settings']!));

/// No tablet as secções estão na coluna da esquerda: abre a pedida. No
/// telemóvel vêm todas seguidas, não há o que abrir.
Future<void> _section(WidgetTester tester, Size size, String label) async {
  if (size != wide) return;
  await tester.tap(find.widgetWithText(ListTile, label));
  await tester.pumpAndSettle();
}

Future<void> _pick(WidgetTester tester, String current, String option) async {
  await tapOn(tester, find.text(current).first);
  await tester.tap(find.text(option).last);
  await tester.pumpAndSettle();
}

void main() {
  for (final size in [narrow, wide]) {
    final at = '${size.width.toInt()}x${size.height.toInt()}';

    testWidgets('todas as secções cabem no ecrã ($at)', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      hub.on('memory.info', (p, _) => {
            'enabled': true,
            'accounts': [
              {
                'engine': 'claude',
                'plan': 'max',
                'windows': [
                  {'name': 'five_hour', 'used': 42.0, 'resets_at': '2026-12-20T15:00:00Z'},
                  {'name': 'seven_day_overage_included', 'used': 97.0}
                ],
                'seen': '2026-12-20T10:00:00Z'
              }
            ]
          });
      final (app, _) = await _app(tester, hub, setup: (s) {
        s.sessionPrefix = 'um prefixo com exatamente quarenta letras';
        s.defaultModel = 'claude-um-modelo-com-um-nome-mesmo-muito-comprido-para-caber[1m]';
      });
      app.profile!
        ..mode = 'relay'
        ..name = 'O hub da empresa com um nome comprido'
        ..relayUrl = 'wss://um-relay-com-um-nome-muito-comprido.example.org:8443'
        ..relayRoom = 'sala'
        ..instance = '0f8fad5b-d9cb-469f-a165-70867728950e';
      await tester.pumpWidget(harness(app, const SettingsScreen()));
      expect(find.text('Definições'), findsOneWidget);

      for (final label in ['Ligação', 'Conversas', 'Memória', 'Uso das contas', 'Aparência', 'Sobre']) {
        await _section(tester, size, label);
        expect(find.text(size == wide ? label : label.toUpperCase()), findsWidgets);
      }
      if (size == narrow) {
        // Tudo numa só lista: a primeira e a última secção existem ao mesmo tempo.
        expect(find.byType(LinkSection), findsOneWidget);
        expect(find.byType(AboutSection), findsOneWidget);
        await tester.ensureVisible(find.text('O que esta app não faz'));
        await tester.pumpAndSettle();
      } else {
        expect(find.byType(LinkSection), findsNothing);
        expect(find.byType(AboutSection), findsOneWidget);
      }
    });

    testWidgets('ligação: o perfil, e os textos de cada estado ($at)', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      final (app, _) = await _app(tester, hub);
      await tester.pumpWidget(harness(app, const SettingsScreen()));

      // O perfil em uso (o do openApp: direto a h:1, sem código de instância).
      expect(find.text('rede local'), findsOneWidget);
      expect(find.text('h:1'), findsWidgets);
      expect(find.text('a do hub (sem código)'), findsOneWidget);

      expect(find.text('Ligado'), findsOneWidget);
      expect(find.widgetWithText(OutlinedButton, 'Desligar'), findsOneWidget);
      expect(find.text('Ligar'), findsNothing);

      // A ligação caiu e o núcleo tenta sozinho.
      hub.event('link.status', {'connected': false, 'target': 'teste', 'reconnecting': true});
      await tester.pump();
      expect(find.text('A religar…'), findsOneWidget);
      expect(find.text('A ligação caiu. A app está a tentar de novo sozinha; «Desligar» para de tentar.'),
          findsOneWidget);
      hub.event('link.status',
          {'connected': false, 'target': 'teste', 'reconnecting': true, 'attempts': 1, 'last_error': 'dial tcp: timeout'});
      await tester.pump();
      expect(find.text('A religar… (1)'), findsOneWidget);
      expect(
          find.text('A ligação caiu. A app está a tentar de novo sozinha (1 tentativa falhada); '
              '«Desligar» para de tentar. Último erro: dial tcp: timeout'),
          findsOneWidget);
      hub.event('link.status', {'connected': false, 'target': 'teste', 'reconnecting': true, 'attempts': 3});
      await tester.pump();
      expect(find.text('A religar… (3)'), findsOneWidget);
      expect(find.textContaining('(3 tentativas falhadas)'), findsOneWidget);
      // A religar o botão é «Desligar»: para de tentar.
      await tapOn(tester, find.widgetWithText(OutlinedButton, 'Desligar'));
      expect(hub.sent('link.disconnect'), hasLength(1));

      expect(find.text('Desligado'), findsOneWidget);
      expect(find.textContaining('A ligação caiu'), findsNothing);

      // «Ligar»: enquanto o núcleo não responde, «A ligar…».
      final answer = Completer<Json>();
      hub.on('link.connect', (p, _) => answer.future);
      await tester.ensureVisible(find.widgetWithText(FilledButton, 'Ligar'));
      await tester.tap(find.widgetWithText(FilledButton, 'Ligar'));
      await tester.pump();
      expect(find.text('A ligar…'), findsOneWidget);
      expect(tester.widget<FilledButton>(find.widgetWithText(FilledButton, 'Ligar')).onPressed, isNull);
      expect(hub.sent('link.connect').last, {'keep': false});
      answer.complete({'connected': true, 'target': 'teste'});
      await tester.pumpAndSettle();
      expect(find.text('Ligado'), findsOneWidget);
      await dropLink(tester, hub);
    });
  }

  test('linkStatusText: a ordem dos estados é a da app de secretária', () async {
    final hub = FakeHub();
    final app = await openApp(hub);
    addTearDown(app.dispose);
    expect(linkStatusText(app), ('Ligado', 'on'));
    hub.event('link.status', {'connected': false, 'reconnecting': true, 'attempts': 2});
    expect(linkStatusText(app), ('A religar… (2)', 'wait'));
    // Um pedido de ligação em curso ganha a «A religar…».
    app.connecting = true;
    expect(linkStatusText(app), ('A ligar…', 'wait'));
    app.connecting = false;
    hub.event('link.status', {'connected': false});
    expect(linkStatusText(app), ('Desligado', 'off'));
  });

  testWidgets('«Ligar» que falha mostra o erro do núcleo', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    final (app, _) = await _app(tester, hub);
    await tester.pumpWidget(harness(app, const SettingsScreen()));
    hub.event('link.status', {'connected': false, 'target': 'teste'});
    await tester.pump();
    hub.on('link.connect', (p, _) => throw AgentException('password do link errada'));
    await tapOn(tester, find.widgetWithText(FilledButton, 'Ligar'));
    expect(find.text('password do link errada'), findsOneWidget);
    expect(find.text('Desligado'), findsOneWidget);
  });

  testWidgets('mudar de ligação pede confirmação e fecha o núcleo', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    final (app, _) = await _app(tester, hub);
    await tester.pumpWidget(harness(app, const SettingsScreen()));

    await tapOn(tester, find.text('Mudar de ligação'));
    expect(find.text('Mudar de ligação?'), findsOneWidget);
    expect(find.textContaining('continuam no hub'), findsOneWidget);
    await tester.tap(find.text('Cancelar'));
    await tester.pumpAndSettle();
    expect(app.started, true);
    expect(hub.closed, false);

    await tapOn(tester, find.text('Mudar de ligação'));
    await tester.tap(find.widgetWithText(FilledButton, 'Mudar'));
    await tester.pumpAndSettle();
    expect(app.started, false);
    expect(app.profile, isNull);
    expect(hub.closed, true);
    // Até a app trocar de ecrã, as Definições aguentam-se sem perfil.
    expect(find.text('Sem ligação escolhida.'), findsOneWidget);
    expect(find.text('Desligado'), findsOneWidget);
  });

  testWidgets('«Ligar sozinho ao abrir» e «Avisar quando um pedido acaba» ficam guardados', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    final (app, store) = await _app(tester, hub);
    await tester.pumpWidget(harness(app, const SettingsScreen()));
    expect(app.settings.autoConnect, true);
    expect(app.settings.notify, true);

    await tapOn(tester, find.widgetWithText(SwitchListTile, 'Ligar sozinho ao abrir'));
    expect(app.settings.autoConnect, false);
    expect(_stored(store)['autoConnect'], false);
    expect(tester.widget<SwitchListTile>(find.widgetWithText(SwitchListTile, 'Ligar sozinho ao abrir')).value, false);

    await tapOn(tester, find.widgetWithText(SwitchListTile, 'Avisar quando um pedido acaba'));
    expect(app.settings.notify, false);
    expect(_stored(store)['notify'], false);
  });

  testWidgets('«Continuar sozinho um pedido interrompido» vem ligado e a escolha fica guardada', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    final (app, store) = await _app(tester, hub);
    await tester.pumpWidget(harness(app, const SettingsScreen()));
    expect(app.settings.autoContinue, true);
    final tile = find.widgetWithText(SwitchListTile, 'Continuar sozinho um pedido interrompido');
    await tapOn(tester, tile);
    expect(app.settings.autoContinue, false);
    expect(_stored(store)['autoContinue'], false);
    expect(tester.widget<SwitchListTile>(tile).value, false);

    // Lida de novo, a escolha mantém-se; sem nada guardado, vem ligada.
    final again = AppSettings(prefs: store, secrets: MemoryStore());
    await tester.runAsync(again.load);
    expect(again.autoContinue, false);
    final fresh = AppSettings(prefs: MemoryStore(), secrets: MemoryStore());
    await tester.runAsync(fresh.load);
    expect(fresh.autoContinue, true);
    // Definições guardadas por uma versão anterior, sem esta opção: ligada.
    final older = MemoryStore();
    older.data['compilot.settings'] = jsonEncode(_stored(store)..remove('autoContinue'));
    expect(_stored(older).containsKey('autoContinue'), false);
    expect(_stored(older), isNotEmpty);
    final upgraded = AppSettings(prefs: older, secrets: MemoryStore());
    await tester.runAsync(upgraded.load);
    expect(upgraded.autoContinue, true);
  });

  testWidgets('«Registo da ligação» mostra o que o núcleo escreveu, o mais recente em cima, e copia', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub()
      ..on('link.log', (p, _) => {
            'lines': ['10:00:01 ligado ao hub por rede local', '10:05:00 ligação ao hub caiu: timeout']
          });
    final (app, _) = await _app(tester, hub);
    await tester.pumpWidget(harness(app, const SettingsScreen()));
    await tapOn(tester, find.widgetWithText(OutlinedButton, 'Registo da ligação'));
    expect(find.text('Registo da ligação'), findsWidgets);
    final first = tester.getTopLeft(find.text('10:05:00 ligação ao hub caiu: timeout')).dy;
    final second = tester.getTopLeft(find.text('10:00:01 ligado ao hub por rede local')).dy;
    expect(first, lessThan(second));

    final copied = captureClipboard(tester);
    await tester.tap(find.byTooltip('Copiar tudo'));
    await tester.pumpAndSettle();
    expect(copied.single, '10:00:01 ligado ao hub por rede local\n10:05:00 ligação ao hub caiu: timeout');

    hub.on('link.log', (p, _) => {'lines': <String>[]});
    await tester.tap(find.byTooltip('Atualizar'));
    await tester.pumpAndSettle();
    expect(find.text('Ainda não há nada no registo.'), findsOneWidget);
    expect(find.byTooltip('Copiar tudo'), findsNothing);

    hub.on('link.log', (p, _) => throw AgentException('método desconhecido: "link.log"'));
    await tester.tap(find.byTooltip('Atualizar'));
    await tester.pumpAndSettle();
    expect(find.textContaining('método desconhecido'), findsOneWidget);
  });

  for (final size in [narrow, wide]) {
    final at = '${size.width.toInt()}x${size.height.toInt()}';

    testWidgets('prefixo: guardar chama ui.prefix e fica no dispositivo ($at)', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      final (app, store) = await _app(tester, hub);
      await tester.pumpWidget(harness(app, const SettingsScreen()));
      await _section(tester, size, 'Conversas');
      final field = find.widgetWithText(TextField, 'Prefixo do título das conversas novas');
      expect(tester.widget<TextField>(field).maxLength, 40);
      expect(hub.sent('ui.prefix'), isEmpty);

      // Ao submeter.
      await tester.ensureVisible(field);
      await tester.enterText(field, '  [Tel]  ');
      await tester.testTextInput.receiveAction(TextInputAction.done);
      await tester.pumpAndSettle();
      expect(hub.sent('ui.prefix'), [
        {'prefix': '[Tel]'}
      ]);
      expect(app.settings.sessionPrefix, '[Tel]');
      expect(_stored(store)['sessionPrefix'], '[Tel]');
      expect(find.byTooltip('Guardado'), findsOneWidget);

      // Sem submeter: pouco depois de parar de escrever.
      await tester.enterText(field, 'ALS ·');
      await tester.pump(const Duration(milliseconds: 300));
      expect(hub.sent('ui.prefix'), hasLength(1));
      expect(find.byTooltip('Guardado'), findsNothing);
      await tester.pump(const Duration(milliseconds: 500));
      await tester.pump();
      expect(hub.sent('ui.prefix').last, {'prefix': 'ALS ·'});
      expect(_stored(store)['sessionPrefix'], 'ALS ·');

      // O mesmo valor não volta a ser enviado.
      await tester.testTextInput.receiveAction(TextInputAction.done);
      await tester.pumpAndSettle();
      expect(hub.sent('ui.prefix'), hasLength(2));

      // Mais de 40 caracteres não entram (o hub recusava o pedido).
      await tester.enterText(field, 'x' * 60);
      await tester.testTextInput.receiveAction(TextInputAction.done);
      await tester.pumpAndSettle();
      expect(hub.sent('ui.prefix').last, {'prefix': 'x' * 40});

      // Apagar o prefixo também segue.
      await tester.enterText(field, '');
      await tester.testTextInput.receiveAction(TextInputAction.done);
      await tester.pumpAndSettle();
      expect(hub.sent('ui.prefix').last, {'prefix': ''});
      expect(_stored(store)['sessionPrefix'], '');
    });

    testWidgets('modelo e esforço por omissão ($at)', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      final (app, store) = await _app(tester, hub);
      await tester.pumpWidget(harness(app, const SettingsScreen()));
      await _section(tester, size, 'Conversas');
      // As duas listas começam em «o do Claude Code» (omissão).
      expect(find.text('o do Claude Code'), findsNWidgets(2));

      await _pick(tester, 'o do Claude Code', 'opus');
      expect(app.settings.defaultModel, 'opus');
      expect(_stored(store)['defaultModel'], 'opus');

      await _pick(tester, 'o do Claude Code', 'xhigh');
      expect(app.settings.defaultEffort, 'xhigh');
      expect(_stored(store)['defaultEffort'], 'xhigh');

      // «outro…» aceita um nome à mão, se o hub o aceitar.
      await _pick(tester, 'opus', 'outro…');
      await tester.enterText(find.byType(TextField).last, 'tem espaços!');
      await tester.tap(find.widgetWithText(FilledButton, 'Guardar'));
      await tester.pumpAndSettle();
      expect(find.textContaining('Nome de modelo inválido'), findsOneWidget);
      expect(app.settings.defaultModel, 'opus');

      await _pick(tester, 'opus', 'outro…');
      await tester.enterText(find.byType(TextField).last, 'claude-fable-5-2[1m]');
      await tester.tap(find.widgetWithText(FilledButton, 'Guardar'));
      await tester.pumpAndSettle();
      expect(app.settings.defaultModel, 'claude-fable-5-2[1m]');
      expect(_stored(store)['defaultModel'], 'claude-fable-5-2[1m]');
      expect(find.text('claude-fable-5-2[1m]'), findsOneWidget);

      // E voltar à omissão.
      await _pick(tester, 'claude-fable-5-2[1m]', 'o do Claude Code');
      expect(app.settings.defaultModel, '');
      await _pick(tester, 'xhigh', 'o do Claude Code');
      expect(app.settings.defaultEffort, '');
      expect(_stored(store)['defaultEffort'], '');
    });

    testWidgets('tema: a escolha fica guardada ($at)', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      final (app, store) = await _app(tester, hub);
      var changes = 0;
      app.settings.addListener(() => changes++);
      await tester.pumpWidget(harness(app, const SettingsScreen()));
      await _section(tester, size, 'Aparência');
      SegmentedButton<String> themes() => tester.widget(find.byType(SegmentedButton<String>));
      expect(themes().selected, {'system'});

      await tapOn(tester, find.text('Escuro'));
      expect(app.settings.theme, 'dark');
      expect(_stored(store)['theme'], 'dark');
      expect(themes().selected, {'dark'});
      // A app ouve as preferências para trocar o tema na hora.
      expect(changes, greaterThan(0));

      await tapOn(tester, find.text('Claro'));
      expect(_stored(store)['theme'], 'light');
      await tapOn(tester, find.text('Sistema'));
      expect(_stored(store)['theme'], 'system');

      // O que ficou guardado é lido de volta ao abrir a app.
      await tapOn(tester, find.text('Escuro'));
      final again = AppSettings(prefs: store, secrets: MemoryStore());
      await again.load();
      expect(again.theme, 'dark');
    });

    testWidgets('memória: só com a memória ligada, e abre as páginas dela ($at)', (tester) async {
      setSurface(tester, size);
      final off = FakeHub();
      final (appOff, _) = await _app(tester, off);
      await tester.pumpWidget(harness(appOff, const SettingsScreen()));
      expect(find.text('Memória automática'), findsNothing);
      expect(find.text(size == wide ? 'Memória' : 'MEMÓRIA'), findsNothing);

      final hub = FakeHub();
      hub.on('memory.info', (p, _) => {'enabled': true});
      final (app, _) = await _app(tester, hub);
      await tester.pumpWidget(harness(app, const SettingsScreen()));
      await _section(tester, size, 'Memória');

      await tester.ensureVisible(find.text('Memória automática'));
      await tester.tap(find.text('Memória automática'));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 500));
      expect(find.byType(MemoryAutoPage), findsOneWidget);
      tester.state<NavigatorState>(find.byType(Navigator)).pop();
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 500));

      await tester.tap(find.text('Relay das memórias'));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 500));
      expect(find.byType(MemoryRelayPage), findsOneWidget);
    });

    testWidgets('sobre: o que o hub tem e o que esta app não faz ($at)', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      hub.on('hub.info', (p, _) => {
            'version': '1.42.0',
            'hostname': 'SERVIDOR-01',
            'claude': '2.1.0 (Claude Code)',
            'features': <String>['attach.watch']
          });
      hub.on('link.connect', (p, _) => {'connected': true, 'target': 'direto h:1'});
      final (app, _) = await _app(tester, hub);
      await tester.pumpWidget(harness(app, const SettingsScreen()));
      await _section(tester, size, 'Sobre');

      expect(find.text('1.42.0'), findsOneWidget);
      expect(find.text('SERVIDOR-01'), findsOneWidget);
      expect(find.text('2.1.0 (Claude Code)'), findsOneWidget);
      expect(find.text('desligado'), findsOneWidget, reason: 'este hub não tem Codex');
      expect(find.text('direto h:1'), findsOneWidget);
      expect(find.text('sim'), findsOneWidget);
      expect(find.textContaining('Hub anterior'), findsNothing);

      expect(find.text('O que esta app não faz'), findsOneWidget);
      expect(find.textContaining('Dar ferramentas da máquina ao Claude'), findsOneWidget);
      expect(find.textContaining('Planos: o orquestrador corre no computador'), findsOneWidget);
      expect(find.textContaining('Modo de administração'), findsOneWidget);
      expect(find.textContaining('Variáveis de ambiente e aplicar o Assessment'), findsOneWidget);
    });
  }

  testWidgets('sobre: hub anterior (sem attach.watch) e com Codex', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    hub.on('hub.info', (p, _) => {'version': '1.30.0', 'hostname': 'velho'});
    hub.on('codex.info', (p, _) => {
          'version': 'codex-cli 0.9',
          'default': 'gpt',
          'models': [
            {'slug': 'gpt', 'efforts': <String>[]}
          ]
        });
    final (app, _) = await _app(tester, hub);
    await tester.pumpWidget(harness(app, const SettingsScreen()));
    expect(find.text('codex-cli 0.9'), findsOneWidget);
    expect(find.text('não'), findsOneWidget);
    expect(find.text('Hub anterior: os pedidos feitos noutro dispositivo só aparecem aqui quando acabam.'),
        findsOneWidget);
  });

  testWidgets('uso das contas: sem dados diz porquê', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    final (app, _) = await _app(tester, hub);
    await tester.pumpWidget(harness(app, const SettingsScreen()));
    expect(find.textContaining('Sem dados de uso'), findsOneWidget);
  });
}
