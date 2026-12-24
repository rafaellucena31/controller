// O que a app pede ao sistema do aparelho, fora do Flutter: saber quando a
// rede muda (outro Wi-Fi, dados móveis), abrir um ficheiro noutra app,
// esconder as barras do sistema (o ecrã inteiro), abrir um ecrã das
// definições do aparelho (o teclado físico, para a Ajuda) e avisar que um
// pedido acabou (uma notificação do sistema, ou só um som). No
// Android é o canal «compilot/device» da MainActivity; nos outros sistemas
// (e nos testes) não há canal e nada disto acontece.

import 'dart:io';

import 'package:flutter/services.dart';

abstract class Device {
  /// Chamado quando a rede do aparelho muda ou volta.
  set onNetwork(void Function() handler);

  /// Guarda [name] numa pasta própria da app e devolve o ficheiro, vazio, para
  /// escrever. Apaga antes o que lá ficou de outras vezes.
  Future<File> newFile(String name);

  /// Abre o ficheiro (um que veio de [newFile]) com outra app do aparelho.
  Future<void> open(File file);

  /// Esconde (ou volta a mostrar) as barras do sistema: a de estado, a de
  /// navegação e, no Samsung DeX, a barra de título da janela. Escondidas,
  /// aparecem por instantes ao deslizar do topo (ou com o rato lá).
  Future<void> fullScreen(bool on);

  /// Esconde o conteúdo da app na lista das apps recentes (a partir do
  /// Android 13; antes não há forma sem impedir também as capturas de ecrã).
  Future<void> hideInRecents(bool on);

  /// Abre um ecrã das definições do aparelho, por cima da app.
  Future<void> openSystemScreen(SystemScreen screen);

  /// Pede ao sistema licença para mostrar notificações (a partir do Android
  /// 13 é preciso; o sistema só pergunta enquanto não lhe responderem).
  Future<void> askNotifications();

  /// Mostra (ou atualiza) a notificação de [key]: a de um pedido que acabou,
  /// com o som de notificação do aparelho. Tocar nela abre a app e chama
  /// [onNotice] com a [key].
  Future<void> notify(String key, {required String title, required String text, String detail = ''});

  /// Tira a notificação de [key], se estiver lá.
  Future<void> cancelNotice(String key);

  /// Toca o som de notificação do aparelho, sem notificação.
  Future<void> sound();

  /// Chamado quando se toca numa notificação com a app já aberta.
  set onNotice(void Function(String key) handler);

  /// A notificação em que se tocou para abrir a app (só uma vez), ou null.
  Future<String?> takeNotice();
}

/// Os ecrãs das definições do aparelho que a app sabe abrir.
enum SystemScreen {
  /// O teclado físico: o esquema das teclas de cada teclado ligado.
  physicalKeyboard,

  /// As definições do teclado do ecrã em uso (o Teclado Samsung, por exemplo).
  keyboard,
}

const _noSettings = 'Neste sistema a app não sabe abrir as definições do aparelho.';

/// Um aparelho sem nada disto (testes, sistemas onde a app não tem canal).
class NoDevice implements Device {
  @override
  set onNetwork(void Function() handler) {}

  @override
  Future<File> newFile(String name) =>
      Future.error(DeviceException('Neste sistema a app ainda não sabe abrir ficheiros noutra app.'));

  @override
  Future<void> open(File file) =>
      Future.error(DeviceException('Neste sistema a app ainda não sabe abrir ficheiros noutra app.'));

  @override
  Future<void> fullScreen(bool on) async {}

  @override
  Future<void> hideInRecents(bool on) async {}

  @override
  Future<void> openSystemScreen(SystemScreen screen) => Future.error(DeviceException(_noSettings));

  @override
  Future<void> askNotifications() async {}

  @override
  Future<void> notify(String key, {required String title, required String text, String detail = ''}) async {}

  @override
  Future<void> cancelNotice(String key) async {}

  @override
  Future<void> sound() async {}

  @override
  set onNotice(void Function(String key) handler) {}

  @override
  Future<String?> takeNotice() async => null;
}

class DeviceException implements Exception {
  final String message;
  DeviceException(this.message);
  @override
  String toString() => message;
}

/// O nome com que um ficheiro fica guardado: só o último segmento do caminho
/// e sem o que um sistema de ficheiros não aceita.
String safeFileName(String path) {
  var name = path.split(RegExp(r'[\\/]')).last.replaceAll(RegExp(r'[<>:"|?*\x00-\x1f]'), '_').trim();
  while (name.startsWith('.')) {
    name = name.substring(1);
  }
  if (name.isEmpty) return 'ficheiro';
  return name.length > 120 ? name.substring(name.length - 120) : name;
}

class NativeDevice implements Device {
  static const _channel = MethodChannel('compilot/device');
  void Function() _onNetwork = () {};
  void Function(String key)? _onNotice;
  String? _notice; // tocada antes de haver quem a trate

  NativeDevice() {
    _channel.setMethodCallHandler((call) async {
      if (call.method == 'network') _onNetwork();
      if (call.method == 'notice' && call.arguments is String) {
        final key = call.arguments as String;
        final h = _onNotice;
        h == null ? _notice = key : h(key);
      }
    });
  }

  @override
  set onNetwork(void Function() handler) => _onNetwork = handler;

  @override
  Future<File> newFile(String name) async {
    final String root;
    try {
      root = await _channel.invokeMethod<String>('cacheDir') ?? '';
    } on MissingPluginException {
      throw DeviceException('Neste sistema a app ainda não sabe abrir ficheiros noutra app.');
    }
    final dir = Directory('$root/abrir');
    if (await dir.exists()) await dir.delete(recursive: true);
    await dir.create(recursive: true);
    return File('${dir.path}/${safeFileName(name)}');
  }

  @override
  Future<void> open(File file) async {
    try {
      await _channel.invokeMethod<void>('open', {'path': file.path});
    } on PlatformException catch (e) {
      throw DeviceException(e.code == 'no-app'
          ? 'Não há nenhuma app neste aparelho que abra este tipo de ficheiro.'
          : 'Não foi possível abrir o ficheiro: ${e.message ?? e.code}');
    } on MissingPluginException {
      throw DeviceException('Neste sistema a app ainda não sabe abrir ficheiros noutra app.');
    }
  }

  @override
  Future<void> fullScreen(bool on) async {
    try {
      await _channel.invokeMethod<void>('fullScreen', {'on': on});
    } on MissingPluginException {
      // sem canal (outro sistema): as barras ficam como estão
    } on PlatformException {
      // o sistema recusou: as barras ficam como estão
    }
  }

  @override
  Future<void> openSystemScreen(SystemScreen screen) async {
    try {
      await _channel.invokeMethod<void>('settings', {'screen': screen.name});
    } on PlatformException {
      throw DeviceException('Este aparelho não tem esse ecrã nas definições: procura-o à mão.');
    } on MissingPluginException {
      throw DeviceException(_noSettings);
    }
  }

  // Os avisos não falham para quem os pede: sem canal, ou com o sistema a
  // recusar (sem licença para notificações), simplesmente não aparecem.
  Future<T?> _quiet<T>(String method, [Object? args]) async {
    try {
      return await _channel.invokeMethod<T>(method, args);
    } on MissingPluginException {
      return null;
    } on PlatformException {
      return null;
    }
  }

  @override
  Future<void> hideInRecents(bool on) => _quiet<void>('hideInRecents', {'on': on});

  @override
  Future<void> askNotifications() => _quiet<void>('askNotifications');

  @override
  Future<void> notify(String key, {required String title, required String text, String detail = ''}) =>
      _quiet<void>('notify', {'key': key, 'title': title, 'text': text, 'detail': detail});

  @override
  Future<void> cancelNotice(String key) => _quiet<void>('cancelNotice', {'key': key});

  @override
  Future<void> sound() => _quiet<void>('sound');

  @override
  set onNotice(void Function(String key) handler) {
    _onNotice = handler;
    final waiting = _notice;
    _notice = null;
    if (waiting != null) handler(waiting);
  }

  @override
  Future<String?> takeNotice() => _quiet<String>('takeNotice');
}

/// Quem quer o ecrã inteiro: a opção das Definições, ou uma página que o
/// precisa enquanto está aberta (o ecrã de uma máquina). Só pede ao aparelho
/// quando o resultado muda.
class FullScreen {
  final Device _device;
  bool _setting = false;
  int _pages = 0;
  bool _applied = false; // a app abre com as barras à vista

  FullScreen(this._device);

  bool get on => _setting || _pages > 0;

  /// A opção das Definições.
  set setting(bool v) {
    _setting = v;
    _apply();
  }

  /// Uma página que o quer abriu-se; [leave] quando fechar.
  void enter() {
    _pages++;
    _apply();
  }

  void leave() {
    if (_pages > 0) _pages--;
    _apply();
  }

  void _apply() {
    final want = on;
    if (want == _applied) return;
    _applied = want;
    _device.fullScreen(want).catchError((_) {});
  }
}
