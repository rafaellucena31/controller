// node projects.test.mjs
import assert from 'node:assert/strict';
import test from 'node:test';
import { moveInLists, patchSession, restoreExpanded, shortPath, unlistedChats, withExpanded } from './src/renderer/projects.ts';

const projects = [{ id: 'a' }, { id: 'b' }, { id: 'c' }];

test('as setas são independentes e abrir um projeto já expandido não o recolhe', () => {
  const first = new Set(['a']);
  const both = withExpanded(first, 'b', true);
  assert.deepEqual([...first], ['a']);
  assert.deepEqual([...both], ['a', 'b']);
  assert.equal(withExpanded(both, 'a', true), both);
  assert.deepEqual([...withExpanded(both, 'a', false)], ['b']);
  assert.deepEqual([...both], ['a', 'b']);
});

test('ao arrancar repõe os projetos existentes e inclui sempre o da conversa aberta', () => {
  const saved = JSON.stringify(['a', 'removido', 'c', 'a', 1]);
  assert.deepEqual([...restoreExpanded(saved, projects, 'b')], ['a', 'c', 'b']);
  for (const bad of [null, '{}', '[']) {
    assert.deepEqual([...restoreExpanded(bad, projects, 'a')], ['a']);
  }
  assert.deepEqual([...restoreExpanded(saved, [], null)], []);
});

const a = { id: '1', project: 'a', title: 'Primeira' };
const b = { id: '2', project: 'b', title: 'Segunda', engine: 'codex' };
const lists = new Map([['a', [a]], ['b', [b]]]);

test('nome e memória de outra conversa mudam só no projeto dela', () => {
  const named = patchSession(lists, 'b', '2', { title: 'Novo' });
  const linked = patchSession(named, 'b', '2', { memory_from: ['c'] });
  assert.equal(linked.get('a'), lists.get('a'));
  assert.deepEqual(linked.get('b'), [{ ...b, title: 'Novo', memory_from: ['c'] }]);
  assert.equal(b.title, 'Segunda');
  assert.equal(patchSession(lists, 'a', '2', { title: 'Errado' }), lists);
});

test('mover usa a origem da conversa, mantém a versão mais recente e não duplica o destino', () => {
  const named = patchSession(lists, 'b', '2', { title: 'Novo' });
  const moved = moveInLists(named, b, 'a');
  assert.deepEqual(moved.get('b'), []);
  assert.deepEqual(moved.get('a'), [{ ...b, project: 'a', title: 'Novo' }, a]);
  assert.deepEqual(named.get('a'), [a]);
  const again = moveInLists(new Map(lists).set('a', moved.get('a')), b, 'a');
  assert.deepEqual(again.get('a').map(s => s.id), ['2', '1']);
  assert.deepEqual(moveInLists(lists, b, 'c').get('c'), [{ ...b, project: 'c' }]);
});

test('apagar preserva as restantes listas e uma resposta tardia não recria a conversa', () => {
  const removed = moveInLists(lists, b);
  assert.deepEqual(removed.get('b'), []);
  assert.equal(removed.get('a'), lists.get('a'));
  assert.equal(patchSession(removed, 'b', '2', { title: 'Tarde' }), removed);
});

test('conversas novas, forks e pedidos na fila aparecem no projeto certo até serem listados', () => {
  const draft = { project: 'a', busy: true, queue: [] };
  const fork = { project: 'b', busy: true, queue: [], hubSession: '2' };
  const queued = { project: 'b', busy: false, queue: [{}] };
  const chats = new Map([
    ['~1', draft], ['~2', fork], ['3', queued], ['1', draft], ['4', { ...draft, busy: false }],
  ]);
  const groups = unlistedChats(chats, lists);
  assert.deepEqual(groups.get('a'), [['~1', draft]]);
  assert.deepEqual(groups.get('b'), [['~2', fork], ['3', queued]]);
  chats.delete('~2');
  chats.set('5', fork);
  assert.deepEqual(unlistedChats(chats, new Map(lists).set('b', [b, { id: '5' }])).get('b'), [['3', queued]]);
});

test('a pasta conserva o início e o fim, sem cortar caracteres, e volta a caber por inteiro', () => {
  const path = 'C:/📂/projetos/cliente';
  const fit = n => text => Array.from(text).length <= n;
  assert.equal(shortPath(path, fit(10)), 'C:/📂…iente');
  assert.equal(shortPath(path, fit(9)), 'C:/📂…ente');
  assert.equal(shortPath(path, fit(1)), '…');
  assert.equal(shortPath(path, fit(Array.from(path).length)), path);
});
