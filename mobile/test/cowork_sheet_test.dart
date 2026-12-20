import 'dart:async';
import 'dart:math';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/common.dart';
import 'package:compilot_mobile/ui/cowork/cowork_screen.dart';
import 'package:compilot_mobile/ui/cowork/cowork_sheet.dart';
import 'package:compilot_mobile/ui/cowork/share_tile.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'cowork_helpers.dart';
import 'fake_hub.dart';

final _suggested = RegExp(r'^[a-hjkmnp-z2-9]{4}(-[a-hjkmnp-z2-9]{4}){3}$');

/// Um ecrã com um botão que abre a folha de coworking da conversa s1.
Widget _opener(AppState app) => harness(
    app,
    Builder(
        builder: (context) => Center(
              child: TextButton(
                  onPressed: () => showCoworkSheet(context, session: AppScope.read(context).session('s1')!),
                  child: const Text('abrir')),
            )));

Future<void> _open(WidgetTester tester) async {
  await tester.tap(find.text('abrir'));
  await tester.pumpAndSettle();
}

String _typed(WidgetTester tester) => tester.widget<TextField>(find.byType(TextField)).controller!.text;

FilledButton _createButton(WidgetTester tester) =>
    tester.widget<FilledButton>(find.widgetWithText(FilledButton, 'Criar link'));

void main() {
  test('a password sugerida: 16 caracteres fáceis de ditar, em grupos de 4', () {
    final seen = <String>{};
    for (var i = 0; i < 200; i++) {
      final s = suggestPassword();
      expect(s, matches(_suggested));
      expect(s.length, 19);
      seen.add(s);
    }
    expect(seen.length, 200, reason: 'cada sugestão é nova');
    // Nenhuma das letras que se confundem: i, l, o, 0 e 1.
    expect(suggestPassword(Random(1)), isNot(matches(RegExp('[ilo01]'))));
  });

  for (final size in [narrow, wide]) {
    final at = '${size.width.toInt()}x${size.height.toInt()}';

    testWidgets('criar um link: o que segue para o hub e a password mostrada uma vez ($at)', (tester) async {
      setSurface(tester, size);
      final copied = captureClipboard(tester);
      final hub = FakeHub();
      FakeCowork(hub);
      final store = MemoryStore();
      final secrets = MemoryStore();
      final app = await openIn(tester, hub, settings: AppSettings(prefs: store, secrets: secrets));
      await tester.pumpWidget(_opener(app));
      await _open(tester);
      expect(find.byType(Dialog), size == wide ? findsOneWidget : findsNothing);

      // O formulário já traz uma sugestão, e «gerar outra» troca-a.
      final first = _typed(tester);
      expect(first, matches(_suggested));
      await tapOn(tester, find.byTooltip('Gerar outra'));
      final password = _typed(tester);
      expect(password, matches(_suggested));
      expect(password, isNot(first));

      // O aviso de que as ferramentas são as de um computador.
      expect(find.textContaining('Esta app não dá ferramentas ao link'), findsOneWidget);

      await tapOn(tester, find.widgetWithText(FilledButton, 'Criar link'));
      expect(hub.sent('cowork.create'), [
        {'session': 's1', 'password': password, 'level': 'full', 'memory_write': false}
      ]);

      // O link e a password aparecem, com o aviso de que é a única vez.
      final tile = find.byType(ShareTile);
      expect(tile, findsOneWidget);
      expect(find.descendant(of: tile, matching: find.text(password)), findsOneWidget);
      expect(find.text('Guarda-a agora: não volta a aparecer.'), findsOneWidget);
      expect(find.text('https://relay.example/#segredo-novo1'), findsOneWidget);
      // O formulário deu lugar a «criar outro»: a password usada não fica numa caixa.
      expect(find.byType(TextField), findsNothing);
      expect(find.text('Criar outro link para esta conversa'), findsOneWidget);

      await tapOn(tester, find.text('Copiar password'));
      expect(find.text('Password copiada.'), findsOneWidget);
      await tapOn(tester, find.text('Copiar link'));
      expect(copied, [password, 'https://relay.example/#segredo-novo1']);

      // Nada disto foi guardado no dispositivo.
      for (final v in [...store.data.values, ...secrets.data.values]) {
        expect(v, isNot(contains(password)));
      }

      // Fechar e voltar a abrir: o link continua, a password já não.
      await tapOn(tester, find.byTooltip('Fechar'));
      await _open(tester);
      expect(find.byType(ShareTile), findsOneWidget);
      expect(find.text(password), findsNothing);
      expect(find.text('Guarda-a agora: não volta a aparecer.'), findsNothing);
      expect(find.text('Copiar password'), findsNothing);
      expectNoAttach(hub);
    });

    testWidgets('nível e memória: «só ver» nunca leva memória ($at)', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      FakeCowork(hub);
      final app = await openIn(tester, hub);
      await tester.pumpWidget(_opener(app));
      await _open(tester);

      // Completo com memória.
      await tapOn(tester, find.text('Pode corrigir a memória'));
      await tapOn(tester, find.widgetWithText(FilledButton, 'Criar link'));
      expect(hub.sent('cowork.create').last, containsPair('level', 'full'));
      expect(hub.sent('cowork.create').last, containsPair('memory_write', true));
      expect(find.text('pode corrigir a memória'), findsOneWidget);

      // Outro, só ver: a caixa da memória some e o que estava marcado não segue.
      await tapOn(tester, find.text('Criar outro link para esta conversa'));
      await tapOn(tester, find.text('Pode corrigir a memória'));
      await tapOn(tester, find.text('Só ver a conversa'));
      expect(find.text('Pode corrigir a memória'), findsNothing);
      await tapOn(tester, find.widgetWithText(FilledButton, 'Criar link'));
      final sent = hub.sent('cowork.create').last;
      expect(sent.keys.toSet(), {'session', 'password', 'level', 'memory_write'});
      expect(sent['level'], 'view');
      expect(sent['memory_write'], false);
      expect(find.byType(ShareTile), findsNWidgets(2));
      expect(find.text('só ver'), findsOneWidget);
      // Cada link mostra a sua password.
      expect(find.text('Guarda-a agora: não volta a aparecer.'), findsNWidgets(2));
      expectNoAttach(hub);
    });
  }

  testWidgets('password curta: não deixa criar', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    FakeCowork(hub);
    final app = await openIn(tester, hub);
    await tester.pumpWidget(_opener(app));
    await _open(tester);

    await tester.enterText(find.byType(TextField), '1234567');
    await tester.pumpAndSettle();
    expect(_createButton(tester).onPressed, isNull);
    expect(find.text('Pelo menos 8 caracteres.'), findsOneWidget);
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pump();
    expect(hub.sent('cowork.create'), isEmpty);

    // Conta caracteres, não unidades UTF-16: oito emojis chegam.
    await tester.enterText(find.byType(TextField), '😀😀😀😀😀😀😀');
    await tester.pump();
    expect(_createButton(tester).onPressed, isNull);
    await tester.enterText(find.byType(TextField), '12345678');
    await tester.pump();
    expect(_createButton(tester).onPressed, isNotNull);
  });

  testWidgets('erro ao criar: aparece na folha, e a password não é dada como criada', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    FakeCowork(hub);
    hub.on('cowork.create', (p, _) => throw AgentException('já há 32 links em vigor: revoga algum primeiro'));
    final app = await openIn(tester, hub);
    await tester.pumpWidget(_opener(app));
    await _open(tester);
    final password = _typed(tester);

    await tapOn(tester, find.widgetWithText(FilledButton, 'Criar link'));
    expect(find.text('já há 32 links em vigor: revoga algum primeiro'), findsOneWidget);
    expect(find.byType(ShareTile), findsNothing);
    expect(find.text('Guarda-a agora: não volta a aparecer.'), findsNothing);
    // Pode tentar de novo com a mesma password.
    expect(_typed(tester), password);
    expect(_createButton(tester).onPressed, isNotNull);
  });

  testWidgets('enquanto o hub cria, o botão fica parado; o link aparece mesmo antes da lista nova', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    FakeCowork(hub);
    final answer = Completer<Json>();
    hub.on('cowork.create', (p, _) => answer.future);
    final app = await openIn(tester, hub);
    await tester.pumpWidget(_opener(app));
    await _open(tester);
    final password = _typed(tester);

    await tapOn(tester, find.widgetWithText(FilledButton, 'Criar link'));
    expect(find.text('A criar…'), findsOneWidget);
    expect(tester.widget<FilledButton>(find.byType(FilledButton)).onPressed, isNull);

    // A resposta chega sem o cowork.watch ter mandado a lista nova.
    answer.complete(shareJson('lento'));
    await tester.pumpAndSettle();
    expect(app.cowork!.shares, isEmpty);
    expect(find.byKey(const ValueKey('lento')), findsOneWidget);
    expect(find.text(password), findsOneWidget);
    expect(hub.sent('cowork.create'), hasLength(1));
  });

  testWidgets('sem relay: mostra os links mas não o formulário', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    FakeCowork(hub, enabled: false, shares: [shareJson('a'), shareJson('z', session: 's2')]);
    final app = await openIn(tester, hub);
    await tester.pumpWidget(_opener(app));
    await _open(tester);
    // Só os links desta conversa.
    expect(find.byType(ShareTile), findsOneWidget);
    expect(find.byKey(const ValueKey('a')), findsOneWidget);
    expect(find.textContaining('não há por onde abrir um link novo'), findsOneWidget);
    expect(find.text('Criar link'), findsNothing);
    expect(find.text('Criar outro link para esta conversa'), findsNothing);
  });

  testWidgets('hub sem coworking, e ligação caída com a folha aberta', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    hub.on('session.list', (p, _) => [
          {'id': 's1', 'project': 'p1', 'title': 'Conversa A'}
        ]);
    hub.on('cowork.watch', (p, _) => throw AgentException('método desconhecido: "cowork.watch"'));
    final app = await openIn(tester, hub);
    await tester.pumpWidget(_opener(app));
    await _open(tester);
    expect(find.text('Este hub não tem coworking.'), findsOneWidget);
    expect(find.text('Criar link'), findsNothing);

    hub.event('link.status', {'connected': false, 'target': 'teste'});
    await tester.pump();
    expect(find.text('Sem ligação ao hub.'), findsOneWidget);
  });

  testWidgets('revogar na folha tira o link e a password dele', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    FakeCowork(hub);
    final app = await openIn(tester, hub);
    await tester.pumpWidget(_opener(app));
    await _open(tester);
    final password = _typed(tester);
    await tapOn(tester, find.widgetWithText(FilledButton, 'Criar link'));
    expect(find.text(password), findsOneWidget);

    await tapOn(tester, find.text('Revogar'));
    expect(find.text('Revogar este link de «Conversa A»?'), findsOneWidget);
    await tester.tap(find.widgetWithText(FilledButton, 'Revogar'));
    await tester.pumpAndSettle();
    expect(hub.sent('cowork.revoke'), [
      {'id': 'novo1'}
    ]);
    expect(find.byType(ShareTile), findsNothing);
    expect(find.text(password), findsNothing);
    // Sem links, o formulário volta, com outra sugestão.
    expect(_typed(tester), isNot(password));
    expectNoAttach(hub);
  });
}
