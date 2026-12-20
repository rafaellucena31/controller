// Tipos do módulo de memória tal como o hub os escreve (internal/hub/mem*.go,
// internal/memory). Complementam api/models.dart.
//
// Três coisas a ter presentes ao ler:
//  - o âmbito (scope) vem de duas maneiras: nos pedidos é o texto `project`
//    ('' = empresa); nas respostas é um objeto {project?}. Aqui é sempre um
//    texto, com '' para a empresa;
//  - nos conectores e nas memórias externas a empresa chama-se "empresa" e,
//    nas ligações, "*" quer dizer «todos os meus projetos»;
//  - as listas vazias podem vir como null.

import 'models.dart';

/// Id do pacote da empresa nos conectores e nas memórias externas.
const companyPackage = 'empresa';

/// Chave de «todos os meus projetos» nas ligações de uma memória externa.
const allProjectsKey = '*';

bool _bool(dynamic v) => v == true;

/// Lê o âmbito de uma resposta: {project?} ou já um texto.
String scopeOf(dynamic v) => v is Map ? str(v['project']) : str(v);

class MemNote {
  final String name;
  final String description;

  /// user | feedback | project | reference
  final String type;
  final String body;

  /// 16 hex; muda com o conteúdo. Vazio numa nota ainda não gravada.
  final String version;

  const MemNote({this.name = '', this.description = '', this.type = 'project', this.body = '', this.version = ''});

  factory MemNote.fromJson(Json j) => MemNote(
        name: str(j['name']),
        description: str(j['description']),
        type: str(j['type']),
        body: str(j['body']),
        version: str(j['version']),
      );

  /// O que vai num pedido: a versão viaja à parte (memory.write.version).
  Json toJson() => {'name': name, 'description': description, 'type': type, 'body': body};

  MemNote copyWith({String? name, String? description, String? type, String? body}) => MemNote(
        name: name ?? this.name,
        description: description ?? this.description,
        type: type ?? this.type,
        body: body ?? this.body,
        version: version,
      );
}

/// Quem fez uma alteração ou uma proposta.
class MemOrigin {
  /// user | claude | codex | import | extract | external | assessment
  final String author;
  final String session;
  final String why;

  /// Dispositivo do convidado de coworking.
  final String by;

  /// «id/alias/projeto, …» das memórias externas lidas antes de escrever.
  final String sources;

  /// connector | extract: a opção de aprovação automática que a aceitou.
  final String autoAccepted;

  const MemOrigin({this.author = '', this.session = '', this.why = '', this.by = '', this.sources = '', this.autoAccepted = ''});

  factory MemOrigin.fromJson(Json j) => MemOrigin(
        author: str(j['author']),
        session: str(j['session']),
        why: str(j['why']),
        by: str(j['by']),
        sources: str(j['sources']),
        autoAccepted: str(j['auto_accepted']),
      );
}

/// Uma linha do diário (também as do lixo).
class MemEntry {
  final String id;
  final DateTime? ts;

  /// '' = empresa.
  final String project;
  final String name;

  /// create | update | delete | restore | external
  final String action;
  final MemOrigin origin;
  final List<String> flags;

  /// Versão depois da ação; vazia se a nota deixou de existir.
  final String version;
  final String prevVersion;

  /// A nota inteira como estava antes.
  final MemNote? prev;

  const MemEntry({
    required this.id,
    this.ts,
    this.project = '',
    this.name = '',
    this.action = '',
    this.origin = const MemOrigin(),
    this.flags = const [],
    this.version = '',
    this.prevVersion = '',
    this.prev,
  });

  factory MemEntry.fromJson(Json j) => MemEntry(
        id: str(j['id']),
        ts: parseTime(j['ts']),
        project: scopeOf(j['scope']),
        name: str(j['name']),
        action: str(j['action']),
        origin: MemOrigin.fromJson(asJson(j['origin'])),
        flags: strings(j['flags']),
        version: str(j['version']),
        prevVersion: str(j['prev_version']),
        prev: j['prev'] is Map ? MemNote.fromJson(asJson(j['prev'])) : null,
      );
}

/// Uma proposta em «Por rever».
class MemProposal {
  final String id;
  final DateTime? created;
  final String project;

  /// create | update | delete
  final String action;
  final MemNote note;
  final String base;
  final MemOrigin origin;
  final String reason;

  /// secret | no-quote | reread | past | guest | connector
  final List<String> flags;
  final String quote;

  /// high | medium | low
  final String confidence;

  /// pending | accepted | rejected
  final String status;

  const MemProposal({
    required this.id,
    this.created,
    this.project = '',
    this.action = '',
    this.note = const MemNote(),
    this.base = '',
    this.origin = const MemOrigin(),
    this.reason = '',
    this.flags = const [],
    this.quote = '',
    this.confidence = '',
    this.status = '',
  });

  factory MemProposal.fromJson(Json j) => MemProposal(
        id: str(j['id']),
        created: parseTime(j['created']),
        project: scopeOf(j['scope']),
        action: str(j['action']),
        note: MemNote.fromJson(asJson(j['note'])),
        base: str(j['base']),
        origin: MemOrigin.fromJson(asJson(j['origin'])),
        reason: str(j['reason']),
        flags: strings(j['flags']),
        quote: str(j['quote']),
        confidence: str(j['confidence']),
        status: str(j['status']),
      );

  bool has(String flag) => flags.contains(flag);

  /// Entra em «Aceitar todas»: as de convidados e as de conversas que leram
  /// memória externa aceitam-se uma a uma.
  bool get batchable => !has('guest') && !has('connector');
}

class AcceptAllResult {
  final int accepted;

  /// id da proposta → erro.
  final Map<String, String> failed;

  const AcceptAllResult({this.accepted = 0, this.failed = const {}});

  factory AcceptAllResult.fromJson(Json j) => AcceptAllResult(
        accepted: intOf(j['accepted']),
        failed: {for (final e in asJson(j['failed']).entries) e.key: str(e.value)},
      );
}

/// O que a memória automática sabe de uma conversa.
class MemSessionState {
  final String session;
  final String project;
  final String title;
  final String engine;
  final DateTime? updated;
  final String summary;

  /// Mensagens já lidas.
  final int read;

  /// Mensagens que já existiam quando a memória automática foi ligada.
  final int baseline;
  final String readBy;
  final DateTime? lastRun;
  final int failures;
  final DateTime? nextTry;
  final String lastError;

  const MemSessionState({
    this.session = '',
    this.project = '',
    this.title = '',
    this.engine = '',
    this.updated,
    this.summary = '',
    this.read = 0,
    this.baseline = 0,
    this.readBy = '',
    this.lastRun,
    this.failures = 0,
    this.nextTry,
    this.lastError = '',
  });

  factory MemSessionState.fromJson(Json j) => MemSessionState(
        session: str(j['session']),
        project: str(j['project']),
        title: str(j['title']),
        engine: str(j['engine']),
        updated: parseTime(j['updated']),
        summary: str(j['summary']),
        read: intOf(j['read']),
        baseline: intOf(j['baseline']),
        readBy: str(j['read_by']),
        lastRun: parseTime(j['last_run']),
        failures: intOf(j['failures']),
        nextTry: parseTime(j['next_try']),
        lastError: str(j['last_error']),
      );
}

/// A origem de uma nota externa (de que memória e em que estado está a cópia).
class ExtNoteSource {
  final String id;
  final String alias;
  final String local;

  /// current | stale | frozen
  final String state;
  final DateTime? checked;
  final DateTime? staleAt;
  final String reason;
  final DateTime? frozenAt;

  const ExtNoteSource({
    this.id = '',
    this.alias = '',
    this.local = '',
    this.state = 'current',
    this.checked,
    this.staleAt,
    this.reason = '',
    this.frozenAt,
  });

  factory ExtNoteSource.fromJson(Json j) => ExtNoteSource(
        id: str(j['id']),
        alias: str(j['alias']),
        local: str(j['local']),
        state: str(j['state']),
        checked: parseTime(j['checked']),
        staleAt: parseTime(j['stale_at']),
        reason: str(j['reason']),
        frozenAt: parseTime(j['frozen_at']),
      );
}

/// Um resultado de memory.search: nota própria, conversa ou nota externa.
class MemHit {
  /// '' = empresa; num resultado externo é o id do projeto EXTERNO.
  final String project;
  final MemNote note;
  final MemSessionState? session;
  final ExtNoteSource? external;

  /// Vem no último resultado externo quando há mais do que os mostrados.
  final bool externalTruncated;

  const MemHit({this.project = '', this.note = const MemNote(), this.session, this.external, this.externalTruncated = false});

  factory MemHit.fromJson(Json j) => MemHit(
        project: str(j['project']),
        note: MemNote.fromJson(asJson(j['note'])),
        session: j['session'] is Map ? MemSessionState.fromJson(asJson(j['session'])) : null,
        external: j['external'] is Map ? ExtNoteSource.fromJson(asJson(j['external'])) : null,
        externalTruncated: _bool(j['external_truncated']),
      );
}

/// As definições da memória automática. memory.config.set substitui a
/// configuração TODA: [toJson] manda sempre o objeto inteiro.
class ExtractConfig {
  final bool enabled;

  /// claude | split | codex | auto
  final String engine;
  final int threshold;
  final String claudeModel, claudeEffort, codexModel, codexEffort;
  final String pastClaudeModel, pastClaudeEffort, pastCodexModel, pastCodexEffort;
  final int daily;

  /// null = o hub não mandou o campo (hub anterior): não se mostra nem se envia.
  final bool? autoAcceptConnector;
  final bool? autoAcceptExtract;

  /// O que veio do hub, para devolver campos que esta app não conheça.
  final Json raw;

  const ExtractConfig({
    this.enabled = false,
    this.engine = 'claude',
    this.threshold = 90,
    this.claudeModel = '',
    this.claudeEffort = '',
    this.codexModel = '',
    this.codexEffort = '',
    this.pastClaudeModel = '',
    this.pastClaudeEffort = '',
    this.pastCodexModel = '',
    this.pastCodexEffort = '',
    this.daily = 0,
    this.autoAcceptConnector,
    this.autoAcceptExtract,
    this.raw = const {},
  });

  factory ExtractConfig.fromJson(Json j) => ExtractConfig(
        enabled: _bool(j['enabled']),
        engine: str(j['engine']).isEmpty ? 'claude' : str(j['engine']),
        threshold: j['threshold'] is num ? intOf(j['threshold']) : 90,
        claudeModel: str(j['claude_model']),
        claudeEffort: str(j['claude_effort']),
        codexModel: str(j['codex_model']),
        codexEffort: str(j['codex_effort']),
        pastClaudeModel: str(j['past_claude_model']),
        pastClaudeEffort: str(j['past_claude_effort']),
        pastCodexModel: str(j['past_codex_model']),
        pastCodexEffort: str(j['past_codex_effort']),
        daily: intOf(j['daily']),
        autoAcceptConnector: j['auto_accept_connector'] is bool ? j['auto_accept_connector'] as bool : null,
        autoAcceptExtract: j['auto_accept_extract'] is bool ? j['auto_accept_extract'] as bool : null,
        raw: j,
      );

  Json toJson() => {
        ...raw,
        'enabled': enabled,
        'engine': engine,
        'threshold': threshold,
        'claude_model': claudeModel,
        'claude_effort': claudeEffort,
        'codex_model': codexModel,
        'codex_effort': codexEffort,
        'past_claude_model': pastClaudeModel,
        'past_claude_effort': pastClaudeEffort,
        'past_codex_model': pastCodexModel,
        'past_codex_effort': pastCodexEffort,
        'daily': daily,
        if (autoAcceptConnector != null) 'auto_accept_connector': autoAcceptConnector,
        if (autoAcceptExtract != null) 'auto_accept_extract': autoAcceptExtract,
      }..remove('enabled_at'); // só o hub o escreve

  ExtractConfig copyWith({
    bool? enabled,
    String? engine,
    int? threshold,
    String? claudeModel,
    String? claudeEffort,
    String? codexModel,
    String? codexEffort,
    String? pastClaudeModel,
    String? pastClaudeEffort,
    String? pastCodexModel,
    String? pastCodexEffort,
    int? daily,
    bool? autoAcceptConnector,
    bool? autoAcceptExtract,
  }) =>
      ExtractConfig(
        enabled: enabled ?? this.enabled,
        engine: engine ?? this.engine,
        threshold: threshold ?? this.threshold,
        claudeModel: claudeModel ?? this.claudeModel,
        claudeEffort: claudeEffort ?? this.claudeEffort,
        codexModel: codexModel ?? this.codexModel,
        codexEffort: codexEffort ?? this.codexEffort,
        pastClaudeModel: pastClaudeModel ?? this.pastClaudeModel,
        pastClaudeEffort: pastClaudeEffort ?? this.pastClaudeEffort,
        pastCodexModel: pastCodexModel ?? this.pastCodexModel,
        pastCodexEffort: pastCodexEffort ?? this.pastCodexEffort,
        daily: daily ?? this.daily,
        autoAcceptConnector: autoAcceptConnector ?? this.autoAcceptConnector,
        autoAcceptExtract: autoAcceptExtract ?? this.autoAcceptExtract,
        raw: raw,
      );

  /// A sugestão (igual à omissão do hub).
  ExtractConfig suggested() => copyWith(
        claudeModel: 'sonnet',
        claudeEffort: 'medium',
        codexModel: 'gpt-6.2-sol',
        codexEffort: 'medium',
        pastClaudeModel: 'sonnet',
        pastClaudeEffort: 'low',
        pastCodexModel: 'gpt-6.2-sol',
        pastCodexEffort: 'low',
      );

  bool get isSuggested =>
      claudeModel == 'sonnet' &&
      claudeEffort == 'medium' &&
      codexModel == 'gpt-6.2-sol' &&
      codexEffort == 'medium' &&
      pastClaudeModel == 'sonnet' &&
      pastClaudeEffort == 'low' &&
      pastCodexModel == 'gpt-6.2-sol' &&
      pastCodexEffort == 'low';
}

/// memory.config.get / memory.config.set.
class ExtractInfo {
  /// O hub arrancou com --memory-extract.
  final bool allowed;
  final ExtractConfig config;
  final int runsToday;

  /// Só os motores já vistos (ao contrário de memory.info).
  final List<AccountUsage> accounts;

  /// O hub tem o Codex.
  final bool codex;

  const ExtractInfo({
    this.allowed = false,
    this.config = const ExtractConfig(),
    this.runsToday = 0,
    this.accounts = const [],
    this.codex = false,
  });

  factory ExtractInfo.fromJson(Json j) => ExtractInfo(
        allowed: _bool(j['allowed']),
        config: ExtractConfig.fromJson(asJson(j['config'])),
        runsToday: intOf(asJson(j['today'])['runs']),
        accounts: listOf(j['accounts'], AccountUsage.fromJson),
        codex: _bool(j['codex']),
      );

  /// A memória automática está mesmo a funcionar nesta instância.
  bool get on => allowed && config.enabled;
}

class BackfillEstimate {
  final int conversations;
  final int kb;
  final int chunks;
  final List<String> engines;

  /// Por exemplo «claude sonnet low».
  final List<String> models;

  const BackfillEstimate({this.conversations = 0, this.kb = 0, this.chunks = 0, this.engines = const [], this.models = const []});

  factory BackfillEstimate.fromJson(Json j) => BackfillEstimate(
        conversations: intOf(j['conversations']),
        kb: intOf(j['kb']),
        chunks: intOf(j['chunks']),
        engines: strings(j['engines']),
        models: strings(j['models']),
      );
}

class BackfillStatus {
  /// Só vem quando a corrida é DESTA instância.
  final String instance;
  final bool running;
  final bool waiting;
  final int conversations, done, chunks, chunksDone;
  final String current;
  final DateTime? finished;
  final bool stopped;
  final String error;

  const BackfillStatus({
    this.instance = '',
    this.running = false,
    this.waiting = false,
    this.conversations = 0,
    this.done = 0,
    this.chunks = 0,
    this.chunksDone = 0,
    this.current = '',
    this.finished,
    this.stopped = false,
    this.error = '',
  });

  factory BackfillStatus.fromJson(Json j) => BackfillStatus(
        instance: str(j['instance']),
        running: _bool(j['running']),
        waiting: _bool(j['waiting']),
        conversations: intOf(j['conversations']),
        done: intOf(j['done']),
        chunks: intOf(j['chunks']),
        chunksDone: intOf(j['chunks_done']),
        current: str(j['current']),
        finished: parseTime(j['finished']),
        stopped: _bool(j['stopped']),
        error: str(j['error']),
      );

  bool get mine => instance.isNotEmpty;

  /// Outra instância está a processar as conversas dela.
  bool get otherRunning => running && !mine;
}

/// Resposta de memory.correct. O hub NÃO grava: a app aplica com
/// memory.write / memory.delete e a versão [base]; salvo quando vem
/// [proposal] ou [applied].
class Correction {
  /// update | delete | none
  final String action;
  final MemNote note;
  final String reason;
  final String base;
  final String engine;

  /// Id em «Por rever»: não há nada a aplicar aqui.
  final String proposal;

  /// Já foi aplicada pela aprovação automática.
  final bool applied;

  const Correction({
    this.action = 'none',
    this.note = const MemNote(),
    this.reason = '',
    this.base = '',
    this.engine = '',
    this.proposal = '',
    this.applied = false,
  });

  factory Correction.fromJson(Json j) => Correction(
        action: str(j['action']),
        note: MemNote.fromJson(asJson(j['note'])),
        reason: str(j['reason']),
        base: str(j['base']),
        engine: str(j['engine']),
        proposal: str(j['proposal']),
        applied: _bool(j['applied']),
      );
}

// --- conectores (o lado que partilha) ---

class Named {
  final String id;
  final String name;
  const Named(this.id, this.name);
  factory Named.fromJson(Json j) => Named(str(j['id']), str(j['name']));
}

class Connector {
  final String id;
  final String name;
  final String relay;
  final String pin;
  final bool all;
  final List<Named> projects;
  final bool company;

  /// registering | registered | published | revoking | revoked
  final String state;
  final String error;
  final DateTime? published;
  final bool pending;
  final bool halted;

  const Connector({
    required this.id,
    this.name = '',
    this.relay = '',
    this.pin = '',
    this.all = false,
    this.projects = const [],
    this.company = false,
    this.state = '',
    this.error = '',
    this.published,
    this.pending = false,
    this.halted = false,
  });

  factory Connector.fromJson(Json j) => Connector(
        id: str(j['id']),
        name: str(j['name']),
        relay: str(j['relay']),
        pin: str(j['pin']),
        all: _bool(j['all']),
        projects: listOf(j['projects'], Named.fromJson),
        company: _bool(j['company']),
        state: str(j['state']),
        error: str(j['error']),
        published: parseTime(j['published']),
        pending: _bool(j['pending']),
        halted: _bool(j['halted']),
      );

  bool get revoked => state == 'revoked';
  bool get revoking => state == 'revoking';
}

/// Uma nota que o conector não envia (tem um link ou parece ter um segredo).
class HeldNote {
  /// Id do projeto ou "empresa".
  final String project;
  final String projectName;
  final String name;
  final String description;
  final String reason;
  final String version;

  /// O envio desta versão foi autorizado («Enviar mesmo assim»).
  final bool allowed;

  const HeldNote({
    this.project = '',
    this.projectName = '',
    this.name = '',
    this.description = '',
    this.reason = '',
    this.version = '',
    this.allowed = false,
  });

  factory HeldNote.fromJson(Json j) => HeldNote(
        project: str(j['project']),
        projectName: str(j['project_name']),
        name: str(j['name']),
        description: str(j['description']),
        reason: str(j['reason']),
        version: str(j['version']),
        allowed: _bool(j['allowed']),
      );
}

class PreviewItem {
  final String id;
  final String name;
  final int notes;
  final int sending;
  final List<HeldNote> held;

  const PreviewItem({this.id = '', this.name = '', this.notes = 0, this.sending = 0, this.held = const []});

  factory PreviewItem.fromJson(Json j) => PreviewItem(
        id: str(j['id']),
        name: str(j['name']),
        notes: intOf(j['notes']),
        sending: intOf(j['sending']),
        held: listOf(j['held'], HeldNote.fromJson),
      );
}

class ConnPreview {
  final List<PreviewItem> items;

  /// Também os projetos criados no futuro.
  final bool future;

  /// Vazio = não há relay utilizável.
  final String relay;

  const ConnPreview({this.items = const [], this.future = false, this.relay = ''});

  factory ConnPreview.fromJson(Json j) =>
      ConnPreview(items: listOf(j['items'], PreviewItem.fromJson), future: _bool(j['future']), relay: str(j['relay']));
}

/// Resposta de memory.conn.create. [link] e [password] só vêm esta vez: ficam
/// no estado do ecrã que os mostra e em mais lado nenhum.
class ConnCreated {
  final Connector connector;
  final String link;
  final String password;
  final bool generated;
  final String warning;

  const ConnCreated({required this.connector, this.link = '', this.password = '', this.generated = false, this.warning = ''});

  factory ConnCreated.fromJson(Json j) => ConnCreated(
        connector: Connector.fromJson(asJson(j['connector'])),
        link: str(j['link']),
        password: str(j['password']),
        generated: _bool(j['generated']),
        warning: str(j['warning']),
      );
}

// --- memória externa (o lado que consome) ---

class ExtProject {
  /// Id do projeto de quem partilha, ou "empresa".
  final String id;

  /// Texto de terceiros.
  final String name;

  /// Nome local, fixo depois de ligado.
  final String local;
  final String suggest;
  final int notes;
  final bool mirrored;
  final bool pending;
  final bool gone;

  const ExtProject({
    this.id = '',
    this.name = '',
    this.local = '',
    this.suggest = '',
    this.notes = 0,
    this.mirrored = false,
    this.pending = false,
    this.gone = false,
  });

  factory ExtProject.fromJson(Json j) => ExtProject(
        id: str(j['id']),
        name: str(j['name']),
        local: str(j['local']),
        suggest: str(j['suggest']),
        notes: intOf(j['notes']),
        mirrored: _bool(j['mirrored']),
        pending: _bool(j['pending']),
        gone: _bool(j['gone']),
      );

  /// Pode ser ligado a um projeto meu: numa cópia congelada só o que já lá está.
  bool canLink(bool frozen) => frozen ? mirrored : !gone;
}

Map<String, List<String>> _links(dynamic v) => {for (final e in asJson(v).entries) e.key: strings(e.value)};

class External {
  final String id;
  final String alias;

  /// Texto de terceiros.
  final String name;
  final String relay;
  final DateTime? checked;
  final String error;

  /// current | stale | frozen
  final String state;

  /// frozen: revoked | bad_token
  final String reason;
  final DateTime? staleAt;
  final DateTime? frozenAt;

  /// O meu projeto (ou "*") → ids dos projetos externos.
  final Map<String, List<String>> links;
  final List<ExtProject> projects;

  const External({
    required this.id,
    this.alias = '',
    this.name = '',
    this.relay = '',
    this.checked,
    this.error = '',
    this.state = 'current',
    this.reason = '',
    this.staleAt,
    this.frozenAt,
    this.links = const {},
    this.projects = const [],
  });

  factory External.fromJson(Json j) => External(
        id: str(j['id']),
        alias: str(j['alias']),
        name: str(j['name']),
        relay: str(j['relay']),
        checked: parseTime(j['checked']),
        error: str(j['error']),
        state: str(j['state']),
        reason: str(j['reason']),
        staleAt: parseTime(j['stale_at']),
        frozenAt: parseTime(j['frozen_at']),
        links: _links(j['links']),
        projects: listOf(j['projects'], ExtProject.fromJson),
      );

  bool get frozen => state == 'frozen';

  ExtNoteSource source(ExtProject p) => ExtNoteSource(
        id: id,
        alias: alias,
        local: p.local.isEmpty ? p.id : p.local,
        state: state,
        checked: checked,
        staleAt: staleAt,
        reason: reason,
        frozenAt: frozenAt,
      );
}

/// Resposta de memory.ext.probe («Ver»).
class ExtProbe {
  final String id;
  final String name;
  final String relay;
  final List<ExtProject> projects;

  /// Alias, se esta memória já foi adicionada aqui.
  final String added;

  /// É um conector desta mesma instância.
  final bool own;

  const ExtProbe({this.id = '', this.name = '', this.relay = '', this.projects = const [], this.added = '', this.own = false});

  factory ExtProbe.fromJson(Json j) => ExtProbe(
        id: str(j['id']),
        name: str(j['name']),
        relay: str(j['relay']),
        projects: listOf(j['projects'], ExtProject.fromJson),
        added: str(j['added']),
        own: _bool(j['own']),
      );
}

/// Resposta de memory.ext.read: a nota e de onde vem. O corpo é texto de
/// terceiros — mostra-se sempre como texto simples.
class ExtNote {
  final MemNote note;
  final ExtNoteSource? source;
  const ExtNote(this.note, this.source);

  factory ExtNote.fromJson(Json j) =>
      ExtNote(MemNote.fromJson(j), j['external'] is Map ? ExtNoteSource.fromJson(asJson(j['external'])) : null);
}

// --- assessment (segredos) ---

class SecretFinding {
  final String id;

  /// '' = empresa.
  final String project;
  final String note;
  final String kind;

  /// O valor com máscara; o verdadeiro nunca chega a esta app.
  final String masked;
  final int length;

  /// Nome sugerido para a variável de ambiente.
  final String variable;

  /// rules | claude | codex | rules+claude …
  final String source;
  final String reason;

  /// A linha, com o segredo mascarado.
  final String context;

  const SecretFinding({
    this.id = '',
    this.project = '',
    this.note = '',
    this.kind = '',
    this.masked = '',
    this.length = 0,
    this.variable = '',
    this.source = '',
    this.reason = '',
    this.context = '',
  });

  factory SecretFinding.fromJson(Json j) => SecretFinding(
        id: str(j['id']),
        project: str(j['project']),
        note: str(j['note']),
        kind: str(j['kind']),
        masked: str(j['masked']),
        length: intOf(j['length']),
        variable: str(j['var']),
        source: str(j['source']),
        reason: str(j['reason']),
        context: str(j['context']),
      );
}

class SecretScan {
  /// O hub manda null quando não encontra nada.
  final List<SecretFinding> findings;
  final int notes;
  final String engine;

  /// A leitura pelo modelo falhou; os achados são só os das regras.
  final String modelError;

  const SecretScan({this.findings = const [], this.notes = 0, this.engine = '', this.modelError = ''});

  factory SecretScan.fromJson(Json j) => SecretScan(
        findings: listOf(j['findings'], SecretFinding.fromJson),
        notes: intOf(j['notes']),
        engine: str(j['engine']),
        modelError: str(j['model_error']),
      );
}

// --- relay das memórias ---

/// Vale para o hub inteiro (todas as instâncias).
class MemoryRelayInfo {
  /// Ficheiro de configuração ilegível; a publicação está parada.
  final bool unreadable;

  /// Limpezas por confirmar no relay anterior.
  final int pending;
  final String url;
  final String pin;
  final bool hasToken;

  /// Há um relay próprio (em vez do das salas).
  final bool own;

  /// O hub tem relay das salas.
  final bool rooms;
  final int connectors;

  const MemoryRelayInfo({
    this.unreadable = false,
    this.pending = 0,
    this.url = '',
    this.pin = '',
    this.hasToken = false,
    this.own = false,
    this.rooms = false,
    this.connectors = 0,
  });

  factory MemoryRelayInfo.fromJson(Json j) => MemoryRelayInfo(
        unreadable: _bool(j['unreadable']),
        pending: intOf(j['pending']),
        url: str(j['url']),
        pin: str(j['pin']),
        hasToken: _bool(j['hasToken']), // o único campo em camelCase do módulo
        own: _bool(j['own']),
        rooms: _bool(j['rooms']),
        connectors: intOf(j['connectors']),
      );

  /// Dá para partilhar memórias por este relay.
  bool get usable => url.isNotEmpty && hasToken && !unreadable;

  MemoryRelayInfo withPending(int n) => MemoryRelayInfo(
        unreadable: unreadable,
        pending: n,
        url: url,
        pin: pin,
        hasToken: hasToken,
        own: own,
        rooms: rooms,
        connectors: connectors,
      );
}

/// Primeiro passo de memory.relay.set (preview).
class RelayPreview {
  /// Quantos conectores mudam de endereço ou de pin.
  final int moving;
  final String revision;
  const RelayPreview({this.moving = 0, this.revision = ''});
  factory RelayPreview.fromJson(Json j) => RelayPreview(moving: intOf(j['moving']), revision: str(j['revision']));
}
