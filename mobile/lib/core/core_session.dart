// Um núcleo a correr: o canal para lhe chamar métodos e os eventos que ele
// envia. A implementação verdadeira arranca a biblioteca nativa (FFI) e liga
// o WebSocket local; os testes dão uma falsa.

import 'agent_client.dart';
import 'native.dart';

abstract class CoreSession {
  Rpc get rpc;
  set onEvent(EventHandler handler);
  set onClose(void Function() handler);
  void close();
}

typedef CoreStarter = Future<CoreSession> Function(Map<String, String> config);

class NativeCoreSession implements CoreSession {
  final NativeCore _native;
  final String _token;
  final AgentClient _client;
  NativeCoreSession._(this._native, this._token, this._client);

  /// Arranca o núcleo com a configuração (mobilecore.Config) e liga-se a ele.
  /// Lança o erro do núcleo se a configuração não servir.
  static Future<CoreSession> start(Map<String, String> config) async {
    final native = NativeCore.open();
    final handle = native.start(config);
    try {
      return NativeCoreSession._(native, handle.token, await AgentClient.connect(handle.url, handle.token));
    } catch (_) {
      native.stop(handle.token);
      rethrow;
    }
  }

  @override
  Rpc get rpc => _client;
  @override
  set onEvent(EventHandler handler) => _client.onEvent = handler;
  @override
  set onClose(void Function() handler) => _client.onClose = handler;

  @override
  void close() {
    _client.close();
    _native.stop(_token);
  }
}
