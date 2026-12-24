// O bloqueio da app: uma password só desta app, que tapa tudo até se escrever.
//
//   abrir a app ─────────────┐
//   sem uso há N minutos ────┼──► bloqueada ── password certa ──► como estava
//   sair da app (se pedido) ─┤       │
//   «Bloquear» / Ctrl+L ─────┘       └─ 5 erradas: espera 30 s, e o dobro a cada nova
//
// É uma password própria: não é a do COMPILOT do computador nem a do link, e
// não sai do aparelho. Guarda-se só um resumo dela (PBKDF2), no cofre do
// sistema. Bloquear não para nada: os hubs continuam ligados e os pedidos
// seguem. Nas preferências fica só que há bloqueio, para a app abrir tapada
// mesmo que o cofre falhe.

import 'dart:async';
import 'dart:convert';
import 'dart:isolate';
import 'dart:math';

import 'package:crypto/crypto.dart';
import 'package:flutter/foundation.dart';

import 'settings.dart';

/// As voltas do resumo de uma password nova. Os testes baixam-nas.
@visibleForTesting
int lockRounds = 100000;

const minLockPassword = 4;
const maxLockPassword = 256;

/// O que se pode escolher para o bloqueio sozinho, em minutos sem uso: 0 = logo
/// que se sai da app; [lockNever] = só ao abrir e à mão.
const lockNever = -1;
const lockChoices = [0, 1, 5, 15, 30, 60, lockNever];

class LockException implements Exception {
  final String message;

  /// Quanto falta para se poder tentar outra vez.
  final Duration wait;
  LockException(this.message, [this.wait = Duration.zero]);
  @override
  String toString() => message;
}

/// PBKDF2 com HMAC-SHA256, um bloco (32 bytes).
Uint8List lockDigest(String password, List<int> salt, int rounds) {
  final mac = Hmac(sha256, utf8.encode(password));
  var u = mac.convert([...salt, 0, 0, 0, 1]).bytes;
  final out = Uint8List.fromList(u);
  for (var i = 1; i < rounds; i++) {
    u = mac.convert(u).bytes;
    for (var j = 0; j < out.length; j++) {
      out[j] ^= u[j];
    }
  }
  return out;
}

class AppLock extends ChangeNotifier {
  static const _key = 'lock';

  final AppSettings _settings;
  final DateTime Function() _now;

  /// Com password definida a app abre sempre bloqueada.
  AppLock(this._settings, {DateTime Function()? now})
      : _now = now ?? DateTime.now,
        _locked = _settings.lockOn {
    _last = _now();
    _arm();
  }

  bool _locked;
  bool get locked => _locked;

  /// Há uma password definida.
  bool get enabled => _settings.lockOn;

  /// A última vez que se mexeu na app.
  late DateTime _last;
  Timer? _timer;
  bool _hidden = false;
  Future<void> _turn = Future.value();

  // --- bloquear ---

  void lock() {
    if (!enabled || _locked) return;
    _timer?.cancel();
    _timer = null;
    _locked = true;
    notifyListeners();
  }

  /// Mexeu-se na app: o tempo sem uso recomeça.
  void touch() {
    if (!enabled || _locked) return;
    _last = _now();
    if (_timer == null) _arm();
  }

  /// A app deixou de se ver (outra app, o ecrã desligado) ou voltou.
  void hidden(bool v) {
    if (_hidden == v) return;
    _hidden = v;
    if (v) {
      if (_settings.lockAfter == 0) lock();
    } else {
      // Com o aparelho a dormir o temporizador pode não ter corrido.
      _check();
    }
  }

  void _check() {
    if (!enabled || _locked || _settings.lockAfter <= 0) return;
    final idle = _now().difference(_last);
    // Um relógio que andou para trás não serve para adiar o bloqueio.
    idle.isNegative || idle >= Duration(minutes: _settings.lockAfter) ? lock() : _arm();
  }

  void _arm() {
    _timer?.cancel();
    _timer = null;
    if (!enabled || _locked || _settings.lockAfter <= 0) return;
    final left = Duration(minutes: _settings.lockAfter) - _now().difference(_last);
    _timer = Timer(left.isNegative ? Duration.zero : left, _check);
  }

  // --- a password ---

  /// Tira o bloqueio. Lança [LockException] se a password não for a certa.
  Future<void> unlock(String password) => _alone(() async {
        if (!_locked) return;
        await _verify(password);
        _locked = false;
        _last = _now();
        _arm();
        notifyListeners();
      });

  /// Define ou muda a password. Para mudar é precisa a atual.
  Future<void> setPassword(String next, {String current = ''}) => _alone(() async {
        _mayChange();
        if (next.length < minLockPassword) {
          throw LockException('A password tem de ter pelo menos $minLockPassword caracteres.');
        }
        if (next.length > maxLockPassword) throw LockException('A password é demasiado comprida.');
        if (enabled) await _verify(current);
        final r = Random.secure();
        final salt = List.generate(16, (_) => r.nextInt(256));
        final rounds = lockRounds;
        final hash = await _digest(next, salt, rounds);
        await _settings.secrets.write(
            _key, jsonEncode({'salt': base64.encode(salt), 'rounds': rounds, 'hash': base64.encode(hash)}));
        await _mark(true);
      });

  /// Deixa de haver bloqueio.
  Future<void> removePassword(String current) => _alone(() async {
        _mayChange();
        if (!enabled) return;
        await _verify(current);
        await _mark(false);
        await _settings.secrets.delete(_key);
      });

  Future<void> setAfter(int minutes) async {
    _mayChange();
    _settings.lockAfter = minutes;
    _last = _now();
    _arm();
    await _settings.save();
  }

  void _mayChange() {
    if (_locked) throw LockException('A app está bloqueada.');
  }

  Future<void> _mark(bool on) async {
    final before = _settings.lockOn;
    _settings.lockOn = on;
    try {
      await _settings.save();
    } catch (_) {
      _settings.lockOn = before;
      rethrow;
    }
    _last = _now();
    _arm();
    notifyListeners();
  }

  /// Confere a password. As erradas ficam contadas no cofre: fechar a app não
  /// recomeça a conta.
  Future<void> _verify(String password) async {
    final Map<String, dynamic> rec;
    final List<int> salt, hash;
    final int rounds;
    try {
      rec = jsonDecode((await _settings.secrets.read(_key))!) as Map<String, dynamic>;
      salt = base64.decode(rec['salt'] as String);
      hash = base64.decode(rec['hash'] as String);
      rounds = rec['rounds'] as int;
    } catch (_) {
      throw LockException('O cofre do aparelho não deu a password do bloqueio. Fecha a app e volta a abri-la.');
    }
    final until = DateTime.fromMillisecondsSinceEpoch(rec['until'] is int ? rec['until'] as int : 0);
    // Uma espera nunca passa de uma hora: se faltar mais, o relógio mudou.
    var left = until.difference(_now());
    if (left > const Duration(hours: 1)) left = const Duration(hours: 1);
    if (left > Duration.zero) throw LockException('Demasiadas tentativas erradas.', left);

    final got = await _digest(password, salt, rounds);
    var diff = got.length ^ hash.length;
    for (var i = 0; i < got.length && i < hash.length; i++) {
      diff |= got[i] ^ hash[i];
    }
    if (diff == 0) {
      if (rec.remove('fails') != null) {
        rec.remove('until');
        // Se não se conseguir gravar, a password não deixa de estar certa.
        await _settings.secrets.write(_key, jsonEncode(rec)).catchError((_) {});
      }
      return;
    }
    final fails = (rec['fails'] is int ? rec['fails'] as int : 0) + 1;
    final wait = fails < 5 ? Duration.zero : Duration(seconds: min(3600, 30 * (1 << min(fails - 5, 10))));
    rec['fails'] = fails;
    if (wait > Duration.zero) rec['until'] = _now().add(wait).millisecondsSinceEpoch;
    await _settings.secrets.write(_key, jsonEncode(rec));
    throw LockException(wait > Duration.zero ? 'Demasiadas tentativas erradas.' : 'Password errada.', wait);
  }

  /// O resumo leva um bocado: faz-se fora do fio que desenha.
  static Future<Uint8List> _digest(String password, List<int> salt, int rounds) async =>
      rounds < 5000 ? lockDigest(password, salt, rounds) : Isolate.run(() => lockDigest(password, salt, rounds));

  /// Uma verificação de cada vez: tentativas ao mesmo tempo não fogem à conta.
  Future<void> _alone(Future<void> Function() action) {
    final r = _turn.then((_) => action());
    _turn = r.catchError((_) {});
    return r;
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }
}
