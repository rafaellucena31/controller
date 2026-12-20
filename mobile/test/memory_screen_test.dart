// O módulo de memória no ecrã: os dois formatos (telemóvel e tablet) e os
// fluxos principais — hoje, por rever, procurar, lixo e as notas de um âmbito.
import 'dart:async';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/ui/memory/memory_screen.dart';
import 'package:flutter/material.dart';
import 'package:flutter_markdown_plus/flutter_markdown_plus.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';
import 'memory_helpers.dart';

void main() {
  testWidgets('sem memória no hub e sem ligação', (tester) async {
    final hub = FakeHub(); // memory.info → enabled:false
    await pumpMem(tester, hub, const MemoryScreen());
    expect(find.textContaining('Este hub não tem a memória ligada. Arranca o controller-hub com «--memory»'), findsOneWidget);

    hub.event('link.status', {'connected': false, 'target': 'teste'});
    await tester.pump();
    expect(find.text('Sem ligação ao hub.'), findsOneWidget);
  });

  testWidgets('tablet: lista ao lado e «Hoje» com o diário desde a meia-noite', (tester) async {
    final hub = memHub();
    hub.on('session.list', (p, _) => p['project'] == 'p1' ? [{'id': 's1', 'project': 'p1', 'title': 'Conversa A'}] : null);
    hub.on('memory.review.list', (p, _) => [proposalJson('a1', 'x'), proposalJson('a2', 'y')]);
    hub.on('memory.journal', (p, _) => [
          entryJson('e2', 'vpn', project: 'p1', author: 'extract', session: 's1'),
          entryJson('e1', 'docs', action: 'update', author: 'user', prev: noteJson('docs', body: 'antes')),
        ]);
    await pumpMem(tester, hub, const MemoryScreen(), size: tablet);

    // A lista das vistas, com o emblema de «Por rever», e os âmbitos.
    for (final t in ['Por rever', 'Procurar', 'Lixo', 'Assessment', 'Partilha', 'Memória externa', 'NOTAS', 'Outro']) {
      expect(find.text(t), findsOneWidget, reason: t);
    }
    expect(find.text('Empresa'), findsNWidgets(2)); // na lista e como âmbito da nota «docs»
    expect(find.text('2'), findsOneWidget);
    expect(find.text('Hoje'), findsNWidgets(2)); // na lista e no título da vista
    expect(find.text('Variáveis de ambiente'), findsNothing);

    // O diário: só desde a meia-noite local, em todos os âmbitos (sem a chave project).
    final sent = hub.sent('memory.journal').single;
    expect(sent.keys, ['since']);
    final now = DateTime.now();
    expect(DateTime.parse(sent['since'] as String).toLocal(), DateTime(now.year, now.month, now.day));

    expect(find.text('Memória automática ligada: 3 de 150 leituras hoje · 1 nota gravada sozinha.'), findsOneWidget);
    expect(find.text('2 propostas à espera de aprovação.'), findsOneWidget);
    expect(find.text('vpn'), findsOneWidget);
    expect(find.textContaining('memória automática · «Conversa A»'), findsOneWidget);
    expect(find.textContaining(' · tu'), findsOneWidget);
    expect(find.text('Criada'), findsOneWidget);
    expect(find.text('Alterada'), findsOneWidget);
    // Só a nota que a memória automática gravou sozinha tem «Desfazer».
    expect(find.text('Desfazer'), findsOneWidget);

    // «Ver Por rever» troca a vista ao lado, sem abrir página nova.
    await tapOn(tester, find.text('Ver «Por rever»'));
    expect(find.text('As propostas que ficaram nesta lista só entram na memória com a tua aprovação.'), findsOneWidget);
    expect(find.byType(BackButton), findsNothing);
  });

  testWidgets('tablet: desfazer uma nota gravada sozinha manda-a para o lixo', (tester) async {
    final hub = memHub();
    hub.on('memory.journal', (p, _) => [entryJson('e2', 'vpn', project: 'p1', author: 'extract', version: 'v9')]);
    hub.on('memory.delete', (p, _) => {'deleted': 'vpn'});
    await pumpMem(tester, hub, const MemoryScreen(), size: tablet);
    await tapOn(tester, find.text('Desfazer'));
    expect(find.text('Desfazer a criação de «vpn»?'), findsOneWidget);
    await tapOn(tester, find.widgetWithText(FilledButton, 'Desfazer'));
    expect(hub.sent('memory.delete').single, {'project': 'p1', 'name': 'vpn', 'version': 'v9'});
    expect(hub.sent('memory.journal').length, 2); // recarregou depois da ação
  });

  testWidgets('telemóvel: a lista é o primeiro ecrã; aceitar e rejeitar em «Por rever»', (tester) async {
    final hub = memHub();
    var pending = [
      proposalJson('a1', 'acessos', project: 'p1', flags: ['secret'], reason: 'ficou dito', confidence: 'high', quote: 'a password é x'),
      proposalJson('a2', 'regras', flags: ['guest']),
    ];
    hub.on('memory.review.list', (p, _) => pending);
    hub.on('memory.review.accept', (p, _) {
      pending = pending.where((x) => x['id'] != p['id']).toList();
      return {'id': p['id'], 'status': 'accepted'};
    });
    hub.on('memory.review.reject', (p, _) {
      pending = pending.where((x) => x['id'] != p['id']).toList();
      return {'id': p['id'], 'status': 'rejected'};
    });
    final app = await pumpMem(tester, hub, const MemoryScreen());

    expect(find.text('Memória'), findsOneWidget);
    expect(find.text('Hoje'), findsOneWidget);
    expect(find.text('2'), findsOneWidget);
    expect(hub.sent('memory.journal'), isEmpty); // nenhuma vista aberta ainda

    await tapOn(tester, find.text('Por rever'));
    expect(find.byType(BackButton), findsOneWidget); // abriu por cima, com a sua barra
    expect(find.text('acessos'), findsOneWidget);
    expect(find.text('Nova'), findsNWidgets(2));
    expect(find.text('Parece ter um segredo (password, chave ou token). Guarda só onde ele está.'), findsOneWidget);
    expect(find.text('Motivo: ficou dito'), findsOneWidget);
    expect(find.text('confiança alta'), findsOneWidget);
    expect(find.text('a password é x'), findsOneWidget);
    expect(find.textContaining('«Aceitar todas» deixa de fora as propostas de convidados'), findsOneWidget);
    // Só uma proposta entra em «Aceitar todas»: o botão não aparece.
    expect(find.textContaining('Aceitar todas ('), findsNothing);

    await tapOn(tester, find.widgetWithText(FilledButton, 'Aceitar'));
    expect(hub.sent('memory.review.accept').single, {'id': 'a1'});
    expect(find.text('acessos'), findsNothing);
    expect(app.pendingReviews, 1);

    await tapOn(tester, find.widgetWithText(OutlinedButton, 'Rejeitar'));
    expect(find.text('Porque não? (opcional)'), findsOneWidget);
    await tester.enterText(find.byType(TextField), ' já existe ');
    await tapOn(tester, find.widgetWithText(FilledButton, 'Rejeitar'));
    expect(hub.sent('memory.review.reject').single, {'id': 'a2', 'why': 'já existe'});
    expect(find.text('Nada à espera.'), findsOneWidget);
    expect(app.pendingReviews, 0);
  });

  testWidgets('initialView review abre logo em «Por rever» (telemóvel)', (tester) async {
    final hub = memHub();
    hub.on('memory.review.list', (p, _) => [proposalJson('a1', 'acessos')]);
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    expect(find.byType(BackButton), findsOneWidget);
    expect(find.text('acessos'), findsOneWidget);
    await tester.pageBack();
    await tester.pumpAndSettle();
    expect(find.text('Memória'), findsOneWidget); // por baixo está a lista das vistas
  });

  testWidgets('initialView review abre logo em «Por rever» (tablet)', (tester) async {
    final hub = memHub();
    hub.on('memory.review.list', (p, _) => [proposalJson('a1', 'acessos')]);
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'), size: tablet);
    expect(find.text('acessos'), findsOneWidget);
    expect(find.text('Por rever'), findsNWidgets(2));
    expect(hub.sent('memory.journal'), isEmpty); // não passou por «Hoje»
  });

  testWidgets('«Aceitar todas» confirma quando há segredos e mostra o que falhou', (tester) async {
    final hub = memHub();
    hub.on('memory.review.list', (p, _) => [
          proposalJson('a1', 'um', flags: ['secret']),
          proposalJson('a2', 'dois'),
          proposalJson('a3', 'tres', action: 'delete'),
        ]);
    hub.on('memory.review.acceptAll', (p, _) => {
          'accepted': 2,
          'failed': {'a3': 'a nota não existe'}
        });
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'), size: tablet);
    expect(find.text('Apagar'), findsOneWidget); // a etiqueta da proposta de remoção
    expect(find.widgetWithText(OutlinedButton, 'Editar'), findsNWidgets(2)); // uma remoção não se edita

    await tapOn(tester, find.text('Aceitar todas (3)'));
    expect(find.text('1 proposta(s) parecem ter um segredo. Aceitar todas na mesma?'), findsOneWidget);
    expect(hub.sent('memory.review.acceptAll'), isEmpty);
    await tapOn(tester, find.widgetWithText(FilledButton, 'Aceitar todas'));
    expect(hub.sent('memory.review.acceptAll').length, 1);
    expect(find.text('2 aceite(s); 1 falharam: a nota não existe'), findsOneWidget);
  });

  testWidgets('editar uma proposta nova pode mudar o âmbito', (tester) async {
    final hub = memHub();
    hub.on('memory.review.list', (p, _) => [proposalJson('a1', 'acessos', project: 'p1')]);
    hub.on('memory.review.edit', (p, _) => proposalJson('a1', 'acessos'));
    await pumpMem(tester, hub, const MemoryScreen(initialView: 'review'));
    await tapOn(tester, find.widgetWithText(OutlinedButton, 'Editar'));
    expect(find.text('Onde'), findsOneWidget);
    expect(find.text('Nunca guardes passwords nem chaves: escreve só onde elas estão.'), findsOneWidget);
    await tester.enterText(find.widgetWithText(TextField, 'Nome'), 'Acessos-VPN');
    await tester.pump();
    await tester.tap(find.text('Projeto').last); // o âmbito escolhido
    await tester.pumpAndSettle();
    await tester.tap(find.text('Empresa').last);
    await tester.pumpAndSettle();
    await tapOn(tester, find.widgetWithText(FilledButton, 'Guardar'));
    expect(hub.sent('memory.review.edit').single, {
      'id': 'a1',
      'project': '',
      'note': {'name': 'acessos-vpn', 'description': 'Uma nota', 'type': 'project', 'body': 'Texto da proposta'},
    });
    expect(find.text('Onde'), findsNothing); // o formulário fechou
  });

  testWidgets('lixo: nome ocupado pede outro, já preenchido com «-antiga»', (tester) async {
    final hub = memHub();
    hub.on('memory.trash', (p, _) => [
          entryJson('e9', 'docs', action: 'delete', project: 'p1', author: 'user', version: null,
              prev: noteJson('docs', description: 'Onde estão os docs', body: '# Docs\n\ntexto')),
        ]);
    hub.on('memory.restore', (p, _) {
      if (p['name'] == null) throw AgentException('já existe uma nota com esse nome');
      return noteJson(p['name'] as String);
    });
    await pumpMem(tester, hub, const MemoryScreen());
    await tapOn(tester, find.text('Lixo'));
    expect(find.text('Notas apagadas. Recuperar volta a gravá-las tal como estavam.'), findsOneWidget);
    expect(find.text('Onde estão os docs'), findsOneWidget);

    await tapOn(tester, find.text('ver'));
    expect(find.byType(MarkdownBody), findsOneWidget); // as notas próprias são Markdown
    await tester.pageBack();
    await tester.pumpAndSettle();

    await tapOn(tester, find.widgetWithText(OutlinedButton, 'Recuperar'));
    expect(find.text('Já há uma nota «docs» em Projeto. Recuperar com outro nome:'), findsOneWidget);
    expect(find.widgetWithText(TextField, 'docs-antiga'), findsOneWidget);
    await tapOn(tester, find.widgetWithText(FilledButton, 'Recuperar'));
    expect(hub.sent('memory.restore'), [
      {'id': 'e9'},
      {'id': 'e9', 'name': 'docs-antiga'}
    ]);
    expect(hub.sent('memory.trash').length, 2);
  });

  testWidgets('procurar: abre a nota no seu âmbito', (tester) async {
    final hub = memHub();
    hub.on('memory.search', (p, _) => [
          {'project': 'p1', 'note': noteJson('docs', description: 'Onde estão', body: 'b', version: 'v1')},
          {
            'project': 'p1',
            'note': {'name': '', 'description': '', 'type': ''},
            'session': {'session': 's1', 'project': 'p1', 'title': 'Conversa A', 'engine': 'claude', 'updated': goTime, 'read': 0, 'summary': 'Falou-se dos docs'}
          },
        ]);
    hub.on('memory.list', (p, _) => [noteJson('docs', description: 'Onde estão', version: 'v1')]);
    hub.on('memory.read', (p, _) => noteJson('docs', description: 'Onde estão', body: 'O **corpo** da nota', version: 'v1'));
    await pumpMem(tester, hub, const MemoryScreen(), size: tablet);
    await tapOn(tester, find.text('Procurar'));
    expect(find.textContaining('nas cópias locais das memórias externas'), findsOneWidget);
    await tester.enterText(find.byType(TextField), 'docs 119');
    await tester.pump();
    await tapOn(tester, find.widgetWithText(FilledButton, 'Procurar'));
    expect(hub.sent('memory.search').single, {'query': 'docs 119', 'sessions': true, 'external': true});
    expect(find.text('Falou-se dos docs'), findsOneWidget);
    expect(find.text('Conversa'), findsOneWidget);

    await tapOn(tester, find.text('Onde estão'));
    // Passou para o projeto e abriu a nota (num ecrã largo, numa janela).
    expect(hub.sent('memory.list').single, {'project': 'p1'});
    expect(hub.sent('memory.read').single, {'project': 'p1', 'name': 'docs'});
    expect(find.byType(Dialog), findsOneWidget);
    expect(find.byType(MarkdownBody), findsOneWidget);
    expect(find.text('Pedir correção'), findsOneWidget);
  });

  testWidgets('notas de um projeto: nova, abrir, editar e apagar', (tester) async {
    final hub = memHub();
    var notes = <Json>[noteJson('docs', description: 'Onde estão', version: 'v1')];
    hub.on('memory.list', (p, _) => notes);
    hub.on('memory.read', (p, _) => noteJson('docs', description: 'Onde estão', body: 'corpo', version: 'v1'));
    hub.on('memory.write', (p, _) {
      final n = asJson(p['note']);
      if (p['version'] == null) notes = [...notes, {...n, 'version': 'n1'}];
      return {...n, 'version': 'v2'};
    });
    hub.on('memory.delete', (p, _) {
      notes = notes.where((n) => n['name'] != p['name']).toList();
      return {'deleted': p['name']};
    });
    hub.on('project.setMemory', (p, _) => {'memory_from': p['memory_from']});
    final app = await pumpMem(tester, hub, const MemoryScreen());
    await tapOn(tester, find.text('Projeto'));
    expect(find.text('Notas deste projeto: as conversas dele leem-nas e escrevem-nas.'), findsOneWidget);
    expect(hub.sent('memory.list').single, {'project': 'p1'});

    // «Lê também a memória de»: grava logo.
    await tapOn(tester, find.text('Outro'));
    expect(hub.sent('project.setMemory').single, {'project': 'p1', 'memory_from': ['p2']});
    expect(app.project('p1')!.memoryFrom, ['p2']);

    // Nova nota: sem versão.
    await tapOn(tester, find.text('+ Nova nota'));
    expect(tester.widget<FilledButton>(find.widgetWithText(FilledButton, 'Guardar')).onPressed, isNull);
    await tester.enterText(find.widgetWithText(TextField, 'Nome'), 'vpn');
    await tester.enterText(find.widgetWithText(TextField, 'Descrição (uma linha, até 150 caracteres)'), 'Como ligar');
    await tester.enterText(find.widgetWithText(TextField, 'Texto'), 'passos');
    await tester.pump();
    await tapOn(tester, find.widgetWithText(FilledButton, 'Guardar'));
    expect(hub.sent('memory.write').single, {
      'project': 'p1',
      'note': {'name': 'vpn', 'description': 'Como ligar', 'type': 'project', 'body': 'passos'}
    });
    expect(find.text('vpn'), findsOneWidget);

    // Abrir, editar (com a versão lida) e apagar (com a versão lida).
    await tapOn(tester, find.text('docs'));
    expect(find.text('corpo'), findsOneWidget);
    await tapOn(tester, find.widgetWithText(OutlinedButton, 'Editar'));
    expect(tester.widget<TextField>(find.widgetWithText(TextField, 'Nome')).enabled, false);
    await tester.enterText(find.widgetWithText(TextField, 'Texto'), 'corpo novo');
    await tapOn(tester, find.widgetWithText(FilledButton, 'Guardar'));
    expect(hub.sent('memory.write').last, {
      'project': 'p1',
      'note': {'name': 'docs', 'description': 'Onde estão', 'type': 'project', 'body': 'corpo novo'},
      'version': 'v1'
    });

    await tapOn(tester, find.widgetWithText(OutlinedButton, 'Apagar'));
    expect(find.text('Apagar a nota «docs»?'), findsOneWidget);
    expect(find.text('Fica no lixo e pode ser recuperada.'), findsOneWidget);
    await tapOn(tester, find.widgetWithText(FilledButton, 'Apagar'));
    expect(hub.sent('memory.delete').single, {'project': 'p1', 'name': 'docs', 'version': 'v1'});
    expect(find.text('docs'), findsNothing);
    expect(find.text('vpn'), findsOneWidget);
  });

  testWidgets('a empresa não tem ligações nem «Por conversa»; gravar que falha deixa o formulário aberto', (tester) async {
    final hub = memHub();
    hub.on('memory.write', (p, _) => throw AgentException('já existe uma nota com esse nome'));
    await pumpMem(tester, hub, const MemoryScreen());
    await tapOn(tester, find.text('Empresa'));
    expect(hub.sent('memory.list').single, {'project': ''});
    expect(find.textContaining('Notas da empresa: todos os projetos desta instância as leem.'), findsOneWidget);
    expect(find.text('Ainda não há notas aqui.'), findsOneWidget);
    expect(find.text('Por conversa'), findsNothing);
    expect(find.text('Lê também a memória de:'), findsNothing);

    await tapOn(tester, find.text('+ Nova nota'));
    await tester.enterText(find.widgetWithText(TextField, 'Nome'), 'docs');
    await tester.enterText(find.widgetWithText(TextField, 'Descrição (uma linha, até 150 caracteres)'), 'd');
    await tester.pump();
    await tapOn(tester, find.widgetWithText(FilledButton, 'Guardar'));
    expect(find.text('já existe uma nota com esse nome'), findsOneWidget);
    expect(find.widgetWithText(TextField, 'Nome'), findsOneWidget);
  });

  testWidgets('pedir correção: o modelo propõe e a app aplica com a versão base', (tester) async {
    final hub = memHub();
    hub.on('memory.list', (p, _) => [noteJson('docs', version: 'v1')]);
    hub.on('memory.read', (p, _) => noteJson('docs', body: 'pasta C:\\docs', version: 'v1'));
    final answer = Completer<Json>();
    hub.on('memory.correct', (p, _) => answer.future);
    hub.on('memory.write', (p, _) => noteJson('docs', version: 'v2'));
    await pumpMem(tester, hub, const MemoryScreen());
    await tapOn(tester, find.text('Projeto'));
    await tapOn(tester, find.text('docs'));
    await tapOn(tester, find.text('Pedir correção'));
    await tester.enterText(find.widgetWithText(TextField, 'O que está errado ou mudou?'), 'a pasta mudou');
    await tester.pump();
    await tester.tap(find.widgetWithText(FilledButton, 'Pedir correção'));
    await tester.pump();
    // À espera do modelo (pode levar minutos): diz o que se passa e não desiste.
    expect(find.text('O modelo está a corrigir a nota (pode levar um minuto)…'), findsOneWidget);
    await tester.pump(const Duration(minutes: 3));
    expect(find.text('A corrigir…'), findsOneWidget);
    expect(hub.sent('memory.correct').single,
        {'project': 'p1', 'name': 'docs', 'version': 'v1', 'instruction': 'a pasta mudou'});

    answer.complete({
      'action': 'update',
      'note': noteJson('docs', body: 'pasta D:\\docs'),
      'reason': 'A pasta passou para D:',
      'base': 'v1',
      'engine': 'claude'
    });
    await tester.pumpAndSettle();
    expect(find.textContaining('A pasta passou para D:'), findsOneWidget);
    expect(find.text('- pasta C:\\docs'), findsOneWidget);
    expect(find.text('+ pasta D:\\docs'), findsOneWidget);
    await tapOn(tester, find.widgetWithText(FilledButton, 'Aplicar'));
    expect(hub.sent('memory.write').single, {
      'project': 'p1',
      'note': {'name': 'docs', 'description': 'Uma nota', 'type': 'project', 'body': 'pasta D:\\docs'},
      'version': 'v1'
    });
    expect(hub.sent('memory.read').length, 2); // a nota aberta foi relida
  });

  testWidgets('por conversa: «Ler agora» lê uma de cada vez e mostra o erro na conversa', (tester) async {
    final hub = memHub();
    hub.on('session.list', (p, _) => p['project'] == 'p1'
        ? [
            {'id': 's1', 'project': 'p1', 'title': 'Conversa A', 'updated': goTime},
            {'id': 's2', 'project': 'p1', 'title': 'Conversa B', 'updated': goTime},
          ]
        : null);
    hub.on('memory.sessions', (p, _) => [
          {'session': 's1', 'project': 'p1', 'title': 'Conversa A', 'engine': 'claude', 'updated': goTime, 'read': 0, 'baseline': 12},
          {'session': 's2', 'project': 'p1', 'title': 'Conversa B', 'engine': 'codex', 'updated': goTime, 'read': 0, 'summary': 'Resumo B', 'failures': 1, 'last_error': 'limite', 'last_run': goTime},
        ]);
    final reading = Completer<Json>();
    hub.on('memory.extract.run', (p, _) => reading.future);
    hub.on('memory.journal', (p, _) => [entryJson('e1', 'docs', project: 'p1', session: 's1')]);
    await pumpMem(tester, hub, const MemoryScreen());
    await tapOn(tester, find.text('Projeto'));
    await tapOn(tester, find.text('Por conversa'));
    expect(hub.sent('memory.sessions').single, {'project': 'p1'});
    expect(find.textContaining('12 mensagens anteriores à memória automática'), findsOneWidget);
    expect(find.text('Resumo B'), findsOneWidget);
    expect(find.text('A última leitura falhou: limite'), findsOneWidget);

    await tester.tap(find.widgetWithText(OutlinedButton, 'Ler agora').first);
    await tester.pump();
    expect(find.text('A ler…'), findsOneWidget);
    expect(hub.sent('memory.extract.run').single, {'session': 's1'});
    // A outra conversa espera a vez; o resto continua a funcionar.
    expect(tester.widget<OutlinedButton>(find.widgetWithText(OutlinedButton, 'Ler agora')).onPressed, isNull);
    await tester.tap(find.text('o que mudou').first);
    await tester.pump();
    await tester.pump(const Duration(seconds: 1));
    expect(hub.sent('memory.journal').last, {'session': 's1'});
    expect(find.text('O que mudou · Conversa A'), findsOneWidget);
    await tester.pageBack();
    await tester.pump();
    await tester.pump(const Duration(seconds: 1));

    reading.completeError(AgentException('chegou ao limite diário de leituras (muda-o nas Definições)'));
    await tester.pumpAndSettle();
    expect(find.text('chegou ao limite diário de leituras (muda-o nas Definições)'), findsOneWidget);
    expect(find.text('A ler…'), findsNothing);
  });

  for (final size in [phone, tablet]) {
    testWidgets('nada transborda a ${size.width.round()} px com textos compridos', (tester) async {
      const long = 'uma-nota-com-um-nome-mesmo-muito-comprido-que-nao-cabe-numa-linha-so';
      final hub = memHub();
      hub.on('project.list', (p, _) => [
            {'id': 'p1', 'name': 'Um projeto com um nome tão comprido que tem de partir ou cortar na lista'},
          ]);
      hub.on('memory.review.list', (p, _) => [
            proposalJson('a1', long,
                project: 'p1',
                flags: ['connector', 'secret', 'no-quote', 'reread', 'past', 'guest'],
                reason: 'Um motivo comprido ' * 12,
                quote: 'Uma citação comprida ' * 12,
                confidence: 'medium'),
          ]);
      hub.on('memory.journal', (p, _) => [
            entryJson('e1', long, project: 'p1', author: 'extract', autoAccepted: 'extract', session: 'fork-123'),
          ]);
      await pumpMem(tester, hub, const MemoryScreen(), size: size);
      if (size == phone) {
        await tapOn(tester, find.text('Hoje'));
        expect(find.text(long), findsOneWidget);
        expect(find.text('aceite sozinha'), findsOneWidget);
        expect(find.textContaining('«fork»'), findsOneWidget);
        await tester.pageBack();
        await tester.pumpAndSettle();
      } else {
        expect(find.text(long), findsOneWidget);
      }
      await tapOn(tester, find.text('Por rever'));
      expect(find.text(long), findsOneWidget);
      expect(find.text('Leu memória externa'), findsOneWidget);
      // Alvos de toque com pelo menos 44 px de altura.
      for (final b in [find.widgetWithText(FilledButton, 'Aceitar'), find.widgetWithText(TextButton, 'ver texto')]) {
        await bringUp(tester, b);
        expect(tester.getSize(b).height, greaterThanOrEqualTo(44.0));
      }
      expect(tester.takeException(), isNull);
    });
  }
}
