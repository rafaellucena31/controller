import 'dart:async';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/state/chat_model.dart';
import 'package:compilot_mobile/state/chat_store.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';

void main() {
  test('pedido novo: transmite, fecha e passa a ter o id do hub', () async {
    final hub = FakeHub();
    hub.on('chat.send', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't1', 'remote_tools': 0});
      emit(delta('Olá '));
      emit(delta('mundo'));
      return {'session_id': 's1', 'text': 'Olá mundo', 'is_error': false};
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.settings.options.mode = 'readonly';
    app.settings.options.model = 'opus';
    app.chats.send(chat, 'diz olá');
    await pump();

    final sent = hub.sent('chat.send').single;
    expect(sent, {
      'project': 'p1',
      'prompt': 'diz olá',
      'detach': true,
      'mode': 'bypassPermissions',
      'memory': 'read',
      'model': 'opus',
    });
    expect(chat.key, 's1');
    expect(app.chats.byKey('s1'), same(chat));
    expect(chat.busy, false);
    expect(chat.msgs.map((m) => '${m.role}:${m.text}'), ['user:diz olá', 'assistant:Olá mundo']);
    expect(chat.msgs.last.streaming, false);
    expect(chat.title, 'diz olá');
    // Uma conversa nova não tem nada antes: o histórico não se pede, nem agora nem ao reabrir.
    expect(chat.historyRead, true);
    expect(hub.sent('session.history'), isEmpty);
  });

  test('erro do pedido fica por baixo da resposta', () async {
    final hub = FakeHub();
    hub.on('chat.send', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't1'});
      throw AgentException('turno cancelado');
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'x');
    await pump(10);
    // linkDropped espera 1,5 s antes de concluir que o erro é do pedido.
    await Future<void>.delayed(const Duration(milliseconds: 1700));
    expect(chat.busy, false);
    expect(chat.msgs.last.error, 'turno cancelado');
    expect(chat.msgs.last.streaming, false);
  });

  test('mensagem a meio do pedido: aceite parte a resposta; recusada volta à fila', () async {
    final hub = FakeHub();
    final end = Completer<void>();
    late void Function(Json) emit1;
    var sends = 0;
    hub.on('chat.send', (p, emit) async {
      sends++;
      if (sends == 1) {
        emit1 = emit;
        emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't1'});
        emit(delta('antes'));
        await end.future;
        return {'session_id': 's1', 'text': 'x', 'is_error': false};
      }
      emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't2'});
      emit(delta('resposta ao segundo'));
      return {'session_id': 's1', 'text': 'x', 'is_error': false};
    });
    var accept = true;
    hub.on('chat.inject', (p, _) => {'accepted': accept});
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'primeiro');
    await pump();
    expect(chat.busy, true);

    app.chats.send(chat, 'a meio');
    await pump();
    expect(hub.sent('chat.inject').single, {'session': 's1', 'prompt': 'a meio'});
    emit1({'type': 'compilot_inject', 'prompt': 'a meio'}); // o eco: não duplica
    emit1(delta('depois'));
    await pump();
    expect(chat.msgs.map((m) => '${m.role}:${m.text}'),
        ['user:primeiro', 'assistant:antes', 'user:a meio', 'assistant:depois']);

    accept = false;
    app.chats.send(chat, 'recusada');
    await pump();
    expect(chat.queue.single.prompt, 'recusada');
    expect(chat.msgs.length, 4, reason: 'a divisão otimista foi desfeita');
    expect(chat.msgs.last.streaming, true);

    end.complete();
    await pump(10);
    // A recusada seguiu como pedido normal quando o primeiro acabou.
    expect(sends, 2);
    expect(hub.sent('chat.send').last['prompt'], 'recusada');
    expect(hub.sent('chat.send').last['session'], 's1');
    expect(chat.msgs.last.text, 'resposta ao segundo');
    expect(chat.queue, isEmpty);
  });

  test('mensagem de um convidado a meio aparece com o nome do dispositivo', () async {
    final hub = FakeHub();
    hub.on('chat.send', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't1'});
      emit(delta('a'));
      emit({'type': 'compilot_inject', 'prompt': 'e isto?', 'by': 'Chrome · Android'});
      emit(delta('b'));
      return {'session_id': 's1', 'text': '', 'is_error': false};
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'x');
    await pump();
    expect(chat.msgs.map((m) => '${m.role}:${m.text}:${m.by}'),
        ['user:x:', 'assistant:a:', 'user:e isto?:Chrome · Android', 'assistant:b:']);
  });

  test('o PC toma o pedido: a app passa a só ver (watch) e não o toma de volta', () async {
    final hub = FakeHub();
    hub.on('chat.send', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't1'});
      emit(delta('um '));
      throw AgentException('este pedido passou a ser acompanhado por outra ligação');
    });
    hub.on('chat.attach', (p, emit) async {
      emit(delta('dois'));
      return {
        'state': 'done',
        'result': {'session_id': 's1', 'text': 'um dois', 'is_error': false}
      };
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'x');
    await pump(10);
    expect(hub.sent('chat.attach').single, {'session': 's1', 'turn': 't1', 'from': 2, 'watch': true});
    expect(chat.msgs.last.text, 'um dois');
    expect(chat.busy, false);
    expect(chat.msgs.last.error, '');
  });

  test('hub sem attach.watch: se o PC toma o pedido, a app não o toma de volta', () async {
    final hub = FakeHub();
    hub.on('hub.info', (p, _) => {'version': 'antigo'});
    var running = true;
    hub.on('session.list', (p, _) => [
          {
            'id': 's1',
            'project': 'p1',
            'title': 'x',
            if (running) 'running': {'turn': 't1', 'prompt': 'x'}
          }
        ]);
    hub.on('session.history', (p, _) => [
          {'role': 'user', 'text': 'x'},
          {'role': 'assistant', 'text': 'um dois'}
        ]);
    hub.on('chat.send', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's1', 'turn': 't1'});
      emit(delta('um '));
      throw AgentException('este pedido passou a ser acompanhado por outra ligação');
    });
    final app = await openApp(hub);
    final chat = app.chats.newChat('p1');
    app.chats.send(chat, 'x');
    await pump(10);
    expect(chat.busy, true, reason: 'o pedido continua no PC');
    expect(hub.sent('chat.attach'), isEmpty, reason: 'sem watch, o attach tirava o pedido ao PC outra vez');
    running = false;
    await Future<void>.delayed(const Duration(milliseconds: 3200));
    await pump(10);
    expect(hub.sent('chat.attach'), isEmpty);
    expect(chat.busy, false);
    expect(chat.msgs.last.text, 'um dois');
    expect(chat.msgs.last.error, '');
  });

  test('o histórico pedido antes de o pedido de outro lado aparecer não entra a dobrar', () async {
    final hub = FakeHub();
    var running = false;
    hub.on('session.list', (p, _) => [
          {
            'id': 's9',
            'project': 'p1',
            'title': 'do PC',
            if (running) 'running': {'turn': 't9', 'prompt': 'trabalho do PC', 'by': ''}
          }
        ]);
    // O primeiro pedido do histórico fica pendurado; os seguintes respondem logo.
    final slow = Completer<dynamic>();
    final old = [
      {'role': 'user', 'text': 'antigo'},
      {'role': 'assistant', 'text': 'resposta antiga'}
    ];
    var asked = 0;
    hub.on('session.history', (p, _) => asked++ == 0 ? slow.future : old);
    hub.on('chat.attach', (p, emit) {
      emit(delta('parte 1'));
      return Completer<dynamic>().future;
    });
    final app = await openApp(hub);
    final chat = app.chats.forSession(app.session('s9')!);
    await app.chats.show(chat);
    await pump(10);
    expect(chat.loadingHistory, true);

    // Entretanto o PC começa um pedido: a app acompanha-o e lê ela o histórico.
    running = true;
    await app.refreshSessions('p1');
    await pump(10);
    expect(chat.busy, true);
    expect(chat.msgs.map((m) => m.text), ['antigo', 'resposta antiga', 'trabalho do PC', 'parte 1']);

    // O histórico pendurado chega agora: já está no ecrã, não entra outra vez.
    slow.complete(old);
    await pump(10);
    expect(chat.msgs.map((m) => m.text), ['antigo', 'resposta antiga', 'trabalho do PC', 'parte 1']);
    expect(chat.loadingHistory, false);
  });

  test('o histórico falha ao apanhar um pedido de outro lado: recarregar põe o que faltava por cima', () async {
    final hub = FakeHub();
    hub.on('session.list', (p, _) => [
          {
            'id': 's9',
            'project': 'p1',
            'title': 'do PC',
            'running': {'turn': 't9', 'prompt': 'trabalho do PC', 'by': ''}
          }
        ]);
    var fail = true;
    hub.on('session.history', (p, _) {
      if (fail) throw AgentException('sem rede');
      return [
        {'role': 'user', 'text': 'antigo'},
        {'role': 'assistant', 'text': 'resposta antiga'}
      ];
    });
    hub.on('chat.attach', (p, emit) {
      emit(delta('parte 1'));
      return Completer<dynamic>().future;
    });
    final app = await openApp(hub);
    final chat = app.chats.forSession(app.session('s9')!);
    await app.chats.show(chat);
    await pump(10);
    expect(chat.msgs.map((m) => m.text), ['trabalho do PC', 'parte 1']);
    expect(chat.historyRead, false);

    fail = false;
    chat.historyLoaded = false; // o que «Recarregar» faz
    await app.chats.loadHistory(chat);
    expect(chat.msgs.map((m) => m.text), ['antigo', 'resposta antiga', 'trabalho do PC', 'parte 1']);
    expect(chat.busy, true);
  });

  test('recarregar com a conversa parada vai buscar o histórico outra vez', () async {
    final hub = FakeHub();
    hub.on('session.list', (p, _) => [
          {'id': 's9', 'project': 'p1', 'title': 'x'}
        ]);
    var text = 'primeira versão';
    hub.on('session.history', (p, _) => [
          {'role': 'user', 'text': 'pergunta'},
          {'role': 'assistant', 'text': text}
        ]);
    final app = await openApp(hub);
    final chat = app.chats.forSession(app.session('s9')!);
    await app.chats.show(chat);
    await pump(10);
    expect(chat.msgs.last.text, 'primeira versão');
    expect(chat.historyRead, true);
    // Outro dispositivo fez entretanto um pedido que a app não viu.
    text = 'segunda versão';
    chat.historyLoaded = false;
    await app.chats.loadHistory(chat);
    expect(chat.msgs.map((m) => m.text), ['pergunta', 'segunda versão']);
  });

  test('pedido a correr feito noutro lado: acompanha com watch desde o início', () async {
    final hub = FakeHub();
    final running = {
      'id': 's9',
      'project': 'p1',
      'title': 'do PC',
      'running': {'turn': 't9', 'prompt': 'trabalho do PC', 'by': ''}
    };
    var done = false;
    hub.on('session.list', (p, _) => [done ? ({...running}..remove('running')) : running]);
    hub.on('session.history', (p, _) => [
          {'role': 'user', 'text': 'antigo'},
          {'role': 'assistant', 'text': 'resposta antiga'}
        ]);
    final go = Completer<void>();
    hub.on('chat.attach', (p, emit) async {
      emit({'type': 'compilot_session', 'session_id': 's9', 'turn': 't9'});
      emit(delta('parte 1'));
      await go.future;
      emit(delta(' parte 2'));
      done = true;
      return {
        'state': 'done',
        'result': {'session_id': 's9', 'text': 'parte 1 parte 2', 'is_error': false}
      };
    });
    final app = await openApp(hub);
    final chat = app.chats.forSession(app.session('s9')!);
    await app.chats.show(chat);
    await pump(10);
    expect(hub.sent('chat.attach').single, {'session': 's9', 'turn': 't9', 'from': 0, 'watch': true});
    expect(chat.busy, true);
    expect(chat.watching, true);
    expect(chat.msgs.map((m) => m.text), ['antigo', 'resposta antiga', 'trabalho do PC', 'parte 1']);
    go.complete();
    await pump(10);
    expect(chat.busy, false);
    expect(chat.msgs.last.text, 'parte 1 parte 2');
    // Não volta a acompanhar o mesmo pedido.
    await app.chats.show(chat);
    await pump();
    expect(hub.sent('chat.attach').length, 1);
  });

  test('hub sem attach.watch: não faz attach, espera e relê a conversa', () async {
    final hub = FakeHub();
    hub.on('hub.info', (p, _) => {'version': 'antigo'});
    var running = true;
    hub.on('session.list', (p, _) => [
          {
            'id': 's9',
            'project': 'p1',
            'title': 'do PC',
            if (running) 'running': {'turn': 't9', 'prompt': 'trabalho'}
          }
        ]);
    hub.on('session.history', (p, _) => running
        ? <dynamic>[]
        : [
            {'role': 'user', 'text': 'trabalho'},
            {'role': 'assistant', 'text': 'feito'}
          ]);
    final app = await openApp(hub);
    final chat = app.chats.forSession(app.session('s9')!);
    await app.chats.show(chat);
    await pump(10);
    expect(chat.busy, true);
    expect(chat.msgs.last.note, noteElsewhere);
    expect(hub.sent('chat.attach'), isEmpty, reason: 'num hub antigo o attach tirava o pedido ao PC');
    running = false;
    await Future<void>.delayed(const Duration(milliseconds: 3200));
    await pump(10);
    expect(chat.busy, false);
    expect(chat.msgs.map((m) => m.text), ['trabalho', 'feito']);
  });

  test('ferramentas e agentes entram na resposta pela ordem', () {
    final reply = ChatMsg.reply();
    final agents = AgentBook();
    void ev(Json e) => applyClaudeEvent(reply, e, agents);
    ev(delta('Vou ver. '));
    ev({
      'type': 'stream_event',
      'event': {
        'type': 'content_block_start',
        'content_block': {'type': 'tool_use', 'id': 't1', 'name': 'mcp__remote__read_file'}
      }
    });
    ev({
      'type': 'assistant',
      'message': {
        'content': [
          {'type': 'tool_use', 'id': 't1', 'name': 'mcp__remote__read_file', 'input': {'file_path': 'a/b.go'}},
          {'type': 'text', 'text': 'ignorado: o texto só vem dos deltas'},
          {'type': 'tool_use', 'id': 'a1', 'name': 'Task', 'input': {'description': 'Rever', 'subagent_type': 'Explore'}},
        ]
      }
    });
    ev({
      'type': 'assistant',
      'parent_tool_use_id': 'a1',
      'message': {
        'content': [
          {'type': 'tool_use', 'id': 'x', 'name': 'Grep', 'input': {'pattern': 'foo'}}
        ]
      }
    });
    ev({'type': 'system', 'subtype': 'task_notification', 'tool_use_id': 'a1', 'status': 'completed', 'summary': 'ok'});
    ev({'type': 'stream_event', 'event': {'type': 'message_start'}});
    ev(delta('Feito.'));

    expect(reply.parts.map((p) => p.runtimeType.toString()), ['TextPart', 'ToolPart', 'AgentPart', 'TextPart']);
    final tool = reply.parts[1] as ToolPart;
    expect('${tool.name} ${tool.detail}', 'read_file a/b.go');
    final a = agents.find('a1')!;
    expect([a.description, a.type, a.status, a.summary, a.tools.single.name], ['Rever', 'Explore', 'completed', 'ok', 'Grep']);
    expect(reply.text, 'Vou ver. Feito.');
  });

  test('datas do Go com 9 casas decimais são lidas', () {
    final t = parseTime('2026-12-20T10:11:12.123456789Z');
    expect(t, isNotNull);
    expect(t!.toUtc().toIso8601String(), '2026-12-20T10:11:12.123456Z');
    expect(parseTime('2026-12-20T10:11:12.123456789+01:00')!.toUtc().hour, 9);
    expect(parseTime('0001-01-01T00:00:00Z'), isNull);
    expect(parseTime('2026-12-20T10:11:12Z'), isNotNull);
  });
}
