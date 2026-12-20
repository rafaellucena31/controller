// O que a app pede ao sistema do aparelho, fora do Flutter: saber quando a
// rede muda (outro Wi-Fi, dados móveis) e abrir um ficheiro noutra app. No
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
}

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

  NativeDevice() {
    _channel.setMethodCallHandler((call) async {
      if (call.method == 'network') _onNetwork();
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
}
