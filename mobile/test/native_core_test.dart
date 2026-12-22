// Prova a ponte FFI a sério: carrega a biblioteca nativa do núcleo Go,
// arranca-o e fala com o WebSocket local. Só corre quando COMPILOT_CORE_LIB
// aponta para a biblioteca (ver scripts/build-mobile-core.ps1).
import 'dart:io';

import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/core/native.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final lib = Platform.environment['COMPILOT_CORE_LIB'] ?? '';
  final skip = lib.isEmpty ? 'defina COMPILOT_CORE_LIB' : false;

  test('núcleo nativo arranca e responde no WebSocket local', () async {
    final core = NativeCore.open();
    final h = core.start({'relay': 'wss://relay.invalid:8443', 'password': 'teste', 'relay_token': 'x'});
    expect(h.url, startsWith('ws://127.0.0.1:'));
    expect(h.token, isNotEmpty);

    final c = await AgentClient.connect(h.url, h.token);
    final st = await c.call<dynamic>('link.status');
    expect((st as Map)['connected'], false);
    // Sem ligação ao hub, um método do hub tem de falhar com erro claro.
    await expectLater(c.call('project.list'), throwsA(isA<AgentException>()));
    // Um segundo núcleo (outro hub) não para o primeiro, nem ao parar.
    final h2 = core.start({'relay': 'wss://outro.invalid:8443', 'password': 'teste', 'relay_token': 'x'});
    expect(h2.token, isNot(h.token));
    core.stop(h2.token);
    expect((await c.call<dynamic>('link.status') as Map)['connected'], false);
    c.close();
    core.stop(h.token);
  }, skip: skip);

  test('configuração inválida devolve o erro do núcleo', () {
    final core = NativeCore.open();
    expect(() => core.start({'relay': 'wss://x', 'password': ''}), throwsA(isA<Exception>()));
  }, skip: skip);
}
