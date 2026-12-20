// Cliente do WebSocket local do núcleo (controller-mobile), porta direta de
// app/src/renderer/agent.ts.
//
// Pedido:   {id, method, params}
// Resposta: {id, chunk}* seguido de {id, result | error, done: true}
// Evento:   {event, data}
//
// O núcleo corre dentro da app (ver core/native.dart) e serve este WebSocket
// em 127.0.0.1; o protocolo é igual ao que a app Electron usa, por isso o hub
// e todas as capacidades são reaproveitados tal como estão.

import 'dart:async';
import 'dart:convert';

import 'package:web_socket_channel/web_socket_channel.dart';

typedef EventHandler = void Function(String name, dynamic data);

/// O mínimo que a app precisa para falar com o núcleo: chamar um método e,
/// se ele transmitir, receber os pedaços. Os testes dão uma implementação
/// falsa; a verdadeira é [AgentClient].
abstract class Rpc {
  Future<T> call<T>(String method, [dynamic params, void Function(dynamic chunk)? onChunk]);
}

class _Pending {
  final Completer<dynamic> completer = Completer<dynamic>();
  final void Function(dynamic chunk)? onChunk;
  _Pending(this.onChunk);
}

class AgentClient implements Rpc {
  final WebSocketChannel _ch;
  final _pending = <int, _Pending>{};
  int _nextId = 1;
  bool _closed = false;

  EventHandler onEvent = (_, __) {};
  void Function() onClose = () {};

  AgentClient._(this._ch) {
    _ch.stream.listen(
      (data) => _receive(data is String ? data : utf8.decode(data as List<int>)),
      onDone: _shutdown,
      onError: (_) => _shutdown(),
      cancelOnError: true,
    );
  }

  /// Liga ao WebSocket local. [url] é o ws://127.0.0.1:porta/ui que o núcleo
  /// devolveu; [token] é o token de autenticação.
  static Future<AgentClient> connect(String url, String token) async {
    final uri = Uri.parse('$url?token=${Uri.encodeComponent(token)}');
    final ch = WebSocketChannel.connect(uri);
    await ch.ready;
    return AgentClient._(ch);
  }

  void _receive(String raw) {
    final dynamic m;
    try {
      m = jsonDecode(raw);
    } catch (_) {
      return;
    }
    if (m is! Map) return;
    if (m['event'] != null) {
      onEvent(m['event'] as String, m['data']);
      return;
    }
    final id = m['id'];
    if (id is! int) return;
    final p = _pending[id];
    if (p == null) return;
    if (m['done'] != true) {
      if (m.containsKey('chunk')) p.onChunk?.call(m['chunk']);
      return;
    }
    _pending.remove(id);
    if (m['error'] != null) {
      p.completer.completeError(AgentException(m['error'] as String));
    } else {
      p.completer.complete(m['result']);
    }
  }

  void _shutdown() {
    if (_closed) return;
    _closed = true;
    for (final p in _pending.values) {
      if (!p.completer.isCompleted) {
        p.completer.completeError(AgentException(AgentException.closed));
      }
    }
    _pending.clear();
    onClose();
  }

  /// Chama um método. [onChunk], se existir, recebe cada pedaço antes do fim.
  @override
  Future<T> call<T>(String method, [dynamic params, void Function(dynamic chunk)? onChunk]) {
    if (_closed) {
      return Future.error(AgentException(AgentException.noCore));
    }
    final id = _nextId++;
    final p = _Pending(onChunk);
    _pending[id] = p;
    _ch.sink.add(jsonEncode({'id': id, 'method': method, if (params != null) 'params': params}));
    return p.completer.future.then((v) => v as T);
  }

  void close() {
    onClose = () {};
    onEvent = (_, __) {};
    _ch.sink.close();
    _shutdown();
  }
}

class AgentException implements Exception {
  static const closed = 'A ligação ao núcleo fechou.';
  static const noCore = 'Sem ligação ao núcleo.';

  final String message;
  AgentException(this.message);
  @override
  String toString() => message;
}
