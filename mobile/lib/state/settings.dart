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

/// Uma ligação guardada: um hub, por onde se chega a ele, e a máquina em que
/// se ficou da última vez.
/// Onde se estava numa máquina: o projeto e a conversa aberta ('' = nenhuma).
class Place {
  final String project;
  final String session;
  const Place({this.project = '', this.session = ''});

  factory Place.fromJson(Json j) => Place(project: str(j['project']), session: str(j['session']));
  Json toJson() => {'project': project, if (session.isNotEmpty) 'session': session};
}

class Profile {
  final String id;
  String name;

  /// relay | direct | auto (tenta a rede local e, se não der, vai pelo relay)
  String mode;
  String hubAddr;
  String relayUrl;
  String relayRoom;
  String relayPin;
  String instance;

  /// A máquina escolhida da última vez ('' = nenhuma, 'hub' = só o hub) e a
  /// instância dela, para abrir logo aí.
  String lastMachine;
  String lastInstance;

  /// A máquina em que se estava antes dessa (e a instância dela), para voltar
  /// com um toque.
  String prevMachine;
  String prevInstance;

  /// Onde se estava em cada máquina, pela chave de [placeKey]: quem trabalha
  /// em duas empresas volta à conversa que tinha aberta em cada uma.
  final Map<String, Place> places;

  /// Conversas com uma resposta que ainda não se viu neste dispositivo, e as
  /// que se viu a correr (para dar por elas quando acabarem, mesmo que a app
  /// tenha estado fechada entretanto).
  final Set<String> unseen;
  final Set<String> awaiting;

  /// O último pedido acabado de cada conversa, como o hub o deu (turn.watch):
  /// o que a área «Concluídas» mostra, e por onde se sabe que um pedido já foi
  /// contado. Guarda também os das conversas de outras instâncias.
  final Map<String, DoneTurn> done;

  /// Desde quando se contam os pedidos acabados (UTC, ISO 8601; '' = ainda
  /// não começou): os que acabaram antes não ficam por ver.
  String doneSince;

  /// Guardar a password e o token no cofre do dispositivo.
  bool remember;

  /// O utilizador quer este hub ligado (a app volta a ligá-lo ao abrir). null =
  /// um perfil de antes de haver vários: vale o último usado.
  bool? on;

  Profile({
    required this.id,
    this.name = '',
    this.mode = 'relay',
    this.hubAddr = '',
    this.relayUrl = '',
    this.relayRoom = '',
    this.relayPin = '',
    this.instance = '',
    this.lastMachine = '',
    this.lastInstance = '',
    this.prevMachine = '',
    this.prevInstance = '',
    Map<String, Place>? places,
    Set<String>? unseen,
    Set<String>? awaiting,
    Map<String, DoneTurn>? done,
    this.doneSince = '',
    this.remember = false,
    this.on,
  })  : places = places ?? {},
        unseen = unseen ?? {},
        awaiting = awaiting ?? {},
        done = done ?? {};

  static String placeKey(String instance, String machine) => '$instance|$machine';

  /// Uma ligação nova: tenta a rede local e, se não der, vai pelo relay.
  factory Profile.create() => Profile(id: _newId(), mode: 'auto');

  static String _newId() {
    final r = Random.secure();
    return List.generate(8, (_) => r.nextInt(256).toRadixString(16).padLeft(2, '0')).join();
  }

  factory Profile.fromJson(Json j) => Profile(
        id: str(j['id']).isEmpty ? _newId() : str(j['id']),
        name: str(j['name']),
        mode: const ['direct', 'auto'].contains(j['mode']) ? j['mode'] as String : 'relay',
        hubAddr: str(j['hub']),
        relayUrl: str(j['relay']),
        relayRoom: str(j['relay_room']),
        relayPin: str(j['relay_pin']),
        instance: str(j['instance']),
        lastMachine: str(j['last_machine']),
        lastInstance: str(j['last_instance']),
        prevMachine: str(j['prev_machine']),
        prevInstance: str(j['prev_instance']),
        places: {
          if (j['places'] is Map)
            for (final e in (j['places'] as Map).entries)
              if (e.value is Map) '${e.key}': Place.fromJson(asJson(e.value)),
        },
        unseen: {if (j['unseen'] is List) ...(j['unseen'] as List).whereType<String>()},
        awaiting: {if (j['awaiting'] is List) ...(j['awaiting'] as List).whereType<String>()},
        done: {for (final d in listOf(j['done'], DoneTurn.fromJson)) if (d.session.isNotEmpty) d.session: d},
        doneSince: str(j['done_since']),
        remember: j['remember'] == true,
        on: j['on'] is bool ? j['on'] as bool : null,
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
        'last_machine': lastMachine,
        'last_instance': lastInstance,
        if (prevMachine.isNotEmpty) 'prev_machine': prevMachine,
        if (prevMachine.isNotEmpty) 'prev_instance': prevInstance,
        if (places.isNotEmpty) 'places': {for (final e in places.entries) e.key: e.value.toJson()},
        if (unseen.isNotEmpty) 'unseen': unseen.toList(),
        if (awaiting.isNotEmpty) 'awaiting': awaiting.toList(),
        if (done.isNotEmpty) 'done': [for (final d in done.values) d.toJson()],
        if (doneSince.isNotEmpty) 'done_since': doneSince,
        'remember': remember,
        if (on != null) 'on': on,
      };

  /// Usa o relay (sozinho, ou como recurso da rede local).
  bool get usesRelay => mode != 'direct';

  /// Usa a ligação direta (sozinha, ou antes do relay).
  bool get usesDirect => mode != 'relay';

  /// Nome a mostrar: o que o utilizador deu, ou o destino.
  String get label => name.trim().isNotEmpty ? name.trim() : target;

  String get target => switch (mode) {
        'direct' => hubAddr,
        'auto' => '$hubAddr, senão $relayUrl',
        _ => relayUrl,
      };

  /// A instância com que a ligação se apresenta: a da máquina em que se ficou
  /// ou, sem ela, a do perfil.
  String get startInstance => lastInstance.trim().isNotEmpty ? lastInstance.trim() : instance.trim();

  /// A configuração que o núcleo recebe no arranque (mobilecore.Config). Com
  /// o hub e o relay, o núcleo tenta primeiro o hub (a rede local).
  Map<String, String> coreConfig({
    required String password,
    String relayToken = '',
    String? instance,
    String deviceId = '',
    String deviceName = '',
  }) {
    final inst = (instance ?? startInstance).trim();
    return {
      if (usesDirect) 'hub': hubAddr.trim(),
      if (usesRelay) 'relay': relayUrl.trim(),
      if (usesRelay && relayRoom.trim().isNotEmpty) 'relay_room': relayRoom.trim(),
      if (usesRelay && relayToken.isNotEmpty) 'relay_token': relayToken,
      if (usesRelay && relayPin.trim().isNotEmpty) 'relay_pin': relayPin.trim(),
      'password': password,
      if (inst.isNotEmpty) 'instance': inst,
      if (inst.isNotEmpty && deviceId.isNotEmpty) 'machine_id': deviceId,
      if (inst.isNotEmpty && deviceId.isNotEmpty && deviceName.trim().isNotEmpty) 'machine_name': deviceName.trim(),
    };
  }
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

  /// O hub que esteve à vista da última vez, para abrir nele.
  String lastProfile = '';

  /// Voltar a ligar ao abrir os hubs que ficaram ligados (os que têm a
  /// password guardada).
  bool autoConnect = true;

  /// O id com que este dispositivo se apresenta ao hub (gerado uma vez) e o
  /// nome com que aparece na lista das máquinas.
  String deviceId = '';
  String deviceName = '';

  /// O nome a apresentar: o escolhido, ou um por omissão.
  String get deviceLabel => deviceName.trim().isNotEmpty ? deviceName.trim() : 'App móvel';

  /// Prefixo do título das conversas feitas nesta app (até 40 caracteres).
  String sessionPrefix = '';
  String defaultModel = '';
  String defaultEffort = '';

  /// system | light | dark
  String theme = 'system';

  /// Avisar com som/vibração quando um pedido acaba.
  bool notify = true;

  /// Se o hub parar a meio de um pedido feito aqui, a app pede sozinha para
  /// continuar quando a ligação voltar.
  bool autoContinue = true;

  /// No tablet: a lista de conversas fica escondida enquanto há uma conversa
  /// aberta, para a conversa ocupar o ecrã todo.
  bool listHidden = false;

  /// Esconder as barras do sistema (e, no Samsung DeX, a barra de título da
  /// janela). A página do ecrã de uma máquina usa-o sempre.
  bool fullScreen = false;

  /// Deixar o teclado sugerir e corrigir palavras na caixa das mensagens.
  /// Desligado, o Teclado Samsung com um teclado físico deixa de mostrar a
  /// barra das sugestões.
  bool keyboardSuggestions = true;

  /// A app tem password (o resumo dela está no cofre: ver app_lock.dart), e ao
  /// fim de quantos minutos sem uso se bloqueia sozinha (0 = logo que se sai
  /// dela, -1 = só ao abrir).
  bool lockOn = false;
  int lockAfter = 5;

  /// Na lista dos ficheiros de uma conversa, esconder os apagados.
  bool hideGoneFiles = false;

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
        deviceId = str(j['deviceId']);
        deviceName = str(j['deviceName']);
        defaultModel = str(j['defaultModel']);
        defaultEffort = str(j['defaultEffort']);
        theme = const ['system', 'light', 'dark'].contains(j['theme']) ? j['theme'] as String : 'system';
        notify = j['notify'] != false;
        autoContinue = j['autoContinue'] != false;
        listHidden = j['listHidden'] == true;
        fullScreen = j['fullScreen'] == true;
        keyboardSuggestions = j['keyboardSuggestions'] != false;
        hideGoneFiles = j['hideGoneFiles'] == true;
        lockOn = j['lockOn'] == true;
        lockAfter = const [-1, 0, 1, 5, 15, 30, 60].contains(j['lockAfter']) ? j['lockAfter'] as int : 5;
        options = ChatOptions.fromJson(asJson(j['options']));
      } catch (_) {
        // Preferências ilegíveis: começa de novo em vez de não abrir.
      }
    }
    if (!RegExp(r'^[A-Za-z0-9-]{8,64}$').hasMatch(deviceId)) {
      // O id nasce com a instalação e não muda: é por ele que o hub distingue
      // este dispositivo, mesmo que o nome mude.
      final r = Random.secure();
      deviceId = 'app-${List.generate(12, (_) => r.nextInt(256).toRadixString(16).padLeft(2, '0')).join()}';
      try {
        await save();
      } catch (_) {
        // sem onde gravar: o id vale só para esta execução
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
          'deviceId': deviceId,
          'deviceName': deviceName,
          'defaultModel': defaultModel,
          'defaultEffort': defaultEffort,
          'theme': theme,
          'notify': notify,
          'autoContinue': autoContinue,
          'listHidden': listHidden,
          'fullScreen': fullScreen,
          'keyboardSuggestions': keyboardSuggestions,
          'hideGoneFiles': hideGoneFiles,
          'lockOn': lockOn,
          'lockAfter': lockAfter,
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
