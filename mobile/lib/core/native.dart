// Ponte FFI para o núcleo Go (cmd/controller-mobile, compilado como c-shared).
//
// Expõe quatro funções em C (há um núcleo por hub ligado):
//   CoreStart(configJSON) -> JSON {"url","token"} ou {"error"}
//   CoreStop(token)   para esse núcleo; os outros continuam
//   CoreStopAll()
//   CoreFree(ptr)   liberta a string devolvida por CoreStart
//
// Ver mobile/DESIGN.md para como compilar a biblioteca por plataforma.

import 'dart:convert';
import 'dart:ffi';
import 'dart:io';

import 'package:ffi/ffi.dart';

typedef _CoreStartC = Pointer<Utf8> Function(Pointer<Utf8>);
typedef _CoreStartDart = Pointer<Utf8> Function(Pointer<Utf8>);
typedef _CoreStopC = Void Function(Pointer<Utf8>);
typedef _CoreStopDart = void Function(Pointer<Utf8>);
typedef _CoreStopAllC = Void Function();
typedef _CoreStopAllDart = void Function();
typedef _CoreFreeC = Void Function(Pointer<Utf8>);
typedef _CoreFreeDart = void Function(Pointer<Utf8>);

class CoreHandle {
  final String url;
  final String token;
  CoreHandle(this.url, this.token);
}

class NativeCore {
  final DynamicLibrary _lib;
  late final _CoreStartDart _start;
  late final _CoreStopDart _stop;
  late final _CoreFreeDart _free;

  static bool _swept = false;

  NativeCore._(this._lib) {
    _start = _lib.lookupFunction<_CoreStartC, _CoreStartDart>('CoreStart');
    _stop = _lib.lookupFunction<_CoreStopC, _CoreStopDart>('CoreStop');
    _free = _lib.lookupFunction<_CoreFreeC, _CoreFreeDart>('CoreFree');
    if (!_swept) {
      // O sistema pode recriar a app sem matar o processo: os núcleos da
      // anterior ficariam ligados sem ninguém do outro lado.
      _swept = true;
      _lib.lookupFunction<_CoreStopAllC, _CoreStopAllDart>('CoreStopAll')();
    }
  }

  factory NativeCore.open() {
    return NativeCore._(_openLibrary());
  }

  /// Onde está a biblioteca em cada plataforma. No iOS vem ligada ao binário;
  /// nas outras é um ficheiro ao lado da app (ver scripts/build-mobile-core.*).
  static DynamicLibrary _openLibrary() {
    if (Platform.isIOS) return DynamicLibrary.process();
    if (Platform.isAndroid || Platform.isLinux) return DynamicLibrary.open('libcontrollermobile.so');
    if (Platform.isMacOS) return DynamicLibrary.open('libcontrollermobile.dylib');
    if (Platform.isWindows) {
      // Em `flutter test`/`dart run` a DLL não está ao lado do executável:
      // COMPILOT_CORE_LIB aponta para ela.
      final override = Platform.environment['COMPILOT_CORE_LIB'];
      return DynamicLibrary.open(override != null && override.isNotEmpty ? override : 'controllermobile.dll');
    }
    throw UnsupportedError('Plataforma sem núcleo nativo: ${Platform.operatingSystem}');
  }

  /// Arranca o núcleo. Devolve o WebSocket local e o token, ou lança em erro.
  CoreHandle start(Map<String, String> config) {
    final cfgPtr = jsonEncode(config).toNativeUtf8();
    final outPtr = _start(cfgPtr);
    calloc.free(cfgPtr);
    final out = outPtr.toDartString();
    _free(outPtr);

    final m = jsonDecode(out) as Map<String, dynamic>;
    final err = m['error'];
    if (err is String && err.isNotEmpty) {
      throw Exception(err);
    }
    return CoreHandle(m['url'] as String, m['token'] as String);
  }

  /// Para o núcleo que [start] devolveu com este [token].
  void stop(String token) {
    final p = token.toNativeUtf8();
    _stop(p);
    calloc.free(p);
  }
}
