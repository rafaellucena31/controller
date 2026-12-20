// Aceitar uma proposta cuja nota mudou entretanto. O hub recusa («a nota mudou
// desde que foi lida»); antes a app mostrava esse erro e não havia mais nada a
// fazer. Agora mostra a nota de agora e deixa aceitar por cima dela.
import 'package:compilot_mobile/api/memory_api.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/ui/memory/mem_common.dart';
import 'package:compilot_mobile/ui/memory/memory_screen.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';
import 'memory_helpers.dart';

const _conflict = 'a nota mudou desde que foi lida: lê-a de novo';

/// Um hub com uma proposta de alteração à nota «regras», que entretanto mudou.
/// [version] é a versão que a nota tem agora no hub.
FakeHub _hub({bool over = true, String action = 'update', String? project = 'p1'}) {
  final hub = memHub();
  hub.on('hub.info', (p, _) => {
        'version': 't',
        'features': ['attach.watch', if (over) 'memory.over']
      });
  var pending = [proposalJson('a1', 'regras', action: action, project: project, body: 'texto proposto')];
  hub.on('memory.review.list', (p, _) => pending);
  hub.on('memory.read', (p, _) => noteJson('regras', body: 'texto de agora', version: 'v2'));
  hub.on('memory.review.accept', (p, _) {
    if (p['over'] != 'v2') throw AgentException(_conflict);
    pending = [];
    return {'id': p['id'], 'status': 'accepted'};
  });
  hub.on('memory.review.reject', (p, _) {
    pending = [];
    return {'id': p['id'], 'status': 'rejected'};
  });
  return hub;
}

Future<void> _accept(WidgetTester tester) => tapOn(tester, find.widgetWithText(FilledButton, 'Aceitar'));

void main() {
  test('o que o hub diz quando a nota mudou ou já não existe', () {
    expect(noteChanged(_conflict), true);
    expect(noteChanged('AgentException: $_conflict'), true);
    expect(noteChanged('a nota não existe'), false);
    expect(noteChanged('o projeto mudou de sítio'), false, reason: 'só o conflito de versões abre a pergunta');
    expect(noteGone('a nota não existe'), true);
    expect(noteGone(_conflict), false);
    expect(noteGone('sem ligação ao hub'), false);
  });

  testWidgets('a nota mudou: mostra-o e «Aceitar na mesma» aceita por cima da versão de agora', (tester) async {
    final hub = _hub();
    final app = await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);

    expect(find.text('A nota mudou depois desta proposta'), findsOneWidget);
    expect(find.textContaining('Aceitar troca o texto de agora pelo da proposta.'), findsOneWidget);
    expect(find.text(_conflict), findsNothing, reason: 'o erro do hub não vai para o ecrã');
    expect(hub.sent('memory.read').single, {'project': 'p1', 'name': 'regras'});

    await tapOn(tester, find.widgetWithText(FilledButton, 'Aceitar na mesma'));
    expect(hub.sent('memory.review.accept'), [
      {'id': 'a1'},
      {'id': 'a1', 'over': 'v2'},
    ]);
    expect(find.text('A nota mudou depois desta proposta'), findsNothing);
    expect(find.text('regras'), findsNothing, reason: 'a proposta saiu da lista');
    expect(app.pendingReviews, 0);
    expect(tester.takeException(), isNull);
  });

  testWidgets('uma nota da empresa lê-se sem projeto', (tester) async {
    final hub = _hub(project: null);
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    expect(hub.sent('memory.read').single, {'project': '', 'name': 'regras'});
  });

  testWidgets('«Ver diferenças» mostra a nota de agora contra a proposta e volta à pergunta', (tester) async {
    final hub = _hub();
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    await tapOn(tester, find.widgetWithText(TextButton, 'Ver diferenças'));
    expect(find.text('Diferenças · regras'), findsOneWidget);
    expect(find.textContaining('texto de agora'), findsWidgets);
    expect(find.textContaining('texto proposto'), findsWidgets);

    await tester.pageBack();
    await tester.pumpAndSettle();
    // De volta à pergunta, com a nota lida outra vez (pode ter mudado de novo).
    expect(find.text('A nota mudou depois desta proposta'), findsOneWidget);
    expect(hub.sent('memory.read').length, 2);

    await tapOn(tester, find.widgetWithText(TextButton, 'Cancelar'));
    expect(find.text('A nota mudou depois desta proposta'), findsNothing);
    expect(hub.sent('memory.review.accept').length, 1, reason: 'cancelar não aceita');
    expect(find.text('regras'), findsOneWidget, reason: 'a proposta continua à espera');
    expect(find.text(_conflict), findsNothing);
  });

  testWidgets('proposta de apagar: as diferenças mostram o que se perde, sem texto proposto', (tester) async {
    final hub = _hub(action: 'delete');
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    await tapOn(tester, find.widgetWithText(TextButton, 'Ver diferenças'));
    expect(find.text('Diferenças · regras'), findsOneWidget);
    expect(find.textContaining('texto de agora'), findsWidgets);
    expect(find.textContaining('texto proposto'), findsNothing);
  });

  testWidgets('se a nota muda outra vez enquanto se decide, volta a perguntar com a nova', (tester) async {
    final hub = _hub();
    var version = 'v1';
    hub.on('memory.read', (p, _) => noteJson('regras', body: 'texto', version: version));
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    version = 'v2'; // mudou com a pergunta no ecrã
    await tapOn(tester, find.widgetWithText(FilledButton, 'Aceitar na mesma'));
    expect(hub.sent('memory.review.accept').last, {'id': 'a1', 'over': 'v1'});
    expect(find.text('A nota mudou depois desta proposta'), findsOneWidget);

    await tapOn(tester, find.widgetWithText(FilledButton, 'Aceitar na mesma'));
    expect(hub.sent('memory.review.accept').last, {'id': 'a1', 'over': 'v2'});
    expect(find.text('A nota mudou depois desta proposta'), findsNothing);
    expect(find.text('regras'), findsNothing);
  });

  testWidgets('proposta de apagar: diz que apaga a nota como está agora', (tester) async {
    final hub = _hub(action: 'delete');
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    expect(find.textContaining('Aceitar apaga a nota como ela está agora.'), findsOneWidget);
    await tapOn(tester, find.widgetWithText(FilledButton, 'Aceitar na mesma'));
    expect(hub.sent('memory.review.accept').last, {'id': 'a1', 'over': 'v2'});
  });

  testWidgets('a nota já não existe: oferece rejeitar a proposta', (tester) async {
    final hub = _hub();
    hub.on('memory.read', (p, _) => throw AgentException('a nota não existe'));
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    expect(find.text('A nota «regras» já não existe'), findsOneWidget);
    await tapOn(tester, find.widgetWithText(FilledButton, 'Rejeitar a proposta'));
    expect(hub.sent('memory.review.reject').single, {'id': 'a1', 'why': 'a nota já não existe'});
    expect(find.text('regras'), findsNothing);
  });

  testWidgets('a nota já não existe: «Fechar» deixa a proposta como está', (tester) async {
    final hub = _hub();
    hub.on('memory.read', (p, _) => throw AgentException('a nota não existe'));
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    await tapOn(tester, find.widgetWithText(TextButton, 'Fechar'));
    expect(hub.sent('memory.review.reject'), isEmpty);
    expect(find.text('regras'), findsOneWidget);
  });

  testWidgets('hub anterior: explica e deixa ver as diferenças, sem «Aceitar na mesma»', (tester) async {
    final hub = _hub(over: false);
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    expect(find.textContaining('Este hub ainda não deixa aceitar por cima'), findsOneWidget);
    expect(find.text('Aceitar na mesma'), findsNothing);
    expect(find.widgetWithText(TextButton, 'Ver diferenças'), findsOneWidget);
    await tapOn(tester, find.widgetWithText(TextButton, 'Cancelar'));
    expect(hub.sent('memory.review.accept').length, 1);
  });

  testWidgets('os outros erros de aceitar continuam a aparecer tal e qual', (tester) async {
    final hub = _hub();
    hub.on('memory.review.accept', (p, _) => throw AgentException('sem permissão'));
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    expect(find.text('sem permissão'), findsOneWidget);
    expect(find.text('A nota mudou depois desta proposta'), findsNothing);
    expect(hub.sent('memory.read'), isEmpty);
  });

  testWidgets('uma nota nova não tem «por cima de quê»: o erro aparece', (tester) async {
    final hub = _hub(action: 'create');
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    expect(find.text(_conflict), findsOneWidget);
    expect(hub.sent('memory.read'), isEmpty);
  });

  testWidgets('ler a nota falha por outra razão: mostra esse erro', (tester) async {
    final hub = _hub();
    hub.on('memory.read', (p, _) => throw AgentException('sem ligação ao hub'));
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await _accept(tester);
    expect(find.text('sem ligação ao hub'), findsOneWidget);
    expect(find.textContaining('já não existe'), findsNothing);
  });

  testWidgets('«Aceitar todas»: as que só falharam porque a nota mudou ficam para aceitar uma a uma', (tester) async {
    final hub = memHub();
    hub.on('memory.review.list', (p, _) => [
          proposalJson('a1', 'um', action: 'update'),
          proposalJson('a2', 'dois', action: 'update'),
          proposalJson('a3', 'tres', action: 'delete'),
        ]);
    hub.on('memory.review.acceptAll', (p, _) => {
          'accepted': 0,
          'failed': {'a1': _conflict, 'a2': _conflict, 'a3': 'a nota não existe'}
        });
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'), size: tablet);
    await tapOn(tester, find.text('Aceitar todas (3)'));
    expect(
        find.text('0 aceite(s). 2 ficaram por aceitar porque a nota mudou entretanto: aceita-as uma a uma. '
            '1 falharam: a nota não existe'),
        findsOneWidget);
  });

  test('accept manda «over» só quando o tem', () async {
    final hub = memHub();
    hub.on('memory.review.accept', (p, _) => <String, dynamic>{});
    final api = MemoryApi(hub);
    await api.accept('a1');
    await api.accept('a1', over: 'v9');
    expect(hub.sent('memory.review.accept'), [
      {'id': 'a1'},
      {'id': 'a1', 'over': 'v9'},
    ]);
  });
}
