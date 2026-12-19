// Modelos mínimos usados pela interface, a espelhar os tipos do hub
// (ver app/src/renderer/agent.ts e internal/hub). Só o necessário para o
// arranque: ligação, projetos, conversas, histórico e resultado de um pedido.

class LinkStatus {
  final bool connected;
  final String target;
  final bool reconnecting;
  final int attempts;
  final String? lastError;

  LinkStatus({
    required this.connected,
    this.target = '',
    this.reconnecting = false,
    this.attempts = 0,
    this.lastError,
  });

  factory LinkStatus.fromJson(Map<String, dynamic> j) => LinkStatus(
        connected: j['connected'] == true,
        target: (j['target'] ?? '') as String,
        reconnecting: j['reconnecting'] == true,
        attempts: (j['attempts'] ?? 0) as int,
        lastError: j['last_error'] as String?,
      );
}

class Project {
  final String id;
  final String name;
  final String dir;

  Project({required this.id, required this.name, this.dir = ''});

  factory Project.fromJson(Map<String, dynamic> j) =>
      Project(id: j['id'] as String, name: j['name'] as String, dir: (j['dir'] ?? '') as String);
}

class Session {
  final String id;
  final String project;
  final String title;
  final DateTime? updated;
  final String? engine;

  Session({
    required this.id,
    required this.project,
    required this.title,
    this.updated,
    this.engine,
  });

  factory Session.fromJson(Map<String, dynamic> j) => Session(
        id: j['id'] as String,
        project: (j['project'] ?? '') as String,
        title: (j['title'] ?? '') as String,
        updated: DateTime.tryParse((j['updated'] ?? '') as String),
        engine: j['engine'] as String?,
      );
}

class HistoryMessage {
  final String role; // user | assistant
  final String text;
  HistoryMessage(this.role, this.text);

  factory HistoryMessage.fromJson(Map<String, dynamic> j) =>
      HistoryMessage((j['role'] ?? '') as String, (j['text'] ?? '') as String);
}

class TurnResult {
  final String sessionId;
  final String text;
  final bool isError;

  TurnResult({required this.sessionId, required this.text, required this.isError});

  factory TurnResult.fromJson(Map<String, dynamic> j) => TurnResult(
        sessionId: (j['session_id'] ?? '') as String,
        text: (j['text'] ?? '') as String,
        isError: j['is_error'] == true,
      );
}

/// Extrai o texto de um evento parcial do Claude Code (stream-json), igual ao
/// textDelta de cmd/controller-agent.
String textDelta(dynamic ev) {
  if (ev is! Map) return '';
  if (ev['type'] != 'stream_event') return '';
  final event = ev['event'];
  if (event is! Map) return '';
  final delta = event['delta'];
  if (delta is! Map || delta['type'] != 'text_delta') return '';
  return (delta['text'] ?? '') as String;
}
