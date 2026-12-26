// Métodos do hub (e do núcleo local), tipados. Cada função é uma chamada do
// protocolo; os nomes dos campos são os do Go. Quem decide quando chamar é o
// estado da app (lib/state).

import '../core/agent_client.dart';
import 'models.dart';

class HubApi {
  final Rpc rpc;
  HubApi(this.rpc);

  Future<Json> _map(String method, [dynamic params]) async => asJson(await rpc.call<dynamic>(method, params));

  // --- ligação (núcleo local) ---

  /// Liga ao hub. Com [keep], se falhar o núcleo fica a tentar sozinho e a
  /// chamada devolve o estado com reconnecting.
  Future<LinkStatus> connect({bool keep = false}) async =>
      LinkStatus.fromJson(await _map('link.connect', {'keep': keep}));

  Future<LinkStatus> disconnect() async => LinkStatus.fromJson(await _map('link.disconnect'));

  Future<LinkStatus> status() async => LinkStatus.fromJson(await _map('link.status'));

  /// Confirma a ligação agora: com ela de pé faz um ping de prazo curto (e
  /// religa já se falhar); a meio das tentativas, antecipa a seguinte.
  Future<LinkStatus> checkLink() async => LinkStatus.fromJson(await _map('link.check'));

  /// As últimas linhas do registo do núcleo (ligações, quedas, tentativas).
  Future<List<String>> linkLog() async => strings((await _map('link.log'))['lines']);

  /// Prefixo do título das conversas novas feitas nesta app (até 40 caracteres).
  Future<void> setPrefix(String prefix) => rpc.call<dynamic>('ui.prefix', {'prefix': prefix});

  // --- hub ---

  Future<HubInfo> hubInfo() async => HubInfo.fromJson(await _map('hub.info'));

  Future<CodexInfo> codexInfo() async => CodexInfo.fromJson(await _map('codex.info'));

  // --- máquinas ---

  /// As máquinas que o hub conhece. Com [all], também as de outras instâncias
  /// que se declararam visíveis.
  Future<List<Machine>> machines({bool all = true}) async =>
      listOf(await rpc.call<dynamic>('machine.list', {'all': all}), Machine.fromJson);

  /// Acompanha a lista das máquinas: [onList] recebe-a agora e de cada vez que
  /// muda. Só volta quando a ligação cai.
  Future<void> watchMachines(void Function(List<Machine> list) onList, {bool all = true}) =>
      rpc.call<dynamic>('machine.watch', {'all': all}, (c) => onList(listOf(c, Machine.fromJson)));

  /// Os pedidos acabados há pouco: os desta instância e os das outras em que a
  /// app também está. Agora e de cada vez que mudam (hubs com turn.done).
  Future<void> watchDone(void Function(List<DoneTurn> list) onList) =>
      rpc.call<dynamic>('turn.watch', {}, (c) => onList(listOf(c, DoneTurn.fromJson)));

  /// Tira da lista uma máquina desligada.
  Future<void> forgetMachine(String id) => rpc.call<dynamic>('machine.forget', {'machine': id});

  // --- o ecrã de uma máquina (hubs com screen) ---

  /// Começa a ver o ecrã de [machine]. A máquina mostra um aviso enquanto durar.
  Future<ScreenStart> screenStart(String machine) async =>
      ScreenStart.fromJson(await _map('screen.start', {'machine': machine}));

  /// A imagem do ecrã. Com [have] (o resumo da que já se tem), espera até
  /// [waitMs] por uma mudança e, sem ela, responde sem imagem.
  ///
  /// [patch]: aceita-se só o retângulo que mudou desde a imagem que se tem
  /// ([have]); uma máquina que não saiba manda sempre a imagem inteira.
  Future<ScreenFrame> screenFrame(String machine, String session,
          {int? have, int side = 1600, int quality = 60, int waitMs = 1500, bool patch = true}) async =>
      ScreenFrame.fromJson(await _map('screen.frame', {
        'machine': machine,
        'session': session,
        if (have != null) 'have': have,
        'side': side,
        'quality': quality,
        'wait_ms': waitMs,
        if (patch) 'patch': true,
      }));

  /// Rato e teclado: os eventos de internal/screen (click, wheel, key, text…).
  Future<void> screenInput(String machine, String session, List<Json> events) =>
      rpc.call<dynamic>('screen.input', {'machine': machine, 'session': session, 'events': events});

  Future<void> screenStop(String machine, String session) =>
      rpc.call<dynamic>('screen.stop', {'machine': machine, 'session': session});

  // --- projetos ---

  Future<List<Project>> projects() async => listOf(await rpc.call<dynamic>('project.list'), Project.fromJson);

  Future<Project> createProject(String name, {List<String> memoryFrom = const []}) async => Project.fromJson(
      await _map('project.create', {'name': name, if (memoryFrom.isNotEmpty) 'memory_from': memoryFrom}));

  /// Devolve o nome tal como o hub o gravou.
  Future<String> renameProject(String project, String name) async =>
      str((await _map('project.rename', {'project': project, 'name': name}))['name']);

  Future<void> deleteProject(String project) => rpc.call<dynamic>('project.delete', {'project': project});

  Future<List<String>> setProjectMemory(String project, List<String> from) async =>
      strings((await _map('project.setMemory', {'project': project, 'memory_from': from}))['memory_from']);

  // --- conversas ---

  /// O hub devolve null para um projeto vazio.
  Future<List<Session>> sessions(String project) async =>
      listOf(await rpc.call<dynamic>('session.list', {'project': project}), Session.fromJson);

  Future<List<HistoryMessage>> history(String session) async =>
      listOf(await rpc.call<dynamic>('session.history', {'session': session}), HistoryMessage.fromJson);

  Future<String> renameSession(String session, String title) async =>
      str((await _map('session.rename', {'session': session, 'title': title}))['title']);

  Future<void> moveSession(String session, String project) =>
      rpc.call<dynamic>('session.move', {'session': session, 'project': project});

  Future<void> deleteSession(String session) => rpc.call<dynamic>('session.delete', {'session': session});

  /// [from] null = voltar a seguir o projeto. Devolve o que a conversa lê agora.
  Future<List<String>> setSessionMemory(String session, List<String>? from) async =>
      strings((await _map('session.setMemory', {'session': session, 'memory_from': from}))['effective']);

  Future<SessionUsage> usage(String session) async =>
      SessionUsage.fromJson(await _map('session.usage', {'session': session}));

  /// Os ficheiros que as ferramentas criaram, alteraram ou apagaram nesta
  /// conversa, os mexidos há menos tempo primeiro. Com [exists], o hub
  /// pergunta onde cada um está se ainda existe (gone); um hub anterior ignora.
  Future<List<ConversationFile>> sessionFiles(String session, {bool exists = false}) async => listOf(
      await rpc.call<dynamic>('session.files', {'session': session, if (exists) 'exists': true}),
      ConversationFile.fromJson);

  /// Um bloco do conteúdo de um ficheiro dessa lista, a partir de [offset]
  /// (só em hubs com files.read). A máquina do ficheiro tem de estar ligada
  /// ao hub e aceitar pedidos de outros dispositivos.
  /// Com [raw] (hubs com files.raw) vêm os bytes tal como estão, seja o que
  /// for o ficheiro, para o guardar e abrir noutra app.
  Future<FileChunk> sessionFile(String session, ConversationFile file, {int offset = 0, bool raw = false}) async =>
      FileChunk.fromJson(asJson(await rpc.call<dynamic>('session.file', {
        'session': session,
        'path': file.path,
        'machine': file.machine,
        'host': file.host,
        'offset': offset,
        if (raw) 'raw': true,
      })));

  /// Um bloco dos bytes de uma imagem mostrada numa conversa (hubs com images).
  Future<ImageBlock> imageBlock(String id, int offset) async =>
      ImageBlock.fromJson(asJson(await rpc.call<dynamic>('image.get', {'id': id, 'offset': offset})));

  // --- pedidos ---

  /// Envia um pedido. [params] é o ChatRequest do hub; [onChunk] recebe cada
  /// evento (o primeiro é sempre compilot_session).
  Future<TurnResult> send(Json params, void Function(Json chunk) onChunk) async =>
      TurnResult.fromJson(asJson(await rpc.call<dynamic>('chat.send', params, (c) => onChunk(asJson(c)))));

  /// O que o hub sabe de um pedido, pela chave que a app lhe deu no chat.send.
  Future<TurnLookup> lookup(String key) async => TurnLookup.fromJson(await _map('chat.lookup', {'key': key}));

  /// Acompanha um pedido a correr. Com [watch] só recebe os eventos: não o
  /// tira a quem o fez (só em hubs com attach.watch).
  Future<AttachResult> attach({
    required String session,
    String turn = '',
    int from = 0,
    bool watch = false,
    required void Function(Json chunk) onChunk,
  }) async =>
      AttachResult.fromJson(asJson(await rpc.call<dynamic>(
        'chat.attach',
        {'session': session, if (turn.isNotEmpty) 'turn': turn, 'from': from, if (watch) 'watch': true},
        (c) => onChunk(asJson(c)),
      )));

  Future<bool> cancel(String session) async => (await _map('chat.cancel', {'session': session}))['cancelled'] == true;

  /// Mensagem a meio do pedido. false = o hub não a aceitou (vai para a fila).
  Future<bool> inject(String session, String prompt, List<Attachment> atts) async => (await _map('chat.inject', {
        'session': session,
        'prompt': prompt,
        if (atts.isNotEmpty) 'attachments': atts.map((a) => a.toJson()).toList(),
      }))['accepted'] ==
      true;

  // --- controlo remoto ---

  /// Liga ou desliga. Devolve o link do claude.ai quando liga, '' quando desliga,
  /// e null quando fica à espera do fim do pedido em curso (`when_done`).
  Future<String?> setRemote(String session, bool enabled, {Json options = const {}}) async {
    final r = await _map('remote.set', {'session': session, 'enabled': enabled, ...options});
    return r['later'] == true ? null : str(r['url']);
  }

  /// Fica a receber os eventos do processo vivo enquanto o controlo remoto
  /// estiver ligado. Devolve "off" ou "replaced".
  Future<String> watchRemote(String session, void Function(Json chunk) onChunk) async =>
      str(asJson(await rpc.call<dynamic>('remote.watch', {'session': session}, (c) => onChunk(asJson(c))))['state']);

  // --- coworking ---

  /// Fica a receber a lista inteira de links sempre que muda. Só acaba com erro.
  Future<void> watchCowork(void Function(ShareList list) onList) =>
      rpc.call<dynamic>('cowork.watch', const <String, dynamic>{}, (c) => onList(ShareList.fromJson(asJson(c))));

  Future<Share> createShare({
    required String session,
    required String password,
    required String level,
    bool memoryWrite = false,
  }) async =>
      Share.fromJson(await _map('cowork.create',
          {'session': session, 'password': password, 'level': level, 'memory_write': memoryWrite}));

  Future<bool> revokeShare(String id) async => (await _map('cowork.revoke', {'id': id}))['revoked'] == true;

  Future<void> setShareMemory(String id, bool memoryWrite) =>
      rpc.call<dynamic>('cowork.setMemory', {'id': id, 'memory_write': memoryWrite});

  // --- artefactos ---

  /// {id, cached, fetch?, artifact?}
  Future<Json> artifactFiles(String url) => _map('artifact.files', {'url': url});

  Future<Json> artifactFetch(String url) => _map('artifact.fetch', {'url': url});

  /// {media_type, data(base64)}
  Future<Json> artifactFile(String id, String path) => _map('artifact.file', {'id': id, 'path': path});

  // --- memória (o resto do módulo está em memory_api.dart) ---

  /// {enabled, external, accounts}. Nunca falha por falta de memória.
  Future<Json> memoryInfo() => _map('memory.info');
}
