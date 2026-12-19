// Testa o AgentClient contra um servidor WebSocket local que imita o /ui do
// núcleo: confirma o token na query, o pedido→resposta, o streaming (chunk) e
// os eventos — tudo sem nada nativo.

import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:compilot_mobile/core/agent_client.dart';
import 'package:flutter_test/flutter_test.dart';

class _FakeCore {
  late HttpServer _server;
  String? seenToken;

  Future<String> start() async {
    _server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    _server.listen((req) async {
      if (req.uri.path != '/ui') {
        req.response.statusCode = HttpStatus.notFound;
        await req.response.close();
        return;
      }
      seenToken = req.uri.queryParameters['token'];
      final ws = await WebSocketTransformer.upgrade(req);
      // Um evento logo à entrada, como o link.status do núcleo.
      ws.add(jsonEncode({'event': 'link.status', 'data': {'connected': true, 'target': 'hub'}}));
      ws.listen((raw) {
        final m = jsonDecode(raw as String) as Map<String, dynamic>;
        final id = m['id'];
        switch (m['method']) {
          case 'echo':
            ws.add(jsonEncode({'id': id, 'chunk': 'pe'}));
            ws.add(jsonEncode({'id': id, 'chunk': 'daço'}));
            ws.add(jsonEncode({'id': id, 'result': m['params'], 'done': true}));
            break;
          case 'boom':
            ws.add(jsonEncode({'id': id, 'error': 'rebentou', 'done': true}));
            break;
          default:
            ws.add(jsonEncode({'id': id, 'error': 'método desconhecido', 'done': true}));
        }
      });
    });
    return 'ws://${_server.address.address}:${_server.port}/ui';
  }

  Future<void> stop() => _server.close(force: true);
}

void main() {
  late _FakeCore core;
  late String url;

  setUp(() async {
    core = _FakeCore();
    url = await core.start();
  });

  tearDown(() => core.stop());

  test('liga com o token na query', () async {
    final c = await AgentClient.connect(url, 'segredo-123');
    expect(core.seenToken, 'segredo-123');
    c.close();
  });

  test('pedido devolve resultado e recebe os chunks', () async {
    final c = await AgentClient.connect(url, 't');
    final chunks = <String>[];
    final res = await c.call<Map<String, dynamic>>('echo', {'ola': 'mundo'}, (ch) => chunks.add(ch as String));
    expect(res, {'ola': 'mundo'});
    expect(chunks, ['pe', 'daço']);
    c.close();
  });

  test('erro do método vira exceção', () async {
    final c = await AgentClient.connect(url, 't');
    expect(() => c.call('boom'), throwsA(isA<AgentException>()));
    c.close();
  });

  test('eventos chegam ao onEvent', () async {
    final c = await AgentClient.connect(url, 't');
    final got = Completer<void>();
    c.onEvent = (name, data) {
      if (name == 'link.status' && data['connected'] == true) got.complete();
    };
    await got.future.timeout(const Duration(seconds: 2));
    c.close();
  });
}
