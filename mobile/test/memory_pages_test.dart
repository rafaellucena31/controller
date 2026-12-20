// As outras entradas do módulo de memória: memória automática, relay das
// memórias, a folha «Ler também a memória de», partilha, memória externa e o
// assessment (só de leitura).
import 'dart:async';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/core/agent_client.dart';
import 'package:compilot_mobile/state/chat_store.dart';
import 'package:compilot_mobile/ui/common.dart';
import 'package:compilot_mobile/ui/memory/memory_auto_page.dart';
import 'package:compilot_mobile/ui/memory/memory_links.dart';
import 'package:compilot_mobile/ui/memory/memory_relay_page.dart';
import 'package:compilot_mobile/ui/memory/memory_screen.dart';
import 'package:flutter/material.dart';
import 'package:flutter_markdown_plus/flutter_markdown_plus.dart';
import 'package:flutter_test/flutter_test.dart';

import 'memory_helpers.dart';

/// Um botão que abre [open], para testar páginas e folhas que se abrem por cima.
Widget opener(Future<void> Function(BuildContext context) open) => Builder(
      builder: (context) => Center(child: TextButton(onPressed: () => open(context), child: const Text('abrir-teste'))),
    );

void main() {
  group('memória automática', () {
    testWidgets('guardar manda a configuração inteira', (tester) async {
      final hub = memHub();
      hub.on('memory.config.set', (p, _) => extractInfoJson(config: p));
      await pumpMem(tester, hub, const MemoryAutoPage());
      expect(find.text('Ligada nesta instância'), findsOneWidget);
      expect(find.text('Leituras por dia (no máximo)'), findsOneWidget);
      expect(find.text('Só o Claude'), findsOneWidget);
      expect(find.text('N: uso do Claude (%)'), findsNothing); // só com o motor «auto»
      expect(find.text('Codex · Todos os dias'), findsNothing);
      // Nada mudou: não há o que guardar.
      expect(tester.widget<TextButton>(find.widgetWithText(TextButton, 'Guardar')).onPressed, isNull);

      await tester.enterText(find.widgetWithText(TextField, 'Leituras por dia (no máximo)'), '40');
      await tester.pump();
      await tapOn(tester, find.text('Aceitar sozinho o que a memória automática propõe'));
      await tapOn(tester, find.widgetWithText(FilledButton, 'Guardar'));
      expect(hub.sent('memory.config.set').single, {
        'enabled': true,
        'engine': 'claude',
        'threshold': 90,
        'claude_model': 'sonnet',
        'claude_effort': 'medium',
        'codex_model': 'gpt-6.2-sol',
        'codex_effort': 'medium',
        'past_claude_model': 'sonnet',
        'past_claude_effort': 'low',
        'past_codex_model': 'gpt-6.2-sol',
        'past_codex_effort': 'low',
        'daily': 40,
        'auto_accept_connector': false,
        'auto_accept_extract': true,
      });
      expect(find.text('Guardado no hub.'), findsOneWidget);
    });

    testWidgets('hub sem --memory-extract: tudo desligado, com o aviso; o erro de guardar leva o prefixo', (tester) async {
      final hub = memHub();
      hub.on('memory.config.get', (p, _) => extractInfoJson(allowed: false, enabled: false));
      hub.on('memory.config.set',
          (p, _) => throw AgentException('este hub não permite a memória automática (arranque-o com --memory-extract)'));
      await pumpMem(tester, hub, const MemoryAutoPage());
      expect(find.text('O hub não permite a memória automática: arranca o controller-hub com «--memory-extract».'), findsOneWidget);
      expect(tester.widget<TextField>(find.widgetWithText(TextField, 'Leituras por dia (no máximo)')).enabled, false);
      expect(find.text('Aceitar sozinho o que a memória automática propõe'), findsNothing);
      expect(find.text('Processar conversas anteriores…'), findsNothing);
      // A aprovação das conversas que leram memória externa não depende do --memory-extract.
      await tapOn(tester, find.text('Aceitar sozinho o que vem de conversas que leram memória externa'));
      await tapOn(tester, find.widgetWithText(FilledButton, 'Guardar'));
      expect(hub.sent('memory.config.set').single['auto_accept_connector'], true);
      expect(find.text('Memória automática: este hub não permite a memória automática (arranque-o com --memory-extract)'),
          findsOneWidget);
    });

    testWidgets('hub sem memória automática', (tester) async {
      final hub = memHub();
      hub.on('memory.config.get', (p, _) => throw AgentException('método desconhecido: "memory.config.get"'));
      await pumpMem(tester, hub, const MemoryAutoPage());
      expect(find.text('O hub não tem a memória automática: tem de correr com --memory e --memory-extract.'), findsOneWidget);
    });

    testWidgets('conversas anteriores: estimativa, começar, progresso e parar', (tester) async {
      final hub = memHub();
      Json status = idleBackfill;
      hub.on('memory.backfill.status', (p, _) => status);
      hub.on('memory.backfill.estimate',
          (p, _) => {'conversations': 4, 'kb': 2048, 'chunks': 9, 'engines': ['claude'], 'models': ['claude sonnet low']});
      hub.on('memory.backfill.start', (p, _) {
        status = {'instance': 'als', 'running': true, 'conversations': 4, 'done': 1, 'chunks': 9, 'chunks_done': 2, 'current': 'Conversa A'};
        return status;
      });
      hub.on('memory.backfill.stop', (p, _) {
        status = {'instance': 'als', 'running': false, 'stopped': true, 'conversations': 4, 'done': 1, 'chunks': 9, 'chunks_done': 2, 'finished': goTime};
        return status;
      });
      await pumpMem(tester, hub, const MemoryAutoPage());
      await tapOn(tester, find.text('Processar conversas anteriores…'));
      expect(
          find.text('4 conversas, 2,0 MB de texto, 9 leituras, com claude sonnet low. '
              'Usa a conta do Claude e não conta para o limite diário. Tudo vai para «Por rever».'),
          findsOneWidget);
      await tapOn(tester, find.widgetWithText(FilledButton, 'Começar'));
      expect(find.text('Conversas anteriores: 2 de 9 bocados · 1 de 4 conversas · a ler «Conversa A»'), findsOneWidget);
      // Enquanto corre, pergunta pelo estado de 3 em 3 segundos.
      final before = hub.sent('memory.backfill.status').length;
      await tester.pump(const Duration(seconds: 3));
      await tester.pump();
      expect(hub.sent('memory.backfill.status').length, before + 1);

      await tapOn(tester, find.widgetWithText(OutlinedButton, 'Parar'));
      expect(find.text('Parado a meio (2 de 9 bocados). Começar de novo continua onde ficou.'), findsOneWidget);
      // Parado: deixa de perguntar.
      final after = hub.sent('memory.backfill.status').length;
      await tester.pump(const Duration(seconds: 10));
      expect(hub.sent('memory.backfill.status').length, after);
    });
  });

  group('relay das memórias', () {
    Json relay({int pending = 0, int connectors = 1, String url = 'https://relay.exemplo'}) =>
        {'unreadable': false, 'pending': pending, 'url': url, 'pin': '', 'hasToken': true, 'own': true, 'rooms': true, 'connectors': connectors};

    testWidgets('guardar: pré-visualização, confirmação quando há conectores a mudar, e a revisão', (tester) async {
      final hub = memHub();
      hub.on('memory.relay.get', (p, _) => relay());
      hub.on('memory.relay.set', (p, _) => p['preview'] == true ? {'moving': 2, 'revision': 'r7'} : relay(url: p['url'] as String));
      await pumpMem(tester, hub, const MemoryRelayPage());
      expect(find.text('Relay das memórias'), findsOneWidget);
      expect(find.textContaining('próprio', findRichText: true), findsOneWidget);
      expect(find.text('Deixa vazio para manter o token atual'), findsOneWidget);

      await tester.enterText(find.widgetWithText(TextField, 'Endereço do relay'), ' wss://novo.exemplo ');
      await tester.enterText(find.widgetWithText(TextField, 'Token do relay'), 'tok');
      await tester.pump();
      await tapBusy(tester, find.widgetWithText(FilledButton, 'Guardar'));
      // Primeiro só a pré-visualização; o hub ainda não mudou nada.
      expect(hub.sent('memory.relay.set').single, {'url': 'wss://novo.exemplo', 'pin': '', 'token': 'tok', 'preview': true});
      expect(find.text('Mudar para wss://novo.exemplo?'), findsOneWidget);
      expect(find.textContaining('2 conectores vão mudar de endereço ou de pin neste hub.'), findsOneWidget);
      await tapBusy(tester, find.widgetWithText(FilledButton, 'Mudar'));
      await tester.pumpAndSettle();
      expect(hub.sent('memory.relay.set').last, {'url': 'wss://novo.exemplo', 'pin': '', 'token': 'tok', 'revision': 'r7'});
      expect(find.text('Guardado. O hub vai voltar a publicar as memórias.'), findsOneWidget);
      // O token escrito não fica no campo.
      expect(tester.widget<TextField>(find.widgetWithText(TextField, 'Token do relay')).controller!.text, '');
    });

    testWidgets('cancelar a confirmação não grava', (tester) async {
      final hub = memHub();
      hub.on('memory.relay.get', (p, _) => relay());
      hub.on('memory.relay.set', (p, _) => {'moving': 1, 'revision': 'r1'});
      await pumpMem(tester, hub, const MemoryRelayPage());
      await tapBusy(tester, find.text('Usar o relay das salas'));
      expect(hub.sent('memory.relay.set').single, {'url': '', 'preview': true});
      expect(find.text('Mudar para o relay das salas?'), findsOneWidget);
      expect(find.textContaining('1 conector vai mudar'), findsOneWidget);
      await tapBusy(tester, find.text('Cancelar'));
      await tester.pumpAndSettle();
      expect(hub.sent('memory.relay.set').length, 1);
      expect(tester.widget<FilledButton>(find.widgetWithText(FilledButton, 'Guardar')).onPressed, isNotNull);
    });

    testWidgets('atualizar um link: reescreve aqui e copia; o segredo não vai ao hub', (tester) async {
      final id = 'ab' * 16;
      final secret = 'S' * 43;
      final hub = memHub();
      hub.on('memory.relay.get', (p, _) => relay());
      hub.on('memory.conn.list', (p, _) => [
            {'id': id, 'name': 'Equipa', 'relay': 'https://relay.exemplo', 'pin': 'c' * 64, 'state': 'published'}
          ]);
      final copied = captureClipboard(tester);
      await pumpMem(tester, hub, const MemoryRelayPage());
      expect(find.text('Atualizar um link'), findsOneWidget);
      await tester.enterText(find.widgetWithText(TextField, 'Link original'), 'https://velho.exemplo/m/$id#$secret');
      await tester.pump();
      await tapOn(tester, find.text('Copiar link atualizado'));
      expect(copied.single, 'https://relay.exemplo/m/$id#$secret&pin=${'c' * 64}');
      await bringUp(tester, find.textContaining('Link copiado. O segredo foi mantido sem verificação.'));
      expect(tester.widget<TextField>(find.widgetWithText(TextField, 'Link original')).controller!.text, '');
      for (final c in hub.calls) {
        expect('${c.$2}'.contains(secret), false, reason: c.$1);
      }

      await tester.enterText(find.widgetWithText(TextField, 'Link original'), 'https://velho.exemplo/m/$id');
      await tester.pump();
      await tapOn(tester, find.text('Copiar link atualizado'));
      await bringUp(tester, find.text('Cola o link original completo, incluindo o segredo a seguir ao #.'));
      expect(copied.length, 1);
    });

    testWidgets('limpezas por confirmar: pergunta de 15 em 15 segundos até acabarem', (tester) async {
      final hub = memHub();
      var pending = 2;
      hub.on('memory.relay.get', (p, _) => relay(pending: pending, connectors: 0));
      await pumpMem(tester, hub, const MemoryRelayPage());
      expect(find.text('Há 2 limpezas por confirmar no relay anterior.'), findsOneWidget);
      expect(find.text('Atualizar um link'), findsNothing); // sem conectores
      pending = 1;
      await tester.pump(const Duration(seconds: 15));
      await tester.pump();
      expect(find.text('Há uma limpeza por confirmar no relay anterior.'), findsOneWidget);
      pending = 0;
      await tester.pump(const Duration(seconds: 15));
      await tester.pump();
      expect(find.textContaining('por confirmar no relay anterior'), findsNothing);
      final n = hub.sent('memory.relay.get').length;
      await tester.pump(const Duration(seconds: 60));
      expect(hub.sent('memory.relay.get').length, n);
    });
  });

  group('ler também a memória de', () {
    testWidgets('conversa nova: a escolha fica na conversa e não vai ao hub', (tester) async {
      final hub = memHub();
      hub.on('project.list', (p, _) => [
            {'id': 'p1', 'name': 'Projeto', 'memory_from': ['p2']},
            {'id': 'p2', 'name': 'Outro'},
            {'id': 'p3', 'name': 'Terceiro'},
          ]);
      late final Chat chat;
      final app = await pumpMem(tester, hub, opener((c) => showMemoryLinksSheet(c, chat: chat)));
      chat = app.chats.newChat('p1');
      var touched = 0;
      chat.addListener(() => touched++);
      await tapOn(tester, find.text('abrir-teste'));
      expect(find.text('Ler também a memória de'), findsOneWidget);
      expect(find.text('Projeto'), findsNothing); // só os OUTROS projetos
      expect(find.text('Escolha do projeto'), findsOneWidget);
      expect(find.text('Repor'), findsNothing);
      // Segue o projeto: «Outro» já vem marcado.
      expect(tester.widgetList<Checkbox>(find.byType(Checkbox)).map((c) => c.value).toList(), [true, false]);

      await tapOn(tester, find.text('Terceiro'));
      expect(chat.memoryFrom, ['p2', 'p3']);
      expect(touched, 1);
      expect(find.text('Escolha só desta conversa'), findsOneWidget);
      await tapOn(tester, find.text('Repor'));
      expect(chat.memoryFrom, isNull);
      expect(find.text('Escolha do projeto'), findsOneWidget);
      expect(hub.sent('session.setMemory'), isEmpty);
    });

    testWidgets('conversa do hub: grava com session.setMemory e repõe com null', (tester) async {
      final hub = memHub();
      List<String>? own = ['p2'];
      hub.on('session.list', (p, _) => p['project'] == 'p1'
          ? [
              {'id': 's1', 'project': 'p1', 'title': 'Conversa A', if (own != null) 'memory_from': own}
            ]
          : null);
      hub.on('session.setMemory', (p, _) {
        own = p['memory_from'] == null ? null : (p['memory_from'] as List).cast<String>();
        return {'memory_from': own, 'effective': own ?? <String>[]};
      });
      late final Chat chat;
      final app = await pumpMem(tester, hub, opener((c) => showMemoryLinksSheet(c, chat: chat)));
      chat = app.chats.forSession(app.session('s1')!);
      await tapOn(tester, find.text('abrir-teste'));
      expect(find.text('Escolha só desta conversa'), findsOneWidget);
      expect(tester.widget<Checkbox>(find.byType(Checkbox)).value, true);

      await tapOn(tester, find.text('Outro'));
      expect(hub.sent('session.setMemory').single, {'session': 's1', 'memory_from': <String>[]});
      expect(tester.widget<Checkbox>(find.byType(Checkbox)).value, false);
      expect(find.text('Escolha só desta conversa'), findsOneWidget); // uma lista vazia também é escolha própria

      await tapOn(tester, find.text('Repor'));
      expect(hub.sent('session.setMemory').last, {'session': 's1', 'memory_from': null});
      expect(find.text('Escolha do projeto'), findsOneWidget);
      expect(app.session('s1')!.memoryFrom, isNull); // a lista de conversas foi relida
    });
  });

  group('partilha', () {
    Json connector(String state, {Json extra = const {}}) => {
          'id': 'ab' * 16,
          'name': 'Equipa',
          'relay': 'https://relay.exemplo',
          'all': false,
          'projects': [
            {'id': 'p1', 'name': 'Projeto'}
          ],
          'company': true,
          'created': goTime,
          'state': state,
          'seq': 1,
          'sent': <dynamic>[],
          ...extra,
        };
    final usable = {'unreadable': false, 'pending': 0, 'url': 'https://relay.exemplo', 'pin': '', 'hasToken': true, 'own': false, 'rooms': true, 'connectors': 0};

    testWidgets('novo conector: pré-visualizar, criar e mostrar o link e a password uma vez', (tester) async {
      final hub = memHub();
      hub.on('memory.relay.get', (p, _) => usable);
      hub.on('memory.conn.list', (p, _) => <dynamic>[]);
      hub.on('memory.conn.preview', (p, _) => {
            'items': [
              {
                'id': 'p1',
                'name': 'Projeto',
                'notes': 5,
                'sending': 4,
                'held': [
                  {'name': 'acessos', 'description': 'd', 'reason': 'parece ter um segredo (password, token ou chave)'}
                ]
              },
              {'id': 'empresa', 'name': 'Empresa', 'notes': 1, 'sending': 1, 'held': null},
            ],
            'future': false,
            'relay': 'https://relay.exemplo'
          });
      const link = 'https://relay.exemplo/m/abababababababababababababababab#segredo-do-link';
      hub.on('memory.conn.create', (p, _) => {'connector': connector('registered'), 'link': link, 'password': 'gerada-pelo-hub-123', 'generated': true});
      final copied = captureClipboard(tester);
      await pumpMem(tester, hub, const MemoryScreen());
      await tapOn(tester, find.text('Partilha'));
      expect(find.text('Ainda não há conectores nesta instância.'), findsOneWidget);
      await tapOn(tester, find.text('Novo conector'));

      // Sem nada escolhido não há o que pré-visualizar.
      expect(tester.widget<FilledButton>(find.widgetWithText(FilledButton, 'Pré-visualizar', skipOffstage: false)).onPressed, isNull);
      await tester.enterText(find.widgetWithText(TextField, 'Nome do conector'), 'Equipa');
      await tapOn(tester, find.text('Projeto'));
      await tapOn(tester, find.text('Incluir a memória da empresa'));
      await tapOn(tester, find.widgetWithText(FilledButton, 'Pré-visualizar'));
      expect(hub.sent('memory.conn.preview').single, {'all': false, 'projects': ['p1'], 'company': true});
      expect(find.textContaining(' · A enviar: 4 · Retidas: 1', findRichText: true), findsOneWidget);
      expect(find.text('acessos — parece ter um segredo (password, token ou chave)'), findsOneWidget);

      await tapOn(tester, find.widgetWithText(FilledButton, 'Criar'));
      expect(hub.sent('memory.conn.create').single,
          {'all': false, 'projects': ['p1'], 'company': true, 'name': 'Equipa', 'password': ''});
      expect(find.text('Guarda o link e a password agora. Não voltam a ser mostrados.'), findsOneWidget);
      expect(find.text(link), findsOneWidget);
      expect(find.text('gerada-pelo-hub-123'), findsOneWidget);
      await tapOn(tester, find.text('Copiar link'));
      await tapOn(tester, find.text('Copiar password'));
      expect(copied, [link, 'gerada-pelo-hub-123']);

      // Fechado o ecrã, o link e a password deixam de existir na app.
      await tapOn(tester, find.widgetWithText(FilledButton, 'Fechar'));
      expect(find.text(link), findsNothing);
      expect(find.text('gerada-pelo-hub-123', skipOffstage: false), findsNothing);
      expect(hub.sent('memory.conn.list').length, 2);
    });

    testWidgets('mudar o que se partilha deita fora a pré-visualização', (tester) async {
      final hub = memHub();
      hub.on('memory.relay.get', (p, _) => usable);
      hub.on('memory.conn.list', (p, _) => <dynamic>[]);
      hub.on('memory.conn.preview', (p, _) => {'items': <dynamic>[], 'future': true, 'relay': 'https://relay.exemplo'});
      await pumpMem(tester, hub, const MemoryScreen(), size: tablet);
      await tapOn(tester, find.text('Partilha'));
      await tapOn(tester, find.text('Novo conector'));
      await tapOn(tester, find.text('Todos os projetos, incluindo os futuros'));
      await tapOn(tester, find.widgetWithText(FilledButton, 'Pré-visualizar'));
      expect(hub.sent('memory.conn.preview').single, {'all': true, 'projects': <String>[], 'company': false});
      expect(find.text('Também vais partilhar os projetos que criares no futuro.'), findsOneWidget);
      expect(find.widgetWithText(FilledButton, 'Criar'), findsOneWidget);
      await tapOn(tester, find.text('Incluir a memória da empresa'));
      expect(find.text('Pré-visualização'), findsNothing);
      expect(find.widgetWithText(FilledButton, 'Criar'), findsNothing);
    });

    testWidgets('sem relay utilizável não se criam conectores; estados e ações de cada conector', (tester) async {
      final hub = memHub();
      hub.on('memory.relay.get', (p, _) => {...usable, 'hasToken': false});
      var list = [
        connector('published', extra: {'published': goTime, 'error': 'o relay não respondeu'}),
        {...connector('revoked'), 'id': 'cd' * 16, 'name': 'Antigo'},
      ];
      hub.on('memory.conn.list', (p, _) => list);
      hub.on('memory.conn.sync', (p, _) => list.first);
      hub.on('memory.conn.revoke', (p, _) => {'connector': connector('revoking'), 'revoked': false});
      hub.on('memory.conn.delete', (p, _) {
        list = [list.first];
        return {'deleted': true};
      });
      hub.on('memory.conn.held', (p, _) => [
            {'project': 'empresa', 'project_name': 'Empresa', 'name': 'acessos', 'description': '', 'reason': 'parece ter um segredo (password, token ou chave)', 'version': 'v1', 'allowed': false}
          ]);
      hub.on('memory.conn.allow', (p, _) => {
            'connector': connector('published'),
            'held': [
              {'project': 'empresa', 'project_name': 'Empresa', 'name': 'acessos', 'description': '', 'reason': 'parece ter um segredo (password, token ou chave)', 'version': 'v1', 'allowed': true}
            ]
          });
      await pumpMem(tester, hub, const MemoryScreen());
      await tapOn(tester, find.text('Partilha'));
      expect(find.textContaining('Não foi possível confirmar um relay utilizável para partilhar memórias.'), findsOneWidget);
      expect(tester.widget<FilledButton>(find.widgetWithText(FilledButton, 'Novo conector')).onPressed, isNull);
      expect(find.text('Projeto · Empresa'), findsNWidgets(2));
      expect(find.textContaining('Publicado em 20/12/2026'), findsOneWidget);
      expect(find.text('o relay não respondeu'), findsOneWidget);
      expect(find.text('Revogado · https://relay.exemplo'), findsOneWidget);

      await tapOn(tester, find.text('Sincronizar agora'));
      expect(hub.sent('memory.conn.sync').single, {'id': 'ab' * 16});
      expect(find.text('Sincronização pedida. Atualiza a lista para ver o resultado.'), findsOneWidget);

      await tapOn(tester, find.text('Notas retidas'));
      expect(find.text('Notas retidas · Equipa'), findsOneWidget);
      await tapOn(tester, find.text('Enviar mesmo assim'));
      expect(find.text('Enviar «acessos» mesmo assim?'), findsOneWidget);
      expect(
          find.text('A nota parece ter um segredo (password, token ou chave). Quem tiver acesso a «Equipa» poderá ler esta versão.'),
          findsOneWidget);
      await tapOn(tester, find.widgetWithText(FilledButton, 'Enviar mesmo assim'));
      expect(hub.sent('memory.conn.allow').single,
          {'id': 'ab' * 16, 'project': 'empresa', 'name': 'acessos', 'version': 'v1', 'allow': true});
      expect(find.text('Envio autorizado para esta versão.'), findsOneWidget);
      expect(find.text('Voltar a reter'), findsOneWidget);
      await tester.pageBack();
      await tester.pumpAndSettle();

      await tapOn(tester, find.widgetWithText(OutlinedButton, 'Revogar'));
      expect(find.text('Revogar «Equipa»?'), findsOneWidget);
      expect(find.text('É definitivo. Quem já descarregou notas mantém a sua cópia.'), findsOneWidget);
      await tapOn(tester, find.widgetWithText(FilledButton, 'Revogar'));
      expect(find.text('O relay ainda não confirmou a revogação.'), findsOneWidget);
      await waitSnack(tester);

      await tapOn(tester, find.widgetWithText(OutlinedButton, 'Apagar'));
      expect(find.text('Apagar o registo local do conector revogado «Antigo»?'), findsOneWidget);
      await tapOn(tester, find.widgetWithText(FilledButton, 'Apagar'));
      expect(hub.sent('memory.conn.delete').single, {'id': 'cd' * 16});
      expect(find.text('Antigo'), findsNothing);
    });
  });

  group('memória externa', () {
    Json external({String state = 'current', Json extra = const {}}) => {
          'id': 'm1',
          'alias': 'equipa',
          'name': 'Memória deles',
          'relay': 'https://relay.exemplo',
          'seq': 3,
          'state': state,
          'checked': goTime,
          'links': {
            '*': ['empresa'],
            'p1': ['x1'],
          },
          'projects': [
            {'id': 'empresa', 'name': 'Empresa', 'local': 'empresa', 'notes': 2, 'mirrored': true, 'copied': 2, 'rejected': 0},
            {'id': 'x1', 'name': 'Docs', 'local': 'docs', 'notes': 1, 'mirrored': true, 'copied': 1, 'rejected': 0, 'pending': true},
            {'id': 'x2', 'name': 'Novo', 'suggest': 'novo', 'notes': 4, 'mirrored': false, 'copied': 0, 'rejected': 0},
          ],
          ...extra,
        };

    testWidgets('lista, e uma nota externa aberta é texto simples (nunca Markdown)', (tester) async {
      final hub = memHub();
      hub.on('memory.ext.list', (p, _) => [external()]);
      hub.on('memory.ext.notes', (p, _) => [noteJson('fora', description: 'Uma nota **deles**')]);
      hub.on('memory.ext.read', (p, _) => {
            ...noteJson('fora', description: 'Uma nota **deles**', body: '# Título\n\n[um link](https://exemplo.invalid) e **negrito**'),
            'external': {'id': 'm1', 'alias': 'equipa', 'local': 'docs', 'state': 'current', 'checked': goTime}
          });
      await pumpMem(tester, hub, const MemoryScreen());
      await tapOn(tester, find.text('Memória externa'));
      expect(find.text('equipa · Memória deles'), findsOneWidget);
      expect(find.textContaining('Em dia, verificada às '), findsOneWidget);
      expect(find.text('Todos os meus projetos → Empresa · empresa'), findsOneWidget);
      expect(find.text('Projeto → Docs · docs · atualização por descarregar'), findsOneWidget);
      expect(find.text('Atualizar agora'), findsOneWidget);
      expect(find.text('Ver notas de equipa/novo'), findsNothing); // ainda não está na cópia

      await tapOn(tester, find.text('Ver notas de equipa/docs'));
      expect(hub.sent('memory.ext.notes').single, {'id': 'm1', 'project': 'x1'});
      expect(find.textContaining(' · Só de leitura'), findsOneWidget);
      await tapOn(tester, find.text('abrir'));
      expect(hub.sent('memory.ext.read').single, {'id': 'm1', 'project': 'x1', 'name': 'fora'});
      // O texto de terceiros aparece tal e qual, com a marcação à vista.
      expect(find.text('# Título\n\n[um link](https://exemplo.invalid) e **negrito**'), findsOneWidget);
      expect(find.byType(MarkdownBody), findsNothing);
    });

    testWidgets('remover, e uma cópia congelada por revogação não se verifica de novo', (tester) async {
      final hub = memHub();
      var list = [external(state: 'frozen', extra: {'reason': 'revoked', 'frozen_at': goTime})];
      hub.on('memory.ext.list', (p, _) => list);
      hub.on('memory.ext.remove', (p, _) {
        list = [];
        return {'removed': true};
      });
      await pumpMem(tester, hub, const MemoryScreen(), size: tablet);
      await tapOn(tester, find.text('Memória externa'));
      expect(find.textContaining('Revogada em 20/12/2026'), findsOneWidget);
      expect(find.text('Atualizar agora'), findsNothing);
      expect(find.text('Verificar de novo'), findsNothing);
      await tapOn(tester, find.widgetWithText(OutlinedButton, 'Remover'));
      expect(find.text('Remover «equipa»?'), findsOneWidget);
      expect(find.text('O hub apaga a cópia local e as ligações aos teus projetos.'), findsOneWidget);
      await tapOn(tester, find.widgetWithText(FilledButton, 'Remover'));
      expect(hub.sent('memory.ext.remove').single, {'id': 'm1'});
      expect(find.text('Ainda não há memórias externas nesta instância.'), findsOneWidget);
    });

    testWidgets('adicionar: ver, dar alias e nomes locais, ligar e adicionar', (tester) async {
      final hub = memHub();
      hub.on('memory.ext.list', (p, _) => <dynamic>[]);
      hub.on('memory.ext.probe', (p, _) => {
            'id': 'm1',
            'name': 'Memória deles',
            'relay': 'https://relay.exemplo',
            'seq': 3,
            'time': goTime,
            'projects': [
              {'id': 'empresa', 'name': 'Empresa', 'notes': 2, 'suggest': 'empresa'},
              {'id': 'x1', 'name': 'Docs', 'notes': 1, 'suggest': 'docs'},
            ]
          });
      hub.on('memory.ext.add', (p, _) => external());
      await pumpMem(tester, hub, const MemoryScreen());
      await tapOn(tester, find.text('Memória externa'));
      await tapOn(tester, find.text('Adicionar memória'));
      // O link traz o segredo: os dois campos ficam escondidos.
      expect(tester.widget<TextField>(find.widgetWithText(TextField, 'Link da memória')).obscureText, true);
      expect(tester.widget<TextField>(find.widgetWithText(TextField, 'Password')).obscureText, true);
      await tester.enterText(find.widgetWithText(TextField, 'Link da memória'), ' https://relay.exemplo/m/x#y ');
      await tester.enterText(find.widgetWithText(TextField, 'Password'), 'a-password-deles');
      await tapOn(tester, find.widgetWithText(FilledButton, 'Ver'));
      expect(hub.sent('memory.ext.probe').single, {'link': 'https://relay.exemplo/m/x#y', 'password': 'a-password-deles'});
      expect(find.text('Que projetos externos queres ligar a cada projeto teu?', skipOffstage: false), findsOneWidget);

      // Sem alias válido não se adiciona.
      await tapOn(tester, find.widgetWithText(TextField, 'Alias'));
      await tester.enterText(find.widgetWithText(TextField, 'Alias'), 'Equipa 1');
      await tester.pump();
      final add = find.widgetWithText(FilledButton, 'Adicionar', skipOffstage: false);
      await bringUp(tester, add, 300);
      expect(tester.widget<FilledButton>(add).onPressed, isNull);
      await bringUp(tester, find.widgetWithText(TextField, 'Alias'), -300);
      await tester.enterText(find.widgetWithText(TextField, 'Alias'), 'equipa');
      await tester.enterText(find.widgetWithText(TextField, 'Docs (1) · Nome local'), 'docs-deles');
      await tester.pump();

      // Linha «Todos os meus projetos» → Empresa; linha «Projeto» → Docs.
      final all = find.byKey(const ValueKey('row-*'), skipOffstage: false);
      final mine = find.byKey(const ValueKey('row-p1'), skipOffstage: false);
      await bringUp(tester, all, 200);
      await tapOn(tester, find.descendant(of: all, matching: find.textContaining('Empresa · empresa')));
      await bringUp(tester, mine, 200);
      await tapOn(tester, find.descendant(of: mine, matching: find.textContaining('Docs · docs-deles')));
      await bringUp(tester, add, 300);
      await tapOn(tester, add);
      expect(hub.sent('memory.ext.add').single, {
        'link': 'https://relay.exemplo/m/x#y',
        'password': 'a-password-deles',
        'alias': 'equipa',
        'links': {
          '*': ['empresa'],
          'p1': ['x1']
        },
        'names': {'empresa': 'empresa', 'x1': 'docs-deles'},
      });
      expect(hub.sent('memory.ext.list').length, 2); // fechou e recarregou a lista
    });

    testWidgets('mudar ligações: manda o mapa inteiro; própria instância fica bloqueada ao adicionar', (tester) async {
      final hub = memHub();
      hub.on('memory.ext.list', (p, _) => [external()]);
      hub.on('memory.ext.setLinks', (p, _) => external());
      hub.on('memory.ext.probe', (p, _) => {'id': 'm9', 'name': 'A nossa', 'relay': 'https://relay.exemplo', 'seq': 1, 'time': goTime, 'projects': <dynamic>[], 'own': true});
      await pumpMem(tester, hub, const MemoryScreen(), size: tablet);
      await tapOn(tester, find.text('Memória externa'));
      await tapOn(tester, find.text('Mudar ligações'));
      expect(find.text('Link da memória'), findsNothing); // só as ligações se mudam
      final other = find.byKey(const ValueKey('row-p2'), skipOffstage: false);
      await bringUp(tester, other, 200);
      await tapOn(tester, find.descendant(of: other, matching: find.textContaining('Novo · novo')));
      final save = find.widgetWithText(FilledButton, 'Guardar ligações', skipOffstage: false);
      await bringUp(tester, save, 300);
      await tapOn(tester, save);
      expect(hub.sent('memory.ext.setLinks').single, {
        'id': 'm1',
        'links': {
          '*': ['empresa'],
          'p1': ['x1'],
          'p2': ['x2']
        },
        'names': {'x2': 'novo'}, // só o projeto que ainda não tinha nome local
      });

      await tapOn(tester, find.text('Adicionar memória'));
      await tester.enterText(find.widgetWithText(TextField, 'Link da memória'), 'https://relay.exemplo/m/x#y');
      await tester.enterText(find.widgetWithText(TextField, 'Password'), 'pw');
      await tapOn(tester, find.widgetWithText(FilledButton, 'Ver'));
      expect(find.text('Esta memória pertence à própria instância.'), findsOneWidget);
      expect(find.widgetWithText(FilledButton, 'Adicionar', skipOffstage: false), findsNothing);
    });
  });

  group('assessment', () {
    testWidgets('só de leitura: procura e mostra, nunca pede o valor nem aplica', (tester) async {
      final hub = memHub();
      final scan = Completer<Json>();
      hub.on('memory.secrets.scan', (p, _) => scan.future);
      await pumpMem(tester, hub, const MemoryScreen());
      await tapOn(tester, find.text('Assessment'));
      expect(find.text('Passar um segredo para uma variável de ambiente faz-se no COMPILOT do computador.'), findsOneWidget);
      expect(hub.sent('memory.secrets.list').length, 1);
      expect(find.text('regras + Claude'), findsOneWidget);

      await tester.tap(find.text('Procurar segredos'));
      await tester.pump();
      expect(find.text('A procurar…'), findsOneWidget);
      expect(find.text('A leitura pelo modelo pode levar alguns minutos.'), findsOneWidget);
      await tester.pump(const Duration(minutes: 9)); // sem tempo limite do lado da app
      expect(find.text('A procurar…'), findsOneWidget);
      expect(hub.sent('memory.secrets.scan').single, {'engine': 'claude', 'model': 'sonnet', 'effort': ''});

      scan.complete({
        'findings': [
          {
            'id': 's1',
            'project': 'p1',
            'note': 'acessos',
            'version': 'v1',
            'kind': 'url-password',
            'masked': 'hu••••42',
            'length': 12,
            'var': 'ACESSOS_PASSWORD',
            'source': 'rules+claude',
            'reason': 'Está escrita a seguir ao utilizador.',
            'context': 'https://user:hu••••42@servidor',
            'description': 'd',
            'body': 'b'
          }
        ],
        'notes': 7,
        'engine': 'claude',
        'model_error': 'limite atingido'
      });
      await tester.pumpAndSettle();
      expect(find.text('A leitura pelo modelo falhou: limite atingido. Os achados abaixo são só os das regras.', skipOffstage: false), findsOneWidget);
      expect(find.text('7 notas lidas (regras + Claude).', skipOffstage: false), findsOneWidget);
      await bringUp(tester, find.text('acessos'), 200);
      expect(find.text('1 segredo encontrado'), findsOneWidget);
      expect(find.text('password num endereço'), findsOneWidget);
      expect(find.widgetWithText(Tag, 'regras + Claude'), findsOneWidget); // a origem do achado
      expect(find.text('hu••••42  (12 caracteres)'), findsOneWidget);
      await bringUp(tester, find.text('Está escrita a seguir ao utilizador.'), 200);
      expect(find.text('https://user:hu••••42@servidor'), findsOneWidget);
      // Nada que aplique: nem botão, nem chamada.
      expect(find.text('Aplicar', skipOffstage: false), findsNothing);
      expect(find.text('Aplicar todos', skipOffstage: false), findsNothing);
      expect(methodsCalled(hub).where((m) => m == 'memory.secrets.take' || m == 'memory.secrets.apply' || m == 'memory.envrefs'), isEmpty);
    });

    testWidgets('procura sem achados: findings vem a null', (tester) async {
      final hub = memHub();
      hub.on('memory.secrets.scan', (p, _) => {'findings': null, 'notes': 1});
      await pumpMem(tester, hub, const MemoryScreen(), size: tablet);
      await tapOn(tester, find.text('Assessment'));
      await tapOn(tester, find.text('regras + Claude'));
      await tapOn(tester, find.text('só as regras').last);
      await tapOn(tester, find.text('Procurar segredos'));
      expect(hub.sent('memory.secrets.scan').single, {'engine': '', 'model': '', 'effort': ''});
      expect(find.text('1 nota lida (só regras).'), findsOneWidget);
      expect(find.text('Nenhum segredo por tratar.'), findsOneWidget);
    });
  });
}
