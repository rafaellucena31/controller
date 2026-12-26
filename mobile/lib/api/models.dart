// Tipos do hub tal como chegam pelo WebSocket local. Espelham os structs Go
// (internal/hub, internal/agent) e os tipos de app/src/renderer/agent.ts.
//
// Regras de leitura: os campos opcionais do Go vêm ausentes (omitempty), as
// listas vazias podem vir como null, e as datas são RFC 3339 com até 9 casas
// decimais (ver [parseTime]).

import 'dart:convert';
import 'dart:typed_data';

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

  /// Por onde a ligação foi feita: 'direct' (rede local) ou 'relay'.
  final String route;

  const LinkStatus({
    this.connected = false,
    this.target = '',
    this.reconnecting = false,
    this.attempts = 0,
    this.lastError = '',
    this.route = '',
  });

  /// A rota por extenso, ou '' se o núcleo não a disser.
  String get routeLabel => switch (route) { 'direct' => 'rede local', 'relay' => 'relay', _ => '' };

  factory LinkStatus.fromJson(Json j) => LinkStatus(
        connected: j['connected'] == true,
        target: str(j['target']),
        reconnecting: j['reconnecting'] == true,
        attempts: intOf(j['attempts']),
        lastError: str(j['last_error']),
        route: str(j['route']),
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

  /// O hub conhece as máquinas ligadas e aceita pedidos «a partir de» uma.
  bool get machines => features.contains('machines');

  /// O hub dá o conteúdo dos ficheiros da lista de uma conversa (session.file).
  bool get filesRead => features.contains('files.read');

  /// O hub dá também os bytes de um ficheiro que não é de texto, para o abrir
  /// noutra app.
  bool get filesRaw => features.contains('files.raw');

  /// O hub guarda o que foi feito de cada pedido: chat.send aceita uma chave,
  /// chat.lookup responde por ela, e chat.attach diz o fim de um pedido antigo.
  bool get turnLookup => features.contains('turn.lookup');

  /// memory.review.accept aceita uma proposta por cima de uma nota que mudou.
  bool get memoryOver => features.contains('memory.over');

  /// O hub passa o ecrã de uma máquina a outro dispositivo (screen.*).
  bool get screen => features.contains('screen');

  /// O hub mostra também o ecrã da máquina dele, sem COMPILOT (--screen).
  bool get screenHub => features.contains('screen.hub');

  /// O hub dá os pedidos acabados há pouco (turn.watch) e aceita chat.send
  /// numa conversa de outra instância em que a app também está.
  bool get turnDone => features.contains('turn.done');

  /// O controlo remoto pode pedir-se a meio de um pedido: liga no fim dele.
  bool get remoteLater => features.contains('remote.later');
}

/// Um pedido que acabou, como o hub o dá em turn.watch: o que a área
/// «Concluídas» mostra de uma conversa (também das de outra instância).
class DoneTurn {
  final String instance;
  final String project;
  final String projectName;
  final String session;

  /// Distingue este pedido do seguinte na mesma conversa.
  final String turn;

  /// A máquina da conversa (o id), [hubMachine] ou ''.
  final String machine;
  final String title;
  final String engine;
  final DateTime? ended;
  final bool error;

  /// O princípio da resposta, em texto corrido, e a pergunta com que ela
  /// acaba (se acabar numa que não caiba já no princípio).
  final String summary;
  final String question;

  const DoneTurn({
    required this.instance,
    required this.session,
    this.project = '',
    this.projectName = '',
    this.turn = '',
    this.machine = '',
    this.title = '',
    this.engine = '',
    this.ended,
    this.error = false,
    this.summary = '',
    this.question = '',
  });

  factory DoneTurn.fromJson(Json j) => DoneTurn(
        instance: str(j['instance']),
        project: str(j['project']),
        projectName: str(j['project_name']),
        session: str(j['session']),
        turn: str(j['turn']),
        machine: str(j['machine']),
        title: str(j['title']),
        engine: str(j['engine']),
        ended: parseTime(j['ended']),
        error: j['error'] == true,
        summary: str(j['summary']),
        question: str(j['question']),
      );

  Json toJson() => {
        'instance': instance,
        'project': project,
        if (projectName.isNotEmpty) 'project_name': projectName,
        'session': session,
        'turn': turn,
        if (machine.isNotEmpty) 'machine': machine,
        if (title.isNotEmpty) 'title': title,
        if (engine.isNotEmpty) 'engine': engine,
        if (ended != null) 'ended': ended!.toUtc().toIso8601String(),
        if (error) 'error': true,
        if (summary.isNotEmpty) 'summary': summary,
        if (question.isNotEmpty) 'question': question,
      };
}

/// O que o hub sabe de um pedido (chat.lookup).
class TurnLookup {
  /// none | running | done | failed | interrupted
  final String state;
  final String session;
  final String turn;
  final String error;

  const TurnLookup({this.state = 'none', this.session = '', this.turn = '', this.error = ''});

  factory TurnLookup.fromJson(Json j) => TurnLookup(
        state: str(j['state']),
        session: str(j['session']),
        turn: str(j['turn']),
        error: str(j['error']),
      );
}

/// Um bloco do conteúdo de um ficheiro da lista de uma conversa. O hub lê-o
/// onde o ficheiro está: nele próprio ou na máquina da conversa.
class FileChunk {
  /// text | binary (sem dados) | missing (o ficheiro já não existe) | raw (os
  /// bytes tal como estão, pedidos para abrir o ficheiro noutra app)
  final String kind;

  /// '' = UTF-8 ou um byte por letra; 'utf-16le' / 'utf-16be'.
  final String encoding;
  final Uint8List data;
  final int offset;

  /// O ficheiro acaba neste bloco.
  final bool eof;

  /// Até onde o hub deixa pedir.
  final int max;

  /// O nome da máquina de onde veio.
  final String from;

  const FileChunk({
    required this.kind,
    required this.data,
    this.encoding = '',
    this.offset = 0,
    this.eof = true,
    this.max = 0,
    this.from = '',
  });

  factory FileChunk.fromJson(Json j) {
    Uint8List data;
    try {
      data = base64Decode(str(j['data']));
    } on FormatException {
      data = Uint8List(0);
    }
    return FileChunk(
      kind: str(j['kind']),
      encoding: str(j['encoding']),
      data: data,
      offset: intOf(j['offset']),
      eof: j['eof'] == true,
      max: intOf(j['max']),
      from: str(j['from']),
    );
  }
}

/// Marca, em [Session.machine], uma conversa que é só do hub.
const hubMachine = 'hub';

/// Uma máquina que já se apresentou ao hub: um COMPILOT num computador
/// (desktop) ou uma app móvel (mobile).
class Machine {
  final String id;
  final String name;
  final String host;

  /// desktop | mobile
  final String kind;

  /// O que aceita de pedidos feitos noutros dispositivos: '' | read | write.
  final String share;
  final String instance;
  final bool online;

  /// É este dispositivo.
  final bool self;

  /// A última vez que esteve ligada (null enquanto está ligada).
  final DateTime? seen;

  /// Quantos pedidos estão a correr em conversas desta máquina (0 num hub
  /// que ainda não o diz).
  final int busy;

  /// A máquina deixa ver e controlar o ecrã dela a partir de outros
  /// dispositivos da mesma instância.
  final bool screen;

  /// O controller-server dessa máquina mostra o ecrã dela, mesmo com o
  /// COMPILOT fechado (nesse caso [online] é falso e o ecrã abre-se na mesma).
  final bool screenServer;

  /// Registada neste hub só para se chegar ao ecrã dela: o COMPILOT dela usa
  /// outro hub e não há conversas dela neste.
  final bool screenOnly;

  const Machine({
    required this.id,
    required this.name,
    this.host = '',
    this.kind = 'desktop',
    this.share = '',
    this.instance = '',
    this.online = false,
    this.self = false,
    this.seen,
    this.busy = 0,
    this.screen = false,
    this.screenServer = false,
    this.screenOnly = false,
  });

  bool get isDesktop => kind != 'mobile';
  bool get shares => share == 'read' || share == 'write';
  bool get canWrite => share == 'write';

  /// Só serve para a página «Remote»: não se escolhe para conversar.
  bool get remoteOnly => screenOnly && !online;

  factory Machine.fromJson(Json j) {
    final seen = parseTime(j['seen']);
    return Machine(
      id: str(j['id']),
      name: str(j['name']),
      host: str(j['host']),
      kind: str(j['kind']) == 'mobile' ? 'mobile' : 'desktop',
      share: str(j['share']),
      instance: str(j['instance']),
      online: j['online'] == true,
      self: j['self'] == true,
      seen: seen != null && seen.year > 2000 ? seen : null,
      busy: intOf(j['busy']),
      screen: j['screen'] == true,
      screenServer: j['screen_server'] == true,
      screenOnly: j['screen_only'] == true,
    );
  }
}

/// O começo de uma sessão de ecrã (screen.start).
class ScreenStart {
  final String session;
  final int screenW;
  final int screenH;
  const ScreenStart({required this.session, this.screenW = 0, this.screenH = 0});

  factory ScreenStart.fromJson(Json j) =>
      ScreenStart(session: str(j['session']), screenW: intOf(j['screen_w']), screenH: intOf(j['screen_h']));
}

/// Uma imagem do ecrã de uma máquina (screen.frame). Sem mudança desde a que
/// já se tem, vem sem bytes.
class ScreenFrame {
  final bool changed;

  /// O resumo da imagem: vai no pedido seguinte, para só vir outra se mudar.
  final int sum;
  final int width;
  final int height;

  /// O tamanho verdadeiro do ecrã (a imagem vem reduzida).
  final int screenW;
  final int screenH;

  /// JPEG.
  final Uint8List data;

  /// A imagem é só o retângulo ([x], [y], [w], [h]) que mudou desde a que já
  /// se tem: desenha-se por cima dela. [width] e [height] continuam a ser os
  /// da imagem inteira.
  final bool patch;
  final int x;
  final int y;
  final int w;
  final int h;

  /// Quanto o pedido esperou, na máquina, por uma mudança do ecrã (ms). null =
  /// a máquina não o diz (uma versão anterior).
  final int? waitedMs;

  ScreenFrame(
      {this.changed = false,
      this.sum = 0,
      this.width = 0,
      this.height = 0,
      this.screenW = 0,
      this.screenH = 0,
      this.patch = false,
      this.x = 0,
      this.y = 0,
      this.w = 0,
      this.h = 0,
      this.waitedMs,
      Uint8List? data})
      : data = data ?? Uint8List(0);

  factory ScreenFrame.fromJson(Json j) {
    Uint8List bytes;
    try {
      bytes = base64Decode(str(j['data']));
    } on FormatException {
      bytes = Uint8List(0);
    }
    return ScreenFrame(
      changed: j['changed'] == true,
      sum: intOf(j['sum']),
      width: intOf(j['width']),
      height: intOf(j['height']),
      screenW: intOf(j['screen_w']),
      screenH: intOf(j['screen_h']),
      patch: j['patch'] == true,
      x: intOf(j['x']),
      y: intOf(j['y']),
      w: intOf(j['w']),
      h: intOf(j['h']),
      waitedMs: j['waited_ms'] is num ? intOf(j['waited_ms']) : null,
      data: bytes,
    );
  }
}

/// O que o hub diz, no início de um pedido feito «a partir de» uma máquina,
/// sobre as ferramentas dela.
class TurnMachine {
  final String id;
  final String name;

  /// online | offline | denied
  final String state;

  /// O pedido tem escrita e comandos nessa máquina.
  final bool write;

  const TurnMachine({required this.id, required this.name, required this.state, this.write = false});

  bool get online => state == 'online';

  factory TurnMachine.fromJson(Json j) =>
      TurnMachine(id: str(j['id']), name: str(j['name']), state: str(j['state']), write: j['write'] == true);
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

  /// O controlo remoto à espera do fim do pedido: null = não está; '' = está;
  /// com texto = tentou-se e não ligou.
  final String? remoteLater;

  /// null = segue o projeto; lista (mesmo vazia) = escolha desta conversa.
  final List<String>? memoryFrom;

  /// A máquina da conversa (o id), [hubMachine] se é só do hub, ou '' numa
  /// conversa anterior às máquinas.
  final String machine;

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
    this.remoteLater,
    this.memoryFrom,
    this.machine = '',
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
        remoteLater: j['remote_later'] is Map ? str(asJson(j['remote_later'])['error']) : null,
        memoryFrom: j['memory_from'] is List ? strings(j['memory_from']) : null,
        machine: str(j['machine']),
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
        remoteLater: remoteLater,
        memoryFrom: memoryFrom,
        machine: machine,
      );
}

/// Um ficheiro em que as ferramentas mexeram numa conversa (session.files).
class ConversationFile {
  final String path;

  /// Onde está: 'hub' (na máquina do hub) ou 'compilot' (na máquina do projeto).
  final String machine;

  /// O nome dessa máquina na rede.
  final String host;

  /// created | modified | deleted | shared (só posto na lista, com share_file,
  /// para se abrir: a conversa não lhe mexeu)
  final String action;
  final DateTime? first;
  final DateTime? last;

  /// Quantas vezes foi escrito.
  final int count;

  /// claude | codex | agent
  final String engine;

  /// Já não existe onde está, apagado por outra via (um comando, um build).
  /// Só o diz um hub que o saiba, quando a app pede com exists.
  final bool gone;

  const ConversationFile({
    required this.path,
    this.machine = '',
    this.host = '',
    this.action = 'modified',
    this.first,
    this.last,
    this.count = 0,
    this.engine = '',
    this.gone = false,
  });

  /// Como está agora: um ficheiro que já não existe conta como apagado.
  String get state => gone ? 'deleted' : action;

  /// Numa pasta de temporários (a do sistema, a do utilizador, /tmp): são
  /// os rascunhos das ferramentas, que a lista mostra à parte.
  bool get temporary {
    final p = '/${path.replaceAll(r'\', '/').toLowerCase()}';
    return const ['/appdata/local/temp/', '/windows/temp/', '/var/folders/'].any(p.contains) ||
        p.startsWith('//tmp/') ||
        p.startsWith('//var/tmp/') ||
        p.startsWith('//private/tmp/');
  }

  bool get onHub => machine == 'hub';

  int get _cut {
    final a = path.lastIndexOf('/'), b = path.lastIndexOf(r'\');
    return a > b ? a : b;
  }

  /// O nome do ficheiro, sem a pasta.
  String get name => _cut < 0 ? path : path.substring(_cut + 1);

  /// A pasta, sem o nome ('' se o caminho não tiver pasta).
  String get dir => _cut <= 0 ? '' : path.substring(0, _cut);

  factory ConversationFile.fromJson(Json j) => ConversationFile(
        path: str(j['path']),
        machine: str(j['machine']),
        host: str(j['host']),
        action: const ['created', 'deleted', 'shared'].contains(j['action']) ? j['action'] as String : 'modified',
        first: parseTime(j['first']),
        last: parseTime(j['last']),
        count: intOf(j['count']),
        engine: str(j['engine']),
        gone: j['gone'] == true,
      );
}

class HistoryMessage {
  final String role; // user | assistant
  final String text;
  final DateTime? time;

  /// As imagens mostradas antes desta resposta (hubs com images).
  final List<ChatImage> images;

  const HistoryMessage(this.role, this.text, [this.time, this.images = const []]);

  factory HistoryMessage.fromJson(Json j) =>
      HistoryMessage(str(j['role']), str(j['text']), parseTime(j['time']), listOf(j['images'], ChatImage.fromJson));
}

/// Uma imagem que o modelo mostrou na conversa: um ficheiro da máquina
/// (show_image) ou uma captura do ecrã dela (screenshot). Os bytes ficam no
/// hub e vêm por image.get.
class ChatImage {
  final String id;
  final String name;
  final String mediaType;
  final int size;
  final int width; // 0 = não se sabe
  final int height;
  final DateTime? time;

  /// A máquina de onde veio.
  final String host;

  const ChatImage({
    required this.id,
    this.name = '',
    this.mediaType = '',
    this.size = 0,
    this.width = 0,
    this.height = 0,
    this.time,
    this.host = '',
  });

  factory ChatImage.fromJson(Json j) => ChatImage(
        id: str(j['id']),
        name: str(j['name']),
        mediaType: str(j['media_type']),
        size: intOf(j['size']),
        width: intOf(j['width']),
        height: intOf(j['height']),
        time: parseTime(j['time']),
        host: str(j['host']),
      );

  /// Largura a dividir pela altura; sem dimensões, a de um ecrã.
  double get aspect => width > 0 && height > 0 ? width / height : 16 / 10;
}

/// Um bloco dos bytes de uma imagem (image.get).
class ImageBlock {
  final Uint8List data;
  final int offset;
  final int size;
  final bool eof;

  const ImageBlock({required this.data, this.offset = 0, this.size = 0, this.eof = true});

  factory ImageBlock.fromJson(Json j) {
    Uint8List data;
    try {
      data = base64Decode(str(j['data']));
    } on FormatException {
      data = Uint8List(0);
    }
    return ImageBlock(data: data, offset: intOf(j['offset']), size: intOf(j['size']), eof: j['eof'] == true);
  }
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

  /// Com state none, o que o hub ainda sabe do pedido: done, failed (com
  /// [error]) ou interrupted (o hub parou a meio); '' = nada.
  final String last;

  /// Com [last], a conversa em que o pedido ficou.
  final String session;

  const AttachResult({required this.state, this.result, this.error = '', this.last = '', this.session = ''});

  factory AttachResult.fromJson(Json j) => AttachResult(
        state: str(j['state']),
        result: j['result'] is Map ? TurnResult.fromJson(asJson(j['result'])) : null,
        error: str(j['error']),
        last: str(j['last']),
        session: str(j['session']),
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
