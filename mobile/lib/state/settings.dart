// O que a app guarda no dispositivo: as ligações (um perfil por hub/instância),
// as opções do compositor e as preferências. Os segredos (password do link e
// token do relay) só ficam guardados se o utilizador o pedir, e nesse caso no
// cofre do sistema (Keystore/Keychain), nunca nas preferências.

import 'dart:convert';
import 'dart:math';

import 'package:flutter/foundation.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../api/models.dart';

/// Onde se guardam valores simples. Os testes usam [MemoryStore].
abstract class KeyValueStore {
  Future<String?> read(String key);
  Future<void> write(String key, String value);
  Future<void> delete(String key);
}

class MemoryStore implements KeyValueStore {
  final Map<String, String> data = {};
  @override
  Future<String?> read(String key) async => data[key];
  @override
  Future<void> write(String key, String value) async => data[key] = value;
  @override
  Future<void> delete(String key) async => data.remove(key);
}

class PrefsStore implements KeyValueStore {
  SharedPreferences? _p;
  Future<SharedPreferences> get _prefs async => _p ??= await SharedPreferences.getInstance();
  @override
  Future<String?> read(String key) async => (await _prefs).getString(key);
  @override
  Future<void> write(String key, String value) async => (await _prefs).setString(key, value);
  @override
  Future<void> delete(String key) async => (await _prefs).remove(key);
}

class SecureStore implements KeyValueStore {
  final _s = const FlutterSecureStorage();
  @override
  Future<String?> read(String key) => _s.read(key: key);
  @override
  Future<void> write(String key, String value) => _s.write(key: key, value: value);
  @override
  Future<void> delete(String key) => _s.delete(key: key);
}

/// Uma ligação guardada: um hub e uma instância (empresa).
class Profile {
  final String id;
  String name;

  /// relay | direct
  String mode;
  String hubAddr;
  String relayUrl;
  String relayRoom;
  String relayPin;
  String instance;

  /// Guardar a password e o token no cofre do dispositivo.
  bool remember;

  Profile({
    required this.id,
    this.name = '',
    this.mode = 'relay',
    this.hubAddr = '',
    this.relayUrl = '',
    this.relayRoom = '',
    this.relayPin = '',
    this.instance = '',
    this.remember = false,
  });

  factory Profile.create() => Profile(id: _newId());

  static String _newId() {
    final r = Random.secure();
    return List.generate(8, (_) => r.nextInt(256).toRadixString(16).padLeft(2, '0')).join();
  }

  factory Profile.fromJson(Json j) => Profile(
        id: str(j['id']).isEmpty ? _newId() : str(j['id']),
        name: str(j['name']),
        mode: str(j['mode']) == 'direct' ? 'direct' : 'relay',
        hubAddr: str(j['hub']),
        relayUrl: str(j['relay']),
        relayRoom: str(j['relay_room']),
        relayPin: str(j['relay_pin']),
        instance: str(j['instance']),
        remember: j['remember'] == true,
      );

  Json toJson() => {
        'id': id,
        'name': name,
        'mode': mode,
        'hub': hubAddr,
        'relay': relayUrl,
        'relay_room': relayRoom,
        'relay_pin': relayPin,
        'instance': instance,
        'remember': remember,
      };

  bool get isRelay => mode == 'relay';

  /// Nome a mostrar: o que o utilizador deu, ou o destino.
  String get label => name.trim().isNotEmpty ? name.trim() : (isRelay ? relayUrl : hubAddr);

  String get target => isRelay ? relayUrl : hubAddr;

  /// A configuração que o núcleo recebe no arranque (mobilecore.Config).
  Map<String, String> coreConfig({required String password, String relayToken = ''}) => {
        if (isRelay) 'relay': relayUrl.trim() else 'hub': hubAddr.trim(),
        if (isRelay && relayRoom.trim().isNotEmpty) 'relay_room': relayRoom.trim(),
        if (isRelay && relayToken.isNotEmpty) 'relay_token': relayToken,
        if (isRelay && relayPin.trim().isNotEmpty) 'relay_pin': relayPin.trim(),
        'password': password,
        if (instance.trim().isNotEmpty) 'instance': instance.trim(),
      };
}

/// As escolhas do compositor: '' é sempre «omissão».
class ChatOptions {
  String model;
  String effort;

  /// bypassPermissions | readonly | plan
  String mode;

  /// claude | codex (só nas conversas novas)
  String engine;
  String codexModel;
  String codexEffort;

  ChatOptions({
    this.model = '',
    this.effort = '',
    this.mode = 'bypassPermissions',
    this.engine = 'claude',
    this.codexModel = '',
    this.codexEffort = '',
  });

  factory ChatOptions.fromJson(Json j) => ChatOptions(
        model: str(j['model']),
        effort: str(j['effort']),
        mode: const ['bypassPermissions', 'readonly', 'plan'].contains(j['mode']) ? j['mode'] as String : 'bypassPermissions',
        engine: j['engine'] == 'codex' ? 'codex' : 'claude',
        codexModel: str(j['codexModel']),
        codexEffort: str(j['codexEffort']),
      );

  Json toJson() => {
        'model': model,
        'effort': effort,
        'mode': mode,
        'engine': engine,
        'codexModel': codexModel,
        'codexEffort': codexEffort,
      };

  ChatOptions copy() => ChatOptions.fromJson(toJson());
}

const claudeModels = ['fable', 'opus', 'sonnet', 'haiku'];
const claudeEfforts = ['low', 'medium', 'high', 'xhigh', 'max'];

class AppSettings extends ChangeNotifier {
  final KeyValueStore prefs;
  final KeyValueStore secrets;

  AppSettings({KeyValueStore? prefs, KeyValueStore? secrets})
      : prefs = prefs ?? PrefsStore(),
        secrets = secrets ?? SecureStore();

  List<Profile> profiles = [];

  /// O perfil usado da última vez, para o propor ao abrir.
  String lastProfile = '';

  /// Ligar sozinho ao abrir, se o último perfil tiver a password guardada.
  bool autoConnect = true;

  /// Prefixo do título das conversas feitas nesta app (até 40 caracteres).
  String sessionPrefix = '';
  String defaultModel = '';
  String defaultEffort = '';

  /// system | light | dark
  String theme = 'system';

  /// Avisar com som/vibração quando um pedido acaba.
  bool notify = true;

  ChatOptions options = ChatOptions();

  Future<void> load() async {
    final raw = await prefs.read('compilot.settings');
    if (raw != null) {
      try {
        final j = asJson(jsonDecode(raw));
        profiles = listOf(j['profiles'], Profile.fromJson);
        lastProfile = str(j['lastProfile']);
        autoConnect = j['autoConnect'] != false;
        sessionPrefix = str(j['sessionPrefix']);
        defaultModel = str(j['defaultModel']);
        defaultEffort = str(j['defaultEffort']);
        theme = const ['system', 'light', 'dark'].contains(j['theme']) ? j['theme'] as String : 'system';
        notify = j['notify'] != false;
        options = ChatOptions.fromJson(asJson(j['options']));
      } catch (_) {
        // Preferências ilegíveis: começa de novo em vez de não abrir.
      }
    }
    notifyListeners();
  }

  Future<void> save() async {
    await prefs.write(
        'compilot.settings',
        jsonEncode({
          'profiles': profiles.map((p) => p.toJson()).toList(),
          'lastProfile': lastProfile,
          'autoConnect': autoConnect,
          'sessionPrefix': sessionPrefix,
          'defaultModel': defaultModel,
          'defaultEffort': defaultEffort,
          'theme': theme,
          'notify': notify,
          'options': options.toJson(),
        }));
    notifyListeners();
  }

  Profile? profile(String id) {
    for (final p in profiles) {
      if (p.id == id) return p;
    }
    return null;
  }

  /// Guarda (ou atualiza) um perfil e os seus segredos. Sem [Profile.remember]
  /// os segredos que lá estivessem são apagados.
  Future<void> putProfile(Profile p, {String? password, String? relayToken}) async {
    final i = profiles.indexWhere((x) => x.id == p.id);
    if (i < 0) {
      profiles.add(p);
    } else {
      profiles[i] = p;
    }
    if (p.remember) {
      if (password != null && password.isNotEmpty) await secrets.write('pw.${p.id}', password);
      if (relayToken != null) {
        relayToken.isEmpty ? await secrets.delete('tok.${p.id}') : await secrets.write('tok.${p.id}', relayToken);
      }
    } else {
      await secrets.delete('pw.${p.id}');
      await secrets.delete('tok.${p.id}');
    }
    await save();
  }

  Future<void> removeProfile(String id) async {
    profiles.removeWhere((p) => p.id == id);
    if (lastProfile == id) lastProfile = '';
    await secrets.delete('pw.$id');
    await secrets.delete('tok.$id');
    await save();
  }

  Future<String> password(String id) async => await _secret('pw.$id');

  Future<String> relayToken(String id) async => await _secret('tok.$id');

  Future<String> _secret(String key) async {
    try {
      return await secrets.read(key) ?? '';
    } catch (_) {
      return ''; // cofre indisponível: pede-se de novo
    }
  }
}
