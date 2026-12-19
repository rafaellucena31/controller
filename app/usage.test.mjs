import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { renderToStaticMarkup } from 'react-dom/server';
import ts from 'typescript';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === './memauto') return next('./memauto.tsx', context);
    if (specifier === './chat') return { shortCircuit: true, url: 'data:text/javascript,export const EFFORTS=[],MODELS=[]' };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.tsx')) return next(url, context);
    const { outputText: source } = ts.transpileModule(readFileSync(new URL(url), 'utf8'), {
      fileName: 'component.tsx',
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.ReactJSX },
    });
    return { format: 'module', source, shortCircuit: true };
  },
});
const { UsageLine, useSessionUsage, trackUsage } = await import('./src/renderer/usage.tsx');

test('a linha distingue contas sem dados, contexto sem janela e compactações dos dois motores', () => {
  const seen = new Date().toISOString();
  const accounts = [
    { engine: 'claude', seen, windows: [{ name: 'five_hour', used: 53 }, { name: 'seven_day', used: 81, resets_at: seen }] },
    { engine: 'codex', windows: [] },
  ];
  const render = usage => renderToStaticMarkup(createElement(UsageLine, { accounts, usage }));
  const draft = render();
  assert.match(draft, /class="warn".*5 h: 53%.*semana: 81% .*renova .*visto às .*Claude 81%/s);
  assert.match(draft, /Codex sem dados/);
  assert.doesNotMatch(draft, /Conversa/);
  const usage = { engine: 'claude', total: { input: 5, output: 4, cache_read: 3, cache_write: 2 }, compactions: 1, context: { used: 48001, window: 0 } };
  assert.match(render(usage), /Conversa 48k tokens/);
  usage.context = { used: 19307, window: 1000000, compacted: true, pre: 367076 };
  assert.match(render(usage), /compactada: 367k → 19k.*Conversa 19k \/ 1M \(2%\) ↘/s);
  usage.engine = 'codex';
  usage.context.used = 0;
  assert.match(render(usage), /Conversa — ↘/);
  usage.context = { used: 960000, window: 1000000 };
  assert.match(render(usage), /class="bad".*Conversa 960k \/ 1M \(96%\)/s);
});

test('só consulta conversas abertas, ignora respostas tardias e acompanha a visibilidade e os eventos', async t => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  globalThis.window = { HTMLIFrameElement: class {} };
  globalThis.document = new EventTarget();
  document.visibilityState = 'visible';
  const root = createRoot({ nodeType: 1, tagName: 'DIV', ownerDocument: document, addEventListener() {} });
  t.after(() => {
    act(() => root.unmount());
    delete globalThis.window;
    delete globalThis.document;
    delete globalThis.IS_REACT_ACT_ENVIRONMENT;
  });
  const calls = [];
  let tick, late, value;
  t.mock.method(globalThis, 'setInterval', (fn, delay) => {
    assert.equal(delay, 60000);
    tick = fn;
    return 0;
  });
  const client = {
    async call(method, { session }) {
      assert.equal(method, 'session.usage');
      calls.push(session);
      if (session === 'a') return new Promise(resolve => { late = resolve; });
      return { accounts: [], engine: 'codex' };
    },
  };
  function Probe({ session }) {
    value = useSessionUsage(client, session, true);
    return null;
  }
  const open = session => act(async () => root.render(createElement(Probe, { session })));
  await open(null);
  assert.deepEqual(calls, []);
  await open('a');
  await open('b');
  await act(async () => late({ engine: 'claude' }));
  assert.equal(value.usage.engine, 'codex');
  document.visibilityState = 'hidden';
  await act(async () => tick());
  assert.deepEqual(calls, ['a', 'b']);
  document.visibilityState = 'visible';
  await act(async () => { document.dispatchEvent(new Event('visibilitychange')); });
  await act(async () => tick());
  const turn = trackUsage(value.refresh);
  await act(async () => turn.event({ type: 'system', subtype: 'compact_boundary' }));
  await act(async () => turn.event({ type: 'result' }));
  await act(async () => turn.finish());
  await act(async () => trackUsage(value.refresh).finish());
  assert.deepEqual(calls, ['a', 'b', 'b', 'b', 'b', 'b', 'b']);
  await open(null);
  assert.equal(value.usage, undefined);
  assert.deepEqual(value.accounts, []);
});
