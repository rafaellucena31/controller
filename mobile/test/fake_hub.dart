// Um hub de faz-de-conta para os testes: responde aos métodos com funções
// dadas pelo teste, e deixa-o enviar eventos (link.status) quando quer.
import 'dart:async';
import 'dart:io';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/core/core_session.dart';
import 'package:compilot_mobile/core/device.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/settings.dart';

typedef Handler = FutureOr<dynamic> Function(Json params, void Function(Json chunk) emit);

class FakeHub implements Rpc, CoreSession {
  final Map<String, Handler> handlers = {};
  final List<(String, Json)> calls = [];
  EventHandler _onEvent = (_, __) {};
  void Function() _onClose = () {};
  bool closed = false;

  FakeHub() {
    // O mínimo para a app ligar e ficar parada.
    on('link.connect', (p, _) => {'connected': true, 'target': 'teste'});
    on('link.disconnect', (p, _) => {'connected': false, 'target': 'teste'});
    on('hub.info', (p, _) => {'version': 't', 'features': <String>['attach.watch']});
    on('project.list', (p, _) => [
          {'id': 'p1', 'name': 'Projeto'}
        ]);
    on('session.list', (p, _) => null);
    on('memory.info', (p, _) => {'enabled': false});
    on('codex.info', (p, _) => throw AgentException('este hub não tem o Codex ligado (--codex)'));
    on('cowork.watch', (p, _) => Completer<dynamic>().future);
    on('session.usage', (p, _) => {
          'engine': 'claude',
          'context': {'used': 1000, 'window': 200000},
          'total': <String, dynamic>{},
          'accounts': <dynamic>[]
        });
    on('ui.prefix', (p, _) => {'prefix': ''});
  }

  void on(String method, Handler h) => handlers[method] = h;

  /// Como [on], mas os pedaços são enviados tal e qual (uma lista, por
  /// exemplo), como faz o hub em machine.watch.
  void onRaw(String method, FutureOr<dynamic> Function(Json params, void Function(dynamic chunk) emit) h) =>
      rawHandlers[method] = h;
  final Map<String, FutureOr<dynamic> Function(Json params, void Function(dynamic chunk) emit)> rawHandlers = {};

  /// Os pedidos feitos a um método, por ordem.
  List<Json> sent(String method) => [for (final c in calls) if (c.$1 == method) c.$2];

  void event(String name, Json data) => _onEvent(name, data);

  @override
  Future<T> call<T>(String method, [dynamic params, void Function(dynamic chunk)? onChunk]) async {
    final p = asJson(params);
    calls.add((method, p));
    final raw = rawHandlers[method];
    if (raw != null) return await raw(p, (c) => onChunk?.call(c)) as T;
    final h = handlers[method];
    if (h == null) throw AgentException('método desconhecido: "$method"');
    return await h(p, (c) => onChunk?.call(c)) as T;
  }

  @override
  Rpc get rpc => this;
  @override
  set onEvent(EventHandler handler) => _onEvent = handler;
  @override
  set onClose(void Function() handler) => _onClose = handler;
  @override
  void close() => closed = true;

  /// O núcleo morreu sem ser pedido.
  void die() => _onClose();
}

/// Uma app ligada a um [FakeHub], pronta a usar.
Future<AppState> openApp(FakeHub hub, {AppSettings? settings, Device? device}) async {
  final s = settings ?? AppSettings(prefs: MemoryStore(), secrets: MemoryStore());
  final app = AppState(settings: s, startCore: (_) async => hub, device: device);
  await app.open(Profile(id: 'x', mode: 'direct', hubAddr: 'h:1'), password: 'pw');
  await pump();
  return app;
}

/// Deixa correr o que está pendente (microtarefas e temporizadores a zero).
Future<void> pump([int times = 5]) async {
  for (var i = 0; i < times; i++) {
    await Future<void>.delayed(Duration.zero);
  }
}

Json delta(String text) => {
      'type': 'stream_event',
      'event': {
        'type': 'content_block_delta',
        'delta': {'type': 'text_delta', 'text': text}
      }
    };

/// Um aparelho de faz-de-conta: guarda os ficheiros numa pasta temporária do
/// teste e regista o que foi pedido para abrir.
class FakeDevice implements Device {
  final Directory dir;
  final List<File> opened = [];
  Object? openError;
  void Function() network = () {};

  FakeDevice(this.dir);

  @override
  set onNetwork(void Function() handler) => network = handler;

  @override
  Future<File> newFile(String name) async => File('${dir.path}${Platform.pathSeparator}${safeFileName(name)}');

  @override
  Future<void> open(File file) async {
    if (openError != null) throw openError!;
    opened.add(file);
  }

  /// O que foi pedido ao aparelho para as barras do sistema, por ordem.
  final List<bool> fullScreens = [];

  @override
  Future<void> fullScreen(bool on) async => fullScreens.add(on);

  /// O que foi pedido para a lista das apps recentes, por ordem.
  final List<bool> recentsHidden = [];

  @override
  Future<void> hideInRecents(bool on) async => recentsHidden.add(on);

  /// Os ecrãs das definições que a app pediu para abrir.
  final List<SystemScreen> screens = [];
  Object? screenError;

  @override
  Future<void> openSystemScreen(SystemScreen screen) async {
    if (screenError != null) throw screenError!;
    screens.add(screen);
  }

  /// Quantas vezes se pediu licença para notificações.
  int asked = 0;

  /// As notificações mostradas (a última de cada conversa) e as tiradas.
  final Map<String, (String, String, String)> notices = {};
  final List<String> noticeLog = [];
  final List<String> cancelled = [];
  int sounds = 0;
  void Function(String key)? noticeTap;
  String? launchNotice;

  @override
  Future<void> askNotifications() async => asked++;

  @override
  Future<void> notify(String key, {required String title, required String text, String detail = ''}) async {
    notices[key] = (title, text, detail);
    noticeLog.add(key);
  }

  @override
  Future<void> cancelNotice(String key) async {
    notices.remove(key);
    cancelled.add(key);
  }

  @override
  Future<void> sound() async => sounds++;

  @override
  set onNotice(void Function(String key) handler) => noticeTap = handler;

  @override
  Future<String?> takeNotice() async {
    final k = launchNotice;
    launchNotice = null;
    return k;
  }
}
