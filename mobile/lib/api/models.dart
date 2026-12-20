// Tipos do hub tal como chegam pelo WebSocket local. Espelham os structs Go
// (internal/hub, internal/agent) e os tipos de app/src/renderer/agent.ts.
//
// Regras de leitura: os campos opcionais do Go vêm ausentes (omitempty), as
// listas vazias podem vir como null, e as datas são RFC 3339 com até 9 casas
// decimais (ver [parseTime]).

typedef Json = Map<String, dynamic>;

Json asJson(dynamic v) => v is Map ? v.cast<String, dynamic>() : <String, dynamic>{};

List<T> listOf<T>(dynamic v, T Function(Json) f) =>
    v is List ? v.whereType<Map>().map((e) => f(e.cast<String, dynamic>())).toList() : <T>[];

List<String> strings(dynamic v) => v is List ? v.whereType<String>().toList() : <String>[];

String str(dynamic v) => v is String ? v : '';

int intOf(dynamic v) => v is num ? v.toInt() : 0;

/// Lê uma data do hub. O Go escreve até 9 casas decimais; o Dart só aceita 6,
/// por isso o excesso é cortado. A data zero do Go ("0001-01-01…") dá null.
DateTime? parseTime(dynamic v) {
  if (v is! String || v.isEmpty || v.startsWith('0001-01-01')) return null;
  final m = RegExp(r'^(.*\.\d{6})\d+(.*)$').firstMatch(v);
  return DateTime.tryParse(m == null ? v : '${m[1]}${m[2]}')?.toLocal();
}

class LinkStatus {
  final bool connected;
  final String target;
  final bool reconnecting;
  final int attempts;
  final String lastError;

  const LinkStatus({
    this.connected = false,
    this.target = '',
    this.reconnecting = false,
    this.attempts = 0,
    this.lastError = '',
  });

  factory LinkStatus.fromJson(Json j) => LinkStatus(
        connected: j['connected'] == true,
        target: str(j['target']),
        reconnecting: j['reconnecting'] == true,
        attempts: intOf(j['attempts']),
        lastError: str(j['last_error']),
      );
}

class HubInfo {
  final String version;
  final String hostname;
  final String claude;
  final String codex;
  final List<String> features;

  const HubInfo({this.version = '', this.hostname = '', this.claude = '', this.codex = '', this.features = const []});

  factory HubInfo.fromJson(Json j) => HubInfo(
        version: str(j['version']),
        hostname: str(j['hostname']),
        claude: str(j['claude']),
        codex: str(j['codex']),
        features: strings(j['features']),
      );

  /// O hub aceita chat.attach com watch (acompanhar sem tomar o pedido).
  bool get attachWatch => features.contains('attach.watch');
}

class Project {
  final String id;
  final String name;
  final String dir;
  final DateTime? created;
  final List<String> memoryFrom;

  const Project({required this.id, required this.name, this.dir = '', this.created, this.memoryFrom = const []});

  factory Project.fromJson(Json j) => Project(
        id: str(j['id']),
        name: str(j['name']),
        dir: str(j['dir']),
        created: parseTime(j['created']),
        memoryFrom: strings(j['memory_from']),
      );

  Project copyWith({String? name, List<String>? memoryFrom}) =>
      Project(id: id, name: name ?? this.name, dir: dir, created: created, memoryFrom: memoryFrom ?? this.memoryFrom);
}

/// Controlo remoto ligado numa conversa: está aberta no claude.ai.
class RemoteConf {
  final String url;
  final String model;
  final String effort;
  final String mode;

  const RemoteConf({this.url = '', this.model = '', this.effort = '', this.mode = ''});

  factory RemoteConf.fromJson(Json j) =>
      RemoteConf(url: str(j['url']), model: str(j['model']), effort: str(j['effort']), mode: str(j['mode']));
}

/// Um pedido a correr no hub, que pode ser acompanhado (chat.attach).
class RunInfo {
  final String turn;
  final String prompt;
  final DateTime? started;
  final bool write;

  /// Dispositivo do convidado de coworking que o fez; vazio = o dono.
  final String by;

  const RunInfo({required this.turn, this.prompt = '', this.started, this.write = false, this.by = ''});

  factory RunInfo.fromJson(Json j) => RunInfo(
        turn: str(j['turn']),
        prompt: str(j['prompt']),
        started: parseTime(j['started']),
        write: j['write'] == true,
        by: str(j['by']),
      );
}

class Session {
  final String id;
  final String project;
  final String title;
  final DateTime? created;
  final DateTime? updated;

  /// '' = Claude Code; 'codex' = Codex CLI.
  final String engine;
  final int contextWindow;
  final RemoteConf? remote;
  final RunInfo? running;

  /// null = segue o projeto; lista (mesmo vazia) = escolha desta conversa.
  final List<String>? memoryFrom;

  const Session({
    required this.id,
    required this.project,
    this.title = '',
    this.created,
    this.updated,
    this.engine = '',
    this.contextWindow = 0,
    this.remote,
    this.running,
    this.memoryFrom,
  });

  bool get isCodex => engine == 'codex';

  factory Session.fromJson(Json j) => Session(
        id: str(j['id']),
        project: str(j['project']),
        title: str(j['title']),
        created: parseTime(j['created']),
        updated: parseTime(j['updated']),
        engine: str(j['engine']),
        contextWindow: intOf(j['context_window']),
        remote: j['remote'] is Map ? RemoteConf.fromJson(asJson(j['remote'])) : null,
        running: j['running'] is Map ? RunInfo.fromJson(asJson(j['running'])) : null,
        memoryFrom: j['memory_from'] is List ? strings(j['memory_from']) : null,
      );

  Session copyWith({String? title, String? project}) => Session(
        id: id,
        project: project ?? this.project,
        title: title ?? this.title,
        created: created,
        updated: updated,
        engine: engine,
        contextWindow: contextWindow,
        remote: remote,
        running: running,
        memoryFrom: memoryFrom,
      );
}

class HistoryMessage {
  final String role; // user | assistant
  final String text;
  final DateTime? time;

  const HistoryMessage(this.role, this.text, [this.time]);

  factory HistoryMessage.fromJson(Json j) => HistoryMessage(str(j['role']), str(j['text']), parseTime(j['time']));
}

class TurnResult {
  final String sessionId;
  final String text;
  final bool isError;

  const TurnResult({this.sessionId = '', this.text = '', this.isError = false});

  factory TurnResult.fromJson(Json j) =>
      TurnResult(sessionId: str(j['session_id']), text: str(j['text']), isError: j['is_error'] == true);
}

/// Resposta de chat.attach: como acabou o pedido acompanhado.
class AttachResult {
  /// done | failed | replaced | none
  final String state;
  final TurnResult? result;
  final String error;

  const AttachResult({required this.state, this.result, this.error = ''});

  factory AttachResult.fromJson(Json j) => AttachResult(
        state: str(j['state']),
        result: j['result'] is Map ? TurnResult.fromJson(asJson(j['result'])) : null,
        error: str(j['error']),
      );
}

/// Um anexo de um pedido. [data] é base64 normal (com padding).
class Attachment {
  final String name;
  final String mediaType;
  final String data;
  final int size;

  const Attachment({required this.name, required this.mediaType, required this.data, required this.size});

  bool get isImage => RegExp(r'^image/(png|jpeg|gif|webp)$').hasMatch(mediaType);

  Json toJson() => {'name': name, 'media_type': mediaType, 'data': data};
}

class AccountWindow {
  final String name;
  final double used; // 0..100
  final DateTime? resetsAt;

  const AccountWindow({required this.name, this.used = 0, this.resetsAt});

  factory AccountWindow.fromJson(Json j) => AccountWindow(
        name: str(j['name']),
        used: j['used'] is num ? (j['used'] as num).toDouble() : 0,
        resetsAt: parseTime(j['resets_at']),
      );
}

/// O último uso visto de uma conta (Claude ou Codex).
class AccountUsage {
  final String engine;
  final String plan;
  final String status;
  final List<AccountWindow> windows;
  final DateTime? seen;

  const AccountUsage({required this.engine, this.plan = '', this.status = '', this.windows = const [], this.seen});

  factory AccountUsage.fromJson(Json j) => AccountUsage(
        engine: str(j['engine']),
        plan: str(j['plan']),
        status: str(j['status']),
        windows: listOf(j['windows'], AccountWindow.fromJson),
        seen: parseTime(j['seen']),
      );

  /// A janela mais gasta, ou null sem dados.
  double? get worst => windows.isEmpty ? null : windows.map((w) => w.used).reduce((a, b) => a > b ? a : b);
}

/// Uso do contexto e totais de uma conversa (session.usage).
class SessionUsage {
  final String engine;
  final int used;
  final int window;
  final bool compacted;
  final int pre;
  final int input, output, cacheRead, cacheWrite;
  final int compactions;
  final List<AccountUsage> accounts;

  const SessionUsage({
    this.engine = 'claude',
    this.used = 0,
    this.window = 0,
    this.compacted = false,
    this.pre = 0,
    this.input = 0,
    this.output = 0,
    this.cacheRead = 0,
    this.cacheWrite = 0,
    this.compactions = 0,
    this.accounts = const [],
  });

  factory SessionUsage.fromJson(Json j) {
    final c = asJson(j['context']);
    final t = asJson(j['total']);
    return SessionUsage(
      engine: str(j['engine']),
      used: intOf(c['used']),
      window: intOf(c['window']),
      compacted: c['compacted'] == true,
      pre: intOf(c['pre']),
      input: intOf(t['input']),
      output: intOf(t['output']),
      cacheRead: intOf(t['cache_read']),
      cacheWrite: intOf(t['cache_write']),
      compactions: intOf(j['compactions']),
      accounts: listOf(j['accounts'], AccountUsage.fromJson),
    );
  }
}

class CodexModel {
  final String slug;
  final String description;
  final String defaultEffort;
  final List<String> efforts;

  const CodexModel({required this.slug, this.description = '', this.defaultEffort = '', this.efforts = const []});

  factory CodexModel.fromJson(Json j) => CodexModel(
        slug: str(j['slug']),
        description: str(j['description']),
        defaultEffort: str(j['default_effort']),
        efforts: strings(j['efforts']),
      );
}

/// O Codex do hub (codex.info); só existe se o hub correr com --codex.
class CodexInfo {
  final String version;
  final String defaultModel;
  final List<CodexModel> models;

  const CodexInfo({this.version = '', this.defaultModel = '', this.models = const []});

  factory CodexInfo.fromJson(Json j) => CodexInfo(
        version: str(j['version']),
        defaultModel: str(j['default']),
        models: listOf(j['models'], CodexModel.fromJson),
      );

  CodexModel? model(String slug) {
    final want = slug.isEmpty ? defaultModel : slug;
    for (final m in models) {
      if (m.slug == want) return m;
    }
    return null;
  }
}

/// Um link de coworking, como o dono o vê (cowork.watch).
class Share {
  final bool pending;
  final String id;
  final String url;
  final String session;
  final String project;
  final String title;
  final String engine;

  /// full | view
  final String level;
  final DateTime? created;
  final bool memoryWrite;
  final bool online;
  final List<String> guests;

  /// Pedido a correr nesta conversa feito por um link; '' = nenhum.
  final String turn;

  const Share({
    required this.id,
    this.pending = false,
    this.url = '',
    this.session = '',
    this.project = '',
    this.title = '',
    this.engine = '',
    this.level = 'full',
    this.created,
    this.memoryWrite = false,
    this.online = false,
    this.guests = const [],
    this.turn = '',
  });

  factory Share.fromJson(Json j) => Share(
        id: str(j['id']),
        pending: j['pending'] == true,
        url: str(j['url']),
        session: str(j['session']),
        project: str(j['project']),
        title: str(j['title']),
        engine: str(j['engine']),
        level: str(j['level']),
        created: parseTime(j['created']),
        memoryWrite: j['memory_write'] == true,
        online: j['online'] == true,
        guests: strings(j['guests']),
        turn: str(j['turn']),
      );
}

class ShareList {
  /// Este hub pode criar links (está ligado a um relay).
  final bool enabled;
  final List<Share> shares;

  const ShareList({this.enabled = false, this.shares = const []});

  factory ShareList.fromJson(Json j) =>
      ShareList(enabled: j['enabled'] == true, shares: listOf(j['shares'], Share.fromJson));

  List<Share> ofSession(String session) => shares.where((s) => s.session == session).toList();
}

class ArtifactFile {
  final String path;
  final int size;
  const ArtifactFile(this.path, this.size);
  factory ArtifactFile.fromJson(Json j) => ArtifactFile(str(j['path']), intOf(j['size']));
}

class ArtifactMeta {
  final String id;
  final String url;
  final String title;
  final DateTime? updated;

  /// publish | fetch
  final String source;
  final List<ArtifactFile> files;

  const ArtifactMeta({required this.id, this.url = '', this.title = '', this.updated, this.source = '', this.files = const []});

  factory ArtifactMeta.fromJson(Json j) => ArtifactMeta(
        id: str(j['id']),
        url: str(j['url']),
        title: str(j['title']),
        updated: parseTime(j['updated']),
        source: str(j['source']),
        files: listOf(j['files'], ArtifactFile.fromJson),
      );
}
