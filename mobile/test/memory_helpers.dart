// Ajudas dos testes do módulo de memória: um FakeHub com a memória ligada,
// respostas com a forma exata do hub, e a vista montada num ecrã de
// telemóvel ou de tablet.
import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/ui/common.dart';
import 'package:compilot_mobile/ui/theme.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';

const phone = Size(360, 780);
const tablet = Size(1280, 800);

/// Uma data como o Go a escreve: 9 casas decimais e fuso.
const goTime = '2026-12-20T10:15:30.123456789Z';

Json noteJson(String name, {String description = 'Uma nota', String type = 'project', String? body, String? version}) => {
      'name': name,
      'description': description,
      'type': type,
      if (body != null) 'body': body,
      if (version != null) 'version': version,
    };

Json entryJson(
  String id,
  String name, {
  String action = 'create',
  String? project,
  String author = 'claude',
  String? session,
  String? version = 'aaaaaaaaaaaaaaaa',
  String? autoAccepted,
  Json? prev,
}) =>
    {
      'id': id,
      'ts': goTime,
      // A empresa vem como {} (a chave é omitida).
      'scope': {if (project != null) 'project': project},
      'name': name,
      'action': action,
      'origin': {
        'author': author,
        if (session != null) 'session': session,
        if (autoAccepted != null) 'auto_accepted': autoAccepted,
      },
      if (version != null) 'version': version,
      if (prev != null) 'prev': prev,
    };

Json proposalJson(
  String id,
  String name, {
  String action = 'create',
  String? project,
  String author = 'extract',
  List<String>? flags,
  String? reason,
  String? quote,
  String? confidence,
  String body = 'Texto da proposta',
}) =>
    {
      'id': id,
      'created': goTime,
      'scope': {if (project != null) 'project': project},
      'action': action,
      'note': noteJson(name, body: body),
      'origin': {'author': author},
      if (reason != null) 'reason': reason,
      if (flags != null) 'flags': flags,
      if (quote != null) 'quote': quote,
      if (confidence != null) 'confidence': confidence,
      'status': 'pending',
    };

/// memory.config.get tal como o hub o devolve.
Json extractInfoJson({bool allowed = true, bool enabled = true, bool codex = false, Json config = const {}}) => {
      'allowed': allowed,
      'config': {
        'enabled': enabled,
        'engine': 'claude',
        'threshold': 90,
        'claude_model': 'sonnet',
        'claude_effort': 'medium',
        'codex_model': 'gpt-6.2-sol',
        'codex_effort': 'medium',
        'past_claude_model': 'sonnet',
        'past_claude_effort': 'low',
        'past_codex_model': 'gpt-6.2-sol',
        'past_codex_effort': 'low',
        'daily': 150,
        'auto_accept_connector': false,
        'auto_accept_extract': false,
        'enabled_at': goTime,
        ...config,
      },
      'today': {'day': '2026-12-20', 'runs': 3, 'kb': 12},
      'accounts': <dynamic>[],
      'codex': codex,
    };

const idleBackfill = {'running': false, 'conversations': 0, 'done': 0, 'chunks': 0, 'chunks_done': 0};

/// Um hub com a memória ligada, dois projetos e tudo vazio.
FakeHub memHub({bool external = true}) {
  final hub = FakeHub();
  hub.on('memory.info', (p, _) => {'enabled': true, 'external': external, 'accounts': <dynamic>[]});
  hub.on('project.list', (p, _) => [
        {'id': 'p1', 'name': 'Projeto', 'memory_from': <String>[]},
        {'id': 'p2', 'name': 'Outro'},
      ]);
  hub.on('memory.review.list', (p, _) => <dynamic>[]);
  hub.on('memory.config.get', (p, _) => extractInfoJson());
  hub.on('memory.journal', (p, _) => <dynamic>[]);
  hub.on('memory.trash', (p, _) => <dynamic>[]);
  hub.on('memory.list', (p, _) => <dynamic>[]);
  hub.on('memory.sessions', (p, _) => <dynamic>[]);
  hub.on('memory.backfill.status', (p, _) => idleBackfill);
  hub.on('memory.secrets.list', (p, _) => {'findings': <dynamic>[]});
  return hub;
}

/// Liga uma app ao [hub] e mostra [child] dentro de um Scaffold, como a
/// moldura da app o faz. O openApp espera com temporizadores verdadeiros, por
/// isso corre fora do relógio falso dos testes de widgets.
Future<AppState> pumpMem(WidgetTester tester, FakeHub hub, Widget child, {Size size = phone}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1.0;
  addTearDown(tester.view.reset);
  final app = (await tester.runAsync(() => openApp(hub)))!;
  addTearDown(app.dispose);
  await tester.pumpWidget(AppScope(
    state: app,
    child: MaterialApp(theme: buildTheme(Brightness.dark), home: Scaffold(body: child)),
  ));
  await tester.pumpAndSettle();
  return app;
}

/// A lista da página que está por cima. Não serve «o último Scrollable»: cada
/// campo de texto tem o seu.
Finder pageScroll() =>
    find.descendant(of: find.byType(ListView).last, matching: find.byType(Scrollable)).first;

/// Roda a lista até a peça existir e estar à vista (as listas só constroem o
/// que está perto). [delta] negativo roda para cima.
Future<void> bringUp(WidgetTester tester, Finder finder, [double delta = 200]) async {
  await tester.scrollUntilVisible(finder, delta, scrollable: pageScroll());
  await tester.pump();
}

/// Traz uma peça à vista e toca-lhe, e espera que o ecrã assente.
Future<void> tapOn(WidgetTester tester, Finder finder) async {
  if (finder.evaluate().isEmpty) await bringUp(tester, finder);
  await tester.ensureVisible(finder.first);
  await tester.pumpAndSettle();
  await tester.tap(finder.first);
  await tester.pumpAndSettle();
}

/// Como [tapOn], mas sem esperar que o ecrã assente: para quando fica uma
/// roda de espera à vista (um pedido que ainda não respondeu).
Future<void> tapBusy(WidgetTester tester, Finder finder) async {
  if (finder.evaluate().isEmpty) await bringUp(tester, finder);
  await tester.ensureVisible(finder.first);
  await tester.pump();
  await tester.tap(finder.first);
  await tester.pump();
  await tester.pump(const Duration(milliseconds: 400));
}

/// Deixa passar o aviso de baixo do ecrã (tapa os botões enquanto lá está).
Future<void> waitSnack(WidgetTester tester) async {
  await tester.pump(const Duration(seconds: 7));
  await tester.pumpAndSettle();
}

/// Guarda o que a app copia, em vez de o mandar ao sistema.
List<String> captureClipboard(WidgetTester tester) {
  final copied = <String>[];
  final messenger = tester.binding.defaultBinaryMessenger;
  messenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
    if (call.method == 'Clipboard.setData') copied.add((call.arguments as Map)['text'] as String);
    return null;
  });
  addTearDown(() => messenger.setMockMethodCallHandler(SystemChannels.platform, null));
  return copied;
}

/// Os métodos que o hub recebeu, sem repetições, por ordem.
List<String> methodsCalled(FakeHub hub) => [
      for (final c in hub.calls) c.$1,
    ];
