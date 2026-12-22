// Dois hubs a sério ao mesmo tempo, com o núcleo nativo: cada um tem a sua
// ligação, e desligar um não toca no outro. Só corre com COMPILOT_CORE_LIB,
// COMPILOT_DEV_HUB e COMPILOT_DEV_HUB2 (dois scripts/mobile-dev-hub.ps1, o
// segundo com outra -Port e outra -Dir).
import 'dart:io';

import 'package:compilot_mobile/core/core_session.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/settings.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final env = Platform.environment;
  final a = env['COMPILOT_DEV_HUB'] ?? '', b = env['COMPILOT_DEV_HUB2'] ?? '';
  final skip = (env['COMPILOT_CORE_LIB'] ?? '').isEmpty || a.isEmpty || b.isEmpty
      ? 'defina COMPILOT_CORE_LIB, COMPILOT_DEV_HUB e COMPILOT_DEV_HUB2'
      : false;

  test('dois hubs ligados: projetos separados, e desligar um deixa o outro', () async {
    final settings = AppSettings(prefs: MemoryStore(), secrets: MemoryStore());
    await settings.load();
    Profile prof(String id, String addr) =>
        Profile(id: id, name: id, mode: 'direct', hubAddr: addr, instance: 'dev-instancia-0001');
    final pa = prof('um', a), pb = prof('dois', b);
    await settings.putProfile(pa);
    await settings.putProfile(pb);
    final hubs = AppState(settings: settings, startCore: NativeCoreSession.start).hubs;
    addTearDown(hubs.dispose);

    await hubs.connect(pa, password: 'compilot-dev');
    await hubs.connect(pb, password: 'compilot-dev');
    final one = hubs.of('um')!, two = hubs.of('dois')!;
    expect([one.connected, two.connected], [true, true]);

    // Um projeto criado num não aparece no outro.
    final name = 'e2e-${DateTime.now().millisecondsSinceEpoch}';
    final p = await one.createProject(name);
    await two.refreshProjects();
    expect(two.projects.any((x) => x.name == name), false);

    // Um pedido em cada, ao mesmo tempo.
    final q = await two.createProject(name);
    final chats = [one.chats.newChat(p.id), two.chats.newChat(q.id)];
    one.chats.send(chats[0], 'olá um');
    two.chats.send(chats[1], 'olá dois');
    for (var i = 0; i < 200 && chats.any((c) => c.active); i++) {
      await Future<void>.delayed(const Duration(milliseconds: 50));
    }
    expect(chats.map((c) => c.active), [false, false]);
    expect(one.sessions[p.id]!.length, 1);
    expect(two.sessions[q.id]!.length, 1);

    await two.deleteProject(q.id);
    await hubs.disconnect(pb);
    expect(hubs.apps, [one]);
    await one.refreshProjects(); // a ligação do primeiro continua de pé
    expect(one.connected, true);
    await one.deleteProject(p.id);

    await hubs.connect(pb, password: 'compilot-dev');
    expect(hubs.of('dois')!.connected, true);
  }, skip: skip, timeout: const Timeout(Duration(seconds: 90)));
}
