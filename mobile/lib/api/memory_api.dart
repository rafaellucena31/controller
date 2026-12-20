// Os métodos memory.* do hub, tipados. Nenhum transmite pedaços e não há
// eventos de memória: as vistas voltam a pedir depois de cada ação.
//
// Nenhuma chamada tem tempo limite do lado da app: várias ficam minutos à
// espera de um modelo ou do relay (memory.correct, memory.extract.run,
// memory.secrets.scan, memory.conn.create, memory.relay.set…), e desistir
// aqui não as parava no hub.
//
// De propósito NÃO existem aqui memory.secrets.take nem memory.secrets.apply:
// passar um segredo para uma variável de ambiente cria-a na máquina do
// COMPILOT de secretária, coisa que um telemóvel não pode fazer; pedir o valor
// só o traria para um sítio onde não tem para onde ir. Também não há
// memory.envrefs (o ecrã das variáveis de ambiente gere o registo do Windows).

import '../core/agent_client.dart';
import 'memory_models.dart';
import 'models.dart';

class MemoryApi {
  final Rpc rpc;
  MemoryApi(this.rpc);

  Future<Json> _map(String method, [dynamic params]) async => asJson(await rpc.call<dynamic>(method, params));

  Future<List<T>> _list<T>(String method, T Function(Json) f, [dynamic params]) async =>
      listOf(await rpc.call<dynamic>(method, params), f);

  // --- notas ---

  /// As notas de um âmbito ('' = empresa), sem o corpo.
  Future<List<MemNote>> list(String project) => _list('memory.list', MemNote.fromJson, {'project': project});

  Future<MemNote> read(String project, String name) async =>
      MemNote.fromJson(await _map('memory.read', {'project': project, 'name': name}));

  /// Sem [version] cria; com ela altera, e tem de ser a versão lida.
  Future<MemNote> write(String project, MemNote note, {String version = ''}) async => MemNote.fromJson(
      await _map('memory.write', {'project': project, 'note': note.toJson(), if (version.isNotEmpty) 'version': version}));

  /// A nota vai para o lixo. A versão lida é obrigatória.
  Future<void> delete(String project, String name, String version) =>
      rpc.call<dynamic>('memory.delete', {'project': project, 'name': name, 'version': version});

  /// Notas próprias, conversas (título e resumo) e, com [external], as cópias
  /// locais das memórias externas.
  Future<List<MemHit>> search(String query, {bool external = false}) =>
      _list('memory.search', MemHit.fromJson, {'query': query, 'sessions': true, 'external': external});

  // --- diário e lixo ---

  /// O diário, do mais recente para o mais antigo. [project] tem três estados:
  /// null = todos os âmbitos (a chave não vai no pedido), '' = só a empresa,
  /// id = só esse projeto. [since] nunca vai vazio: o hub não o saberia ler.
  Future<List<MemEntry>> journal({String? project, String name = '', String session = '', DateTime? since}) =>
      _list('memory.journal', MemEntry.fromJson, {
        if (project != null) 'project': project,
        if (name.isNotEmpty) 'name': name,
        if (session.isNotEmpty) 'session': session,
        if (since != null) 'since': since.toUtc().toIso8601String(),
      });

  /// O lixo da instância inteira; cada entrada traz a nota em `prev`.
  Future<List<MemEntry>> trash() => _list('memory.trash', MemEntry.fromJson);

  /// Recupera uma nota apagada; [name] dá-lhe outro nome se o original estiver ocupado.
  Future<MemNote> restore(String id, {String name = ''}) async =>
      MemNote.fromJson(await _map('memory.restore', {'id': id, if (name.isNotEmpty) 'name': name}));

  // --- por rever ---

  Future<List<MemProposal>> pending() => _list('memory.review.list', MemProposal.fromJson, {'status': 'pending'});

  /// Aceita uma proposta. Com [over] (a versão da nota que se acabou de ver),
  /// aceita-a por cima de uma nota que mudou depois de a proposta ser feita
  /// (só em hubs com memory.over).
  Future<void> accept(String id, {String over = ''}) =>
      rpc.call<dynamic>('memory.review.accept', {'id': id, if (over.isNotEmpty) 'over': over});

  Future<AcceptAllResult> acceptAll() async => AcceptAllResult.fromJson(await _map('memory.review.acceptAll'));

  Future<void> reject(String id, {String why = ''}) =>
      rpc.call<dynamic>('memory.review.reject', {'id': id, if (why.trim().isNotEmpty) 'why': why.trim()});

  /// [project] é o âmbito de destino; só uma proposta de nota nova o pode mudar.
  Future<void> editProposal(String id, String project, MemNote note) =>
      rpc.call<dynamic>('memory.review.edit', {'id': id, 'project': project, 'note': note.toJson()});

  // --- memória automática ---

  Future<ExtractInfo> config() async => ExtractInfo.fromJson(await _map('memory.config.get'));

  /// Substitui a configuração toda: [c] tem de ser a lida, alterada.
  Future<ExtractInfo> setConfig(ExtractConfig c) async => ExtractInfo.fromJson(await _map('memory.config.set', c.toJson()));

  Future<List<MemSessionState>> sessions(String project) =>
      _list('memory.sessions', MemSessionState.fromJson, {'project': project});

  /// «Ler agora». Bloqueia enquanto o modelo lê; uma leitura falhada vem
  /// dentro do estado (failures / last_error), não como erro.
  Future<MemSessionState> extractRun(String session) async =>
      MemSessionState.fromJson(await _map('memory.extract.run', {'session': session}));

  Future<BackfillEstimate> backfillEstimate() async => BackfillEstimate.fromJson(await _map('memory.backfill.estimate'));

  Future<BackfillStatus> backfillStart() async => BackfillStatus.fromJson(await _map('memory.backfill.start'));

  Future<BackfillStatus> backfillStatus() async => BackfillStatus.fromJson(await _map('memory.backfill.status'));

  Future<BackfillStatus> backfillStop() async => BackfillStatus.fromJson(await _map('memory.backfill.stop'));

  // --- pedir correção ---

  /// Bloqueia até 4 minutos. O resultado aplica-se com [write] ou [delete].
  Future<Correction> correct(String project, String name, String version, String instruction) async =>
      Correction.fromJson(await _map('memory.correct', {
        'project': project,
        'name': name,
        if (version.isNotEmpty) 'version': version,
        'instruction': instruction,
      }));

  // --- conectores ---

  Future<List<Connector>> connectors() => _list('memory.conn.list', Connector.fromJson);

  Json _scope(bool all, List<String> projects, bool company) =>
      {'all': all, 'projects': all ? <String>[] : projects, 'company': company};

  Future<ConnPreview> connPreview({required bool all, required List<String> projects, required bool company}) async =>
      ConnPreview.fromJson(await _map('memory.conn.preview', _scope(all, projects, company)));

  /// [password] vazia = o hub gera uma. O link e a password só vêm nesta resposta.
  Future<ConnCreated> connCreate({
    required String name,
    String password = '',
    required bool all,
    required List<String> projects,
    required bool company,
  }) async =>
      ConnCreated.fromJson(
          await _map('memory.conn.create', {..._scope(all, projects, company), 'name': name, 'password': password}));

  Future<Connector> connSync(String id) async => Connector.fromJson(await _map('memory.conn.sync', {'id': id}));

  /// false = o relay ainda não confirmou (fica «a revogar»).
  Future<({Connector connector, bool revoked})> connRevoke(String id) async {
    final j = await _map('memory.conn.revoke', {'id': id});
    return (connector: Connector.fromJson(asJson(j['connector'])), revoked: j['revoked'] == true);
  }

  Future<void> connDelete(String id) => rpc.call<dynamic>('memory.conn.delete', {'id': id});

  Future<List<HeldNote>> connHeld(String id) => _list('memory.conn.held', HeldNote.fromJson, {'id': id});

  /// «Enviar mesmo assim» / «Voltar a reter». Devolve a lista de retidas atualizada.
  Future<List<HeldNote>> connAllow(String id, HeldNote n, bool allow) async => listOf(
      (await _map('memory.conn.allow',
          {'id': id, 'project': n.project, 'name': n.name, 'version': n.version, 'allow': allow}))['held'],
      HeldNote.fromJson);

  // --- memória externa ---

  Future<List<External>> externals() => _list('memory.ext.list', External.fromJson);

  Future<ExtProbe> extProbe(String link, String password) async =>
      ExtProbe.fromJson(await _map('memory.ext.probe', {'link': link, 'password': password}));

  Future<External> extAdd({
    required String link,
    required String password,
    required String alias,
    required Map<String, List<String>> links,
    required Map<String, String> names,
  }) async =>
      External.fromJson(await _map(
          'memory.ext.add', {'link': link, 'password': password, 'alias': alias, 'links': links, 'names': names}));

  /// [links] substitui o mapa inteiro; [names] só dá nome aos projetos externos novos.
  Future<External> extSetLinks(String id, Map<String, List<String>> links, Map<String, String> names) async =>
      External.fromJson(await _map('memory.ext.setLinks', {'id': id, 'links': links, 'names': names}));

  Future<External> extSync(String id) async => External.fromJson(await _map('memory.ext.sync', {'id': id}));

  Future<void> extRemove(String id) => rpc.call<dynamic>('memory.ext.remove', {'id': id});

  /// [project] é o id do projeto EXTERNO. As notas vêm sem corpo.
  Future<List<MemNote>> extNotes(String id, String project) =>
      _list('memory.ext.notes', MemNote.fromJson, {'id': id, 'project': project});

  Future<ExtNote> extRead(String id, String project, String name) async =>
      ExtNote.fromJson(await _map('memory.ext.read', {'id': id, 'project': project, 'name': name}));

  // --- assessment (só leitura; ver a nota no topo) ---

  /// [engine] '' = só as regras. Bloqueia minutos quando há um modelo a ler.
  Future<SecretScan> secretsScan({String engine = '', String model = '', String effort = ''}) async =>
      SecretScan.fromJson(await _map('memory.secrets.scan', {'engine': engine, 'model': model, 'effort': effort}));

  /// Os achados da última procura que ainda estão por tratar.
  Future<List<SecretFinding>> secretsList() async =>
      listOf((await _map('memory.secrets.list'))['findings'], SecretFinding.fromJson);

  // --- relay das memórias ---

  Future<MemoryRelayInfo> relay() async => MemoryRelayInfo.fromJson(await _map('memory.relay.get'));

  Json _relayData(String url, String token, String pin) =>
      url.isEmpty ? {'url': ''} : {'url': url, 'pin': pin, 'token': token};

  /// Primeiro passo: quantos conectores mudam, e a revisão a confirmar.
  /// [url] vazio = usar o relay das salas.
  Future<RelayPreview> relayPreview({required String url, String token = '', String pin = ''}) async =>
      RelayPreview.fromJson(await _map('memory.relay.set', {..._relayData(url, token, pin), 'preview': true}));

  /// Segundo passo: os mesmos dados e a revisão do primeiro.
  Future<MemoryRelayInfo> relayCommit({required String url, String token = '', String pin = '', required String revision}) async =>
      MemoryRelayInfo.fromJson(await _map('memory.relay.set', {..._relayData(url, token, pin), 'revision': revision}));
}
