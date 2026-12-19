// Ponte FFI para o núcleo Go (cmd/controller-mobile, compilado como c-shared).
//
// Expõe três funções em C:
//   CoreStart(configJSON) -> JSON {"url","token"} ou {"error"}
//   CoreStop()
//   CoreFree(ptr)   liberta a string devolvida por CoreStart
//
// Ver docs/mobile/DESIGN.md para como compilar a biblioteca por plataforma.

import 'dart:convert';
import 'dart:ffi';
import 'dart:io';

import 'package:ffi/ffi.dart';

typedef _CoreStartC = Pointer<Utf8> Function(Pointer<Utf8>);
typedef _CoreStartDart = Pointer<Utf8> Function(Pointer<Utf8>);
typedef _CoreStopC = Void Function();
typedef _CoreStopDart = void Function();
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

  NativeCore._(this._lib) {
    _start = _lib.lookupFunction<_CoreStartC, _CoreStartDart>('CoreStart');
    _stop = _lib.lookupFunction<_CoreStopC, _CoreStopDart>('CoreStop');
    _free = _lib.lookupFunction<_CoreFreeC, _CoreFreeDart>('CoreFree');
  }

  factory NativeCore.open() {
    final lib = Platform.isAndroid
        ? DynamicLibrary.open('libcontrollermobile.so')
        : DynamicLibrary.process(); // iOS: ligada estaticamente ao binário
    return NativeCore._(lib);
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

  void stop() => _stop();
}
