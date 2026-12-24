// O motor das conversas: enviar pedidos, a fila, as mensagens a meio do
// pedido, cancelar, acompanhar pedidos a correr e o controlo remoto. Segue o
// que a app Electron faz (app/src/renderer/app.tsx), com as diferenças de um
// segundo cliente da mesma instância, que não tem ferramentas:
//
//  - Nunca toma um pedido a outro cliente. Um pedido que não começou aqui é
//    acompanhado com chat.attach {watch} (só ver); num hub sem isso, a app
//    espera que ele acabe e relê a conversa.
//  - Nunca volta a ligar um controlo remoto que já está ligado (isso apontaria
//    as ferramentas para aqui): só o observa com remote.watch.

import 'dart:async';
import 'dart:math';

import 'package:flutter/foundation.dart';

import '../api/hub_api.dart';
import '../api/models.dart';
import '../core/agent_client.dart';
import 'app_state.dart';
import 'chat_model.dart';
import 'settings.dart';

const noteOffline =
    'Sem ligação ao hub. O pedido continua a correr lá; a app volta a acompanhá-lo quando a ligação voltar.';
const noteLive =
    'A ligação caiu a meio. Com o controlo remoto ligado o pedido continua no hub; o resto aparece aqui quando a ligação voltar.';
const noteElsewhere =
    'Este pedido está a ser acompanhado noutro dispositivo. A resposta aparece aqui quando acabar.';
const noteResend = 'Sem ligação ao hub. O pedido segue assim que a ligação voltar.';

/// Um pedido interrompido usava os ficheiros de uma máquina que ainda não
/// voltou a ligar-se ao hub: continuar já era correr sem eles.
String noteWaitMachine(String name) => 'À espera de «$name» voltar a ligar-se ao hub para continuar o pedido…';
String errMachineAway(String name) =>
    'O pedido foi interrompido e «$name» ainda não voltou a ligar-se ao hub. Pede para continuar quando ela estiver online.';

/// O que a app pede sozinha quando o hub parou a meio de um pedido feito aqui.
const continuePrompt = 'Continua de onde ficaste: o pedido anterior foi interrompido a meio.';

/// Quem «escreveu» um pedido que a app fez sozinha.
const autoBy = 'automático';
const errInterrupted = 'O hub parou a meio deste pedido (foi reiniciado). Vê o que ficou feito e pede para continuar.';

/// Quantas vezes seguidas a app retoma sozinha a mesma conversa, e quantas
/// vezes volta a enviar um pedido que o hub nunca chegou a receber.
const maxAutoContinue = 2;
const maxResend = 3;

const _gapDropped =
    '\n\n_(parte desta resposta perdeu-se com a queda da ligação; reabre a conversa no fim para a ver inteira)_\n\n';
const _gapFound = '_(o início desta resposta já não está no hub; reabre a conversa no fim para a ver inteira)_\n\n';

/// Um pedido à espera de vez.
class Queued {
  static int _next = 0;
  final int id = ++_next;
  final String prompt;
  final List<Attachment> atts;
  final bool fork;
  final ChatOptions options;

  /// A app fez este pedido sozinha, para retomar um que o hub interrompeu.
  final bool auto;

  /// A máquina (id) por que este pedido espera antes de seguir: a de um
  /// pedido interrompido que usava os ficheiros dela.
  final String waitFor;

  /// A chave com que o hub reconhece este pedido se ele for enviado outra vez
  /// (a ligação caiu e não se sabe se o primeiro envio chegou).
  final String key = _newKey();
  Queued(this.prompt, this.atts, this.fork, this.options, {this.auto = false, this.waitFor = ''});

  static final _rnd = Random.secure();
  static const _alphabet = 'abcdefghijklmnopqrstuvwxyz0123456789';
  static String _newKey() => List.generate(24, (_) => _alphabet[_rnd.nextInt(_alphabet.length)]).join();
}

/// Uma conversa aberta na app. A chave é o id da conversa no hub, ou uma
/// chave temporária («~n») enquanto o hub ainda não lhe deu id.
class Chat extends ChangeNotifier {
  String key;
  String project;
  String title;
  final List<ChatMsg> msgs = [];

  /// Um pedido desta conversa está a correr (feito aqui ou acompanhado).
  bool busy = false;

  /// Id no hub do pedido a correr: o alvo de cancelar e de escrever a meio.
  String hubSession = '';
  final List<Queued> queue = [];
  bool canInject = false;
  bool injecting = false;

  /// '' = ainda não se sabe (conversa nova); claude; codex.
  String engine = '';

  /// Link do claude.ai quando o controlo remoto está ligado.
  String remoteUrl = '';

  /// O pedido a correr veio de fora (telemóvel com o claude.ai, outro cliente).
  bool remoteTurn = false;
  bool remotePending = false;

  /// O controlo remoto liga-se quando o pedido em curso acabar (é o hub que o
  /// faz, mesmo com a app fechada). [remoteError]: tentou-se e não ligou.
  bool remoteLater = false;
  String remoteError = '';
  bool _laterLook = false;

  /// Conversa de origem, numa bifurcação ainda sem id.
  String forkOf = '';

  /// Numa conversa nova: que memórias lê (null = as do projeto).
  List<String>? memoryFrom;

  bool historyLoaded = false;

  /// O histórico do hub já entrou no ecrã (um pedido feito antes de ele
  /// chegar marca [historyLoaded] sem o ter lido).
  bool historyRead = false;
  bool loadingHistory = false;
  String historyError = '';

  /// A máquina da conversa: um id, 'hub' (só do hub) ou '' num hub que não
  /// conhece máquinas. Os pedidos feitos aqui correm «a partir de» ela.
  String machine = '';

  /// O que o hub disse da máquina no início do último pedido feito aqui.
  TurnMachine? via;

  /// Para a espera pela máquina de um pedido que ia continuar sozinho.
  void Function()? _stopWait;

  /// O último pedido pediu escrita na máquina.
  bool askedWrite = false;

  /// A acompanhar um pedido que não começou aqui.
  bool watching = false;
  final AgentBook agents = AgentBook();
  SessionUsage? usage;

  /// Os ficheiros em que esta conversa mexeu; null = ainda não se perguntou
  /// ao hub (ou ele não soube dizer).
  List<ConversationFile>? files;
  bool _filesBusy = false;
  bool _filesAgain = false;

  /// Quantas folhas de ficheiros estão abertas: com uma aberta, a lista vem
  /// com os que já não existem marcados (o hub tem de perguntar às máquinas,
  /// por isso não se pede sempre).
  int filesOpen = 0;

  /// Mensagens a meio escritas aqui cujo eco ainda não chegou.
  int _ownInjects = 0;

  /// Vezes seguidas que a app retomou sozinha um pedido interrompido.
  int _autoRuns = 0;

  Chat(this.key, this.project, [this.title = '']);

  bool get isNew => key.startsWith('~');
  bool get isCodex => engine == 'codex';

  /// Com trabalho pendente: não se pode mover nem apagar.
  bool get active => busy || queue.isNotEmpty;

  void touch() => notifyListeners();

  void setTitle(String t) {
    title = t;
    notifyListeners();
  }
}

class _Track {
  String sid;
  String turn;
  int seen = 0;
  bool live = false;
  _Track({this.sid = '', this.turn = ''});
}

/// O pedido acabou mal por uma razão a mostrar tal e qual.
class TurnError implements Exception {
  final String message;
  TurnError(this.message);
  @override
  String toString() => message;
}

/// O pedido foi resolvido de outra maneira (a conversa foi relida): nada a
/// mostrar. Sem [notify], o trabalho ainda não acabou (vai ser retomado) e
/// não se avisa que o pedido terminou.
class _Handled implements Exception {
  final bool notify;
  _Handled({this.notify = true});
}

class ChatStore {
  final AppState app;
  ChatStore(this.app);

  /// Quanto um pedido que ia continuar sozinho espera pela máquina dele.
  Duration machineWait = const Duration(minutes: 2);

  final Map<String, Chat> _chats = {};
  final Set<Chat> _shown = {};
  final Set<String> _followed = {};
  final Set<String> _skipTurns = {};
  final Set<String> _remoteWatch = {};
  int _temp = 0;
  int _gen = 0;

  /// Chamado quando um pedido acaba (para avisar o utilizador).
  void Function(Chat chat, bool ok)? onTurnDone;

  // --- respostas por ver ---
  //
  //   pedido acaba ──► a conversa está no ecrã, com a app à frente? ──► vista
  //                                        │ não
  //                                        ▼
  //                    fica «por ver» (ponto verde) até a conversa se abrir
  //
  // Vale também para um pedido que outro dispositivo fez: a app viu a conversa
  // «a correr» na lista e, quando deixa de estar, a resposta está por ver.

  final Set<String> _unseenHere = {};
  final Set<String> _awaitingHere = {};
  Set<String> get _unseen => app.profile?.unseen ?? _unseenHere;
  Set<String> get _awaiting => app.profile?.awaiting ?? _awaitingHere;

  /// Quantas conversas se guardam no máximo (as apagadas noutro dispositivo
  /// nunca se chegam a abrir).
  static const unseenCap = 300;

  bool _foreground = true;

  /// A app está à frente, com o ecrã ligado: só assim a resposta que chega à
  /// conversa aberta conta como vista.
  bool get foreground => _foreground;
  set foreground(bool v) {
    if (_foreground == v) return;
    _foreground = v;
    if (v) {
      for (final c in _shown.toList()) {
        _see(c.key);
      }
    }
  }

  /// A conversa tem uma resposta que ainda não se viu.
  bool isUnseen(String key) => _unseen.contains(key);

  /// Quantas conversas de um projeto (as da máquina à vista) têm resposta por ver.
  int unseenIn(String project) => app.sessionsOf(project).where((s) => _unseen.contains(s.id)).length;

  /// O mesmo, em todos os projetos.
  int get unseenCount => app.projects.fold(0, (n, p) => n + unseenIn(p.id));

  void _saveSeen() => unawaited(app.settings.save().catchError((_) {}));

  /// A conversa foi aberta: a resposta dela está vista.
  void _see(String key) {
    app.done.seen(key);
    if (!_unseen.remove(key)) return;
    _saveSeen();
    app.touch();
  }

  /// A resposta da conversa [key] deixa de estar por ver (respondeu-se-lhe
  /// pelo cartão das «Concluídas», ou marcou-se tudo como visto).
  void markSeen(String key) => _see(key);

  /// O hub disse que um pedido da conversa [key] acabou (turn.watch). Fica por
  /// ver se não estiver no ecrã com a app à frente; devolve se ficou (é o que
  /// pede aviso). [here]: a conversa é da instância da ligação.
  bool doneByHub(String key, {required bool here}) {
    final chat = here ? _chats[key] : null;
    final seen = chat != null && _shown.contains(chat) && _foreground;
    // Também a de outra instância: senão, ao voltar lá, ficava outra vez por ver.
    var changed = _awaiting.remove(key);
    if (!seen && _unseen.add(key)) {
      changed = true;
      while (_unseen.length > unseenCap) {
        _unseen.remove(_unseen.first);
      }
    }
    if (changed) _saveSeen();
    return !seen;
  }

  /// O pedido da conversa [key] acabou. Devolve se alguma coisa mudou.
  bool _answered(String key, Chat? chat) {
    var changed = _awaiting.remove(key);
    final seen = chat != null && _shown.contains(chat) && _foreground;
    if (!seen && _unseen.add(key)) {
      changed = true;
      while (_unseen.length > unseenCap) {
        _unseen.remove(_unseen.first);
      }
    }
    if (changed) _saveSeen();
    return changed;
  }

  HubApi get _api {
    final a = app.api;
    if (a == null) throw AgentException(AgentException.noCore);
    return a;
  }

  Chat? byKey(String key) => _chats[key];

  Iterable<Chat> get all => _chats.values;

  /// A conversa da app para uma conversa do hub (criada na primeira vez).
  Chat forSession(Session s) {
    final c = _chats.putIfAbsent(s.id, () => Chat(s.id, s.project, s.title));
    if (!c.busy) {
      c.title = s.title;
      c.project = s.project;
    }
    if (s.engine.isNotEmpty || !c.busy) c.engine = s.isCodex ? 'codex' : 'claude';
    if (app.byMachine) c.machine = app.machineOf(s);
    return c;
  }

  /// Uma conversa nova, ainda só na app. Com [forkOf] é uma bifurcação: o
  /// primeiro pedido cria a cópia.
  Chat newChat(String project, {Session? forkOf}) {
    final c = Chat('~${++_temp}', project);
    if (app.byMachine) c.machine = app.machineId;
    if (forkOf != null) {
      c.forkOf = forkOf.id;
      c.title = 'Fork de «${forkOf.title}»';
      c.engine = 'claude';
      if (app.byMachine) c.machine = app.machineOf(forkOf);
    }
    _chats[c.key] = c;
    return c;
  }

  /// Conversas da app que o hub ainda não lista (novas, com pedido a correr).
  List<Chat> unlisted(String project) {
    final listed = {for (final s in app.sessions[project] ?? const <Session>[]) s.id};
    return _chats.values
        .where((c) => c.project == project && !listed.contains(c.key) && (c.active || (c.isNew && c.msgs.isNotEmpty)))
        .toList();
  }

  /// Há pedidos a correr ou à espera nas conversas abertas na app.
  bool get anyActive => _chats.values.any((c) => c.active);

  void reset() {
    _gen++;
    _chats.clear();
    _shown.clear();
    _followed.clear();
    _skipTurns.clear();
    _remoteWatch.clear();
  }

  void drop(String key) {
    app.done.seen(key);
    final c = _chats.remove(key);
    if (c != null) _shown.remove(c);
    final a = _unseen.remove(key), b = _awaiting.remove(key);
    if (a || b) _saveSeen();
  }

  void dropProject(String project) {
    _chats.removeWhere((_, c) => c.project == project);
    _shown.removeWhere((c) => c.project == project);
  }

  // --- o que a vista pede ---

  /// A conversa passou a estar no ecrã: carrega o histórico e, se houver um
  /// pedido a correr ou o controlo remoto ligado, passa a acompanhá-lo.
  Future<void> show(Chat chat) async {
    _shown.add(chat);
    if (_foreground) _see(chat.key);
    await _sync(chat);
    // A lista de conversas pode ter até 20 s: ao abrir, pergunta-se de novo ao
    // hub, para apanhar já um pedido que outro dispositivo acabou de começar.
    if (!chat.isNew && app.connected) unawaited(app.refreshSessions(chat.project, quiet: true));
  }

  void hide(Chat chat) => _shown.remove(chat);

  /// Volta a acertar as conversas que estão no ecrã com o hub.
  void resync() {
    for (final c in _shown.toList()) {
      unawaited(_sync(c));
    }
  }

  Future<void> _sync(Chat chat) async {
    if (chat.isNew || !app.connected) return;
    final s = app.session(chat.key);
    if (s?.remote != null) {
      _adoptRemote(chat, s!);
      unawaited(_watchRemote(chat));
    }
    if (s?.running != null && s?.remote == null) {
      unawaited(_followRunning(chat, s!));
    } else if (!chat.historyLoaded) {
      unawaited(loadHistory(chat));
    }
    unawaited(refreshUsage(chat));
    unawaited(refreshFiles(chat));
  }

  Future<void> loadHistory(Chat chat) async {
    if (chat.isNew || chat.loadingHistory) return;
    // Com um pedido a correr, o que está no ecrã fica; só falta o que veio
    // antes, se ainda não foi lido.
    if (chat.active && chat.historyRead) return;
    chat.loadingHistory = true;
    chat.touch();
    try {
      final list = await _api.history(chat.key);
      final hist = list.where((m) => m.text.trim().isNotEmpty).map(fromHistory).toList();
      if (chat.active) {
        // Entretanto começou um pedido, ou já corria um no controlo remoto
        // quando a conversa se abriu: o que está no ecrã fica, e as
        // mensagens anteriores entram por cima dele.
        if (!chat.historyRead) chat.msgs.insertAll(0, earlierThan(hist, chat));
      } else {
        chat.msgs
          ..clear()
          ..addAll(hist);
      }
      chat.historyRead = true;
      chat.historyLoaded = true;
      chat.historyError = '';
    } catch (e) {
      chat.historyError = e.toString();
    } finally {
      chat.loadingHistory = false;
      chat.touch();
    }
  }

  /// Do histórico que o hub deu, o que é anterior ao que já está no ecrã de
  /// uma conversa com um pedido a correr. Num pedido do controlo remoto
  /// escrito enquanto o histórico vinha a caminho, o hub pode já o ter
  /// incluído: se a última pergunta do histórico é a que está no ecrã, o
  /// histórico acaba antes dela.
  @visibleForTesting
  static List<ChatMsg> earlierThan(List<ChatMsg> hist, Chat chat) {
    if (!chat.remoteTurn) return hist;
    final asked = chat.msgs.where((m) => m.isUser).firstOrNull;
    if (asked == null) return hist;
    final last = hist.lastIndexWhere((m) => m.isUser);
    return last >= 0 && hist[last].text == asked.text ? hist.sublist(0, last) : hist;
  }

  Future<void> refreshUsage(Chat chat) async {
    if (chat.isNew || !app.connected) return;
    try {
      final u = await _api.usage(chat.key);
      chat.usage = u;
      app.setAccounts(u.accounts);
      chat.touch();
    } catch (_) {
      // Fica a última leitura.
    }
  }

  /// Relê do hub os ficheiros em que a conversa mexeu.
  Future<void> refreshFiles(Chat chat) async {
    if (chat.isNew || !app.connected) return;
    if (chat._filesBusy) {
      // A que corre pode ter sido pedida antes de a folha abrir, sem exists.
      chat._filesAgain = true;
      return;
    }
    chat._filesBusy = true;
    try {
      final list = await _api.sessionFiles(chat.key, exists: chat.filesOpen > 0);
      final old = chat.files;
      final same = old != null &&
          old.length == list.length &&
          Iterable<int>.generate(list.length).every((i) =>
              old[i].path == list[i].path &&
              old[i].action == list[i].action &&
              old[i].count == list[i].count &&
              old[i].gone == list[i].gone);
      chat.files = list;
      if (!same) chat.touch();
    } catch (_) {
      // Fica a última leitura (um hub anterior pode não ter o método).
    } finally {
      chat._filesBusy = false;
      if (chat._filesAgain) {
        chat._filesAgain = false;
        unawaited(refreshFiles(chat));
      }
    }
  }

  /// Põe um pedido na fila da conversa. Se houver um a correr e o motor o
  /// permitir, segue já como mensagem a meio do pedido.
  /// Sem ligação fica na fila e segue quando ela voltar (ver [onLinkUp]).
  void send(Chat chat, String prompt, {List<Attachment> atts = const []}) {
    if (app.api == null) throw AgentException(AgentException.noCore);
    final text = prompt.trim().isEmpty && atts.isNotEmpty ? 'Vê os anexos.' : prompt.trim();
    if (text.isEmpty) return;
    final fork = chat.isNew && chat.forkOf.isNotEmpty;
    chat.queue.add(Queued(text, atts, fork, app.settings.options.copy()));
    if (chat.isNew && chat.msgs.isEmpty && !fork) {
      final r = text.runes.toList();
      chat.title = r.length > 60 ? String.fromCharCodes(r.take(60)) : text;
    }
    chat.touch();
    app.touch();
    drain();
    unawaited(_tryInject(chat));
  }

  void unqueue(Chat chat, Queued q) {
    chat.queue.remove(q);
    chat.touch();
  }

  Future<void> cancel(Chat chat) async {
    final stop = chat._stopWait;
    if (stop != null) return stop(); // ainda nem foi enviado: só espera pela máquina
    if (chat.hubSession.isEmpty) return;
    await _api.cancel(chat.hubSession);
  }

  // --- reações ao estado da ligação e às listas ---

  /// A ligação voltou: seguem os pedidos que ficaram na fila sem ela.
  void onLinkUp() {
    drain();
    for (final chat in _chats.values.toList()) {
      unawaited(_tryInject(chat));
    }
  }

  /// Chegou a lista de conversas de um projeto: acerta títulos e motores e,
  /// para as conversas no ecrã, acompanha o que estiver a correr.
  /// A lista das máquinas chegou (ou mudou). Uma conversa aberta antes disso
  /// ainda não sabia de que máquina é, e os pedidos dela iam sem máquina.
  void onMachines() {
    if (!app.byMachine) return;
    for (final c in _chats.values) {
      if (c.machine.isNotEmpty) continue;
      final s = c.isNew ? null : app.session(c.key);
      if (s == null && !c.isNew) continue; // as conversas dela ainda não chegaram
      c.machine = s == null ? app.machineId : app.machineOf(s);
      c.touch();
    }
  }

  void onSessions(String project, List<Session> list) {
    var marks = false;
    for (final s in list) {
      final c = _chats[s.id];
      // Viu-se a correr; quando deixar de estar, a resposta está por ver. O
      // fim de um pedido que a app acompanha é dado por [_endTurn].
      if (s.running != null) {
        if (_awaiting.add(s.id)) _saveSeen();
      } else if (!(c?.busy ?? false) && _awaiting.contains(s.id)) {
        marks = _answered(s.id, c) || marks;
      }
    }
    if (marks) app.touch();
    for (final s in list) {
      final c = _chats[s.id];
      if (c == null) continue;
      if (c.machine.isEmpty && app.byMachine) c.machine = app.machineOf(s);
      if (!c.busy && c.title != s.title) c.setTitle(s.title);
      if (s.engine.isNotEmpty) c.engine = 'codex';
      _noteLater(c, s);
      if (_shown.contains(c)) {
        if (s.remote != null) {
          _adoptRemote(c, s);
          unawaited(_watchRemote(c));
        }
        if (s.running != null && s.remote == null) unawaited(_followRunning(c, s));
      }
    }
  }

  /// Arranca o próximo pedido de cada conversa parada com fila.
  void drain() {
    if (!app.connected) return;
    for (final chat in _chats.values.toList()) {
      if (chat.queue.isEmpty || chat.busy || chat.injecting) continue;
      // Uma bifurcação a correr está registada no hub sob a conversa de origem.
      if (_chats.values.any((f) => f.busy && f.isNew && f.forkOf == chat.key)) continue;
      unawaited(_runTurn(chat, chat.queue.removeAt(0)));
    }
  }

  // --- o pedido ---

  ChatMsg _current(Chat chat) {
    if (chat.msgs.isNotEmpty && !chat.msgs.last.isUser && chat.msgs.last.streaming) return chat.msgs.last;
    final r = ChatMsg.reply();
    chat.msgs.add(r);
    return r;
  }

  void _rekey(Chat chat, String sid) {
    if (sid.isEmpty || chat.key == sid) return;
    _chats.remove(chat.key);
    chat.key = sid;
    chat.forkOf = '';
    _chats[sid] = chat;
    app.touch();
  }

  /// Fecha a resposta em curso, mostra a mensagem que outra pessoa escreveu e
  /// abre uma resposta nova para o que vier a seguir.
  void _splitFor(Chat chat, String prompt, String by) {
    if (chat.msgs.isNotEmpty && !chat.msgs.last.isUser) {
      chat.msgs.last.streaming = false;
      if (chat.msgs.last.isEmpty) chat.msgs.removeLast();
    }
    chat.msgs
      ..add(ChatMsg.user(prompt, by: by))
      ..add(ChatMsg.reply());
  }

  void _onTurnEvent(Chat chat, _Track track, Json ev, {required bool found, bool fork = false}) {
    final type = ev['type'];
    if (type == 'compilot_gap') {
      track.seen = intOf(ev['next']);
      _current(chat).appendText(found ? _gapFound : _gapDropped);
      chat.touch();
      return;
    }
    track.seen++;
    switch (type) {
      case 'compilot_session':
        if (ev['machine'] is Map) chat.via = TurnMachine.fromJson(asJson(ev['machine']));
        if (found) break; // o pedido já era conhecido pela lista
        track.sid = str(ev['session_id']);
        track.turn = str(ev['turn']);
        track.live = ev['live'] == true;
        if (track.turn.isNotEmpty) _followed.add(track.turn);
        chat.hubSession = track.sid;
        if (!fork) _rekey(chat, track.sid);
        chat.touch();
        unawaited(_tryInject(chat));
        return;
      case 'compilot_inject':
        final by = str(ev['by']);
        if (by.isEmpty && chat._ownInjects > 0) {
          chat._ownInjects--; // o eco do que foi escrito aqui
        } else {
          _splitFor(chat, str(ev['prompt']), by);
        }
      default:
        if (isHumanReplay(ev)) {
          _splitFor(chat, userEventText(ev), '');
        } else {
          applyClaudeEvent(_current(chat), ev, chat.agents);
          if (type == 'result' || (type == 'system' && ev['subtype'] == 'compact_boundary')) {
            unawaited(refreshUsage(chat));
          }
        }
    }
    chat.touch();
  }

  Json _sendParams(Chat chat, Queued q, String origin, bool fork, String engine) {
    final o = q.options;
    final s = app.settings;
    final fresh = chat.isNew && !fork;
    final model = engine == 'codex' ? o.codexModel : (o.model.isNotEmpty ? o.model : s.defaultModel);
    final effort = engine == 'codex' ? o.codexEffort : (o.effort.isNotEmpty ? o.effort : s.defaultEffort);
    // O pedido corre «a partir da» máquina da conversa: com as ferramentas
    // dela, se estiver ligada. Em «Só leitura» e «Plan mode» não pede escrita.
    final via = app.hub.machines ? chat.machine : '';
    final write = via.isNotEmpty && via != hubMachine && o.mode == 'bypassPermissions';
    chat
      ..via = null
      ..askedWrite = write;
    return {
      'project': chat.project,
      if (origin.isNotEmpty) 'session': origin,
      if (fork) 'fork': true,
      'prompt': q.prompt,
      'detach': true,
      // «Só leitura» não é um modo do hub: é a memória só de leitura.
      'mode': o.mode == 'plan' ? 'plan' : 'bypassPermissions',
      if (o.mode == 'readonly') 'memory': 'read',
      if (fresh && engine == 'codex') 'engine': 'codex',
      if (model.isNotEmpty) 'model': model,
      if (effort.isNotEmpty) 'effort': effort,
      if (app.hub.turnLookup) 'key': q.key,
      if (q.atts.isNotEmpty) 'attachments': q.atts.map((a) => a.toJson()).toList(),
      if (fresh && chat.memoryFrom != null) 'memory_from': chat.memoryFrom,
      if (via.isNotEmpty) 'machine': via,
      if (write) 'machine_write': true,
    };
  }

  Future<void> _runTurn(Chat chat, Queued q) async {
    final gen = _gen;
    final fork = q.fork && chat.isNew && chat.forkOf.isNotEmpty;
    final origin = chat.isNew ? (fork ? chat.forkOf : '') : chat.key;
    final engine = chat.engine.isNotEmpty
        ? chat.engine
        : (q.options.engine == 'codex' && app.codex != null ? 'codex' : 'claude');
    chat.engine = engine;
    if (chat.isNew) chat.historyRead = true; // uma conversa nova não tem nada antes
    chat.msgs
      ..add(ChatMsg.user(q.prompt, atts: q.atts, by: q.auto ? autoBy : ''))
      ..add(ChatMsg.reply());
    chat
      ..busy = true
      ..watching = false
      ..hubSession = origin
      ..canInject = engine != 'codex'
      ..historyLoaded = true;
    chat.touch();
    app.touch();

    final track = _Track();
    void onEvent(Json ev) => _onTurnEvent(chat, track, ev, found: false, fork: fork);
    var ok = false;
    var notify = true;
    try {
      // Entrou na fila sem ligação, ou a ligação acabou de voltar: só com o
      // que o hub suporta se sabe se o pedido leva chave.
      if (!app.connected) {
        _current(chat).note = noteResend;
        chat.touch();
        await app.waitConnected();
        if (gen != _gen) return;
        _current(chat).note = '';
      }
      await app.hubReady;
      if (gen != _gen) return;
      if (q.waitFor.isNotEmpty) {
        await _waitMachine(chat, q.waitFor, gen);
        if (gen != _gen) return;
      }
      final res = await _sendTurn(chat, q, track, _sendParams(chat, q, origin, fork, engine), onEvent, 0);
      if (gen != _gen) return;
      closeReply(_current(chat), res.text, res.isError);
      _rekey(chat, res.sessionId);
      ok = !res.isError;
      chat._autoRuns = 0;
    } on _Handled catch (h) {
      ok = true;
      notify = h.notify;
      if (notify) chat._autoRuns = 0;
    } catch (e) {
      if (gen != _gen) return;
      final cur = _current(chat);
      cur.streaming = false;
      if (cur.note != noteLive) {
        cur.note = '';
        cur.error = e.toString();
      }
    } finally {
      if (gen == _gen) _endTurn(chat, ok, notify: notify);
    }
  }

  /// Espera que a máquina [id] volte a ligar-se ao hub, até [machineWait].
  /// Depois de um reinício do hub a app volta primeiro do que os
  /// computadores: sem esta espera, o pedido que continua sozinho corria sem
  /// os ficheiros da máquina.
  Future<void> _waitMachine(Chat chat, String id, int gen) async {
    bool back() => app.machine(id)?.online ?? false;
    if (back()) return;
    final name = app.machine(id)?.name ?? chat.via?.name ?? id;
    _current(chat).note = noteWaitMachine(name);
    chat.touch();
    final done = Completer<String>();
    void end(String how) {
      if (!done.isCompleted) done.complete(how);
    }

    void check() {
      if (gen != _gen || back()) end('');
    }

    final timer = Timer(machineWait, () => end(errMachineAway(name)));
    chat._stopWait = () => end(errInterrupted);
    app.addListener(check);
    try {
      final error = await done.future;
      if (gen != _gen) return;
      _current(chat).note = '';
      if (error.isNotEmpty) throw TurnError(error);
    } finally {
      timer.cancel();
      chat._stopWait = null;
      app.removeListener(check);
    }
  }

  void _endTurn(Chat chat, bool ok, {bool notify = true}) {
    chat
      ..busy = false
      ..watching = false
      ..remoteTurn = false
      ..hubSession = ''
      ..canInject = false
      .._ownInjects = 0;
    chat.agents.settle(keepBackground: chat.remoteUrl.isNotEmpty);
    // Um pedido que passou para outro lado (notify a falso) ainda não acabou.
    if (notify && !chat.isNew) _answered(chat.key, chat);
    chat.touch();
    app.touch();
    if (notify) onTurnDone?.call(chat, ok);
    unawaited(app.refreshSessions(chat.project, quiet: true));
    unawaited(refreshUsage(chat));
    unawaited(refreshFiles(chat));
    unawaited(app.refreshReviewCount());
    drain();
  }

  /// Envia o pedido ao hub e fica até ao resultado; [sent] conta os envios
  /// repetidos do mesmo pedido.
  Future<TurnResult> _sendTurn(
      Chat chat, Queued q, _Track track, Json params, void Function(Json) onEvent, int sent) async {
    final epoch = app.linkEpoch;
    try {
      return await _api.send(params, onEvent);
    } catch (e) {
      return _recover(chat, q, track, params, e, epoch, onEvent, sent);
    }
  }

  /// O chat.send falhou: se foi a ligação ou outro cliente que tomou o pedido,
  /// continua a acompanhá-lo; senão o erro é do próprio pedido.
  Future<TurnResult> _recover(Chat chat, Queued q, _Track track, Json params, Object error, int epoch,
      void Function(Json) onEvent, int sent) async {
    final msg = error.toString();
    if (track.turn.isNotEmpty && msg.contains('acompanhado por outra ligação')) {
      // O PC tomou o pedido (e deu-lhe as ferramentas dele): daqui só se vê.
      if (app.hub.attachWatch) return _follow(chat, track, onEvent, dropped: false, own: q);
      await _passive(chat, track.sid, track.turn);
      throw _Handled();
    }
    final keyed = params.containsKey('key');
    // O hub já tinha este pedido: o envio anterior chegou lá, afinal.
    if (keyed && track.turn.isEmpty && msg.contains('pedido repetido')) {
      return _refind(chat, q, track, params, error, onEvent, sent);
    }
    if (!await app.linkDropped(error, epoch)) throw error;
    if (track.turn.isNotEmpty) return _follow(chat, track, onEvent, dropped: true, own: q);
    if (track.live) {
      final cur = _current(chat);
      cur.streaming = false;
      cur.note = noteLive;
    }
    // A ligação caiu antes de o hub dizer que pedido era: não se sabe se o
    // recebeu. Com a chave pergunta-se-lhe, em vez de desistir.
    if (keyed) return _refind(chat, q, track, params, error, onEvent, sent);
    throw error;
  }

  /// O envio caiu sem se saber se o hub o recebeu. Com a ligação de volta, o
  /// hub diz pela chave o que foi feito do pedido: se corre, acompanha-se; se
  /// acabou, relê-se a conversa; se nunca lá chegou, envia-se outra vez.
  Future<TurnResult> _refind(Chat chat, Queued q, _Track track, Json params, Object error,
      void Function(Json) onEvent, int sent) async {
    final gen = _gen;
    while (true) {
      if (gen != _gen) throw _Handled();
      if (!app.connected) {
        _current(chat).note = noteResend;
        chat.touch();
      }
      await app.waitConnected();
      await app.hubReady;
      if (gen != _gen) throw _Handled();
      final epoch = app.linkEpoch;
      final TurnLookup found;
      try {
        found = await _api.lookup(q.key);
      } catch (e) {
        if (gen != _gen) throw _Handled();
        if (!await app.linkDropped(e, epoch)) rethrow;
        continue; // caiu outra vez: pergunta de novo quando voltar
      }
      if (gen != _gen) throw _Handled();
      _current(chat).note = '';
      chat.touch();
      if (found.state == 'running') {
        track
          ..sid = found.session
          ..turn = found.turn;
        return _follow(chat, track, onEvent, dropped: false, own: q);
      }
      if (found.state == 'failed') throw TurnError(found.error.isEmpty ? 'O pedido falhou.' : found.error);
      if (found.state == 'done' || found.state == 'interrupted') {
        try {
          if (found.state == 'done') {
            await _reload(chat, found.session);
            throw _Handled();
          }
          await _interrupted(chat, q, found.session);
        } on _Handled {
          rethrow;
        } on TurnError {
          rethrow;
        } catch (e) {
          if (gen != _gen) throw _Handled();
          if (!await app.linkDropped(e, epoch)) rethrow;
          continue; // caiu ao reler a conversa: volta a perguntar
        }
      }
      // O hub nunca o recebeu: envia-se outra vez, com a mesma chave.
      if (sent >= maxResend) throw error;
      return _sendTurn(chat, q, track, params, onEvent, sent + 1);
    }
  }

  /// Troca o que está no ecrã pelo que o hub tem da conversa.
  Future<List<HistoryMessage>> _reload(Chat chat, String sid) async {
    final gen = _gen;
    final hist = await _api.history(sid);
    if (gen != _gen) throw _Handled();
    chat.msgs
      ..clear()
      ..addAll(hist.where((m) => m.text.trim().isNotEmpty).map(fromHistory));
    chat.historyLoaded = true;
    chat.historyRead = true;
    // Uma bifurcação que não acabou continua sem conversa própria.
    if (!(chat.isNew && chat.forkOf.isNotEmpty && sid == chat.forkOf)) _rekey(chat, sid);
    chat.touch();
    return hist;
  }

  /// O hub parou a meio de um pedido (foi reiniciado). Se o pedido foi feito
  /// aqui ([own]), a app retoma-o sozinha: pede para continuar, ou volta a
  /// fazer o pedido se ele nem chegou a ficar na conversa. Acaba sempre numa
  /// exceção: [_Handled] se retomou, [TurnError] se fica para o utilizador.
  Future<Never> _interrupted(Chat chat, Queued? own, String sid) async {
    final fork = chat.isNew && chat.forkOf.isNotEmpty;
    final auto = own != null && !fork && app.settings.autoContinue && chat._autoRuns < maxAutoContinue;
    var kept = false; // o pedido ficou escrito na conversa
    var reloaded = false;
    if (sid.isNotEmpty && !fork) {
      final epoch = app.linkEpoch;
      try {
        final hist = await _reload(chat, sid);
        reloaded = true;
        final last = hist.where((m) => m.role == 'user').lastOrNull;
        kept = own != null && last != null && last.text.contains(own.prompt);
      } on _Handled {
        rethrow;
      } catch (e) {
        // Sem ligação tenta-se de novo quando ela voltar; qualquer outro erro
        // quer dizer que a conversa nem chegou a existir.
        if (await app.linkDropped(e, epoch)) rethrow;
      }
    }
    if (!auto) throw TurnError(errInterrupted);
    chat._autoRuns++;
    // O pedido usava os ficheiros de uma máquina: só continua com ela de volta.
    final via = chat.via;
    final waitFor = via != null && via.online ? via.id : '';
    final again = kept
        ? Queued(continuePrompt, const [], false, own.options, auto: true, waitFor: waitFor)
        : Queued(own.prompt, own.atts, own.fork, own.options, auto: true, waitFor: waitFor);
    if (!reloaded) {
      // O ecrã ainda tem o pedido e a resposta a meio; o pedido volta a
      // aparecer quando for enviado de novo.
      if (chat.msgs.isNotEmpty && !chat.msgs.last.isUser) chat.msgs.removeLast();
      if (chat.msgs.isNotEmpty && chat.msgs.last.isUser && chat.msgs.last.text == own.prompt) chat.msgs.removeLast();
    }
    chat.queue.insert(0, again);
    chat.touch();
    throw _Handled(notify: false);
  }

  /// Acompanha um pedido até ao resultado, voltando a pegar nele cada vez que
  /// a ligação cai. Num hub com attach.watch é sempre «só ver».
  /// [own] é o pedido, quando foi feito aqui: só esse a app retoma sozinha se
  /// o hub o interrompeu.
  Future<TurnResult> _follow(Chat chat, _Track track, void Function(Json) onEvent,
      {required bool dropped, Queued? own}) async {
    final gen = _gen;
    for (var first = true;; first = false) {
      if (gen != _gen) throw _Handled();
      if (dropped || !first || !app.connected) {
        _current(chat).note = noteOffline;
        chat.touch();
      }
      await app.waitConnected();
      await app.hubReady;
      if (gen != _gen) throw _Handled();
      final epoch = app.linkEpoch;
      try {
        final r = await _api.attach(
          session: track.sid,
          turn: track.turn,
          from: track.seen,
          watch: app.hub.attachWatch,
          onChunk: (ev) {
            final cur = _current(chat);
            if (cur.note.isNotEmpty) cur.note = '';
            onEvent(ev);
          },
        );
        _current(chat).note = '';
        switch (r.state) {
          case 'done' when r.result != null:
            return r.result!;
          case 'failed':
            throw TurnError(r.error.isEmpty ? 'O pedido falhou.' : r.error);
          case 'replaced':
            throw TurnError('Este pedido passou a ser acompanhado noutro dispositivo.');
        }
        // O hub já não tem o pedido à mão, mas o diário dele ainda sabe como
        // acabou (hubs com turn.lookup; nos outros `last` vem vazio).
        final sid = r.session.isEmpty ? track.sid : r.session;
        switch (r.last) {
          case 'done':
            await _reload(chat, sid);
            throw _Handled();
          case 'failed':
            throw TurnError(r.error.isEmpty ? 'O pedido falhou.' : r.error);
          case 'interrupted':
            await _interrupted(chat, own, sid);
        }
        throw TurnError(
            'A ligação caiu e o hub já não tem este pedido (pode ter sido reiniciado). Vê o que ficou feito e pede para continuar.');
      } on TurnError {
        _skipTurns.add(track.turn);
        rethrow;
      } on _Handled {
        _skipTurns.add(track.turn);
        rethrow;
      } catch (e) {
        if (gen != _gen) throw _Handled();
        if (!await app.linkDropped(e, epoch)) rethrow;
        dropped = true;
      }
    }
  }

  /// Hub sem attach.watch: espera que o pedido acabe (quem o acompanha é outro
  /// cliente) e relê a conversa.
  Future<void> _passive(Chat chat, String sid, String turn) async {
    final gen = _gen;
    _current(chat).note = noteElsewhere;
    chat.touch();
    while (true) {
      await Future<void>.delayed(const Duration(seconds: 3));
      if (gen != _gen) throw _Handled();
      if (!app.connected) {
        await app.waitConnected();
        continue;
      }
      try {
        final list = await _api.sessions(chat.project);
        final s = list.where((x) => x.id == sid).firstOrNull;
        if (s?.running?.turn != turn) break;
      } catch (_) {
        // Tenta de novo na próxima volta.
      }
    }
    final hist = await _api.history(sid);
    if (gen != _gen) throw _Handled();
    chat.msgs
      ..clear()
      ..addAll(hist.where((m) => m.text.trim().isNotEmpty).map(fromHistory));
    _rekey(chat, sid);
  }

  /// Um pedido já corria no hub quando a app o encontrou (feito no PC, por um
  /// convidado, ou aqui antes de a app fechar): mostra-o e acompanha-o.
  Future<void> _followRunning(Chat chat, Session s) async {
    final run = s.running!;
    if (chat.busy || _followed.contains(run.turn) || _skipTurns.contains(run.turn)) return;
    _followed.add(run.turn);
    final gen = _gen;
    chat
      ..busy = true
      ..watching = true
      ..hubSession = s.id
      ..canInject = !s.isCodex;
    chat.touch();
    var ok = false;
    try {
      List<HistoryMessage> hist = const [];
      var read = false;
      try {
        hist = await _api.history(s.id); // o hub corta-o antes deste pedido
        read = true;
      } catch (_) {}
      if (gen != _gen) return;
      chat.msgs
        ..clear()
        ..addAll(hist.where((m) => m.text.trim().isNotEmpty).map(fromHistory))
        ..add(ChatMsg.user(run.prompt, by: run.by))
        ..add(ChatMsg.reply());
      chat.historyLoaded = true;
      chat.historyRead = read; // se falhou, «Recarregar» ainda o vai buscar
      chat.touch();
      await app.hubReady;
      if (!app.hub.attachWatch) {
        await _passive(chat, s.id, run.turn);
        ok = true;
        return;
      }
      final track = _Track(sid: s.id, turn: run.turn);
      final res = await _follow(chat, track, (ev) => _onTurnEvent(chat, track, ev, found: true), dropped: false);
      if (gen != _gen) return;
      closeReply(_current(chat), res.text, res.isError);
      ok = !res.isError;
    } on _Handled {
      ok = true;
    } catch (e) {
      if (gen != _gen) return;
      final cur = _current(chat);
      cur
        ..streaming = false
        ..note = ''
        ..error = e.toString();
      _skipTurns.add(run.turn);
    } finally {
      if (gen == _gen) _endTurn(chat, ok);
    }
  }

  // --- mensagens a meio do pedido ---

  Future<void> _tryInject(Chat chat) async {
    if (!app.connected) return; // fica na fila até a ligação voltar
    if (!chat.busy || !chat.canInject || chat.hubSession.isEmpty || chat.injecting || chat.queue.isEmpty) return;
    final q = chat.queue.first;
    if (q.fork) return;
    final gen = _gen;
    chat.queue.removeAt(0);
    chat.injecting = true;
    // Otimista: parte já a resposta, para o que vier a seguir cair depois da mensagem.
    final before = _current(chat)..streaming = false;
    final user = ChatMsg.user(q.prompt, atts: q.atts);
    final after = ChatMsg.reply();
    chat.msgs
      ..add(user)
      ..add(after);
    chat._ownInjects++;
    chat.touch();
    var accepted = false;
    try {
      accepted = await _api.inject(chat.hubSession, q.prompt, q.atts);
    } catch (_) {}
    if (gen != _gen) return;
    chat.injecting = false;
    if (accepted) {
      chat.touch();
      unawaited(_tryInject(chat));
      return;
    }
    // Recusada (o pedido já tinha acabado, ou o motor não aceita): desfaz e
    // volta para a frente da fila, para seguir como pedido normal.
    if (chat._ownInjects > 0) chat._ownInjects--;
    chat.msgs.remove(user);
    if (chat.msgs.remove(after)) {
      before.parts.addAll(after.parts);
      before.streaming = chat.busy && after.streaming;
      if (before.isEmpty) chat.msgs.remove(before);
    }
    chat.queue.insert(0, q);
    chat.touch();
    drain();
  }

  // --- controlo remoto ---

  Json _remoteOptions(Chat chat) {
    final o = app.settings.options;
    final s = app.settings;
    final model = o.model.isNotEmpty ? o.model : s.defaultModel;
    final effort = o.effort.isNotEmpty ? o.effort : s.defaultEffort;
    final via = app.hub.machines ? chat.machine : '';
    return {
      if (model.isNotEmpty) 'model': model,
      if (effort.isNotEmpty) 'effort': effort,
      'mode': o.mode == 'plan' ? 'plan' : 'bypassPermissions',
      if (o.mode == 'readonly') 'memory': 'read',
      // O tablet não tem ferramentas suas: as do processo vivo são as da
      // máquina da conversa, como num pedido normal (_sendParams).
      if (via.isNotEmpty) 'machine': via,
      if (via.isNotEmpty && via != hubMachine && o.mode == 'bypassPermissions') 'machine_write': true,
      if (app.hub.remoteLater) 'when_done': true,
    };
  }

  /// O que o hub diz do controlo remoto à espera do fim do pedido.
  void _noteLater(Chat chat, Session s) {
    if (chat.remotePending) return; // vai a caminho uma mudança feita aqui
    final later = s.remote == null && s.remoteLater == '';
    final error = s.remote == null ? s.remoteLater ?? '' : '';
    if (chat.remoteLater != later || chat.remoteError != error) {
      chat
        ..remoteLater = later
        ..remoteError = error
        ..touch();
    }
    if (later && s.running == null) unawaited(_awaitLater(chat));
  }

  /// O pedido acabou e o hub está a ligar o controlo remoto, o que leva uns
  /// segundos: vai-se vendo a lista até ele aparecer (ou o hub dizer que não deu).
  Future<void> _awaitLater(Chat chat) async {
    if (chat._laterLook) return;
    chat._laterLook = true;
    final gen = _gen;
    try {
      for (var i = 0; i < 45; i++) {
        await Future<void>.delayed(laterLook);
        if (gen != _gen || !chat.remoteLater || !app.connected) return;
        await app.refreshSessions(chat.project, quiet: true);
      }
    } finally {
      chat._laterLook = false;
    }
  }

  /// De quanto em quanto tempo se vê se o controlo remoto já ligou.
  static Duration laterLook = const Duration(seconds: 2);

  /// Liga ou desliga o controlo remoto da conversa. Com um pedido a correr, num
  /// hub que o saiba fazer, fica marcado para o fim dele ([Chat.remoteLater]), e
  /// chamar outra vez desmarca-o.
  ///
  /// Ligar o que já está ligado relançava o processo no hub e mudava as
  /// ferramentas de sítio (tirava-as ao computador). Por isso, antes de ligar,
  /// pergunta-se ao hub o estado de agora: se outro dispositivo já o ligou, a
  /// app só passa a acompanhar. Devolve false nesse caso.
  Future<bool> toggleRemote(Chat chat) async {
    if (chat.isNew || chat.remotePending) return true;
    final on = chat.remoteUrl.isNotEmpty || chat.remoteLater;
    chat.remotePending = true;
    chat.touch();
    try {
      if (!on) {
        await app.refreshSessions(chat.project); // se falhar, não se liga às cegas
        final live = app.session(chat.key)?.remote;
        if (live != null) {
          if (live.url.isNotEmpty) chat.remoteUrl = live.url;
          unawaited(_watchRemote(chat));
          return false;
        }
      }
      final url = await _api.setRemote(chat.key, !on, options: on ? const {} : _remoteOptions(chat));
      chat
        ..remoteUrl = on ? '' : url ?? ''
        ..remoteLater = url == null
        ..remoteError = '';
      if (!on && url != null) unawaited(_watchRemote(chat));
      return true;
    } finally {
      chat.remotePending = false;
      chat.touch();
      unawaited(app.refreshSessions(chat.project, quiet: true));
    }
  }

  /// O controlo remoto já ligado (aqui ou noutro dispositivo) aparece logo
  /// como ligado, sem esperar pelo primeiro evento do remote.watch.
  void _adoptRemote(Chat chat, Session s) {
    final url = s.remote?.url ?? '';
    if (url.isEmpty || chat.remoteUrl == url) return;
    chat.remoteUrl = url;
    chat.touch();
  }

  Future<void> _watchRemote(Chat chat) async {
    final sid = chat.key;
    if (chat.isNew || !_remoteWatch.add(sid)) return;
    final gen = _gen;
    try {
      await _api.watchRemote(sid, (ev) {
        if (gen == _gen) _onRemoteEvent(chat, sid, ev);
      });
    } catch (_) {
      // A ligação caiu: volta a observar com a próxima lista de conversas.
    }
    if (gen != _gen) return;
    _remoteWatch.remove(sid);
    chat.remoteUrl = '';
    if (chat.remoteTurn) {
      if (chat.msgs.isNotEmpty && !chat.msgs.last.isUser) chat.msgs.last.streaming = false;
      _endTurn(chat, true);
    } else {
      chat.touch();
    }
  }

  void _beginRemoteTurn(Chat chat, String sid) {
    chat
      ..busy = true
      ..remoteTurn = true
      ..hubSession = sid
      ..canInject = true;
  }

  void _onRemoteEvent(Chat chat, String sid, Json ev) {
    final type = ev['type'];
    if (type == 'compilot_remote') {
      if (ev['state'] == 'on') {
        chat.remoteUrl = str(ev['url']);
        if (ev['busy'] == true && !chat.busy) {
          _current(chat);
          _beginRemoteTurn(chat, sid);
        }
      } else {
        chat.remoteUrl = '';
      }
      chat.touch();
      return;
    }
    if (type == 'system' && ev['subtype'] == 'session_title_changed') {
      chat.setTitle(str(ev['title']));
      unawaited(app.refreshSessions(chat.project, quiet: true));
      return;
    }
    // Um pedido feito aqui recebe os seus eventos pelo chat.send.
    if (chat.busy && !chat.remoteTurn) return;

    final injected = type == 'compilot_inject' && str(ev['by']).isNotEmpty;
    final typed = type == 'user' && ev['isReplay'] == true && str(ev['parent_tool_use_id']).isEmpty;
    if (injected || typed) {
      final text = injected ? str(ev['prompt']) : userEventText(ev);
      if (text.isEmpty) return;
      // A repetição de uma mensagem que já está no ecrã (escrita aqui) não entra outra vez.
      final lastUser = chat.msgs.where((m) => m.isUser).lastOrNull;
      if (!injected && !isHumanReplay(ev) && lastUser != null && lastUser.text == text) return;
      _splitFor(chat, text, injected ? str(ev['by']) : '');
      _beginRemoteTurn(chat, sid);
      chat.touch();
      return;
    }
    if (type == 'result') {
      if (!chat.remoteTurn) return;
      closeReply(_current(chat), str(ev['result']), ev['is_error'] == true);
      _endTurn(chat, ev['is_error'] != true);
      return;
    }
    if (type != 'stream_event' && type != 'assistant' && type != 'user' && type != 'compilot_agent' && type != 'system') {
      return;
    }
    if (!chat.busy && (type == 'stream_event' || type == 'assistant')) _beginRemoteTurn(chat, sid);
    if (!chat.busy) return;
    applyClaudeEvent(_current(chat), ev, chat.agents);
    chat.touch();
  }
}
