// node relay.test.mjs
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';
import ts from 'typescript';
import { createElement } from 'react';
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
const { CoworkDialog } = await import('./src/renderer/coworking.tsx');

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
