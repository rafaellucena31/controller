// Ajudas dos testes de coworking e de definições: o coworking de faz-de-conta
// em cima do FakeHub, o ecrã à medida de um telemóvel ou de um tablet, e a
// área de transferência.
import 'dart:async';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/common.dart';
import 'package:compilot_mobile/ui/theme.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';

const narrow = Size(360, 780);
const wide = Size(1280, 800);

/// Põe o ecrã do teste com este tamanho (em píxeis lógicos).
void setSurface(WidgetTester tester, Size size) {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1.0;
  addTearDown(tester.view.reset);
}

/// A vista dentro de um Scaffold, como a moldura da app a mostra.
Widget harness(AppState app, Widget child) => MaterialApp(
      theme: buildTheme(Brightness.dark),
      home: Scaffold(body: AppScope(state: app, child: child)),
    );

/// Uma app ligada ao [hub]. O openApp espera com temporizadores verdadeiros,
/// por isso corre fora do relógio falso dos testes de widgets.
Future<AppState> openIn(WidgetTester tester, FakeHub hub, {AppSettings? settings}) async {
  final app = (await tester.runAsync(() => openApp(hub, settings: settings)))!;
  addTearDown(app.dispose);
  return app;
}

/// A ligação ao hub cai. Um teste que tenha (re)ligado dentro do relógio
/// falso acaba com isto: é o que para o temporizador que relê as conversas.
Future<void> dropLink(WidgetTester tester, FakeHub hub) async {
  hub.event('link.status', {'connected': false, 'target': 'teste'});
  await tester.pump();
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

/// Traz uma peça à vista e toca-lhe.
Future<void> tapOn(WidgetTester tester, Finder finder) async {
  await tester.ensureVisible(finder);
  await tester.pumpAndSettle();
  await tester.tap(finder);
  await tester.pumpAndSettle();
}

/// Roda a lista do ecrã até a peça existir e estar à vista: uma lista só
/// constrói o que está perto.
Future<void> scrollTo(WidgetTester tester, Finder finder) async {
  await tester.scrollUntilVisible(finder, 150, scrollable: find.byType(Scrollable).first);
  await tester.pumpAndSettle();
}

/// Um link como o hub o manda (ShareInfo).
Json shareJson(
  String id, {
  String session = 's1',
  String project = 'p1',
  String title = 'Conversa A',
  String level = 'full',
  bool pending = false,
  bool online = true,
  bool memoryWrite = false,
  List<String> guests = const [],
  String turn = '',
}) =>
    {
      'pending': pending,
      'id': id,
      'url': pending ? '' : 'https://relay.example/#segredo-$id',
      'session': session,
      'project': project,
      'title': title,
      'level': level,
      'created': '2026-12-19T10:11:12.123456789Z',
      'memory_write': memoryWrite,
      'online': online,
      'guests': guests,
      if (turn.isNotEmpty) 'turn': turn,
    };

/// O coworking do hub de faz-de-conta: guarda os links, responde a create,
/// revoke e setMemory, e manda a lista inteira a quem faz cowork.watch.
/// Tem de ser criado antes de a app ligar.
class FakeCowork {
  final FakeHub hub;
  bool enabled;
  final List<Json> shares;
  final List<void Function(Json)> _watchers = [];
  int _next = 0;

  FakeCowork(this.hub, {this.enabled = true, List<Json>? shares}) : shares = shares ?? [] {
    hub.on('session.list', (p, _) => [
          {'id': 's1', 'project': 'p1', 'title': 'Conversa A'},
          {'id': 's2', 'project': 'p1', 'title': 'Conversa B'},
        ]);
    hub.on('cowork.watch', (p, emit) {
      _watchers.add(emit);
      emit(_snapshot());
      return Completer<dynamic>().future;
    });
    hub.on('cowork.create', (p, _) {
      final s = shareJson('novo${++_next}',
          session: p['session'] as String, level: p['level'] as String, memoryWrite: p['memory_write'] == true);
      this.shares.add(s);
      push();
      return s;
    });
    hub.on('cowork.revoke', (p, _) {
      final before = this.shares.length;
      this.shares.removeWhere((s) => s['id'] == p['id']);
      push();
      return {'revoked': this.shares.length != before};
    });
    hub.on('cowork.setMemory', (p, _) {
      final s = this.shares.firstWhere((s) => s['id'] == p['id']);
      s['memory_write'] = p['memory_write'] == true;
      push();
      return s;
    });
  }

  Json _snapshot() => {
        'enabled': enabled,
        'shares': [for (final s in shares) Map<String, dynamic>.of(s)]
      };

  /// Manda a lista de agora a todos os que a estão a ver.
  void push() {
    for (final w in _watchers) {
      w(_snapshot());
    }
  }
}

/// Os métodos de coworking que a app chamou, por ordem.
List<String> coworkCalls(FakeHub hub) => [for (final c in hub.calls) if (c.$1.startsWith('cowork.')) c.$1];

/// Esta app nunca pode chamar cowork.attach: tirava as ferramentas ao
/// computador que serve o link.
void expectNoAttach(FakeHub hub) =>
    expect(coworkCalls(hub), isNot(contains('cowork.attach')), reason: 'a app móvel nunca faz cowork.attach');
