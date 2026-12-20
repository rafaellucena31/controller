import 'dart:io';

import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/ui/common.dart';
import 'package:compilot_mobile/ui/cowork/cowork_screen.dart';
import 'package:compilot_mobile/ui/cowork/share_tile.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'cowork_helpers.dart';
import 'fake_hub.dart';

void main() {
  for (final size in [narrow, wide]) {
    final at = '${size.width.toInt()}x${size.height.toInt()}';

    testWidgets('sem ligação, sem coworking, sem relay e sem links ($at)', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      final cw = FakeCowork(hub, enabled: false);
      final app = await openIn(tester, hub);
      await tester.pumpWidget(harness(app, const CoworkScreen()));

      expect(find.textContaining('Este hub não está ligado a um relay'), findsOneWidget);

      cw.enabled = true;
      cw.push();
      await tester.pump();
      expect(find.textContaining('Ainda não há links.'), findsOneWidget);
      expect(find.textContaining('abre a conversa e escolhe «Coworking»'), findsOneWidget);

      hub.event('link.status', {'connected': false, 'target': 'teste'});
      await tester.pump();
      expect(find.text('Sem ligação ao hub.'), findsOneWidget);
      expectNoAttach(hub);
    });

    testWidgets('hub sem coworking ($at)', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      hub.on('cowork.watch', (p, _) => throw AgentException('método desconhecido: "cowork.watch"'));
      final app = await openIn(tester, hub);
      await tester.pumpWidget(harness(app, const CoworkScreen()));
      expect(app.cowork, isNull);
      expect(find.text('Este hub não tem coworking.'), findsOneWidget);
    });

    testWidgets('lista os links por conversa, com o estado de cada um ($at)', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      FakeCowork(hub, shares: [
        shareJson('a', guests: ['Chrome · Android', 'Safari · iPhone'], memoryWrite: true, turn: 't1'),
        shareJson('b', level: 'view', online: false),
        shareJson('c', session: 's2', title: 'Conversa B', pending: true),
      ]);
      final app = await openIn(tester, hub);
      await tester.pumpWidget(harness(app, const CoworkScreen()));

      // Um cabeçalho por conversa, com o projeto.
      expect(find.text('3 links · 2 ligados'), findsOneWidget);
      final headerA = find.ancestor(of: find.text('Conversa A'), matching: find.byType(Column)).first;
      expect(find.descendant(of: headerA, matching: find.text('Projeto')), findsOneWidget);

      // Os três estados, com as palavras da app de secretária.
      Finder inTile(String id, Finder f) => find.descendant(of: find.byKey(ValueKey(id)), matching: f);
      expect(inTile('a', find.text('Ligado agora: Chrome · Android, Safari · iPhone')), findsOneWidget);
      expect(inTile('a', find.text('acesso completo')), findsOneWidget);
      expect(inTile('a', find.text('pode corrigir a memória')), findsOneWidget);
      expect(inTile('a', find.text('pedido a correr')), findsOneWidget);
      expect(inTile('a', find.textContaining('criado a ')), findsOneWidget);
      expect(inTile('a', find.text('computador desligado')), findsNothing);
      // Os botões têm altura para o dedo.
      for (final b in tester.widgetList<TextButton>(inTile('a', find.bySubtype<TextButton>()))) {
        expect(tester.getSize(find.byWidget(b)).height, greaterThanOrEqualTo(44));
      }
      expect(inTile('a', find.bySubtype<TextButton>()), findsNWidgets(3));

      await scrollTo(tester, find.byKey(const ValueKey('b')));
      expect(inTile('b', find.text('Ninguém ligado')), findsOneWidget);
      expect(inTile('b', find.text('só ver')), findsOneWidget);
      expect(inTile('b', find.text('computador desligado')), findsOneWidget);
      expect(inTile('b', find.textContaining('não consegue pedir nada')), findsOneWidget);
      // Só ver: não há memória para dar.
      expect(inTile('b', find.textContaining('«pode corrigir a memória»')), findsNothing);

      // À espera do relay: ainda não há link para copiar nem memória para mudar.
      await scrollTo(tester, find.byKey(const ValueKey('c')));
      expect(find.text('Conversa B'), findsOneWidget);
      expect(inTile('c', find.text('A aguardar registo no relay')), findsOneWidget);
      expect(inTile('c', find.text('computador desligado')), findsNothing);
      expect(inTile('c', find.textContaining('«pode corrigir a memória»')), findsNothing);
      final copy = tester.widget<TextButton>(inTile('c', find.widgetWithText(TextButton, 'Copiar link')));
      expect(copy.onPressed, isNull);
      expect(inTile('c', find.text('Revogar')), findsOneWidget);
      expectNoAttach(hub);
    });
  }

  testWidgets('a data de criação mostra o dia e a hora', (tester) async {
    expect(shareWhen(DateTime(2026, 12, 9, 8, 5)), '09/12/2026 08:05');
    expect(shareWhen(null), '');
  });

  testWidgets('sem relay mas com links: avisa e deixa geri-los', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    FakeCowork(hub, enabled: false, shares: [shareJson('a')]);
    final app = await openIn(tester, hub);
    await tester.pumpWidget(harness(app, const CoworkScreen()));
    expect(find.textContaining('não dá para criar links novos'), findsOneWidget);
    expect(find.byType(ShareTile), findsOneWidget);
    expect(find.byTooltip('Criar outro link para esta conversa'), findsNothing);
  });

  testWidgets('copiar o link', (tester) async {
    setSurface(tester, narrow);
    final copied = captureClipboard(tester);
    final hub = FakeHub();
    FakeCowork(hub, shares: [shareJson('a')]);
    final app = await openIn(tester, hub);
    await tester.pumpWidget(harness(app, const CoworkScreen()));

    await tapOn(tester, find.text('Copiar link'));
    expect(copied, ['https://relay.example/#segredo-a']);
    expect(find.text('Link copiado.'), findsOneWidget);
    expectNoAttach(hub);
  });

  testWidgets('revogar pede confirmação e só então chama o hub', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    FakeCowork(hub, shares: [shareJson('a'), shareJson('b', session: 's2', title: 'Conversa B')]);
    final app = await openIn(tester, hub);
    await tester.pumpWidget(harness(app, const CoworkScreen()));
    final revokeA = find.descendant(of: find.byKey(const ValueKey('a')), matching: find.text('Revogar'));
    expect(find.text('2 links'), findsOneWidget);

    await tapOn(tester, revokeA);
    expect(find.text('Revogar este link de «Conversa A»?'), findsOneWidget);
    expect(find.text('Deixa de funcionar já, e quem estiver ligado por ele sai.'), findsOneWidget);
    await tester.tap(find.text('Cancelar'));
    await tester.pumpAndSettle();
    expect(hub.sent('cowork.revoke'), isEmpty);
    expect(find.byKey(const ValueKey('a')), findsOneWidget);
    expect(find.text('2 links'), findsOneWidget);

    await tapOn(tester, revokeA);
    await tester.tap(find.widgetWithText(FilledButton, 'Revogar'));
    await tester.pumpAndSettle();
    expect(hub.sent('cowork.revoke'), [
      {'id': 'a'}
    ]);
    // A lista nova veio do hub: o link e o grupo dele saíram.
    expect(find.byKey(const ValueKey('a')), findsNothing);
    expect(find.text('Conversa A'), findsNothing);
    expect(find.byKey(const ValueKey('b')), findsOneWidget);
    expect(find.text('1 link'), findsOneWidget);
    expectNoAttach(hub);
  });

  testWidgets('revogar: o erro do hub aparece e o link fica', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    FakeCowork(hub, shares: [shareJson('a')]);
    hub.on('cowork.revoke', (p, _) => throw AgentException('o link foi cortado, mas não consegui gravar isso'));
    final app = await openIn(tester, hub);
    await tester.pumpWidget(harness(app, const CoworkScreen()));

    await tapOn(tester, find.text('Revogar'));
    await tester.tap(find.widgetWithText(FilledButton, 'Revogar'));
    await tester.pumpAndSettle();
    expect(find.text('o link foi cortado, mas não consegui gravar isso'), findsOneWidget);
    expect(find.byType(ShareTile), findsOneWidget);
    // Os botões voltam a estar disponíveis.
    expect(tester.widget<TextButton>(find.widgetWithText(TextButton, 'Revogar')).onPressed, isNotNull);
  });

  testWidgets('«pode corrigir a memória»: dar pede confirmação, tirar não', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    FakeCowork(hub, shares: [shareJson('a')]);
    final app = await openIn(tester, hub);
    await tester.pumpWidget(harness(app, const CoworkScreen()));

    await tapOn(tester, find.text('Dar «pode corrigir a memória»'));
    expect(find.text('Dar a este link «pode corrigir a memória»?'), findsOneWidget);
    expect(find.textContaining('sem passar por «Por rever»'), findsOneWidget);
    await tester.tap(find.text('Cancelar'));
    await tester.pumpAndSettle();
    expect(hub.sent('cowork.setMemory'), isEmpty);

    await tapOn(tester, find.text('Dar «pode corrigir a memória»'));
    await tester.tap(find.widgetWithText(FilledButton, 'Dar'));
    await tester.pumpAndSettle();
    expect(hub.sent('cowork.setMemory'), [
      {'id': 'a', 'memory_write': true}
    ]);
    expect(find.text('pode corrigir a memória'), findsOneWidget);

    await tapOn(tester, find.text('Tirar «pode corrigir a memória»'));
    expect(find.byType(AlertDialog), findsNothing);
    expect(hub.sent('cowork.setMemory').last, {'id': 'a', 'memory_write': false});
    expect(find.text('pode corrigir a memória'), findsNothing);
    expect(find.text('Dar «pode corrigir a memória»'), findsOneWidget);
    expectNoAttach(hub);
  });

  for (final size in [narrow, wide]) {
    testWidgets('o atalho do grupo abre a folha da conversa (${size.width.toInt()})', (tester) async {
      setSurface(tester, size);
      final hub = FakeHub();
      FakeCowork(hub, shares: [shareJson('a')]);
      final app = await openIn(tester, hub);
      await tester.pumpWidget(harness(app, const CoworkScreen()));

      await tapOn(tester, find.byTooltip('Criar outro link para esta conversa'));
      // Folha em baixo no telemóvel, diálogo no tablet.
      expect(find.byType(Dialog), size == wide ? findsOneWidget : findsNothing);
      expect(find.byType(BottomSheet), size == wide ? findsNothing : findsOneWidget);
      expect(find.textContaining('Um link secreto que abre «Conversa A»'), findsOneWidget);
      // O link da conversa está lá, e na folha também se pode revogar.
      expect(find.byKey(const ValueKey('a')), findsNWidgets(2));
      await tapOn(tester, find.byTooltip('Fechar'));
      expect(find.textContaining('Um link secreto'), findsNothing);
      expectNoAttach(hub);
    });
  }

  testWidgets('em nenhum dos passos (ver, criar, memória, revogar, religar) há cowork.attach', (tester) async {
    setSurface(tester, narrow);
    final hub = FakeHub();
    final cw = FakeCowork(hub, shares: [shareJson('a', online: false), shareJson('b', session: 's2', title: 'Conversa B')]);
    final app = await openIn(tester, hub);
    await tester.pumpWidget(harness(
        app,
        Builder(
            builder: (context) => Column(children: [
                  TextButton(
                      onPressed: () => showCoworkSheet(context, session: AppScope.read(context).session('s1')!),
                      child: const Text('abrir a folha')),
                  const Expanded(child: CoworkScreen()),
                ]))));

    // Ver a lista, com um link sem computador (o caso em que a app de
    // secretária faria attach).
    expect(find.text('computador desligado'), findsOneWidget);

    // Criar um link na folha da conversa.
    await tester.tap(find.text('abrir a folha'));
    await tester.pumpAndSettle();
    await tapOn(tester, find.text('Criar outro link para esta conversa'));
    await tapOn(tester, find.widgetWithText(FilledButton, 'Criar link'));
    expect(hub.sent('cowork.create'), hasLength(1));
    await tapOn(tester, find.byTooltip('Fechar'));

    // Memória e revogar no ecrã.
    final b = find.byKey(const ValueKey('b'));
    await scrollTo(tester, b);
    await tapOn(tester, find.descendant(of: b, matching: find.text('Dar «pode corrigir a memória»')));
    await tester.tap(find.widgetWithText(FilledButton, 'Dar'));
    await tester.pumpAndSettle();
    await tapOn(tester, find.descendant(of: b, matching: find.text('Revogar')));
    await tester.tap(find.widgetWithText(FilledButton, 'Revogar'));
    await tester.pumpAndSettle();

    // Um convidado entra, a ligação cai e volta: listas novas, watch novo.
    cw.shares.first['guests'] = ['Firefox · Linux'];
    cw.push();
    await tester.pump();
    hub.event('link.status', {'connected': false, 'target': 'teste', 'reconnecting': true});
    await tester.pump();
    hub.event('link.status', {'connected': true, 'target': 'teste'});
    await tester.pump();
    await tester.pump();
    expect(find.text('Ligado agora: Firefox · Linux'), findsOneWidget);
    expect(find.text('2 links · 1 ligado'), findsOneWidget);

    expect(coworkCalls(hub).toSet(), {'cowork.watch', 'cowork.create', 'cowork.setMemory', 'cowork.revoke'});
    expectNoAttach(hub);
    await dropLink(tester, hub);
  });

  test('o código da app não tem nenhuma chamada a cowork.attach', () {
    // Guarda contra alguém o juntar à API «para ficar igual à app de
    // secretária»: lá o attach dá as ferramentas daquela máquina; aqui tirava-as.
    final offenders = <String>[];
    for (final f in Directory('lib').listSync(recursive: true).whereType<File>()) {
      if (!f.path.endsWith('.dart')) continue;
      final lines = f.readAsLinesSync();
      for (var i = 0; i < lines.length; i++) {
        final code = lines[i].split('//').first;
        if (code.contains('cowork.attach')) offenders.add('${f.path}:${i + 1}');
      }
    }
    expect(offenders, isEmpty);
  });
}
