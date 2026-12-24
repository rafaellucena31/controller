// O estado da app: a ligação ao hub, o que ele tem (projetos, conversas,
// Codex, memória, links de coworking) e as conversas abertas. As vistas ouvem
// este objeto; o motor dos pedidos está em chat_store.dart. É o estado de um
// hub: com vários ligados há um destes por cada (ver hubs.dart).

import 'dart:async';

import 'package:flutter/foundation.dart';

import '../api/hub_api.dart';
import '../api/image_fetch.dart';
import '../api/models.dart';
import '../core/agent_client.dart';
import '../core/core_session.dart';
import 'chat_store.dart';
import '../core/device.dart';
import 'done_store.dart';
import 'hubs.dart';
import 'settings.dart';

class AppState extends ChangeNotifier {
  final AppSettings settings;

  /// Os hubs ligados, de que este é um.
  late final HubSet hubs;

  /// O sistema do aparelho: avisa das mudanças de rede e abre ficheiros
  /// noutra app. Sem ele (testes, sistemas sem canal) nada disso acontece.
  Device get device => hubs.device;

  /// Sem [hubs], é o primeiro: cria o conjunto, com este aparelho e este
  /// arranque do núcleo, que os seguintes usam também.
  AppState({required this.settings, CoreStarter? startCore, Device? device, HubSet? hubs}) {
    chats = ChatStore(this);
    done = DoneStore(this);
    this.hubs = hubs ??
        HubSet(this,
            settings: settings, startCore: startCore ?? NativeCoreSession.start, device: device ?? NoDevice());
  }

  late final ChatStore chats;

  /// A área «Concluídas»: as respostas por ver de todas as instâncias.
  late final DoneStore done;

  /// O ecrã inteiro: a opção das Definições e as páginas que o pedem.
  FullScreen get fullScreen => hubs.fullScreen;

  /// As imagens das conversas já descarregadas do hub.
  final images = ChatImages();

  CoreSession? _core;
  HubApi? api;

  /// O perfil em uso; null = no ecrã de ligação.
  Profile? profile;

  /// O último perfil aberto: a chave da moldura, que assim não recomeça
  /// quando a ligação troca de instância.
  String shellKey = '';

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

  /// As máquinas que o hub conhece (as desta instância e as visíveis das
  /// outras); null = o hub não conhece máquinas, ou ainda não respondeu.
  List<Machine>? machines;

  /// A máquina cujas conversas se estão a ver: um id, [hubMachine] (as
  /// conversas só do hub) ou '' enquanto não se escolheu.
  String machineId = '';

  /// A trocar de instância para chegar a uma máquina: a moldura fica.
  bool switching = false;

  /// A conversa a reabrir depois de trocar de máquina: null = nada à espera,
  /// '' = nenhuma (a que estiver aberta fecha), senão o id dela. Quem a abre
  /// é a moldura, que depois põe isto a null.
  String? reopen;
  String _reopenProject = '';

  /// Um pedido acabou numa máquina que não é a que se está a ver.
  void Function(Machine m)? onMachineDone;

  /// Os pedidos a correr vistos da última vez em cada máquina. Fica de uma
  /// instância para a outra: é ao trocar que mais interessa.
  final Map<String, int> _busy = {};

  String _password = '';
  String _relayToken = '';
  String _instance = '';

  /// A instância com que a ligação atual se apresentou.
  String get instance => _instance;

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

  /// As conversas do projeto atual que são da máquina escolhida.
  List<Session> get currentSessions => sessionsOf(currentProject);

  /// As conversas de um projeto que são da máquina escolhida (todas, num hub
  /// que não conhece máquinas).
  List<Session> sessionsOf(String projectId) {
    final list = sessions[projectId] ?? const <Session>[];
    if (!byMachine) return list;
    return list.where((s) => machineOf(s) == machineId).toList();
  }

  // --- máquinas ---

  /// As conversas aparecem separadas por máquina.
  bool get byMachine => hub.machines && machines != null && machineId.isNotEmpty;

  /// Os computadores com COMPILOT: os desta instância primeiro.
  List<Machine> get desktops {
    final list = (machines ?? const <Machine>[]).where((m) => m.isDesktop).toList();
    final own = list.where((m) => m.instance == _instance).toList();
    return [...own, ...list.where((m) => m.instance != _instance)];
  }

  /// As que se escolhem para conversar: sem as que estão aqui só pelo ecrã.
  List<Machine> get chatDesktops => desktops.where((m) => !m.remoteOnly).toList();

  List<Machine> get _ownDesktops => chatDesktops.where((m) => m.instance == _instance).toList();

  /// Uma máquina desta instância pelo id.
  Machine? machine(String id) {
    for (final m in machines ?? const <Machine>[]) {
      if (m.id == id && m.instance == _instance) return m;
    }
    return null;
  }

  /// A máquina escolhida; null = nenhuma, ou só o hub.
  Machine? get currentMachine => machine(machineId);

  /// De que máquina é uma conversa: a dela ou, numa conversa anterior às
  /// máquinas, a única máquina da instância (se só houver uma). [hubMachine]
  /// = não é de máquina nenhuma, ou é de uma que aqui só mostra o ecrã.
  String machineOf(Session s) {
    if (s.machine.isNotEmpty) return machine(s.machine)?.remoteOnly ?? false ? hubMachine : s.machine;
    final own = _ownDesktops;
    return own.length == 1 ? own.first.id : hubMachine;
  }

  /// A máquina em que se estava antes desta, se o hub ainda a conhece.
  Machine? get previousMachine {
    final p = profile;
    if (p == null || p.prevMachine.isEmpty || p.prevMachine == hubMachine) return null;
    if (p.prevMachine == machineId && p.prevInstance == _instance) return null;
    for (final m in machines ?? const <Machine>[]) {
      if (m.isDesktop && !m.remoteOnly && m.id == p.prevMachine && m.instance == p.prevInstance) return m;
    }
    return null;
  }

  /// Guarda onde se está na máquina escolhida: o projeto à vista e a conversa
  /// aberta ('' = nenhuma). Enquanto há uma conversa por reabrir não guarda
  /// nada: o ecrã ainda mostra o que era da máquina anterior.
  void notePlace(String session) {
    final p = profile;
    if (p == null || switching || reopen != null || machineId.isEmpty || currentProject.isEmpty) return;
    final key = Profile.placeKey(_instance, machineId);
    final old = p.places[key];
    if (old != null && old.project == currentProject && old.session == session) return;
    p.places[key] = Place(project: currentProject, session: session);
    unawaited(settings.save().catchError((_) {}));
  }

  /// Vai para o projeto guardado, se ainda existir.
  void _restoreProject() {
    final want = _reopenProject;
    if (want.isEmpty || projects.isEmpty) return;
    _reopenProject = '';
    if (project(want) != null) {
      currentProject = want;
    } else if (reopen != null) {
      reopen = ''; // o projeto desapareceu, e a conversa com ele
    }
  }

  /// Avisa de pedidos que acabaram noutras máquinas: a conta de uma delas
  /// desceu desde a última lista.
  void _noteBusy(List<Machine> list) {
    for (final m in list) {
      if (!m.isDesktop) continue;
      final key = Profile.placeKey(m.instance, m.id);
      final before = _busy[key] ?? 0;
      _busy[key] = m.busy;
      final here = m.id == machineId && m.instance == _instance;
      if (m.busy < before && !here) onMachineDone?.call(m);
    }
  }

  void _setMachines(List<Machine> list) {
    machines = list;
    // Sem escolha (ou com uma máquina que já não existe): a única máquina da
    // instância, ou a primeira ligada; sem nenhuma, as conversas do hub.
    final here = machineId == hubMachine ? null : machine(machineId);
    if (machineId.isEmpty || (machineId != hubMachine && (here == null || here.remoteOnly))) {
      final own = _ownDesktops;
      final pick = own.length == 1
          ? own.first
          : own.where((m) => m.online).firstOrNull ?? own.firstOrNull;
      machineId = pick?.id ?? hubMachine;
    }
    chats.onMachines();
    notifyListeners();
    _noteBusy(list);
  }

  /// Passa a ver as conversas de uma máquina (null = as que são só do hub). Se
  /// ela for de outra instância, a ligação volta a apresentar-se com essa.
  Future<void> selectMachine(Machine? m) async {
    final p = profile;
    if (p == null) return;
    final id = m?.id ?? hubMachine;
    final inst = m?.instance ?? p.instance.trim();
    if (id == machineId && inst == _instance) return;
    if (machineId.isNotEmpty) {
      p
        ..prevMachine = machineId
        ..prevInstance = _instance;
    }
    p
      ..lastMachine = id
      ..lastInstance = inst;
    // Cada máquina volta a onde se estava nela.
    final place = p.places[Profile.placeKey(inst, id)] ?? const Place();
    reopen = place.session;
    _reopenProject = place.project;
    unawaited(settings.save().catchError((_) {}));
    if (inst == _instance) {
      machineId = id;
      final before = currentProject;
      _restoreProject();
      notifyListeners();
      if (currentProject != before) unawaited(refreshSessions(currentProject, quiet: true));
      _checkReopen();
      return;
    }
    switching = true;
    notifyListeners();
    try {
      await open(p, password: _password, relayToken: _relayToken);
    } catch (_) {
      reopen = null;
      _reopenProject = '';
      rethrow;
    } finally {
      switching = false;
      notifyListeners();
    }
  }

  /// A conversa a reabrir já não existe (as conversas do projeto dela já
  /// chegaram e ela não está lá): fica sem nenhuma aberta.
  void _checkReopen() {
    final want = reopen;
    if (want == null || want.isEmpty || session(want) != null) return;
    if (_reopenProject.isNotEmpty || !sessions.containsKey(currentProject)) return; // ainda não se sabe
    reopen = '';
    notifyListeners();
  }

  Future<void> _watchDone(HubApi a, int epoch) async {
    try {
      await a.watchDone((list) {
        if (api != a || linkEpoch != epoch) return;
        done.onList(list);
      });
    } catch (_) {
      // A ligação caiu: a lista volta com a próxima.
    }
  }

  Future<void> forgetMachine(Machine m) async {
    await api!.forgetMachine(m.id);
    if (machineId == m.id) machineId = '';
  }

  Future<void> _watchMachines(HubApi a, int epoch) async {
    try {
      await a.watchMachines((list) {
        if (api != a || linkEpoch != epoch) return;
        _setMachines(list);
      });
    } catch (_) {
      // A ligação caiu: a lista volta com a próxima.
    }
  }

  // --- arranque e ligação ---

  /// Arranca o núcleo com o perfil e liga ao hub. Lança se a configuração não
  /// servir; uma falha de rede não lança: o núcleo fica a tentar.
  ///
  /// Com [keep] falso (a primeira vez de um perfil), uma falha ao ligar é
  /// lançada e o núcleo para: assim uma password errada aparece logo, em vez
  /// de a app ficar a tentar para sempre.
  ///
  /// [onStarted] é chamado com o núcleo de pé, antes de tentar ligar.
  Future<void> open(Profile p,
      {required String password, String relayToken = '', bool keep = true, void Function()? onStarted}) async {
    await close();
    final config = p.coreConfig(
        password: password, relayToken: relayToken, deviceId: settings.deviceId, deviceName: settings.deviceLabel);
    // O registo do núcleo é um só: com vários hubs, cada linha diz de qual é.
    if (settings.profiles.length > 1) config['label'] = p.label;
    final core = await hubs.startCore(config);
    _core = core;
    api = HubApi(core.rpc);
    profile = p;
    _password = password;
    _relayToken = relayToken;
    _instance = p.startInstance;
    machineId = p.lastMachine;
    if (!switching) {
      // Ao abrir a app volta-se a onde se estava nessa máquina: o projeto e a
      // conversa que estava aberta.
      final place = p.places[Profile.placeKey(_instance, machineId)] ?? const Place();
      _reopenProject = place.project;
      reopen = place.session.isEmpty ? null : place.session;
      if (shellKey != p.id) _busy.clear();
    }
    shellKey = p.id;
    core.onEvent = _onEvent;
    core.onClose = _onCoreClosed;
    if (hubs.current == this) settings.lastProfile = p.id;
    unawaited(settings.save());
    onStarted?.call();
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

  /// Recomeça a ligação do perfil aberto com outros dados (mudou-se o endereço
  /// ou a password). A moldura fica. Em branco, valem os que estavam.
  Future<void> restart({String password = '', String relayToken = ''}) async {
    final p = profile;
    if (p == null || switching) return;
    final pw = password.isEmpty ? _password : password;
    final tok = relayToken.isEmpty ? _relayToken : relayToken;
    final place = p.places[Profile.placeKey(_instance, machineId)] ?? const Place();
    reopen = place.session;
    _reopenProject = place.project;
    switching = true;
    notifyListeners();
    try {
      await open(p, password: pw, relayToken: tok);
    } finally {
      switching = false;
      notifyListeners();
    }
  }

  /// Este hub passou a ser o que está à vista: volta-se à conversa que estava
  /// aberta nele.
  void backInView() {
    if (reopen == null) {
      final last = profile?.places[Profile.placeKey(_instance, machineId)]?.session ?? '';
      if (last.isNotEmpty) reopen = last;
    }
    _checkReopen();
    unawaited(refreshSessions(currentProject, quiet: true));
  }

  /// A app voltou a primeiro plano: o sistema pode ter cortado a rede
  /// entretanto. Primeiro confirma a ligação (ou antecipa a tentativa de
  /// voltar a ligar); com ela de pé volta a pedir as listas e a acompanhar o
  /// que corre.
  Future<void> onResume() async {
    await checkLink();
    if (!connected) return;
    unawaited(refreshSessions(currentProject, quiet: true));
    chats.resync();
    unawaited(refreshReviewCount());
  }

  Future<void>? _checking;
  bool _checkAgain = false;

  /// Pede ao núcleo para confirmar já a ligação ao hub: um ping de prazo
  /// curto com ela de pé, ou a próxima tentativa já, se estava a voltar a
  /// ligar. Os pedidos não se sobrepõem: um feito a meio de outro corre a
  /// seguir (a rede pode ter mudado outra vez entretanto).
  Future<void> checkLink() {
    if (_checking != null) {
      _checkAgain = true;
      return _checking!;
    }
    return _checking = _check().whenComplete(() => _checking = null);
  }

  Future<void> _check() async {
    do {
      _checkAgain = false;
      final a = api;
      if (a == null || profile == null) return;
      try {
        final s = await a.checkLink();
        if (api == a) _setLink(s);
      } catch (_) {
        // o núcleo parou entretanto: quem o parou trata do resto
      }
    } while (_checkAgain);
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
    _password = _relayToken = '';
    core.close();
    link = const LinkStatus();
    if (!switching) {
      reopen = null;
      _reopenProject = '';
    }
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
    machines = null;
    machineId = '';
    _instance = '';
    chats.reset();
  }

  void _onCoreClosed() {
    // O WebSocket local fechou sem ser pedido: o núcleo morreu.
    final core = _core;
    if (core == null) return;
    _pollTimer?.cancel();
    _core = null;
    core.close(); // o núcleo nativo é um por hub: este já não serve
    api = null;
    profile = null;
    link = const LinkStatus();
    reopen = null;
    _reopenProject = '';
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
      // Sem ligação não se sabe quem está ligado: as máquinas ficam como
      // desligadas até a lista voltar.
      final known = machines;
      if (known != null) {
        machines = [
          for (final m in known)
            Machine(id: m.id, name: m.name, host: m.host, kind: m.kind, share: m.share, instance: m.instance, self: m.self, seen: m.seen, busy: m.busy)
        ];
      }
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
      if (v.machines) unawaited(_watchMachines(a, epoch));
      if (v.turnDone) unawaited(_watchDone(a, epoch));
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

    try {
      await refreshProjects();
    } catch (_) {
      return; // a ligação caiu, ou o hub foi desligado: a próxima volta a pedir
    }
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
    _restoreProject();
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
      _checkReopen();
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

  bool _disposed = false;

  /// Uma resposta que chegue depois de a app fechar já não tem quem a ouça.
  @override
  void notifyListeners() {
    if (!_disposed) super.notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    _pollTimer?.cancel();
    _core?.close();
    _core = null;
    api = null;
    super.dispose();
  }
}
