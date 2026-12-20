// Os tipos da memória lidos de respostas com a forma exata do hub (campos
// omitidos, listas a null, datas do Go) e o que a API manda em cada pedido.
import 'package:compilot_mobile/api/memory_api.dart';
import 'package:compilot_mobile/api/memory_models.dart';
import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/ui/memory/mem_common.dart';
import 'package:compilot_mobile/ui/memory/mem_diff.dart';
import 'package:compilot_mobile/ui/memory/memory_relay_page.dart';
import 'package:compilot_mobile/ui/memory/sharing_view.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';
import 'memory_helpers.dart';

void main() {
  group('modelos', () {
    test('data do Go com 9 casas decimais e a data zero', () {
      final t = parseTime(goTime)!.toUtc();
      expect([t.year, t.month, t.day, t.hour, t.minute, t.second, t.microsecond + t.millisecond * 1000],
          [2026, 12, 20, 10, 15, 30, 123456]);
      expect(parseTime('2026-12-20T11:15:30.1234567+01:00')!.toUtc().hour, 10);
      expect(parseTime('0001-01-01T00:00:00Z'), isNull);
    });

    test('entrada do diário: empresa vem como {} e o projeto como {project}', () {
      final company = MemEntry.fromJson(entryJson('e1', 'docs', action: 'delete', version: null, prev: noteJson('docs', body: 'x')));
      expect(company.project, '');
      expect(company.version, '');
      expect(company.prev!.body, 'x');
      expect(company.flags, isEmpty);
      expect(company.ts, isNotNull);

      final j = entryJson('e2', 'vpn', project: 'p1', author: 'extract', session: 's1', autoAccepted: 'extract')
        ..['flags'] = ['connector']
        ..['prev_version'] = 'bbbbbbbbbbbbbbbb';
      (j['origin'] as Json)['sources'] = 'id1/equipa-1/docs, fonte desconhecida';
      final e = MemEntry.fromJson(j);
      expect(e.project, 'p1');
      expect(e.origin.author, 'extract');
      expect(e.origin.session, 's1');
      expect(e.origin.autoAccepted, 'extract');
      expect(e.flags, ['connector']);
      expect(e.prevVersion, 'bbbbbbbbbbbbbbbb');
      expect(e.prev, isNull);
      expect(sourceLabels(e.origin.sources), 'equipa-1/docs, fonte desconhecida');
    });

    test('proposta: marcas, confiança e o que entra em «Aceitar todas»', () {
      final p = MemProposal.fromJson(proposalJson('a1', 'nota',
          project: 'p1', flags: ['secret', 'no-quote'], reason: 'porque sim', quote: 'frase', confidence: 'high'));
      expect(p.project, 'p1');
      expect(p.note.name, 'nota');
      expect(p.note.version, '');
      expect(p.has('secret'), true);
      expect(p.batchable, true);
      expect(p.confidence, 'high');
      expect(p.status, 'pending');
      expect(MemProposal.fromJson(proposalJson('a2', 'x', flags: ['guest'])).batchable, false);
      expect(MemProposal.fromJson(proposalJson('a3', 'x', flags: ['connector'])).batchable, false);
      // Sem marcas o campo nem vem.
      expect(MemProposal.fromJson(proposalJson('a4', 'x')).flags, isEmpty);
    });

    test('aceitar todas: failed é um objeto id → erro', () {
      final r = AcceptAllResult.fromJson({
        'accepted': 2,
        'failed': {'a1': 'já existe uma nota com esse nome'}
      });
      expect(r.accepted, 2);
      expect(r.failed, {'a1': 'já existe uma nota com esse nome'});
      expect(AcceptAllResult.fromJson({'accepted': 0, 'failed': <String, dynamic>{}}).failed, isEmpty);
    });

    test('resultado da procura: nota própria, conversa e nota externa', () {
      final hits = listOf([
        {'project': '', 'note': noteJson('docs', body: 'texto', version: 'v1')},
        {
          'project': 'p1',
          'note': {'name': '', 'description': '', 'type': ''},
          'session': {'session': 's1', 'project': 'p1', 'title': 'Conversa A', 'engine': 'claude', 'updated': goTime, 'read': 0}
        },
        {
          'project': 'ext-proj',
          'note': noteJson('fora'),
          'external': {'id': 'm1', 'alias': 'equipa', 'local': 'docs', 'state': 'stale', 'stale_at': goTime, 'reason': 'network'},
          'external_truncated': true
        },
      ], MemHit.fromJson);
      expect(hits[0].session, isNull);
      expect(hits[0].external, isNull);
      expect(hits[0].note.body, 'texto');
      expect(hits[1].session!.title, 'Conversa A');
      expect(hits[2].external!.alias, 'equipa');
      expect(hits[2].external!.state, 'stale');
      expect(hits[2].externalTruncated, true);
    });

    test('memory.config: lê tudo e devolve o objeto INTEIRO, sem enabled_at', () {
      final info = ExtractInfo.fromJson(extractInfoJson(config: {'futuro': 7}));
      expect(info.allowed, true);
      expect(info.on, true);
      expect(info.runsToday, 3);
      expect(info.config.daily, 150);
      expect(info.config.autoAcceptConnector, false);
      expect(info.config.isSuggested, true);

      final sent = info.config.copyWith(enabled: false, pastClaudeModel: '', daily: 10).toJson();
      expect(sent, {
        'enabled': false,
        'engine': 'claude',
        'threshold': 90,
        'claude_model': 'sonnet',
        'claude_effort': 'medium',
        'codex_model': 'gpt-6.2-sol',
        'codex_effort': 'medium',
        'past_claude_model': '',
        'past_claude_effort': 'low',
        'past_codex_model': 'gpt-6.2-sol',
        'past_codex_effort': 'low',
        'daily': 10,
        'auto_accept_connector': false,
        'auto_accept_extract': false,
        'futuro': 7, // um campo que esta app não conhece volta como veio
      });
    });

    test('memory.config de um hub anterior: as aprovações automáticas não vêm nem vão', () {
      final c = ExtractConfig.fromJson({'enabled': true, 'engine': 'auto', 'threshold': 80, 'daily': 0});
      expect(c.autoAcceptConnector, isNull);
      expect(c.autoAcceptExtract, isNull);
      expect(c.toJson().containsKey('auto_accept_connector'), false);
      expect(c.toJson().containsKey('auto_accept_extract'), false);
      expect(c.toJson()['threshold'], 80);
    });

    test('conversas anteriores: sem corrida, a desta instância e a de outra', () {
      final zero = BackfillStatus.fromJson(idleBackfill);
      expect(zero.running, false);
      expect(zero.mine, false);
      expect(zero.otherRunning, false);

      final mine = BackfillStatus.fromJson(
          {'instance': 'als', 'running': true, 'waiting': true, 'conversations': 4, 'done': 1, 'chunks': 9, 'chunks_done': 2, 'current': 'Conversa A', 'started': goTime});
      expect(mine.mine, true);
      expect(mine.otherRunning, false);
      expect(mine.chunksDone, 2);
      expect(mine.current, 'Conversa A');

      final other = BackfillStatus.fromJson({
        'running': true,
        'error': 'outra instância está a processar as suas conversas anteriores',
        'conversations': 0,
        'done': 0,
        'chunks': 0,
        'chunks_done': 0
      });
      expect(other.otherRunning, true);
    });

    test('correção: aplicar, proposta em «Por rever» e já aplicada', () {
      final c = Correction.fromJson({'action': 'update', 'note': noteJson('docs', body: 'novo'), 'reason': 'mudou', 'base': 'v1', 'engine': 'codex'});
      expect([c.action, c.note.body, c.base, c.engine, c.proposal, c.applied], ['update', 'novo', 'v1', 'codex', '', false]);
      expect(Correction.fromJson({'action': 'none', 'note': noteJson(''), 'reason': 'r', 'base': '', 'engine': 'claude', 'proposal': 'ab12'}).proposal, 'ab12');
      expect(Correction.fromJson({'action': 'none', 'note': noteJson(''), 'reason': 'r', 'base': '', 'engine': 'claude', 'applied': true}).applied, true);
    });

    test('conector: estado por extenso e o que cobre', () {
      Connector c(Json extra) => Connector.fromJson({
            'id': 'a' * 32,
            'name': 'Equipa',
            'relay': 'https://relay.exemplo',
            'all': false,
            'projects': [
              {'id': 'p1', 'name': 'Projeto'},
              {'id': 'px', 'name': ''}
            ],
            'company': true,
            'created': goTime,
            'state': 'published',
            'seq': 3,
            'sent': <dynamic>[],
            ...extra,
          });
      expect(connectorCoverage(c({})), 'Projeto · Projeto apagado · Empresa');
      expect(connectorCoverage(c({'all': true, 'projects': null, 'company': false})), 'Todos os projetos, incluindo os futuros');
      expect(connectorStateLabel(c({})), 'Publicado');
      expect(connectorStateLabel(c({'published': goTime})), startsWith('Publicado em 20/12/2026'));
      expect(connectorStateLabel(c({'state': 'registered'})), 'Registado · a aguardar publicação');
      expect(connectorStateLabel(c({'state': 'registering'})), 'A registar');
      expect(connectorStateLabel(c({'pending': true})), 'Por confirmar');
      expect(connectorStateLabel(c({'halted': true})), 'Parado');
      expect(connectorStateLabel(c({'state': 'revoking'})), 'A revogar · por confirmar');
      expect(connectorStateLabel(c({'state': 'revoking', 'halted': true})), 'A revogar · parado');
      expect(connectorStateLabel(c({'state': 'revoked', 'halted': true})), 'Revogado');
    });

    test('memória externa: ligações com "*" e "empresa", e o que se pode ligar', () {
      final e = External.fromJson({
        'id': 'm1',
        'alias': 'equipa',
        'name': 'Memória deles',
        'relay': 'https://relay.exemplo',
        'seq': 2,
        'state': 'frozen',
        'reason': 'revoked',
        'frozen': 'revoked',
        'frozen_at': goTime,
        'links': {
          '*': ['empresa'],
          'p1': ['x1', 'x2']
        },
        'projects': [
          {'id': 'empresa', 'name': 'Empresa', 'local': 'empresa', 'notes': 3, 'mirrored': true, 'copied': 3, 'rejected': 0},
          {'id': 'x1', 'name': 'Docs', 'suggest': 'docs', 'notes': 1, 'mirrored': false, 'copied': 0, 'rejected': 0, 'pending': true},
          {'id': 'x2', 'name': 'Velho', 'local': 'velho', 'notes': 0, 'mirrored': true, 'copied': 0, 'rejected': 0, 'gone': true},
        ]
      });
      expect(e.frozen, true);
      expect(e.links[allProjectsKey], [companyPackage]);
      expect(e.links['p1'], ['x1', 'x2']);
      expect(e.projects[0].canLink(true), true);
      expect(e.projects[1].canLink(true), false); // congelada: só o que já está na cópia
      expect(e.projects[1].canLink(false), true);
      expect(e.projects[2].canLink(false), false); // já não é partilhado
      expect(e.source(e.projects[0]).local, 'empresa');
      expect(e.source(e.projects[1]).local, 'x1');
      expect(externalStateLabel(state: e.state, reason: e.reason, frozenAt: e.frozenAt), startsWith('Revogada em 20/12/2026'));
      expect(externalStateLabel(state: 'frozen', reason: 'bad_token', frozenAt: e.frozenAt), startsWith('Sem acesso desde '));
      expect(externalStateLabel(state: 'current'), 'Em dia');
      // Sem ligações nem projetos o hub manda {} e [] (ou null).
      final empty = External.fromJson({'id': 'm2', 'state': 'current', 'links': null, 'projects': null});
      expect(empty.links, isEmpty);
      expect(empty.projects, isEmpty);
    });

    test('nota externa lida: os campos da nota vêm ao lado da origem', () {
      final n = ExtNote.fromJson({
        'name': 'fora',
        'description': 'd',
        'type': 'reference',
        'body': '**texto** de terceiros',
        'external': {'id': 'm1', 'alias': 'equipa', 'local': 'docs', 'state': 'current', 'checked': goTime}
      });
      expect(n.note.body, '**texto** de terceiros');
      expect(n.source!.alias, 'equipa');
    });

    test('segredos: findings a null e a lista com o valor mascarado', () {
      final none = SecretScan.fromJson({'findings': null, 'notes': 12});
      expect(none.findings, isEmpty);
      expect(none.notes, 12);
      final some = SecretScan.fromJson({
        'findings': [
          {'id': 's1', 'note': 'acessos', 'version': 'v', 'kind': 'password', 'masked': 'ab••••yz', 'length': 14, 'var': 'ACESSOS_PASSWORD', 'source': 'rules+claude', 'context': 'password: ab••••yz', 'description': 'd', 'body': 'b'}
        ],
        'notes': 3,
        'engine': 'claude',
        'model_error': 'limite'
      });
      final f = some.findings.single;
      expect([f.project, f.note, f.masked, f.length, f.variable, f.source], ['', 'acessos', 'ab••••yz', 14, 'ACESSOS_PASSWORD', 'rules+claude']);
      expect(some.modelError, 'limite');
    });

    test('relay das memórias: hasToken vem em camelCase', () {
      final r = MemoryRelayInfo.fromJson(
          {'unreadable': false, 'pending': 2, 'url': 'https://r.exemplo', 'pin': 'ab', 'hasToken': true, 'own': true, 'rooms': false, 'connectors': 4});
      expect(r.hasToken, true);
      expect(r.usable, true);
      expect(r.pending, 2);
      expect(r.withPending(0).pending, 0);
      expect(r.withPending(0).connectors, 4);
      expect(MemoryRelayInfo.fromJson({'url': 'https://r.exemplo', 'has_token': true}).usable, false);
    });
  });

  group('pedidos', () {
    late FakeHub hub;
    late MemoryApi api;
    setUp(() {
      hub = FakeHub();
      api = MemoryApi(hub);
    });

    test('memory.journal: project ausente, vazio ou id; since nunca vai vazio', () async {
      hub.on('memory.journal', (p, _) => null); // lista vazia como null
      expect(await api.journal(), isEmpty);
      await api.journal(project: '');
      await api.journal(project: 'p1', name: 'docs');
      await api.journal(session: 's1');
      await api.journal(since: DateTime.utc(2026, 12, 20));
      expect(hub.sent('memory.journal'), [
        <String, dynamic>{},
        {'project': ''},
        {'project': 'p1', 'name': 'docs'},
        {'session': 's1'},
        {'since': '2026-12-20T00:00:00.000Z'},
      ]);
    });

    test('memory.write cria sem versão e altera com ela; a versão da nota não vai dentro', () async {
      hub.on('memory.write', (p, _) => noteJson('docs', version: 'v2'));
      const n = MemNote(name: 'docs', description: 'd', type: 'reference', body: 'b', version: 'velha');
      expect((await api.write('', n)).version, 'v2');
      await api.write('p1', n, version: 'v1');
      expect(hub.sent('memory.write'), [
        {'project': '', 'note': {'name': 'docs', 'description': 'd', 'type': 'reference', 'body': 'b'}},
        {'project': 'p1', 'note': {'name': 'docs', 'description': 'd', 'type': 'reference', 'body': 'b'}, 'version': 'v1'},
      ]);
    });

    test('apagar, recuperar, procurar e rever', () async {
      for (final m in ['memory.delete', 'memory.review.accept', 'memory.review.reject', 'memory.review.edit']) {
        hub.on(m, (p, _) => <String, dynamic>{});
      }
      hub.on('memory.restore', (p, _) => noteJson('docs'));
      hub.on('memory.search', (p, _) => <dynamic>[]);
      hub.on('memory.review.list', (p, _) => null);
      await api.delete('p1', 'docs', 'v1');
      await api.restore('e1');
      await api.restore('e1', name: 'docs-antiga');
      await api.search('doc 119', external: true);
      expect(await api.pending(), isEmpty);
      await api.accept('a1');
      await api.reject('a1');
      await api.reject('a1', why: '  repetida ');
      await api.editProposal('a1', '', const MemNote(name: 'n', description: 'd'));
      expect(hub.sent('memory.delete').single, {'project': 'p1', 'name': 'docs', 'version': 'v1'});
      expect(hub.sent('memory.restore'), [
        {'id': 'e1'},
        {'id': 'e1', 'name': 'docs-antiga'}
      ]);
      expect(hub.sent('memory.search').single, {'query': 'doc 119', 'sessions': true, 'external': true});
      expect(hub.sent('memory.review.list').single, {'status': 'pending'});
      expect(hub.sent('memory.review.reject'), [
        {'id': 'a1'},
        {'id': 'a1', 'why': 'repetida'}
      ]);
      expect(hub.sent('memory.review.edit').single,
          {'id': 'a1', 'project': '', 'note': {'name': 'n', 'description': 'd', 'type': 'project', 'body': ''}});
    });

    test('memory.relay.set: pré-visualização e depois a revisão, com os mesmos dados', () async {
      hub.on('memory.relay.set', (p, _) => p['preview'] == true ? {'moving': 2, 'revision': 'r7'} : {'url': p['url'], 'hasToken': true});
      final pre = await api.relayPreview(url: 'wss://r.exemplo', token: 't', pin: 'ab');
      expect([pre.moving, pre.revision], [2, 'r7']);
      await api.relayCommit(url: 'wss://r.exemplo', token: 't', pin: 'ab', revision: pre.revision);
      await api.relayPreview(url: '');
      expect(hub.sent('memory.relay.set'), [
        {'url': 'wss://r.exemplo', 'pin': 'ab', 'token': 't', 'preview': true},
        {'url': 'wss://r.exemplo', 'pin': 'ab', 'token': 't', 'revision': 'r7'},
        {'url': '', 'preview': true}, // o relay das salas
      ]);
    });

    test('conectores e memória externa: os campos de cada pedido', () async {
      hub.on('memory.conn.preview', (p, _) => {'items': null, 'future': true});
      hub.on('memory.conn.create', (p, _) => {
            'connector': {'id': 'c1', 'name': 'x', 'state': 'registered'},
            'link': 'https://r/m/x#y',
            'password': 'gerada',
            'generated': true
          });
      hub.on('memory.conn.allow', (p, _) => {
            'connector': {'id': 'c1'},
            'held': [
              {'project': 'empresa', 'project_name': 'Empresa', 'name': 'n', 'description': '', 'reason': 'r', 'version': 'v', 'allowed': true}
            ]
          });
      hub.on('memory.conn.revoke', (p, _) => {
            'connector': {'id': 'c1', 'state': 'revoking'},
            'revoked': false
          });
      hub.on('memory.ext.setLinks', (p, _) => {'id': 'm1', 'state': 'current'});
      hub.on('memory.ext.notes', (p, _) => [noteJson('fora')]);

      final pre = await api.connPreview(all: true, projects: ['p1'], company: false);
      expect(pre.items, isEmpty);
      expect(pre.relay, '');
      final created = await api.connCreate(name: 'x', all: false, projects: ['p1'], company: true);
      expect([created.link, created.password, created.generated], ['https://r/m/x#y', 'gerada', true]);
      const held = HeldNote(project: 'empresa', name: 'n', version: 'v');
      expect((await api.connAllow('c1', held, true)).single.allowed, true);
      expect((await api.connRevoke('c1')).revoked, false);
      await api.extSetLinks('m1', {
        '*': ['empresa']
      }, {});
      expect((await api.extNotes('m1', 'x1')).single.name, 'fora');

      expect(hub.sent('memory.conn.preview').single, {'all': true, 'projects': <String>[], 'company': false});
      expect(hub.sent('memory.conn.create').single,
          {'all': false, 'projects': ['p1'], 'company': true, 'name': 'x', 'password': ''});
      expect(hub.sent('memory.conn.allow').single,
          {'id': 'c1', 'project': 'empresa', 'name': 'n', 'version': 'v', 'allow': true});
      expect(hub.sent('memory.ext.setLinks').single, {
        'id': 'm1',
        'links': {
          '*': ['empresa']
        },
        'names': <String, String>{}
      });
      expect(hub.sent('memory.ext.notes').single, {'id': 'm1', 'project': 'x1'});
    });

    test('segredos: só procura e lista — a API nem tem take nem apply', () async {
      hub.on('memory.secrets.scan', (p, _) => {'findings': null, 'notes': 0});
      hub.on('memory.secrets.list', (p, _) => {'findings': <dynamic>[]});
      expect((await api.secretsScan()).findings, isEmpty);
      expect(await api.secretsList(), isEmpty);
      await api.secretsScan(engine: 'claude', model: 'sonnet');
      expect(hub.sent('memory.secrets.scan'), [
        {'engine': '', 'model': '', 'effort': ''},
        {'engine': 'claude', 'model': 'sonnet', 'effort': ''}
      ]);
    });
  });

  group('diferenças e links', () {
    test('diferenças linha a linha', () {
      final d = lineDiff('a\nb\nc', 'a\nx\nc\nd');
      expect(d.map((l) => '${l.kind}${l.text}').toList(), [' a', '-b', '+x', ' c', '+d']);
      expect(lineDiff('', 'a').single.kind, '+');
      expect(lineDiff('a', '').single.kind, '-');
      expect(noteText(const MemNote(name: 'n', description: 'd', type: 'user', body: 'b')), 'd\n[user]\n\nb');
      expect(noteText(null), '');
    });

    test('atualizar um link: troca o endereço e o pin, mantém o segredo', () {
      final id = 'ab' * 16;
      final secret = 'S' * 43;
      final conns = [
        Connector(id: id, relay: 'https://novo.exemplo:8443', pin: 'c' * 64, state: 'published'),
        Connector(id: 'cd' * 16, relay: 'https://novo.exemplo', state: 'revoked'),
      ];
      expect(rewriteMemoryLink(' https://velho.exemplo/m/$id#$secret ', conns),
          'https://novo.exemplo:8443/m/$id#$secret&pin=${'c' * 64}');
      expect(rewriteMemoryLink('https://velho.exemplo/m/$id#$secret&pin=${'d' * 64}', conns), contains('&pin=${'c' * 64}'));
      expect(() => rewriteMemoryLink('https://velho.exemplo/m/$id', conns),
          throwsA(predicate((e) => '$e'.startsWith('Cola o link original completo'))));
      expect(() => rewriteMemoryLink('https://velho.exemplo/m/${'cd' * 16}#$secret', conns),
          throwsA(predicate((e) => '$e' == 'Esta instância não tem um conector ativo com esse ID.')));
    });
  });
}
