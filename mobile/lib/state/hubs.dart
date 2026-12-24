// Os hubs a que a app está ligada ao mesmo tempo. Cada um tem o seu AppState
// (núcleo, projetos, conversas, «Concluídas») e continua vivo quando não está
// à vista: os pedidos dele seguem, e os que acabam avisam.
//
//   HubSet ─┬─ AppState «Casa»   ◀── current: o que as vistas mostram (AppScope)
//           ├─ AppState «Mac»        ligado, por trás
//           └─ Profile  «X»          desligado: só está nas preferências
//
// Quem liga e desliga cada hub é o utilizador (Profile.on, que fica guardado);
// ao abrir, a app volta a ligar os que ficaram ligados.

import 'dart:async';

import 'package:flutter/foundation.dart';

import '../api/models.dart';
import '../core/core_session.dart';
import '../core/device.dart';
import 'app_lock.dart';
import 'app_state.dart';
import 'chat_store.dart';
import 'settings.dart';

class HubSet extends ChangeNotifier {
  final AppSettings settings;
  final CoreStarter startCore;
  final Device device;

  /// O ecrã inteiro é do aparelho, não de um hub.
  late final FullScreen fullScreen;

  /// O bloqueio também: tapa a app toda, seja qual for o hub.
  late final AppLock lock;

  final List<AppState> _all = [];
  late AppState _current;

  /// Os perfis a ligar pela primeira vez: se falhar, a app não avança.
  final Map<String, AppState> _trying = {};

  /// Os hubs ligados com [keep] que ainda não têm núcleo.
  final Set<AppState> _opening = {};
  bool _autoTried = false;
  bool _disposed = false;

  HubSet(AppState first, {required this.settings, required this.startCore, required this.device}) {
    _current = first;
    fullScreen = FullScreen(device)..setting = settings.fullScreen;
    lock = AppLock(settings)..addListener(_onLock);
    if (lock.enabled) _onLock();
    // Outro Wi-Fi, dados móveis, a rede voltou: não se espera pelo próximo
    // ping para saber se as ligações ainda servem.
    device.onNetwork = () {
      for (final a in List.of(_all)) {
        unawaited(a.checkLink());
      }
    };
    _add(first);
  }

  // --- avisos: a moldura trata dos de todos os hubs ---

  void Function(AppState app, Chat chat, bool ok)? onTurnDone;
  void Function(AppState app, Machine m)? onMachineDone;
  void Function(AppState app, DoneTurn d, bool here)? onDone;

  void _add(AppState a) {
    _all.add(a);
    a.chats
      ..foreground = _foreground
      ..onTurnDone = (chat, ok) => onTurnDone?.call(a, chat, ok);
    a.onMachineDone = (m) => onMachineDone?.call(a, m);
    a.done.onDone = (d, here) => onDone?.call(a, d, here);
    a.addListener(() => _changed(a));
  }

  bool _front = true;
  bool _private = false;

  /// Vê-se o que a app tem no ecrã: está à frente e não está bloqueada. Só
  /// assim o que chega conta como visto.
  bool get _foreground => _front && !lock.locked;

  /// A app está à frente, com o ecrã ligado.
  set foreground(bool v) {
    _front = v;
    _applyFront();
  }

  void _applyFront() {
    for (final a in _all) {
      a.chats.foreground = _foreground;
    }
  }

  void _onLock() {
    _applyFront();
    // Com password, a lista das apps recentes também não mostra o ecrã dela.
    if (_private == lock.enabled) return;
    _private = lock.enabled;
    unawaited(device.hideInRecents(_private).catchError((_) {}));
  }

  // --- o que está ligado ---

  bool _live(AppState a) => (a.started || a.switching) && !_trying.containsValue(a);

  /// Os hubs ligados (ou a voltar a ligar-se), pela ordem das preferências.
  List<AppState> get apps {
    final list = _all.where(_live).toList();
    int at(AppState a) => settings.profiles.indexWhere((p) => p.id == a.shellKey);
    return list..sort((a, b) => at(a).compareTo(at(b)));
  }

  /// O hub à vista. Sem nenhum ligado é um estado vazio (o ecrã de ligação).
  AppState get current => _current;

  /// Há mais do que um ligado: só então as vistas dizem de que hub é cada coisa.
  bool get several => _all.where(_live).length > 1;

  /// O hub ligado com este perfil.
  AppState? of(String profileId) {
    for (final a in _all) {
      if (_live(a) && a.shellKey == profileId) return a;
    }
    return null;
  }

  /// Uma primeira ligação a este perfil está em curso.
  bool isTrying(String profileId) => _trying.containsKey(profileId);

  /// O hub em que se estava antes deste, para voltar com um toque.
  AppState? get back => _back != null && _back != _current && _live(_back!) ? _back : null;
  AppState? _back;

  /// A área em que a moldura deve abrir (ou para onde deve passar), uma vez.
  int? _tab;
  int? takeTab() {
    final t = _tab;
    _tab = null;
    return t;
  }

  /// Passa já para uma área.
  void showTab(int i) {
    _tab = i;
    notifyListeners();
  }

  /// A área em que abre a moldura do hub seguinte.
  set nextTab(int i) => _tab = i;

  void _changed(AppState a) {
    if (_disposed) return;
    // O núcleo dele parou (foi desligado, ou morreu): sai, a não ser que seja
    // o único, que fica como o estado vazio do ecrã de ligação.
    if (!a.started && !a.switching && !_trying.containsValue(a) && !_opening.contains(a)) _drop(a);
    _fixCurrent();
    notifyListeners();
  }

  void _drop(AppState a) {
    if (_all.length < 2) return;
    if (a == _current && !_all.any((x) => x != a && _live(x))) return;
    _all.remove(a);
    if (_back == a) _back = null;
  }

  void _fixCurrent() {
    if (_live(_current) || _opening.contains(_current)) return;
    final next = apps.firstOrNull;
    if (next == null) return;
    final gone = _current;
    _show(next);
    _back = null;
    if (!gone.started && !_trying.containsValue(gone)) _all.remove(gone);
  }

  void _show(AppState a) {
    _back = _current;
    _current = a;
    settings.lastProfile = a.shellKey;
    unawaited(settings.save().catchError((_) {}));
    a.backInView();
  }

  /// Passa a ver outro hub ligado. O que estava à vista continua ligado.
  void select(AppState a) {
    if (a == _current || !_live(a)) return;
    _show(a);
    notifyListeners();
  }

  // --- ligar e desligar ---

  /// Liga um hub, sem desligar os outros. Com [keep] falso, uma falha é lançada
  /// e ele fica desligado; com [keep], fica a tentar. Um que já esteja ligado
  /// recomeça com estes dados (mudou-se o endereço, por exemplo).
  Future<void> connect(Profile p, {required String password, String relayToken = '', bool keep = false}) async {
    if (_trying.containsKey(p.id)) return;
    final on = of(p.id);
    if (on != null) return on.restart(password: password, relayToken: relayToken);
    final AppState a;
    if (_all.length == 1 && !_live(_current) && _trying.isEmpty && _opening.isEmpty) {
      a = _current;
    } else {
      a = AppState(settings: settings, hubs: this);
      _add(a);
    }
    keep ? _opening.add(a) : _trying[p.id] = a;
    notifyListeners();
    try {
      await a.open(p, password: password, relayToken: relayToken, keep: keep, onStarted: () => _opening.remove(a));
      p.on = true;
      unawaited(settings.save().catchError((_) {}));
    } finally {
      _trying.remove(p.id);
      _opening.remove(a);
      _changed(a);
    }
  }

  /// Desliga um hub e só esse. Os pedidos a correr nele continuam lá.
  Future<void> disconnect(Profile p) async {
    p.on = false;
    unawaited(settings.save().catchError((_) {}));
    await of(p.id)?.close();
  }

  /// Ao abrir a app (uma vez): volta a ligar os hubs que ficaram ligados e
  /// cuja password está guardada. O que estava à vista é o primeiro.
  Future<void> autoConnect() async {
    if (_autoTried) return;
    _autoTried = true;
    if (!settings.autoConnect) return;
    // Um perfil de antes disto não diz se fica ligado: vale o último usado.
    final want = settings.profiles.where((p) => p.remember && (p.on ?? p.id == settings.lastProfile)).toList();
    final last = settings.lastProfile;
    want.sort((a, b) => (b.id == last ? 1 : 0) - (a.id == last ? 1 : 0));
    for (final p in want) {
      final pw = await settings.password(p.id);
      final tok = await settings.relayToken(p.id);
      if (_disposed) return;
      if (pw.isEmpty || of(p.id) != null) continue;
      unawaited(connect(p, password: pw, relayToken: tok, keep: true).catchError((Object _) {}));
    }
  }

  /// A app voltou a primeiro plano.
  void onResume() {
    for (final a in List.of(_all)) {
      unawaited(a.onResume());
    }
  }

  // --- ir a um sítio, em qualquer hub ---

  /// Passa a ver uma máquina de um hub ligado (null = as conversas só do hub).
  Future<void> goMachine(AppState a, Machine? m) async {
    if (a == _current) _back = null; // volta-se à máquina anterior deste hub
    await a.selectMachine(m);
    select(a);
  }

  /// Vai a uma conversa de um hub que não está à vista: a moldura dele abre-a.
  /// Devolve falso se a máquina dela já não está na lista.
  Future<bool> goConversation(AppState a,
      {required String instance, required String machine, required String project, required String session}) async {
    final p = a.profile;
    if (p == null) return false;
    final sameMachine = !a.byMachine || machine.isEmpty || machine == a.machineId;
    if (instance == a.instance && sameMachine) {
      if (a.project(project) != null) a.selectProject(project);
      a.reopen = session;
    } else {
      final m = a.desktops.where((x) => x.id == machine && x.instance == instance).firstOrNull;
      if (m == null && !(machine == hubMachine && instance == a.instance)) return false;
      p.places[Profile.placeKey(instance, machine)] = Place(project: project, session: session);
      await a.selectMachine(m);
    }
    select(a);
    return true;
  }

  @override
  void dispose() {
    _disposed = true;
    lock.dispose();
    for (final a in _all) {
      a.dispose();
    }
    super.dispose();
  }
}
