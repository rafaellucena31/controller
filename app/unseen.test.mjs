// node unseen.test.mjs
import assert from 'node:assert/strict';
import test from 'node:test';
import { UNSEEN_CAP, clearUnseen, dropUnseenProject, markUnseen, moveUnseen, parseUnseen, projectUnseen } from './src/renderer/unseen.ts';

test('a resposta que chega sem a conversa à vista fica por ver, e sobe ao projeto', () => {
  const none = {};
  assert.equal(markUnseen(none, 's1', 'p1', true), none, 'vista: nada muda');
  assert.equal(markUnseen(none, '', 'p1', false), none, 'sem conversa não há marca');
  const one = markUnseen(none, 's1', 'p1', false);
  assert.deepEqual(one, { s1: 'p1' });
  assert.deepEqual(none, {}, 'o anterior não é mexido');
  assert.equal(markUnseen(one, 's1', 'p1', false), one, 'já estava: não redesenha');
  const two = markUnseen(markUnseen(one, 's2', 'p1', false), 's9', 'p2', false);
  assert.equal(projectUnseen(two, 'p1'), 2);
  assert.equal(projectUnseen(two, 'p2'), 1);
  assert.equal(projectUnseen(two, 'p3'), 0);
});

test('abrir a conversa tira a marca; as outras ficam', () => {
  const u = { s1: 'p1', s2: 'p1' };
  assert.deepEqual(clearUnseen(u, 's1'), { s2: 'p1' });
  assert.deepEqual(u, { s1: 'p1', s2: 'p1' });
  assert.equal(clearUnseen(u, 'outra'), u);
  assert.equal(projectUnseen(clearUnseen(clearUnseen(u, 's1'), 's2'), 'p1'), 0);
});

test('a conversa que ganha id no hub, ou muda de projeto, leva a marca consigo', () => {
  const u = { '~1': 'p1', s2: 'p1' };
  assert.deepEqual(moveUnseen(u, '~1', 's7'), { s7: 'p1', s2: 'p1' });
  assert.deepEqual(Object.keys(moveUnseen(u, '~1', 's7')), ['s7', 's2'], 'fica no mesmo lugar');
  assert.deepEqual(moveUnseen(u, 's2', 's2', 'p2'), { '~1': 'p1', s2: 'p2' });
  assert.equal(moveUnseen(u, 's2', 's2'), u);
  assert.equal(moveUnseen(u, 's2', 's2', 'p1'), u);
  assert.equal(moveUnseen(u, 'outra', 's8'), u);
  assert.equal(moveUnseen(u, 's2', ''), u);
});

test('apagar um projeto tira as marcas das conversas dele', () => {
  const u = { s1: 'p1', s2: 'p2', s3: 'p1' };
  assert.deepEqual(dropUnseenProject(u, 'p1'), { s2: 'p2' });
  assert.equal(dropUnseenProject(u, 'p9'), u);
});

test('não se guardam marcas sem fim: saem as mais antigas, e a que se repete passa a ser a mais recente', () => {
  let u = {};
  for (let i = 0; i < UNSEEN_CAP; i++) u = markUnseen(u, `s${i}`, 'p1', false);
  assert.equal(Object.keys(u).length, UNSEEN_CAP);
  u = markUnseen(u, 'nova', 'p1', false);
  assert.equal(Object.keys(u).length, UNSEEN_CAP);
  assert.equal('s0' in u, false);
  assert.equal('s1' in u, true);
  assert.equal(Object.keys(u).at(-1), 'nova');
  // A mesma conversa, agora noutro projeto: vai para o fim, sem crescer.
  u = markUnseen(u, 's1', 'p2', false);
  assert.equal(Object.keys(u).length, UNSEEN_CAP);
  assert.equal(Object.keys(u).at(-1), 's1');
  assert.equal(u.s1, 'p2');
});

test('o que ficou guardado: lê o que percebe e ignora o resto', () => {
  assert.deepEqual(parseUnseen(JSON.stringify({ s1: 'p1', s2: 7, '': 'p1', s3: '', s4: 'p2' })), { s1: 'p1', s4: 'p2' });
  for (const bad of [null, '', '[', '[]', '["p1","p2"]', '"x"', 'null', '7']) assert.deepEqual(parseUnseen(bad), {});
  const many = Object.fromEntries(Array.from({ length: UNSEEN_CAP + 2 }, (_, i) => [`s${i}`, 'p1']));
  const read = parseUnseen(JSON.stringify(many));
  assert.equal(Object.keys(read).length, UNSEEN_CAP);
  assert.equal('s1' in read, false);
  assert.equal('s2' in read, true);
});
