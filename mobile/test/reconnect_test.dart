// A ligação cai e volta: o que acontece aos pedidos. Com um hub que guarda o
// que foi feito de cada pedido (turn.lookup), a app pergunta-lhe e segue
// sozinha, em vez de deixar um erro para o utilizador resolver.
import 'dart:async';
import 'dart:io';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/state/chat_store.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';

const _off = {'connected': false, 'target': 'teste', 'reconnecting': true, 'attempts': 1};
const _on = {'connected': true, 'target': 'teste'};

FakeHub _hub({List<String> features = const ['attach.watch', 'turn.lookup']}) =>
    FakeHub()..on('hub.info', (p, _) => {'version': 't', 'features': features});

/// A ligação cai a meio de um método: o núcleo avisa e o pedido falha.
Never _drop(FakeHub hub) {
  hub.event('link.status', _off);
  throw AgentException('ligação fechada');
}

Future<void> _back(FakeHub hub) async {
  hub.event('link.status', _on);
  await pump(20);
}

List<String> _msgs(Chat chat) => [for (final m in chat.msgs) '${m.role}:${m.text}'];

Json _session(String sid, String turn) => {'type': 'compilot_session', 'session_id': sid, 'turn': turn};
Json _result(String sid, String text) => {'session_id': sid, 'text': text, 'is_error': false};

void main() {
  test('o envio cai e o hub nunca o recebeu: volta a enviar com a mesma chave', () async {
    final hub = _hub();
    var sends = 0;
    hub.on('chat.send', (p, emit) async {
      if (++sends == 1) _drop(hub);
      emit(_session('s1', 't1'));
      emit(delta('feito'));
      return _result('s1', 'feito');
    });
    hub.on('chat.lookup', (p, _) => {'state': 'none'});
    final app = await openApp(hub);
    final done = <bool>[];
    app.chats.onTurnDone = (_, ok) => done.add(ok);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz isto');
    await pump(20);
    expect(chat.busy, true, reason: 'à espera da ligação');
    expect(chat.msgs.last.note, noteResend);
    expect(hub.sent('chat.lookup'), isEmpty, reason: 'sem ligação não pergunta');

    await _back(hub);
    final key = hub.sent('chat.send').first['key'];
    expect(key, matches(RegExp(r'^[a-z0-9]{24}$')));
    expect(hub.sent('chat.lookup').single, {'key': key});
    expect(hub.sent('chat.send').length, 2);
    expect(hub.sent('chat.send').last, hub.sent('chat.send').first, reason: 'o mesmo pedido, com a mesma chave');
    expect(chat.busy, false);
    expect(chat.key, 's1');
    expect(_msgs(chat), ['user:faz isto', 'assistant:feito']);
    expect(chat.msgs.last.note, '');
    expect(chat.msgs.last.error, '');
    expect(done, [true]);
  });

  test('cada pedido leva a sua chave; num hub sem turn.lookup não leva nenhuma', () async {
    for (final lookup in [true, false]) {
      final hub = _hub(features: ['attach.watch', if (lookup) 'turn.lookup']);
      hub.on('chat.send', (p, emit) async {
        emit(_session('s1', 't${hub.sent('chat.send').length}'));
        return _result('s1', 'ok');
      });
      final app = await openApp(hub);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'um');
      await pump(10);
      app.chats.send(chat, 'dois');
      await pump(10);
      final keys = [for (final s in hub.sent('chat.send')) s['key']];
      if (lookup) {
        expect(keys.toSet().length, 2);
        expect(keys, everyElement(isA<String>()));
      } else {
        expect(keys, [null, null]);
      }
    }
  });

  test('hub sem turn.lookup: o envio que cai antes de começar fica com o erro, como antes', () async {
    final hub = _hub(features: ['attach.watch']);
    hub.on('chat.send', (p, emit) async => _drop(hub));
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'x');
    await pump(20);
    expect(chat.busy, false);
    expect(chat.msgs.last.error, 'ligação fechada');
    await _back(hub);
    expect(hub.sent('chat.send').length, 1);
    expect(hub.sent('chat.lookup'), isEmpty);
  });

  test('o envio cai mas o hub recebeu-o e ainda corre: acompanha-o desde o início', () async {
    final hub = _hub();
    hub.on('chat.send', (p, emit) async => _drop(hub));
    hub.on('chat.lookup', (p, _) => {'state': 'running', 'session': 's7', 'turn': 't7'});
    hub.on('chat.attach', (p, emit) async {
      emit(_session('s7', 't7'));
      emit(delta('a correr'));
      return {'state': 'done', 'result': _result('s7', 'a correr')};
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz');
    await pump(20);
    await _back(hub);
    expect(hub.sent('chat.send').length, 1, reason: 'não repete um pedido que o hub tem');
    expect(hub.sent('chat.attach').single, {'session': 's7', 'turn': 't7', 'from': 0, 'watch': true});
    expect(chat.key, 's7');
    expect(chat.busy, false);
    expect(_msgs(chat), ['user:faz', 'assistant:a correr']);
  });

  test('o envio cai mas o pedido já acabou no hub: relê a conversa e avisa que acabou', () async {
    final hub = _hub();
    hub.on('chat.send', (p, emit) async => _drop(hub));
    hub.on('chat.lookup', (p, _) => {'state': 'done', 'session': 's3', 'turn': 't3'});
    hub.on('session.history', (p, _) => [
          {'role': 'user', 'text': 'faz'},
          {'role': 'assistant', 'text': 'ficou feito'},
        ]);
    final app = await openApp(hub);
    final done = <bool>[];
    app.chats.onTurnDone = (_, ok) => done.add(ok);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz');
    await pump(20);
    await _back(hub);
    expect(hub.sent('session.history').single, {'session': 's3'});
    expect(hub.sent('chat.send').length, 1);
    expect(chat.key, 's3');
    expect(chat.busy, false);
    expect(_msgs(chat), ['user:faz', 'assistant:ficou feito']);
    expect(done, [true]);
  });

  test('o envio cai e o pedido falhou no hub: mostra o erro dele', () async {
    final hub = _hub();
    hub.on('chat.send', (p, emit) async => _drop(hub));
    hub.on('chat.lookup', (p, _) => {'state': 'failed', 'session': 's3', 'turn': 't3', 'error': 'sem créditos'});
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz');
    await pump(20);
    await _back(hub);
    expect(chat.busy, false);
    expect(chat.msgs.last.error, 'sem créditos');
    expect(hub.sent('chat.send').length, 1);
  });

  test('a pergunta ao hub também cai: volta a perguntar quando a ligação voltar', () async {
    final hub = _hub();
    var sends = 0, lookups = 0;
    hub.on('chat.send', (p, emit) async {
      if (++sends == 1) _drop(hub);
      emit(_session('s1', 't1'));
      return _result('s1', 'ok');
    });
    hub.on('chat.lookup', (p, _) {
      if (++lookups == 1) _drop(hub);
      return {'state': 'none'};
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz');
    await pump(20);
    await _back(hub);
    expect(lookups, 1);
    expect(chat.busy, true);
    await _back(hub);
    expect(lookups, 2);
    expect(sends, 2);
    expect(chat.busy, false);
    expect(_msgs(chat), ['user:faz', 'assistant:ok']);
  });

  test('a ligação cai ao reler a conversa de um pedido acabado: volta a perguntar e relê', () async {
    final hub = _hub();
    var lookups = 0, reads = 0;
    hub.on('chat.send', (p, emit) async => _drop(hub));
    hub.on('chat.lookup', (p, _) {
      lookups++;
      return {'state': 'done', 'session': 's3', 'turn': 't3'};
    });
    hub.on('session.history', (p, _) {
      if (++reads == 1) _drop(hub);
      return [
        {'role': 'user', 'text': 'faz'},
        {'role': 'assistant', 'text': 'ficou feito'},
      ];
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz');
    await pump(20);
    await _back(hub);
    expect([lookups, reads], [1, 1]);
    expect(chat.busy, true, reason: 'ainda não conseguiu reler: não pode dar o pedido por acabado nem por falhado');
    expect(chat.msgs.last.error, '');
    await _back(hub);
    expect([lookups, reads], [2, 2]);
    expect(chat.busy, false);
    expect(_msgs(chat), ['user:faz', 'assistant:ficou feito']);
    expect(hub.sent('chat.send').length, 1);
  });

  test('o hub nunca recebe o pedido: desiste ao fim de $maxResend reenvios, com o erro', () async {
    final hub = _hub();
    hub.on('chat.send', (p, emit) async => _drop(hub));
    hub.on('chat.lookup', (p, _) => {'state': 'none'});
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz');
    await pump(20);
    for (var i = 0; i < maxResend + 3; i++) {
      await _back(hub);
    }
    expect(hub.sent('chat.send').length, 1 + maxResend);
    expect(chat.busy, false);
    expect(chat.msgs.last.error, 'ligação fechada');
  });

  test('o reenvio encontra o pedido já no hub («pedido repetido»): acompanha-o', () async {
    final hub = _hub();
    var sends = 0, lookups = 0;
    hub.on('chat.send', (p, emit) async {
      if (++sends == 1) _drop(hub);
      throw AgentException('pedido repetido: o hub já o recebeu');
    });
    // Primeiro o hub ainda não o tinha (o envio chegou atrasado); depois já.
    hub.on('chat.lookup',
        (p, _) => ++lookups == 1 ? {'state': 'none'} : {'state': 'running', 'session': 's5', 'turn': 't5'});
    hub.on('chat.attach', (p, emit) async {
      emit(_session('s5', 't5'));
      return {'state': 'done', 'result': _result('s5', 'chegou')};
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz');
    await pump(20);
    await _back(hub);
    expect(sends, 2);
    expect(lookups, 2);
    expect(chat.busy, false);
    expect(chat.key, 's5');
    expect(_msgs(chat), ['user:faz', 'assistant:chegou']);
  });

  group('o hub parou a meio do pedido', () {
    /// Um pedido que começa, a ligação cai, e o hub (reiniciado) já não o tem.
    FakeHub interrupted({required List<Json> history, void Function()? onSecond}) {
      final hub = _hub();
      var sends = 0;
      hub.on('chat.send', (p, emit) async {
        sends++;
        if (sends == 2) onSecond?.call();
        if (sends == 1) {
          emit(_session('s1', 't1'));
          emit(delta('a meio'));
          _drop(hub);
        }
        emit(_session('s1', 't$sends'));
        emit(delta('resto'));
        return _result('s1', 'resto');
      });
      hub.on('chat.attach', (p, _) => {'state': 'none', 'last': 'interrupted', 'session': 's1'});
      hub.on('session.history', (p, _) => history);
      return hub;
    }

    test('a app pede sozinha para continuar, e só avisa quando acaba de vez', () async {
      late final AppState app;
      bool? unseenEarly;
      final hub = interrupted(history: [
        {'role': 'user', 'text': 'arruma a casa'},
        {'role': 'assistant', 'text': 'já arrumei a sala'},
      ], onSecond: () => unseenEarly = app.chats.isUnseen('s1'));
      app = await openApp(hub);
      final done = <bool>[];
      app.chats.onTurnDone = (_, ok) => done.add(ok);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'arruma a casa');
      await pump(20);
      expect(chat.msgs.last.note, noteOffline);
      expect(done, isEmpty);

      await _back(hub);
      expect(hub.sent('chat.attach').single, {'session': 's1', 'turn': 't1', 'from': 2, 'watch': true});
      final again = hub.sent('chat.send').last;
      expect(again['prompt'], continuePrompt);
      expect(again['session'], 's1');
      expect(again['key'], isNot(hub.sent('chat.send').first['key']), reason: 'é outro pedido');
      expect(_msgs(chat), [
        'user:arruma a casa',
        'assistant:já arrumei a sala',
        'user:$continuePrompt',
        'assistant:resto',
      ]);
      expect(chat.msgs[2].by, autoBy);
      expect(chat.busy, false);
      expect(chat.queue, isEmpty);
      expect(done, [true], reason: 'um aviso só, no fim');
      // O ponto de «resposta por ver» também só aparece no fim de vez.
      expect(unseenEarly, false);
      expect(app.chats.isUnseen('s1'), true);
    });

    test('o que foi escrito entretanto só segue depois de o pedido interrompido continuar', () async {
      final hub = interrupted(history: [
        {'role': 'user', 'text': 'arruma a casa'},
        {'role': 'assistant', 'text': 'já arrumei a sala'},
      ]);
      final app = await openApp(hub);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'arruma a casa');
      await pump(20);
      app.chats.send(chat, 'e depois a cozinha'); // sem ligação: fica na fila
      await pump();
      await _back(hub);
      await pump(20);
      expect([for (final s in hub.sent('chat.send')) s['prompt']],
          ['arruma a casa', continuePrompt, 'e depois a cozinha']);
      expect(chat.busy, false);
      expect(chat.queue, isEmpty);
    });

    test('se o pedido nem ficou na conversa, volta a fazê-lo em vez de dizer «continua»', () async {
      final hub = interrupted(history: [
        {'role': 'user', 'text': 'pedido antigo'},
        {'role': 'assistant', 'text': 'resposta antiga'},
      ]);
      final app = await openApp(hub);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'arruma a casa');
      await pump(20);
      await _back(hub);
      expect(hub.sent('chat.send').last['prompt'], 'arruma a casa');
      expect(_msgs(chat), ['user:pedido antigo', 'assistant:resposta antiga', 'user:arruma a casa', 'assistant:resto']);
      expect(chat.msgs[2].by, autoBy);
    });

    test('a conversa nem chegou a existir: tira o que ficou a meio e faz o pedido de novo', () async {
      final hub = interrupted(history: const []);
      hub.on('session.history', (p, _) => throw AgentException('conversa não encontrada'));
      final app = await openApp(hub);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'arruma a casa');
      await pump(20);
      hub.event('link.status', _on);
      await pump(20);
      // linkDropped espera 1,5 s antes de concluir que o erro não foi da ligação.
      await Future<void>.delayed(const Duration(milliseconds: 1700));
      await pump(20);
      expect(hub.sent('chat.send').last['prompt'], 'arruma a casa');
      expect(_msgs(chat), ['user:arruma a casa', 'assistant:resto']);
    });

    test('com a opção desligada fica o aviso, para o utilizador decidir', () async {
      final hub = interrupted(history: [
        {'role': 'user', 'text': 'arruma a casa'},
      ]);
      final app = await openApp(hub);
      app.settings.autoContinue = false;
      final done = <bool>[];
      app.chats.onTurnDone = (_, ok) => done.add(ok);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'arruma a casa');
      await pump(20);
      await _back(hub);
      expect(hub.sent('chat.send').length, 1);
      expect(chat.busy, false);
      expect(chat.msgs.last.error, errInterrupted);
      expect(_msgs(chat).first, 'user:arruma a casa');
      expect(done, [false]);
    });

    test('não retoma para sempre: ao fim de $maxAutoContinue vezes seguidas fica o aviso', () async {
      final hub = _hub();
      hub.on('chat.send', (p, emit) async {
        emit(_session('s1', 't${hub.sent('chat.send').length}'));
        _drop(hub);
      });
      hub.on('chat.attach', (p, _) => {'state': 'none', 'last': 'interrupted', 'session': 's1'});
      hub.on('session.history', (p, _) => [
            {'role': 'user', 'text': 'arruma a casa'},
            {'role': 'user', 'text': continuePrompt},
          ]);
      final app = await openApp(hub);
      final chat = app.chats.newChat('p1');
      app.chats.send(chat, 'arruma a casa');
      await pump(20);
      for (var i = 0; i < maxAutoContinue + 3; i++) {
        await _back(hub);
      }
      expect(hub.sent('chat.send').length, 1 + maxAutoContinue);
      expect(chat.busy, false);
      expect(chat.queue, isEmpty);
      expect(chat.msgs.last.error, errInterrupted);
    });

    test('um pedido que acabou bem volta a pôr a contagem a zero', () async {
      final hub = _hub();
      var fail = true;
      hub.on('chat.send', (p, emit) async {
        emit(_session('s1', 't${hub.sent('chat.send').length}'));
        if (fail) _drop(hub);
        return _result('s1', 'ok');
      });
      hub.on('chat.attach', (p, _) => {'state': 'none', 'last': 'interrupted', 'session': 's1'});
      hub.on('session.history', (p, _) => [
            {'role': 'user', 'text': 'arruma a casa'},
            {'role': 'user', 'text': continuePrompt},
          ]);
      final app = await openApp(hub);
      final chat = app.chats.newChat('p1');
      for (var round = 0; round < 3; round++) {
        fail = true;
        app.chats.send(chat, 'arruma a casa');
        await pump(20);
        fail = false;
        await _back(hub);
        expect(chat.busy, false);
        expect(chat.msgs.last.error, '', reason: 'ronda $round');
      }
      expect(hub.sent('chat.send').length, 6);
    });

    test('um pedido que não foi feito aqui não é retomado', () async {
      final hub = _hub();
      hub.on('session.list', (p, _) => [
            {
              'id': 's1',
              'title': 'Conversa',
              'project': 'p1',
              'running': {'turn': 't9', 'prompt': 'do PC', 'started': '2026-12-20T10:00:00Z'},
            }
          ]);
      hub.on('session.history', (p, _) => [
            {'role': 'user', 'text': 'do PC'},
          ]);
      hub.on('chat.attach', (p, _) => {'state': 'none', 'last': 'interrupted', 'session': 's1'});
      final app = await openApp(hub);
      await app.refreshSessions('p1');
      final chat = app.chats.forSession(app.session('s1')!);
      await app.chats.show(chat);
      await pump(20);
      expect(hub.sent('chat.attach'), isNotEmpty);
      expect(hub.sent('chat.send'), isEmpty);
      expect(chat.busy, false);
      expect(chat.msgs.last.error, errInterrupted);
    });
  });

  test('o hub já não tem o pedido à mão mas sabe que acabou bem: relê a conversa, sem erro', () async {
    // O caso das quedas longas: o resultado só fica 15 minutos no hub.
    final hub = _hub();
    hub.on('chat.send', (p, emit) async {
      emit(_session('s1', 't1'));
      emit(delta('a meio'));
      _drop(hub);
    });
    hub.on('chat.attach', (p, _) => {'state': 'none', 'last': 'done', 'session': 's1'});
    hub.on('session.history', (p, _) => [
          {'role': 'user', 'text': 'faz'},
          {'role': 'assistant', 'text': 'resposta inteira'},
        ]);
    final app = await openApp(hub);
    final done = <bool>[];
    app.chats.onTurnDone = (_, ok) => done.add(ok);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz');
    await pump(20);
    await _back(hub);
    expect(chat.busy, false);
    expect(_msgs(chat), ['user:faz', 'assistant:resposta inteira']);
    expect(chat.msgs.last.error, '');
    expect(hub.sent('chat.send').length, 1);
    expect(done, [true]);
  });

  test('o hub já não tem o pedido e sabe que falhou: mostra o erro dele', () async {
    final hub = _hub();
    hub.on('chat.send', (p, emit) async {
      emit(_session('s1', 't1'));
      _drop(hub);
    });
    hub.on('chat.attach', (p, _) => {'state': 'none', 'last': 'failed', 'error': 'o processo morreu', 'session': 's1'});
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz');
    await pump(20);
    await _back(hub);
    expect(chat.busy, false);
    expect(chat.msgs.last.error, 'o processo morreu');
  });

  test('hub que não diz como o pedido acabou: fica a mensagem de sempre', () async {
    final hub = _hub(features: ['attach.watch']);
    hub.on('chat.send', (p, emit) async {
      emit(_session('s1', 't1'));
      _drop(hub);
    });
    hub.on('chat.attach', (p, _) => {'state': 'none'});
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'faz');
    await pump(20);
    await _back(hub);
    expect(chat.busy, false);
    expect(chat.msgs.last.error, contains('o hub já não tem este pedido'));
    expect(hub.sent('session.history'), isEmpty);
  });

  test('escrever sem ligação: fica na fila e segue quando ela volta', () async {
    final hub = _hub();
    hub.on('chat.send', (p, emit) async {
      emit(_session('s1', 't1'));
      return _result('s1', 'ok');
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    hub.event('link.status', _off);
    await pump();
    app.chats.send(chat, 'para depois');
    await pump(20);
    expect(chat.queue.single.prompt, 'para depois');
    expect(chat.busy, false);
    expect(hub.sent('chat.send'), isEmpty);

    await _back(hub);
    expect(hub.sent('chat.send').single['prompt'], 'para depois');
    expect(chat.queue, isEmpty);
    expect(_msgs(chat), ['user:para depois', 'assistant:ok']);
  });

  test('a meio de um pedido e sem ligação: a mensagem espera na fila em vez de se perder', () async {
    final hub = _hub();
    final end = Completer<void>();
    hub.on('chat.send', (p, emit) async {
      emit(_session('s1', 't${hub.sent('chat.send').length}'));
      if (hub.sent('chat.send').length == 1) await end.future;
      return _result('s1', 'ok');
    });
    hub.on('chat.inject', (p, _) => {'accepted': true});
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'primeiro');
    await pump(20);
    hub.event('link.status', _off);
    await pump();
    app.chats.send(chat, 'a meio');
    await pump(20);
    expect(hub.sent('chat.inject'), isEmpty);
    expect(chat.queue.single.prompt, 'a meio');

    await _back(hub);
    expect(hub.sent('chat.inject').single, {'session': 's1', 'prompt': 'a meio'});
    expect(chat.queue, isEmpty);
    end.complete();
    await pump(20);
  });

  group('confirmar a ligação', () {
    test('ao voltar a primeiro plano pergunta primeiro ao núcleo; sem ligação não pede listas', () async {
      final hub = _hub();
      var answer = _on;
      hub.on('link.check', (p, _) => answer);
      final app = await openApp(hub);
      final before = hub.sent('session.list').length;

      await app.onResume();
      await pump();
      expect(hub.sent('link.check').length, 1);
      expect(hub.sent('session.list').length, greaterThan(before), reason: 'ligada: atualiza as listas');

      // O ping falhou: o núcleo responde já que a ligação caiu.
      answer = _off;
      final lists = hub.sent('session.list').length;
      await app.onResume();
      await pump();
      expect(app.connected, false);
      expect(app.link.reconnecting, true);
      expect(hub.sent('session.list').length, lists);

      // Sem ligação também pergunta: é o que antecipa a tentativa seguinte.
      answer = _on;
      await app.onResume();
      await pump();
      expect(hub.sent('link.check').length, 3);
      expect(app.connected, true);
    });

    test('a rede mudou: confirma logo; pedidos seguidos não se sobrepõem, mas o último conta', () async {
      final hub = _hub();
      final gate = Completer<void>();
      var checks = 0;
      hub.on('link.check', (p, _) async {
        if (++checks == 1) await gate.future;
        return _on;
      });
      final dev = FakeDevice(Directory.systemTemp);
      await openApp(hub, device: dev);
      dev.network();
      dev.network();
      dev.network();
      await pump();
      expect(checks, 1, reason: 'um de cada vez');
      gate.complete();
      await pump(10);
      expect(checks, 2, reason: 'a rede mudou outra vez a meio: confirma de novo, uma vez');
      dev.network();
      await pump(10);
      expect(checks, 3);
    });

    test('núcleo sem link.check ou parado: não rebenta', () async {
      final hub = _hub();
      final app = await openApp(hub);
      await app.onResume(); // o FakeHub responde «método desconhecido»
      expect(app.connected, true);
      await app.close();
      await app.checkLink();
      await app.onResume();
    });

    test('o registo do núcleo chega como linhas', () async {
      final hub = _hub()
        ..on('link.log', (p, _) => {
              'lines': ['a', 'b']
            });
      final app = await openApp(hub);
      expect(await app.api!.linkLog(), ['a', 'b']);
    });
  });

  test('o que o hub diz que sabe fazer', () {
    final h = HubInfo.fromJson({
      'features': ['files.raw', 'turn.lookup', 'memory.over']
    });
    expect([h.filesRaw, h.turnLookup, h.memoryOver, h.filesRead], [true, true, true, false]);
    const none = HubInfo();
    expect([none.filesRaw, none.turnLookup, none.memoryOver], [false, false, false]);
    final a = AttachResult.fromJson({'state': 'none', 'last': 'interrupted', 'session': 's1'});
    expect([a.state, a.last, a.session], ['none', 'interrupted', 's1']);
    expect(const TurnLookup().state, 'none');
    final l = TurnLookup.fromJson({'state': 'failed', 'session': 's', 'turn': 't', 'error': 'e'});
    expect([l.state, l.session, l.turn, l.error], ['failed', 's', 't', 'e']);
  });
}
