// Ponta a ponta: núcleo nativo (FFI) -> hub de desenvolvimento -> devclaude.
// Só corre com COMPILOT_CORE_LIB (a biblioteca) e COMPILOT_DEV_HUB (host:porta
// do hub de scripts/mobile-dev-hub.ps1) definidos.
import 'dart:io';

import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/core/native.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final lib = Platform.environment['COMPILOT_CORE_LIB'] ?? '';
  final hub = Platform.environment['COMPILOT_DEV_HUB'] ?? '';
  final skip = (lib.isEmpty || hub.isEmpty) ? 'defina COMPILOT_CORE_LIB e COMPILOT_DEV_HUB' : false;

  test('liga, cria projeto, conversa em streaming, histórico e uso', () async {
    final core = NativeCore.open();
    final h = core.start({'hub': hub, 'password': 'compilot-dev', 'instance': 'dev-instancia-0001'});
    final c = await AgentClient.connect(h.url, h.token);
    addTearDown(() {
      c.close();
      core.stop(h.token);
    });

    final st = await c.call<dynamic>('link.connect') as Map;
    expect(st['connected'], true, reason: '$st');

    final info = await c.call<dynamic>('hub.info') as Map;
    expect(info['features'], contains('attach.watch'));

    final name = 'e2e-${DateTime.now().millisecondsSinceEpoch}';
    final p = await c.call<dynamic>('project.create', {'name': name}) as Map;
    final pid = p['id'] as String;

    final types = <String>[];
    final text = StringBuffer();
    String? sid;
    final res = await c.call<dynamic>('chat.send', {'project': pid, 'prompt': 'olá mundo', 'detach': true}, (ch) {
      final m = ch as Map;
      types.add(m['type'] as String);
      if (m['type'] == 'compilot_session') sid = m['session_id'] as String;
      final ev = m['event'];
      if (ev is Map && ev['delta'] is Map) text.write((ev['delta'] as Map)['text'] ?? '');
    }) as Map;
    expect(types.first, 'compilot_session');
    expect(text.toString(), 'Eco: olá mundo');
    expect(res['text'], 'Eco: olá mundo');
    expect(res['is_error'], false);
    expect(res['session_id'], sid);

    final hist = await c.call<dynamic>('session.history', {'session': sid}) as List;
    expect(hist.map((m) => (m as Map)['role']), ['user', 'assistant']);
    expect((hist.last as Map)['text'], 'Eco: olá mundo');

    final sessions = await c.call<dynamic>('session.list', {'project': pid}) as List;
    expect((sessions.single as Map)['id'], sid);

    final usage = await c.call<dynamic>('session.usage', {'session': sid}) as Map;
    expect((usage['context'] as Map)['used'], greaterThan(0));
    expect(((usage['accounts'] as List).first as Map)['engine'], 'claude');

    await c.call<dynamic>('project.delete', {'project': pid});
  }, skip: skip, timeout: const Timeout(Duration(seconds: 60)));
}
