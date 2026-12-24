// O bloqueio da app: a password, as tentativas, quando se bloqueia sozinha, e
// que com ela bloqueada nada do que está por baixo se vê nem recebe teclas.
import 'dart:convert';
import 'dart:io';

import 'package:compilot_mobile/main.dart';
import 'package:compilot_mobile/state/app_lock.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:compilot_mobile/ui/chat/composer.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'shots_helpers.dart';
import 'app_ui_test.dart' show settle;
import 'fake_hub.dart';

class _BrokenStore extends MemoryStore {
  @override
  Future<String?> read(String key) async => throw Exception('cofre estragado');
}

Matcher _refused(String text, [Duration wait = Duration.zero]) =>
    throwsA(isA<LockException>().having((e) => e.message, 'mensagem', contains(text)).having((e) => e.wait, 'espera', wait));

void main() {
  setUp(() => lockRounds = 10);

  late DateTime now;
  AppLock open(AppSettings s) => AppLock(s, now: () => now);
  setUp(() => now = DateTime(2026, 12, 24, 10));

  // Vetor conhecido do PBKDF2-HMAC-SHA256 (RFC 7914, secção 11).
  test('o resumo é PBKDF2-HMAC-SHA256', () {
    final hex = lockDigest('passwd', utf8.encode('salt'), 1).map((b) => b.toRadixString(16).padLeft(2, '0')).join();
    expect(hex, '55ac046e56e3089fec1691c22544b605f94185216dde0465e68b9d57c20dacbc');
  });

  test('definir, abrir bloqueada, desbloquear, mudar e tirar', () async {
    final prefs = MemoryStore(), secrets = MemoryStore();
    final s = AppSettings(prefs: prefs, secrets: secrets);
    var lock = open(s);
    expect((lock.enabled, lock.locked), (false, false));
    lock.lock();
    expect(lock.locked, isFalse, reason: 'sem password não há como sair');
    await expectLater(lock.setPassword('abc'), _refused('pelo menos 4'));
    await lock.setPassword('segredo-1');
    expect((lock.enabled, lock.locked), (true, false));
    expect('${prefs.data}${secrets.data}', isNot(contains('segredo-1')));
    expect(prefs.data['compilot.settings'], isNot(contains('hash')));
    lock.dispose();

    // A app fecha e abre: começa tapada, e nada se muda sem a password.
    final again = AppSettings(prefs: prefs, secrets: secrets);
    await again.load();
    lock = open(again);
    expect(lock.locked, isTrue);
    await expectLater(lock.setPassword('outra-coisa', current: 'segredo-1'), _refused('bloqueada'));
    await expectLater(lock.removePassword('segredo-1'), _refused('bloqueada'));
    await expectLater(lock.unlock('errada'), _refused('Password errada'));
    expect(lock.locked, isTrue);
    await lock.unlock('segredo-1');
    expect(lock.locked, isFalse);

    await expectLater(lock.setPassword('segredo-2', current: 'errada'), _refused('Password errada'));
    await lock.setPassword('segredo-2', current: 'segredo-1');
    lock.lock();
    await expectLater(lock.unlock('segredo-1'), _refused('Password errada'));
    await lock.unlock('segredo-2');
    await expectLater(lock.removePassword('errada'), _refused('Password errada'));
    await lock.removePassword('segredo-2');
    expect(lock.enabled, isFalse);
    expect(secrets.data, isEmpty);
    lock.dispose();
  });

  test('cinco erradas obrigam a esperar, e fechar a app não recomeça a conta', () async {
    final s = AppSettings(prefs: MemoryStore(), secrets: MemoryStore());
    var lock = open(s);
    await lock.setPassword('certa');
    lock.lock();
    // Ao mesmo tempo: nenhuma foge à conta.
    final r = await Future.wait([
      for (var i = 0; i < 5; i++)
        lock.unlock('x$i').then<Duration?>((_) => null, onError: (Object e) => (e as LockException).wait),
    ]);
    expect(r, [Duration.zero, Duration.zero, Duration.zero, Duration.zero, const Duration(seconds: 30)]);
    lock.dispose();
    lock = open(s);
    now = now.add(const Duration(seconds: 10));
    await expectLater(lock.unlock('certa'), _refused('Demasiadas', const Duration(seconds: 20)));
    now = now.add(const Duration(seconds: 21));
    await expectLater(lock.unlock('x'), _refused('Demasiadas', const Duration(minutes: 1)));
    // O relógio andou um dia para trás: não fica um dia fechada.
    now = now.subtract(const Duration(days: 1));
    await expectLater(lock.unlock('certa'), _refused('Demasiadas', const Duration(hours: 1)));
    now = now.add(const Duration(days: 1, minutes: 2));
    await lock.unlock('certa');
    lock.lock();
    await expectLater(lock.unlock('x'), _refused('Password errada')); // a conta recomeçou
    lock.dispose();
  });

  test('com o cofre estragado a app não abre destapada', () async {
    final s = AppSettings(prefs: MemoryStore(), secrets: _BrokenStore())..lockOn = true;
    final lock = open(s);
    expect(lock.locked, isTrue);
    await expectLater(lock.unlock(''), _refused('cofre'));
    expect(lock.locked, isTrue);
    lock.dispose();
  });

  testWidgets('bloqueia-se sozinha: sem uso, ao sair e depois de o aparelho dormir', (tester) async {
    final s = AppSettings(prefs: MemoryStore(), secrets: MemoryStore());
    final lock = open(s);
    await lock.setPassword('certa');
    Future<void> pass(Duration d) async {
      now = now.add(d);
      await tester.pump(d);
    }

    // Por omissão, 5 minutos; mexer na app recomeça o tempo.
    await pass(const Duration(minutes: 4));
    lock.touch();
    await pass(const Duration(minutes: 4));
    expect(lock.locked, isFalse);
    lock.hidden(true); // sair, por si só, não bloqueia
    expect(lock.locked, isFalse);
    lock.hidden(false);
    await pass(const Duration(minutes: 1, seconds: 1));
    expect(lock.locked, isTrue);

    // A dormir os temporizadores não correm: conta-se ao voltar.
    await lock.unlock('certa');
    lock.hidden(true);
    now = now.add(const Duration(minutes: 6));
    lock.hidden(false);
    expect(lock.locked, isTrue);

    await lock.unlock('certa');
    await lock.setAfter(0);
    await pass(const Duration(hours: 2));
    expect(lock.locked, isFalse);
    lock.hidden(true);
    expect(lock.locked, isTrue);

    await lock.unlock('certa');
    lock.hidden(false);
    await lock.setAfter(lockNever);
    lock.hidden(true);
    await pass(const Duration(hours: 9));
    lock.hidden(false);
    expect(lock.locked, isFalse);
    lock.dispose();
  });

  testWidgets('ao abrir: bloqueada, com o foco na caixa, e o hub liga-se por baixo', (tester) async {
    setSurface(tester, const Size(1280, 800));
    final prefs = MemoryStore(), secrets = MemoryStore();
    final first = AppSettings(prefs: prefs, secrets: secrets);
    final before = open(first);
    await before.setPassword('certa');
    before.dispose();
    final settings = AppSettings(prefs: prefs, secrets: secrets);
    await settings.load();
    final hub = FakeHub();
    final app = AppState(settings: settings, startCore: (_) async => hub);
    await tester.pumpWidget(CompilotApp(state: app));
    await settle(tester);
    expect(find.byType(NavigationRail), findsNothing);
    final field = find.widgetWithText(TextField, 'Password da app');
    expect(tester.widget<TextField>(field).focusNode!.hasPrimaryFocus, isTrue);
    expect(tester.testTextInput.hasAnyClients, isTrue);
    await tester.enterText(field, 'certa');
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await settle(tester);
    expect(app.hubs.lock.locked, isFalse);
    await tester.pumpWidget(const SizedBox());
    await tester.pump(const Duration(seconds: 1));
  });

  testWidgets('na app: definir nas Definições, bloquear, não ver nem mexer em nada, e voltar ao mesmo sítio', (tester) async {
    setSurface(tester, const Size(1280, 800));
    final dir = Directory.systemTemp.createTempSync('lock');
    addTearDown(() => dir.deleteSync(recursive: true));
    final device = FakeDevice(dir);
    final hub = FakeHub()
      ..on('session.list', (p, _) => [
            {'id': 's1', 'project': 'p1', 'title': 'Conversa secreta', 'updated': '2026-12-24T10:00:00Z'}
          ])
      ..on('session.history', (p, _) => []);
    final settings = AppSettings(prefs: MemoryStore(), secrets: MemoryStore());
    final p = Profile(id: 'x', name: 'Casa', mode: 'direct', hubAddr: 'h:1');
    settings.profiles.add(p);
    final app = AppState(settings: settings, startCore: (_) async => hub, device: device);
    await tester.runAsync(() => app.hubs.connect(p, password: 'pw'));
    final lock = app.hubs.lock;
    await tester.pumpWidget(CompilotApp(state: app));
    await settle(tester);
    expect(find.text('Bloquear'), findsNothing);

    // Definir.
    await tester.tap(find.text('Definições'));
    await settle(tester);
    await tester.tap(find.widgetWithText(ListTile, 'Bloqueio'));
    await settle(tester);
    await tester.tap(find.text('Definir password'));
    await settle(tester);
    await tester.enterText(find.widgetWithText(TextField, 'Password nova'), 'certa');
    await tester.enterText(find.widgetWithText(TextField, 'Repetir a password nova'), 'certo');
    await tester.tap(find.text('Guardar'));
    await settle(tester);
    expect(find.text('As duas passwords não são iguais.'), findsOneWidget);
    await tester.enterText(find.widgetWithText(TextField, 'Repetir a password nova'), 'certa');
    await tester.tap(find.text('Guardar'));
    await settle(tester);
    expect(lock.enabled, isTrue);
    expect(device.recentsHidden, [true]);
    await tester.pump(const Duration(seconds: 10));

    // Com a conversa aberta e a escrever, Ctrl+L.
    await tester.tap(find.text('Conversas').first);
    await settle(tester);
    await tester.tap(find.text('Conversa secreta').first);
    await settle(tester);
    final box = find.descendant(of: find.byType(Composer), matching: find.byType(TextField));
    await tester.enterText(box, 'a meio');
    await tester.sendKeyDownEvent(LogicalKeyboardKey.controlLeft);
    await tester.sendKeyEvent(LogicalKeyboardKey.keyL);
    await tester.sendKeyUpEvent(LogicalKeyboardKey.controlLeft);
    await settle(tester);
    expect(lock.locked, isTrue);
    expect(find.text('Conversa secreta'), findsNothing);
    expect(find.text('Desbloquear'), findsOneWidget);
    expect(app.chats.foreground, isFalse, reason: 'o que chegar fica por ver');

    // As teclas não chegam à conversa, nem com o foco fora da caixa; o «voltar» não faz nada.
    final field = find.widgetWithText(TextField, 'Password da app');
    expect(tester.widget<TextField>(field).focusNode!.hasFocus, isTrue);
    FocusManager.instance.primaryFocus?.unfocus();
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyZ);
    await tester.binding.handlePopRoute();
    await settle(tester);
    expect(lock.locked, isTrue);

    // Uma notificação não diz de que se trata.
    app.done.post('s1', title: 'Conversa secreta', text: 'Concluído · WS', detail: 'o resumo');
    await tester.pump();
    expect(device.notices['s1'], ('COMPILOT', 'Um pedido acabou.', ''));

    await tester.enterText(field, 'errada');
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await settle(tester);
    expect(find.text('Password errada.'), findsOneWidget);
    await tester.enterText(field, 'certa');
    await tester.tap(find.text('Desbloquear'));
    await settle(tester);
    expect(lock.locked, isFalse);
    expect(app.chats.foreground, isTrue);
    expect(tester.widget<TextField>(box).controller!.text, 'a meio');

    // O botão da barra, por cima de um diálogo e tudo.
    await tester.tap(find.text('Bloquear'));
    await settle(tester);
    expect(lock.locked, isTrue);
    await tester.tap(find.text('Esqueci-me da password'));
    await settle(tester);
    expect(find.textContaining('Limpar dados'), findsOneWidget);
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox());
    await tester.pump(const Duration(seconds: 1));
  });
}
