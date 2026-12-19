// CompilotController junta o núcleo nativo (FFI) e o cliente WebSocket, e
// expõe à interface o essencial: arrancar, ligar ao hub, listar projetos e
// conversas, ver o histórico e enviar pedidos com streaming.

import 'package:flutter/foundation.dart';

import 'core/agent_client.dart';
import 'core/native.dart';
import 'models.dart';

class CompilotController {
  NativeCore? _native;
  AgentClient? _client;

  final status = ValueNotifier<LinkStatus>(LinkStatus(connected: false));
  final started = ValueNotifier<bool>(false);

  /// Arranca o núcleo com a configuração e liga-se ao WebSocket local. Não liga
  /// já ao hub — isso é [connect], como no Electron.
  Future<void> start(Map<String, String> config) async {
    final native = NativeCore.open();
    final handle = native.start(config);
    final client = await AgentClient.connect(handle.url, handle.token);
    client.onEvent = _onEvent;
    client.onClose = () => started.value = false;
    _native = native;
    _client = client;
    started.value = true;
  }

  void _onEvent(String name, dynamic data) {
    if (name == 'link.status' && data is Map) {
      status.value = LinkStatus.fromJson(data.cast<String, dynamic>());
    }
  }

  AgentClient get _c {
    final c = _client;
    if (c == null) throw AgentException('O núcleo ainda não arrancou.');
    return c;
  }

  /// Liga ao hub. keep: se falhar, fica a tentar (a rede pode não estar pronta).
  Future<void> connect({bool keep = true}) async {
    final res = await _c.call<dynamic>('link.connect', {'keep': keep});
    if (res is Map) status.value = LinkStatus.fromJson(res.cast<String, dynamic>());
  }

  Future<void> disconnect() async {
    final res = await _c.call<dynamic>('link.disconnect');
    if (res is Map) status.value = LinkStatus.fromJson(res.cast<String, dynamic>());
  }

  Future<List<Project>> projects() async {
    final res = await _c.call<dynamic>('project.list');
    return ((res ?? []) as List).map((e) => Project.fromJson((e as Map).cast<String, dynamic>())).toList();
  }

  Future<Project> createProject(String name) async {
    final res = await _c.call<dynamic>('project.create', {'name': name});
    return Project.fromJson((res as Map).cast<String, dynamic>());
  }

  Future<List<Session>> sessions(String project) async {
    final res = await _c.call<dynamic>('session.list', {'project': project});
    return ((res ?? []) as List).map((e) => Session.fromJson((e as Map).cast<String, dynamic>())).toList();
  }

  Future<List<HistoryMessage>> history(String session) async {
    final res = await _c.call<dynamic>('session.history', {'session': session});
    return ((res ?? []) as List).map((e) => HistoryMessage.fromJson((e as Map).cast<String, dynamic>())).toList();
  }

  /// Envia um pedido. [onDelta] recebe o texto do Claude à medida que chega.
  Future<TurnResult> send({
    required String project,
    String session = '',
    required String prompt,
    String engine = '',
    void Function(String delta)? onDelta,
  }) async {
    final req = {
      'project': project,
      if (session.isNotEmpty) 'session': session,
      'prompt': prompt,
      if (engine.isNotEmpty) 'engine': engine,
    };
    final res = await _c.call<dynamic>('chat.send', req, (chunk) {
      final t = textDelta(chunk);
      if (t.isNotEmpty) onDelta?.call(t);
    });
    return TurnResult.fromJson((res as Map).cast<String, dynamic>());
  }

  void dispose() {
    _client?.close();
    _native?.stop();
    _client = null;
    _native = null;
    started.value = false;
  }
}
