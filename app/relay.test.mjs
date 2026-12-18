// node relay.test.mjs
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';
import ts from 'typescript';
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { renderToStaticMarkup } from 'react-dom/server';

registerHooks({
  load(url, context, next) {
    if (!url.endsWith('.tsx')) return next(url, context);
    const { outputText: code } = ts.transpileModule(readFileSync(new URL(url), 'utf8'), {
      fileName: 'component.tsx',
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.ReactJSX },
    });
    return { format: 'module', source: code, shortCircuit: true };
  },
});
const { MemoryRelayForm } = await import('./src/renderer/memrelay.tsx');
const { CoworkDialog, useCoworkLinks } = await import('./src/renderer/coworking.tsx');

test('as definições permitem reparar sem assumir o relay das salas', () => {
  const initial = { unreadable: true, url: '', pin: '', rooms: true, connectors: 1, pending: 0 };
  const html = renderToStaticMarkup(createElement(MemoryRelayForm, { initial }));
  assert.match(html, /Configuração ilegível/);
  assert.match(html, /<input type="password"/);
  assert.match(html, /<button [^>]*>Usar o relay das salas/);
  assert.doesNotMatch(html, /Relay em uso|Atualizar um link/);
});

test('as definições mostram as limpezas por confirmar', () => {
  const initial = { pending: 2, own: true, url: 'wss://relay.exemplo', pin: '' };
  const html = renderToStaticMarkup(createElement(MemoryRelayForm, { initial }));
  assert.match(html, /2 limpezas.*por confirmar/);
});

test('um link pendente permite revogar e não permite copiar', () => {
  const share = { session: 's', id: 'a', pending: true, guests: [], created: new Date().toISOString() };
  const list = { enabled: true, shares: [share] };
  const html = renderToStaticMarkup(createElement(CoworkDialog, { session: 's', list }));
  assert.match(html, /A aguardar registo/);
  assert.doesNotMatch(html, /aria-label="Link"/);
  assert.match(html, /<button [^>]*disabled[^>]*>Copiar link/);
  assert.match(html, /<button type="button" class="danger">Revogar/);
});

// Executar os hooks com o React real. Só precisamos dos elementos devolvidos
// e dos seus handlers, sem criar nós HTML nem simular o layout.
function mount(t, render) {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  globalThis.window = { HTMLIFrameElement: class {} };
  const doc = { addEventListener() {} };
  const root = createRoot({ nodeType: 1, tagName: 'DIV', ownerDocument: doc, addEventListener() {} });
  let value;
  function Probe({ arg }) {
    value = render(arg);
    return null;
  }
  t.after(() => {
    act(() => root.unmount());
    delete globalThis.window;
    delete globalThis.IS_REACT_ACT_ENVIRONMENT;
  });
  return {
    render: arg => act(() => { root.render(createElement(Probe, { arg })); }),
    get value() { return value; },
  };
}

function fakeClient() {
  const calls = [];
  return {
    calls,
    call(method, params, chunk) {
      const job = Promise.withResolvers();
      calls.push({ method, params, chunk, ...job });
      return job.promise;
    },
  };
}

test('reparar o relay confirma a revisão da pré-visualização e acompanha a limpeza', async t => {
  const client = fakeClient();
  const initial = { unreadable: true, url: '', pin: '', rooms: true, connectors: 1, pending: 0 };
  const form = mount(t, () => MemoryRelayForm({ client, initial }));
  const html = () => renderToStaticMarkup(form.value);
  const target = { url: 'wss://novo.exemplo', pin: 'a'.repeat(64), token: 'teste' };
  let poll;
  t.mock.method(globalThis, 'setInterval', fn => { poll = fn; });
  form.render();
  const prompts = [];
  window.confirm = text => { prompts.push(text); return prompts.length === 2; };
  const labels = form.value.props.children.filter(x => x?.type === 'label');
  act(() => {
    for (const [i, value] of [target.url, target.token, target.pin].entries()) {
      const input = labels[i].props.children.find(x => x?.type === 'input');
      input.props.onChange({ target: { value } });
    }
  });
  for (const i of [0, 1]) {
    act(() => form.value.props.onSubmit({ preventDefault() {} }));
    assert.equal(client.calls.length, i + 1);
    const preview = client.calls[i];
    assert.equal(preview.method, 'memory.relay.set');
    assert.deepEqual(preview.params, { ...target, preview: true });
    assert.equal(prompts.length, i);
    await act(async () => preview.resolve({ moving: 1, revision: 'r' + i }));
    assert.match(prompts[i], /novo\.exemplo.*[\s\S]*1 conector/);
    if (!i) assert.equal(client.calls.length, 1);
  }
  assert.equal(client.calls.length, 3);
  const save = client.calls[2];
  assert.equal(save.method, 'memory.relay.set');
  assert.deepEqual(save.params, { ...target, revision: 'r1' });
  assert.match(html(), /Configuração ilegível/);
  await act(async () => save.resolve({ ...initial, unreadable: false, own: true, url: target.url, pending: 1 }));
  assert.match(html(), /uma limpeza por confirmar/);
  assert.doesNotMatch(html(), /Configuração ilegível|value="teste"/);
  const refreshing = poll();
  assert.equal(client.calls[3].method, 'memory.relay.get');
  await act(async () => { client.calls[3].resolve({ pending: 0 }); await refreshing; });
  assert.doesNotMatch(html(), /limpeza por confirmar/);
});

test('attach espera pela lista da ligação, ignora pendentes e repete após falha', async t => {
  const client = fakeClient();
  const { calls } = client;
  const owner = () => ({ root: 'pasta' });
  const errors = [], saved = [];
  const save = on => saved.push(on);
  const fail = e => errors.push(e);
  const links = mount(t, c => useCoworkLinks(c, owner, save, fail));
  const list = (watch, pending) => act(() => {
    watch.chunk({ enabled: true, shares: [{ id: 'a', pending }] });
  });
  links.render(client);
  assert.equal(calls[0].method, 'cowork.watch');
  list(calls[0], false);
  assert.equal(calls[1].method, 'cowork.attach');
  links.render(null);
  assert.equal(links.value, null);
  links.render(client);
  assert.equal(calls[2].method, 'cowork.watch');
  list(calls[0], false);
  assert.equal(links.value, null);
  list(calls[2], true);
  assert.deepEqual(saved, [true, true]);
  assert.equal(calls.length, 3);
  list(calls[2], false);
  assert.equal(calls[3].method, 'cowork.attach');
  assert.deepEqual(calls[3].params, { id: 'a', root: 'pasta' });
  await act(async () => { calls[0].reject(new Error('watch antigo')); calls[1].reject(new Error('antigo')); });
  list(calls[2], false);
  assert.equal(calls.length, 4);
  await act(async () => calls[3].reject(new Error('falhou')));
  assert.equal(errors.length, 1);
  list(calls[2], false);
  assert.equal(calls[4].method, 'cowork.attach');
  assert.deepEqual(calls[4].params, calls[3].params);
  await act(async () => calls[4].resolve({}));
  list(calls[2], false);
  assert.equal(calls.length, 5);
});
