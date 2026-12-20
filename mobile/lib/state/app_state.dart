// O estado da app: a ligação ao hub, o que ele tem (projetos, conversas,
// Codex, memória, links de coworking) e as conversas abertas. As vistas ouvem
// este objeto; o motor dos pedidos está em chat_store.dart.

import 'dart:async';

import 'package:flutter/foundation.dart';

import '../api/hub_api.dart';
import '../api/models.dart';
import '../core/agent_client.dart';
import '../core/core_session.dart';
import 'chat_store.dart';
import 'settings.dart';

class AppState extends ChangeNotifier {
  final AppSettings settings;
  final CoreStarter _startCore;

  AppState({required this.settings, CoreStarter? startCore}) : _startCore = startCore ?? NativeCoreSession.start {
    chats = ChatStore(this);
  }

  late final ChatStore chats;

  CoreSession? _core;
  HubApi? api;

  /// O perfil em uso; null = no ecrã de ligação.
  Profile? profile;

  LinkStatus link = const LinkStatus();

  /// Um link.connect está em curso.
  bool connecting = false;

  /// Conta as vezes que a ligação ao hub ficou de pé: serve para saber se um
  /// erro foi da ligação (mudou entretanto) ou do pedido.
  int linkEpoch = 0;

  HubInfo hub = const HubInfo();
  CodexInfo? codex;
  bool memoryEnabled = false;

  /// O hub já disse se tem memória (até lá não se sabe, e não se afirma que não tem).
  bool memoryKnown = false;
  bool memoryExternal = false;

  /// Último uso visto das contas (de session.usage ou de memory.info).
  List<AccountUsage> accounts = const [];

  /// Propostas de memória à espera em «Por rever».
  int pendingReviews = 0;

  List<Project> projects = [];
  final Map<String, List<Session>> sessions = {};
  String currentProject = '';

  /// Os links de coworking da instância; null = o hub não tem coworking.
  ShareList? cowork;

  bool get started => _core != null;
  bool get connected => _core != null && link.connected;

  Project? project(String id) {
    for (final p in projects) {
      if (p.id == id) return p;
    }
    return null;
  }

  Session? session(String id) {
    for (final list in sessions.values) {
      for (final s in list) {
        if (s.id == id) return s;
      }
    }
    return null;
  }

  List<Session> get currentSessions => sessions[currentProject] ?? const [];

  // --- arranque e ligação ---

  /// Arranca o núcleo com o perfil e liga ao hub. Lança se a configuração não
  /// servir; uma falha de rede não lança: o núcleo fica a tentar.
  ///
  /// Com [keep] falso (a primeira vez de um perfil), uma falha ao ligar é
  /// lançada e o núcleo para: assim uma password errada aparece logo, em vez
  /// de a app ficar a tentar para sempre.
  Future<void> open(Profile p, {required String password, String relayToken = '', bool keep = true}) async {
    await close();
    final core = await _startCore(p.coreConfig(password: password, relayToken: relayToken));
    _core = core;
    api = HubApi(core.rpc);
    profile = p;
    core.onEvent = _onEvent;
    core.onClose = _onCoreClosed;
    settings.lastProfile = p.id;
    unawaited(settings.save());
    notifyListeners();
    if (settings.sessionPrefix.isNotEmpty) {
      unawaited(api!.setPrefix(settings.sessionPrefix).catchError((_) {}));
    }
    try {
      await connect(keep: keep);
    } catch (_) {
      if (!keep) await close();
      rethrow;
    }
  }

  /// A app voltou a primeiro plano: o sistema pode ter cortado a rede
  /// entretanto, por isso volta a pedir as listas e a acompanhar o que corre.
  void onResume() {
    if (!connected) return;
    unawaited(refreshSessions(currentProject, quiet: true));
    chats.resync();
    unawaited(refreshReviewCount());
  }

  Future<void> connect({bool keep = false}) async {
    final a = api;
    if (a == null) return;
    connecting = true;
    notifyListeners();
    try {
      _setLink(await a.connect(keep: keep));
    } finally {
      connecting = false;
      notifyListeners();
    }
  }

  /// Fica desligado do hub, com o núcleo ainda de pé (para voltar a ligar).
  Future<void> disconnect() async {
    final a = api;
    if (a == null) return;
    try {
      _setLink(await a.disconnect());
    } catch (_) {}
  }

  /// Para o núcleo e volta ao ecrã de ligação.
  Future<void> close() async {
    final core = _core;
    if (core == null) return;
    _pollTimer?.cancel();
    _core = null;
    api = null;
    profile = null;
    core.close();
    link = const LinkStatus();
    _reset();
    notifyListeners();
  }

  void _reset() {
    // Quem esperava pela ligação deixa de esperar: já não há núcleo.
    for (final w in _linkWaiters) {
      if (!w.isCompleted) w.completeError(AgentException(AgentException.closed));
    }
    _linkWaiters.clear();
    hub = const HubInfo();
    codex = null;
    memoryEnabled = memoryExternal = memoryKnown = false;
    accounts = const [];
    pendingReviews = 0;
    projects = [];
    sessions.clear();
    currentProject = '';
    cowork = null;
    chats.reset();
  }

  void _onCoreClosed() {
    // O WebSocket local fechou sem ser pedido: o núcleo morreu.
    if (_core == null) return;
    _core = null;
    api = null;
    profile = null;
    link = const LinkStatus();
    _reset();
    notifyListeners();
  }

  void _onEvent(String name, dynamic data) {
    if (name == 'link.status') _setLink(LinkStatus.fromJson(asJson(data)));
  }

  void _setLink(LinkStatus s) {
    final was = link.connected;
    link = s;
    if (s.connected && !was) {
      linkEpoch++;
      unawaited(_onConnected());
    }
    if (!s.connected && was) {
      _pollTimer?.cancel();
      cowork = null;
    }
    for (final w in List.of(_linkWaiters)) {
      if (s.connected && !w.isCompleted) w.complete();
    }
    if (s.connected) _linkWaiters.clear();
    notifyListeners();
  }

  final List<Completer<void>> _linkWaiters = [];

  /// Espera até haver ligação ao hub (o núcleo volta a ligar sozinho).
  Future<void> waitConnected() {
    if (connected) return Future.value();
    if (_core == null) return Future.error(AgentException(AgentException.noCore));
    final c = Completer<void>();
    _linkWaiters.add(c);
    return c.future;
  }

  /// Um erro foi da ligação e não do pedido? Primeiro pelo texto; se não der,
  /// espera um instante e vê se a ligação mudou entretanto.
  Future<bool> linkDropped(Object error, int epoch) async {
    final msg = error.toString();
    if (RegExp(r'ligação fechada|sem ligação ao hub|ligação ao núcleo', caseSensitive: false).hasMatch(msg)) return true;
    await Future<void>.delayed(const Duration(milliseconds: 1500));
    return linkEpoch != epoch || !connected;
  }

  Timer? _pollTimer;
  Completer<void>? _hubReady;

  /// Completa quando se sabe o que o hub desta ligação suporta (hub.info).
  Future<void> get hubReady => _hubReady?.future ?? Future.value();

  Future<void> _onConnected() async {
    final a = api;
    if (a == null) return;
    final epoch = linkEpoch;
    bool stale() => api != a || linkEpoch != epoch;

    // O que o hub tem. Cada um falha sozinho: um hub anterior pode não ter o método.
    final ready = Completer<void>();
    _hubReady = ready;
    unawaited(a.hubInfo().then((v) {
      if (stale()) return;
      hub = v;
      notifyListeners();
    }).catchError((_) {}).whenComplete(ready.complete));
    unawaited(a.codexInfo().then((v) {
      if (stale()) return;
      codex = v.models.isEmpty ? null : v;
      notifyListeners();
    }).catchError((_) {
      if (stale()) return;
      codex = null;
      notifyListeners();
    }));
    unawaited(refreshMemoryInfo());
    unawaited(_watchCowork(a, epoch));

    await refreshProjects();
    if (stale()) return;
    chats.onLinkUp();
    _pollTimer?.cancel();
    _pollTimer = Timer.periodic(const Duration(seconds: 20), (_) => refreshSessions(currentProject, quiet: true));
  }

  Future<void> refreshMemoryInfo() async {
    final a = api;
    if (a == null) return;
    try {
      final j = await a.memoryInfo();
      if (api != a) return;
      memoryEnabled = j['enabled'] == true;
      memoryExternal = j['external'] == true;
      memoryKnown = true;
      final acc = listOf(j['accounts'], AccountUsage.fromJson);
      if (accounts.isEmpty) accounts = acc;
      notifyListeners();
      unawaited(refreshReviewCount());
    } catch (_) {
      if (api != a) return;
      memoryEnabled = memoryExternal = false;
      memoryKnown = connected; // um hub que não conhece o método não tem memória
      notifyListeners();
    }
  }

  int _reviewSeq = 0;

  /// Conta as propostas à espera em «Por rever» (para o emblema).
  Future<void> refreshReviewCount() async {
    final a = api;
    if (a == null || !memoryEnabled || !connected) return;
    final seq = ++_reviewSeq;
    try {
      final r = await a.rpc.call<dynamic>('memory.review.list', {'status': 'pending'});
      if (seq != _reviewSeq) return; // só conta a resposta mais recente
      pendingReviews = r is List ? r.length : 0;
      notifyListeners();
    } catch (_) {}
  }

  Future<void> _watchCowork(HubApi a, int epoch) async {
    try {
      await a.watchCowork((list) {
        if (api != a || linkEpoch != epoch) return;
        cowork = list;
        notifyListeners();
      });
    } catch (_) {
      // Sem coworking (hub anterior) ou a ligação caiu: volta com a próxima.
    }
    if (api == a && linkEpoch == epoch) {
      cowork = null;
      notifyListeners();
    }
  }

  // --- projetos e conversas ---

  Future<void> refreshProjects() async {
    final a = api;
    if (a == null) return;
    final list = await a.projects();
    if (api != a) return;
    projects = list;
    if (project(currentProject) == null) currentProject = list.isEmpty ? '' : list.first.id;
    sessions.removeWhere((id, _) => project(id) == null);
    notifyListeners();
    await Future.wait(list.map((p) => refreshSessions(p.id, quiet: true)));
  }

  final Map<String, int> _sessionSeq = {};

  /// Volta a pedir as conversas de um projeto. Com [quiet] os erros não sobem.
  Future<void> refreshSessions(String projectId, {bool quiet = false}) async {
    final a = api;
    if (a == null || projectId.isEmpty || !connected) return;
    final seq = (_sessionSeq[projectId] ?? 0) + 1;
    _sessionSeq[projectId] = seq;
    try {
      final list = await a.sessions(projectId);
      if (api != a || _sessionSeq[projectId] != seq) return; // só a resposta mais recente
      sessions[projectId] = list;
      notifyListeners();
      chats.onSessions(projectId, list);
    } catch (e) {
      if (!quiet) rethrow;
    }
  }

  void selectProject(String id) {
    if (currentProject == id) return;
    currentProject = id;
    notifyListeners();
    unawaited(refreshSessions(id, quiet: true));
  }

  Future<Project> createProject(String name, {List<String> memoryFrom = const []}) async {
    final p = await api!.createProject(name.trim(), memoryFrom: memoryFrom);
    projects = [...projects, p]..sort((a, b) => a.name.toLowerCase().compareTo(b.name.toLowerCase()));
    sessions[p.id] = [];
    currentProject = p.id;
    notifyListeners();
    return p;
  }

  Future<void> renameProject(String id, String name) async {
    final clean = name.replaceAll(RegExp(r'\s+'), ' ').trim();
    final p = project(id);
    if (p == null || clean.isEmpty || clean == p.name) return;
    final saved = await api!.renameProject(id, clean);
    projects = [for (final x in projects) x.id == id ? x.copyWith(name: saved) : x]
      ..sort((a, b) => a.name.toLowerCase().compareTo(b.name.toLowerCase()));
    notifyListeners();
  }

  Future<void> deleteProject(String id) async {
    await api!.deleteProject(id);
    chats.dropProject(id);
    projects = projects.where((p) => p.id != id).toList();
    sessions.remove(id);
    if (currentProject == id) currentProject = projects.isEmpty ? '' : projects.first.id;
    notifyListeners();
  }

  Future<void> setProjectMemory(String id, List<String> from) async {
    final saved = await api!.setProjectMemory(id, from);
    projects = [for (final x in projects) x.id == id ? x.copyWith(memoryFrom: saved) : x];
    notifyListeners();
  }

  Future<void> renameSession(Session s, String title) async {
    final clean = title.replaceAll(RegExp(r'\s+'), ' ').trim();
    if (clean.isEmpty || clean == s.title) return;
    final saved = await api!.renameSession(s.id, clean);
    _replaceSession(s.copyWith(title: saved));
    chats.byKey(s.id)?.setTitle(saved);
  }

  Future<void> moveSession(Session s, String toProject) async {
    if (toProject == s.project) return;
    if (chats.byKey(s.id)?.active ?? false) {
      throw AgentException('Esta conversa tem um pedido a correr: espera que acabe.');
    }
    await api!.moveSession(s.id, toProject);
    chats.byKey(s.id)?.project = toProject;
    await Future.wait([refreshSessions(s.project, quiet: true), refreshSessions(toProject, quiet: true)]);
  }

  Future<void> deleteSession(Session s) async {
    await api!.deleteSession(s.id);
    chats.drop(s.id);
    sessions[s.project] = (sessions[s.project] ?? []).where((x) => x.id != s.id).toList();
    notifyListeners();
  }

  void _replaceSession(Session s) {
    final list = sessions[s.project];
    if (list == null) return;
    sessions[s.project] = [for (final x in list) x.id == s.id ? s : x];
    notifyListeners();
  }

  /// Chamado pelo motor quando chega um uso novo das contas.
  void setAccounts(List<AccountUsage> list) {
    if (list.isEmpty) return;
    accounts = list;
    notifyListeners();
  }

  void touch() => notifyListeners();

  @override
  void dispose() {
    _pollTimer?.cancel();
    _core?.close();
    _core = null;
    super.dispose();
  }
}
