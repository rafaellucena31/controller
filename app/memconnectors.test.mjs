// node memconnectors.test.mjs
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';
import ts from 'typescript';
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { Simulate } from 'react-dom/test-utils';

const relay = 'https://relay.exemplo';
const link = relay + '/m/' + 'a'.repeat(32) + '#' + 'b'.repeat(43);
const password = 'apenas-um-teste';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === './memconnectors') return next('./memconnectors.tsx', context);
    if (specifier === 'react' && context.parentURL.endsWith('/memconnectors.tsx')) {
      return { shortCircuit: true, url: import.meta.url + '?react' };
    }
    if (specifier === './memauto') return next('./memauto.tsx', context);
    if (specifier === './md' || specifier === './chat') {
      return { shortCircuit: true, url: 'data:text/javascript,export const Markdown=({text})=>text,EFFORTS=[],MODELS=[]' };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    // Verificar o estado em cada renderização, mesmo antes de fechar.
    if (url === import.meta.url + '?react') {
      return { format: 'module', shortCircuit: true, source: `
        export * from 'react';
        import { useState as state } from 'react';
        export function useState(initial) {
          const pair = state(initial);
          const value = JSON.stringify(pair[0]) ?? '';
          if (value.includes('${link}') || value.includes('${password}')) throw Error('Segredo no estado do React');
          return pair;
        }` };
    }
    if (!url.endsWith('.tsx')) return next(url, context);
    const { outputText: source } = ts.transpileModule(readFileSync(new URL(url), 'utf8'), {
      fileName: 'component.tsx',
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.ReactJSX },
    });
    return { format: 'module', source, shortCircuit: true };
  },
});
const { MemoryView, useMemoryReview } = await import('./src/renderer/memory.tsx');
const { MemoryAutoSettings } = await import('./src/renderer/memauto.tsx');
const { ProjectExternalPicker, createProjectWithMemory } = await import('./src/renderer/memconnectors.tsx');

// DOM mínimo para o React montar os componentes e ligar/desligar os refs
// reais dos campos. Distinguir a propriedade value dos atributos HTML.
class Element {
  nodeType = 1;
  children = [];
  attrs = {};
  value = '';
  constructor(doc, name) {
    this.ownerDocument = doc;
    this.tagName = this.nodeName = name.toUpperCase();
  }
  addEventListener() {}
  focus() {}
  setAttribute(name, value) { this.attrs[name] = String(value); }
  removeAttribute(name) { delete this.attrs[name]; }
  appendChild(child) { this.insertBefore(child, null); }
  insertBefore(child, before) {
    child.parentNode?.removeChild(child);
    child.parentNode = this;
    this.children.splice(before ? this.children.indexOf(before) : this.children.length, 0, child);
  }
  removeChild(child) {
    this.children.splice(this.children.indexOf(child), 1);
    child.parentNode = null;
  }
  get options() { return this.children; }
  get firstChild() { return this.children[0]; }
  get lastChild() { return this.children.at(-1); }
  get textContent() { return this.children.map(x => x.nodeValue ?? x.textContent).join(''); }
  set textContent(value) {
    this.children = [];
    if (value) this.appendChild(this.ownerDocument.createTextNode(value));
  }
  find(tag) {
    if ('hidden' in this.attrs) return [];
    return [ ...(this.tagName === tag ? [this] : []), ...this.children.flatMap(n => n.find?.(tag) ?? []) ];
  }
  button(text) { return this.find('BUTTON').find(n => n.textContent === text); }
  // O React procura os outros botões de opção com o mesmo nome.
  querySelectorAll() {
    return [];
  }
  field(text) {
    const label = this.find('LABEL').find(n => n.textContent.startsWith(text));
    assert.ok(label, 'campo ' + text);
    return label.find('INPUT')[0] ?? label.find('SELECT')[0];
  }
}

const connector = { id: 'c', name: 'Equipa', relay, projects: [], state: 'published', published: '2026-03-01T10:00:00Z', all: true };
const ext = { id: 'x', name: 'Equipa externa', alias: 'equipa', relay, projects: [], links: {}, state: 'current', checked: '2026-03-01T10:00:00Z' };

function MemoryPage(props) {
  const review = useMemoryReview(props.client, props.connected);
  return createElement(MemoryView, { ...props, review });
}

async function mount(t, handlers = {}, view = props => createElement(MemoryPage, props)) {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  globalThis.window = { HTMLIFrameElement: class {} };
  const doc = {
    addEventListener() {},
    createElement(name) { return new Element(this, name); },
    createTextNode(nodeValue) { return { nodeType: 3, nodeValue }; },
  };
  const dom = doc.createElement('div');
  const root = createRoot(dom);
  t.after(() => {
    act(() => root.unmount());
    delete globalThis.window;
    delete globalThis.IS_REACT_ACT_ENVIRONMENT;
  });
  const calls = [];
  const replies = {
    'memory.info': { enabled: true, external: true },
    'memory.relay.get': { url: relay, hasToken: true },
    'memory.config.get': {}, 'memory.review.list': [], 'session.list': [], 'memory.journal': [],
    'memory.conn.list': [], 'memory.ext.list': [], ...handlers,
  };
  const client = {
    async call(method, params) {
      calls.push(method);
      const reply = replies[method];
      if (reply === undefined) throw new Error('Pedido inesperado ' + method);
      return typeof reply === 'function' ? reply(params) : reply;
    },
  };
  const projects = [{ id: 'p', name: 'Local' }];
  const props = { client, projects, connected: true, fail: assert.fail };
  const render = async () => act(async () => { root.render(view(props)); });
  await render();
  return { dom, calls, replies, render, props };
}

async function click(dom, text) {
  const button = dom.button(text);
  assert.ok(button, 'botão ' + text);
  assert.ok(!('disabled' in button.attrs), 'botão ativo ' + text);
  await act(async () => { Simulate.click(button); });
}

function change(dom, text, value) {
  const field = dom.field(text);
  assert.ok(!('disabled' in field.attrs), 'campo ativo ' + text);
  act(() => {
    if (value !== undefined) field.value = value;
    Simulate.change(field);
  });
}

test('hub antigo esconde ambos os ecrãs, mesmo ao trocar de ligação', async t => {
  const { dom, calls, replies, props, render } = await mount(t);
  assert.ok(dom.button('Partilha') && dom.button('Memória externa'));
  await click(dom, 'Partilha');
  replies['memory.info'] = { enabled: true };
  props.client = { ...props.client };
  calls.length = 0;
  await render();
  assert.ok(!dom.button('Partilha') && !dom.button('Memória externa'));
  assert.ok(dom.button('Hoje'));
  assert.ok(!calls.some(m => /^memory\.(conn|ext|relay)\./.test(m)));
});

test('partilha vazia sem relay aponta para as Definições e impede criar', async t => {
  const { dom } = await mount(t, { 'memory.relay.get': { url: '', hasToken: false } });
  await click(dom, 'Partilha');
  assert.match(dom.textContent, /Ainda não há conectores/);
  assert.match(dom.textContent, /Definições → Relay das memórias/);
  assert.ok('disabled' in dom.button('Novo conector').attrs);
});

test('criar exige pré-visualizar o âmbito atual e só mostra os segredos uma vez', async t => {
  const scopes = [];
  const { dom, calls, replies } = await mount(t, {
    'memory.conn.preview': scope => {
      scopes.push(scope);
      return { relay, future: scope.all, items: [{ id: 'p', name: 'Local', sending: 3, held: [{ name: 'config', reason: 'parece ter um segredo' }] }] };
    },
    'memory.conn.create': data => {
      assert.deepEqual(data, { name: 'Equipa', all: true, company: true, projects: [], password: '' });
      return { connector, link, password, warning: 'a aguardar confirmação' };
    },
  });
  const copied = [];
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText(s) { copied.push(s); } } });
  t.after(() => { delete navigator.clipboard; });
  await click(dom, 'Partilha');
  await click(dom, 'Novo conector');
  assert.ok(!dom.button('Criar'));
  change(dom, 'Nome do conector', 'Equipa');
  change(dom, 'Local');
  await click(dom, 'Pré-visualizar');
  assert.match(dom.textContent, /A enviar: 3.*Retidas: 1.*config.*parece ter um segredo/);
  change(dom, 'Todos os projetos');
  change(dom, 'Incluir a memória');
  assert.ok(!dom.button('Criar'));
  await click(dom, 'Pré-visualizar');
  assert.deepEqual(scopes, [{ all: false, company: false, projects: ['p'] }, { all: true, company: true, projects: [] }]);
  assert.match(dom.textContent, /projetos que criares no futuro/);
  await click(dom, 'Criar');
  assert.ok(calls.includes('memory.conn.create'));
  assert.match(dom.textContent, /a aguardar confirmação.*Não voltam a ser mostrados/);
  const fields = [dom.field('Link'), dom.field('Password')];
  assert.ok(fields[0].value === link && fields[1].value === password);
  assert.ok(fields.every(f => !f.attrs.value && !f.attrs.title && !f.defaultValue));
  await click(dom, 'Copiar link');
  await click(dom, 'Copiar password');
  assert.ok(copied.length === 2 && copied[0] === link && copied[1] === password);
  replies['memory.conn.list'] = [connector];
  await click(dom, 'Fechar');
  assert.ok(fields.every(f => !f.value));
  assert.equal(dom.find('INPUT').length, 0);
  assert.ok(!dom.textContent.includes(link) && !dom.textContent.includes(password));
  await click(dom, 'Novo conector');
  assert.ok(!dom.button('Copiar link') && !dom.button('Copiar password'));
  assert.ok(dom.find('INPUT').every(f => !f.value));
});

test('sair enquanto cria limpa a password e descarta uma resposta tardia', async t => {
  const job = Promise.withResolvers();
  let received = false;
  const { dom } = await mount(t, {
    'memory.conn.preview': { relay, items: [] },
    'memory.conn.create': data => { received = data.password === password; return job.promise; },
  });
  await click(dom, 'Partilha');
  await click(dom, 'Novo conector');
  change(dom, 'Nome do conector', 'Equipa');
  change(dom, 'Local');
  await click(dom, 'Pré-visualizar');
  const input = dom.field('Password opcional');
  change(dom, 'Password opcional', password);
  await click(dom, 'Criar');
  assert.ok(received && !input.value);
  assert.match(dom.textContent, /A comunicar com o hub…/);
  assert.ok('disabled' in dom.button('Criar').attrs);
  await click(dom, 'Hoje');
  await act(async () => job.resolve({ connector, link, password }));
  await click(dom, 'Partilha');
  assert.ok(!dom.button('Copiar link'));
});

test('estados, sincronização, confirmação da revogação e eliminação local', async t => {
  const { dom, calls, replies } = await mount(t, {
    'memory.conn.list': [connector, ...[
      { state: 'registering' }, { state: 'registered' }, { pending: true }, { halted: true, error: 'falha no relay' },
    ].map((extra, i) => ({ ...connector, id: String(i), all: false, projects: [{ id: 'p', name: 'Projeto A' }], company: true, ...extra }))],
    'memory.conn.sync': ({ id }) => ({ ...connector, id, pending: true }),
    'memory.conn.revoke': { connector: { ...connector, state: 'revoking' }, revoked: false },
    'memory.conn.delete': { deleted: true },
  });
  await click(dom, 'Partilha');
  for (const text of ['Todos os projetos, incluindo os futuros', 'Projeto A · Empresa', relay, 'Publicado em', 'A registar',
    'Registado · a aguardar publicação', 'Por confirmar', 'Parado', 'falha no relay']) assert.ok(dom.textContent.includes(text), text);
  await click(dom, 'Sincronizar agora');
  assert.match(dom.textContent, /Sincronização pedida/);
  const prompts = [];
  window.confirm = text => { prompts.push(text); return prompts.length > 1; };
  await click(dom, 'Revogar');
  assert.match(prompts[0], /mantém a sua cópia/);
  assert.ok(!calls.includes('memory.conn.revoke'));
  await click(dom, 'Revogar');
  assert.match(dom.textContent, /A revogar · por confirmar/);
  assert.ok(!dom.button('Apagar'));
  replies['memory.conn.list'] = [{ ...connector, state: 'revoked' }];
  await click(dom, 'Atualizar lista');
  assert.match(dom.textContent, /Revogado/);
  assert.ok(!dom.button('Revogar') && !dom.button('Sincronizar agora'));
  await click(dom, 'Apagar');
  assert.match(dom.textContent, /Ainda não há conectores/);
});

test('retidas exige confirmação e autoriza apenas a versão apresentada', async t => {
  const note = { name: 'config', version: 'v1', project: 'p', project_name: 'Local', reason: 'parece ter um segredo', allowed: false };
  const sent = [];
  const { dom } = await mount(t, {
    'memory.conn.list': [connector],
    'memory.conn.held': [note],
    'memory.conn.allow': data => { sent.push(data); return { connector, held: [{ ...note, allowed: data.allow }] }; },
  });
  await click(dom, 'Partilha');
  await click(dom, 'Notas retidas');
  assert.match(dom.textContent, /Local · config.*parece ter um segredo/);
  window.confirm = () => false;
  await click(dom, 'Enviar mesmo assim');
  assert.equal(sent.length, 0);
  window.confirm = () => true;
  await click(dom, 'Enviar mesmo assim');
  assert.deepEqual(sent, [{ id: 'c', project: 'p', name: 'config', version: 'v1', allow: true }]);
  await click(dom, 'Voltar a reter');
  assert.equal(sent[1].allow, false);
});

const remote = { id: 'a', name: 'Remoto', notes: 3, suggest: 'remoto' };
const company = { id: 'empresa', name: 'Empresa', notes: 2, suggest: 'empresa' };

test('Ver, nomes locais, alias, ligações por projeto e para todos, limpeza e remoção', async t => {
  let added;
  const { dom, calls } = await mount(t, {
    'memory.ext.probe': data => {
      assert.ok(data.link === link && data.password === password);
      return { ...ext, projects: [remote, company] };
    },
    'memory.ext.add': ({ link: l, password: p, ...data }) => {
      assert.ok(l === link && p === password);
      added = data;
      return { ...ext, alias: data.alias, links: data.links, projects: [{ ...remote, local: 'novo', pending: true }, { ...company, local: 'empresa' }] };
    },
    'memory.ext.remove': { removed: true },
  });
  await click(dom, 'Memória externa');
  assert.match(dom.textContent, /conversas dos projetos ligados leem estas notas/);
  await click(dom, 'Adicionar memória');
  change(dom, 'Link da memória', link);
  change(dom, 'Password', password);
  const fields = [dom.field('Link da memória'), dom.field('Password')];
  assert.ok(fields.every(f => f.attrs.type === 'password' && !f.attrs.value && !f.attrs.title));
  await click(dom, 'Ver');
  assert.ok(dom.textContent.includes(ext.name) && dom.textContent.includes(relay));
  change(dom, 'Password', password);
  assert.ok(!dom.button('Adicionar'));
  await click(dom, 'Ver');
  assert.equal(dom.field('Remoto').value, 'remoto');
  change(dom, 'Remoto', 'novo');
  change(dom, 'Alias', '-erro');
  assert.ok('disabled' in dom.button('Adicionar').attrs);
  change(dom, 'Alias', 'als-1');
  const [all, mine] = dom.find('DIV').filter(n => n.attrs.class === 'task' && n.find('INPUT').length);
  change(all, 'Empresa');
  change(mine, 'Remoto');
  await click(dom, 'Adicionar');
  assert.deepEqual(added, { alias: 'als-1', links: { '*': ['empresa'], p: ['a'] }, names: { a: 'novo', empresa: 'empresa' } });
  assert.ok(fields.every(f => !f.value));
  assert.equal(dom.find('INPUT').length, 0);
  assert.match(dom.textContent, /Local → Remoto · novo · por descarregar/);
  await click(dom, 'Mudar ligações');
  assert.ok(dom.find('INPUT').every(f => f.attrs.type === 'checkbox'));
  await click(dom, 'Cancelar');
  window.confirm = () => false;
  await click(dom, 'Remover');
  assert.ok(!calls.includes('memory.ext.remove'));
  window.confirm = () => true;
  await click(dom, 'Remover');
  assert.match(dom.textContent, /Ainda não há memórias externas/);
});

test('sair do formulário limpa os dois campos, mesmo após erro do hub', async t => {
  const { dom } = await mount(t, { 'memory.ext.probe': () => { throw new Error('a password não abre esta memória'); } });
  await click(dom, 'Memória externa');
  await click(dom, 'Adicionar memória');
  change(dom, 'Link da memória', link);
  change(dom, 'Password', password);
  const fields = dom.find('INPUT');
  await click(dom, 'Ver');
  assert.match(dom.textContent, /a password não abre esta memória/);
  await click(dom, 'Partilha');
  assert.ok(fields.every(f => !f.value));
});

const frozen = { ...ext, state: 'frozen', reason: 'bad_token', frozen_at: ext.checked };

test('quatro estados externos, erro e botões de sincronização por memória', async t => {
  const synced = [];
  const { dom } = await mount(t, {
    'memory.ext.list': [ext, { ...ext, id: 's', state: 'stale', stale_at: ext.checked, reason: 'network', error: 'falhou a ligação' },
      { ...frozen, id: 'f' }, { ...frozen, id: 'r', reason: 'revoked' }],
    'memory.ext.sync': ({ id }) => { synced.push(id); return { ...ext, id }; },
  });
  await click(dom, 'Memória externa');
  const [current, stale, denied, revoked] = dom.find('SECTION');
  assert.match(current.textContent, /Em dia, verificada às \d/);
  assert.match(stale.textContent, /Desatualizada desde \d.*falhou a ligação/);
  assert.match(denied.textContent, /Sem acesso desde \d.*cópia congelada/);
  assert.match(revoked.textContent, /Revogada em \d.*cópia congelada/);
  assert.ok(current.button('Atualizar agora') && stale.button('Atualizar agora'));
  assert.ok(!denied.button('Atualizar agora') && denied.button('Verificar de novo'));
  assert.ok(!revoked.button('Atualizar agora') && !revoked.button('Verificar de novo'));
  await click(stale, 'Atualizar agora');
  await click(denied, 'Verificar de novo');
  assert.deepEqual(synced, ['s', 'f']);
});

test('cópia congelada só permite ligar a cópia e desligar, mantendo o erro do hub', async t => {
  const requests = [];
  const { dom } = await mount(t, {
    'memory.ext.list': [{ ...frozen, projects: [{ ...remote, mirrored: true, local: 'fixo' }, company], links: { p: ['a'] } }],
    'memory.ext.setLinks': data => {
      requests.push(data);
      if (requests.length === 1) throw new Error('o projeto externo a não está nesta memória');
      return { ...frozen, links: data.links, projects: [{ ...remote, mirrored: true, local: 'fixo' }] };
    },
  });
  await click(dom, 'Memória externa');
  await click(dom, 'Mudar ligações');
  const [all, mine] = dom.find('DIV').filter(n => n.attrs.class === 'task' && n.find('INPUT').length);
  assert.ok('disabled' in all.field('Empresa').attrs);
  change(mine, 'Remoto');
  change(all, 'Remoto');
  await click(dom, 'Guardar ligações');
  assert.equal(requests[0].id, ext.id);
  assert.deepEqual(requests[0].links, { '*': ['a'] });
  assert.match(dom.textContent, /o projeto externo a não está nesta memória/);
  await click(dom, 'Guardar ligações');
  assert.match(dom.textContent, /Todos os meus projetos → Remoto · fixo/);
});

const note = { name: 'guia', description: 'Manual de instalação', type: 'reference' };
const mirrored = { ...remote, mirrored: true, local: 'fixo' };
const sources = 'id-privado/equipa/fixo, outro-id/sul/empresa, fonte desconhecida';

async function mountPicker(t, list) {
  let picks = {};
  const page = await mount(t, { 'memory.ext.list': list }, ({ client, fail }) =>
    createElement(ProjectExternalPicker, { client, fail, picks, onChange(next) { picks = next; } }));
  return { ...page, picks: () => picks };
}

test('projeto novo sem cópias disponíveis omite a linha externa', async t => {
  const { dom, calls } = await mountPicker(t, [ext, {
    ...frozen, id: 'f', projects: [remote, { ...company, local: 'empresa', pending: true }],
  }]);
  assert.deepEqual(calls, ['memory.ext.list']);
  assert.equal(dom.textContent, '');
  assert.equal(dom.find('INPUT').length, 0);
});

test('projeto novo oferece cópias utilizáveis, incluindo atualizações pendentes e congeladas', async t => {
  const { dom, picks, render } = await mountPicker(t, [
    { ...ext, links: { '*': ['empresa'] }, projects: [mirrored, { ...company, mirrored: true, local: 'empresa' },
      { ...mirrored, id: 'b', local: 'antigo', gone: true }, { ...remote, id: 'c', local: 'novo', pending: true }] },
    { ...ext, id: 's', alias: 'sul', state: 'stale', projects: [{ ...mirrored, pending: true }] },
    { ...frozen, id: 'f', alias: 'norte', projects: [{ ...mirrored, gone: true }, company] },
    { ...frozen, id: 'r', alias: 'oeste', reason: 'revoked', projects: [mirrored] },
  ]);
  assert.match(dom.textContent, /^Ler memória externa de:/);
  assert.equal(dom.firstChild.attrs.class, 'mem-pick');
  assert.deepEqual(dom.find('LABEL').map(n => n.textContent),
    ['equipa/fixo', 'equipa/empresa (todos os projetos)', 'sul/fixo', 'norte/fixo', 'oeste/fixo']);
  const all = dom.field('equipa/empresa');
  assert.ok(all.checked && 'disabled' in all.attrs);
  assert.deepEqual(picks(), {});
  const field = dom.field('equipa/fixo');
  let prevented = false;
  Simulate.mouseDown(field, { nativeEvent: { preventDefault() { prevented = true; } } });
  assert.ok(prevented, 'o nome mantém o foco');
  field.checked = true;
  change(dom, 'equipa/fixo');
  await render();
  assert.ok(field.checked && !dom.field('sul/fixo').checked);
  assert.deepEqual(picks(), { x: { a: 'equipa/fixo' } });
  field.checked = false;
  change(dom, 'equipa/fixo');
  assert.deepEqual(picks(), {});
});

const created = { id: 'novo', name: 'Novo' };

test('criar relê cada de-para, preserva alterações e omite ligações já cobertas', async t => {
  const sent = [];
  const { props, calls, replies, picks, dom, render } = await mountPicker(t, [
    { ...ext, projects: [mirrored, { ...company, mirrored: true, local: 'empresa' }] },
    { ...ext, id: 's', alias: 'sul', projects: [mirrored] },
  ]);
  for (const label of ['equipa/fixo', 'equipa/empresa', 'sul/fixo']) {
    dom.field(label).checked = true;
    change(dom, label);
    await render();
  }
  const links = { '*': ['b'], p: ['a'], outro: ['empresa'], novo: ['c'] };
  replies['project.create'] = data => {
    assert.deepEqual(data, { name: 'Novo', memory_from: ['p'] });
    replies['memory.ext.list'] = [{ ...ext, links }, { ...ext, id: 's' }];
    return created;
  };
  replies['memory.ext.setLinks'] = data => {
    sent.push(data);
    replies['memory.ext.list'] = [{ ...ext, id: 's', links: { '*': ['a'] } }];
    return { ...ext, links: data.links };
  };
  const warning = await createProjectWithMemory(props.client, 'Novo', ['p'], picks(), p => assert.deepEqual(p, created));
  assert.equal(warning, undefined);
  assert.deepEqual(calls, ['memory.ext.list', 'project.create', 'memory.ext.list', 'memory.ext.setLinks', 'memory.ext.list']);
  assert.deepEqual(sent, [{ id: 'x', links: { '*': ['b'], p: ['a'], outro: ['empresa'], novo: ['c', 'a', 'empresa'] }, names: {} }]);
  assert.deepEqual(links.novo, ['c']);
});

test('falhar uma ligação mantém o projeto, tenta as restantes e indica como recuperar', async t => {
  const opened = [];
  const sent = [];
  const { props, replies } = await mountPicker(t, [ext, { ...ext, id: 's' }]);
  replies['project.create'] = created;
  const error = 'o projeto externo a não está nesta memória';
  replies['memory.ext.setLinks'] = data => {
    sent.push([data.id, opened.length]);
    if (data.id === 'x') throw new Error(error);
    return { ...frozen, links: data.links, error: 'sem acesso' };
  };
  const picks = { x: { a: 'equipa/fixo' }, s: { a: 'sul/fixo' }, r: { a: 'removida/fixo' } };
  const warning = await createProjectWithMemory(props.client, 'Novo', [], picks, p => opened.push(p));
  assert.deepEqual(opened, [created]);
  assert.deepEqual(sent, [['x', 1], ['s', 1]]);
  assert.match(warning, /Projeto «Novo» criado.*equipa\/fixo.*removida\/fixo.*Memória → Memória externa → «Mudar ligações»/);
  assert.ok(warning.includes(error));
  assert.doesNotMatch(warning, /sul\/fixo/);
});

test('se falhar a releitura não grava o de-para antigo', async t => {
  const { props, replies, calls } = await mountPicker(t, [{ ...ext, projects: [mirrored] }]);
  replies['project.create'] = created;
  replies['memory.ext.list'] = () => { throw new Error('sem ligação ao hub'); };
  const warning = await createProjectWithMemory(props.client, 'Novo', [], { x: { a: 'equipa/fixo' } }, () => {});
  assert.match(warning, /equipa\/fixo.*sem ligação ao hub/);
  assert.deepEqual(calls, ['memory.ext.list', 'project.create', 'memory.ext.list']);
});

test('sem escolhas ou sem projeto criado não há pedidos externos', async () => {
  const calls = [];
  const client = { async call(method) {
    calls.push(method);
    if (calls.length > 1) throw new Error('nome repetido');
    return created;
  } };
  await createProjectWithMemory(client, 'Novo', [], {}, p => assert.deepEqual(p, created));
  await assert.rejects(createProjectWithMemory(client, 'Novo', [], { x: { a: 'equipa/fixo' } }, assert.fail), /nome repetido/);
  assert.deepEqual(calls, ['project.create', 'project.create']);
});

function assertReadOnly(dom) {
  for (const action of ['Editar', 'Apagar', 'Pedir correção']) assert.ok(!dom.button(action), action);
  assert.match(dom.textContent, /Só de leitura/);
}

test('lista só do espelho, mesmo desligado, e leitura de texto simples numa cópia congelada', async t => {
  const body = '<b>texto literal</b>\nsegunda linha';
  const job = Promise.withResolvers();
  const { dom, calls } = await mount(t, {
    'memory.ext.list': [{ ...frozen, projects: [mirrored, { ...company, local: 'empresa', pending: true }], links: { p: ['empresa'] } }],
    'memory.ext.notes': params => {
      assert.deepEqual(params, { id: 'x', project: 'a' });
      return [note];
    },
    'memory.ext.read': params => {
      assert.deepEqual(params, { id: 'x', project: 'a', name: 'guia' });
      return job.promise;
    },
  });
  await click(dom, 'Memória externa');
  assert.match(dom.textContent, /empresa · por descarregar/);
  assert.ok(!dom.button('Ver notas de equipa/empresa'));
  assert.ok(!calls.includes('memory.ext.notes'));
  await click(dom, 'Ver notas de equipa/fixo');
  assert.match(dom.textContent, /Manual de instalação/);
  assert.ok(!calls.includes('memory.ext.read'));
  await click(dom, 'abrir');
  assert.match(dom.textContent, /A comunicar com o hub…/);
  await act(async () => job.resolve({ ...note, body }));
  const card = dom.find('DIV').find(n => n.attrs.class === 'task' && n.button('fechar'));
  assert.match(card.textContent, /guia.*equipa\/fixo.*Sem acesso desde .*cópia congelada/);
  assert.ok(card.textContent.includes(body));
  assert.equal(card.find('B').length, 0);
  assertReadOnly(card);
  await click(card, 'fechar');
  assert.ok(!dom.textContent.includes(body));
  await click(dom, 'Fechar notas de equipa/fixo');
  assert.ok(!dom.button('abrir'));
});

test('uma atualização pendente conserva a cópia anterior e os erros do hub ficam visíveis', async t => {
  const { dom } = await mount(t, {
    'memory.ext.list': [{ ...ext, projects: [{ ...mirrored, pending: true }], links: { p: ['a'] } }],
    'memory.ext.notes': [note],
    'memory.ext.read': () => { throw new Error('a memória externa mudou entretanto'); },
  });
  await click(dom, 'Memória externa');
  assert.match(dom.textContent, /atualização por descarregar/);
  await click(dom, 'Ver notas de equipa/fixo');
  await click(dom, 'abrir');
  assert.match(dom.textContent, /a memória externa mudou entretanto/);
  assert.ok(dom.button('abrir'));
});

test('Por rever já montado relê a cada clique e ignora uma resposta antiga', async t => {
  const { dom, replies, props, render } = await mount(t);
  let finish;
  replies['memory.review.list'] = () => new Promise(resolve => { finish = resolve; });
  props.startReview = 1;
  await render();
  assert.equal(typeof finish, 'function');
  replies['memory.review.list'] = [{ id: '1', action: 'create', scope: {}, origin: { author: 'claude' }, created: ext.checked, note }];
  props.startReview++;
  await render();
  assert.ok(dom.button('Aceitar'));
  await act(async () => finish([]));
  assert.ok(dom.button('Aceitar'));
  replies['memory.review.list'] = [];
  await click(dom, 'Por rever 1');
  assert.match(dom.textContent, /Nada à espera/);
});

test('a primeira contagem pode falhar e a seguinte atualiza a barra e o módulo juntos', async t => {
  let review;
  const failures = [];
  const fail = e => failures.push(e.message);
  function Page(props) {
    review = useMemoryReview(props.client, props.connected);
    return review.enabled && createElement(MemoryView, { ...props, review, fail });
  }
  const { dom, replies } = await mount(t, {
    'memory.review.list': () => { throw Error('indisponível'); },
  }, props => createElement(Page, props));
  assert.deepEqual(failures, ['indisponível']);
  assert.ok(review.enabled && dom.button('Hoje'));
  replies['memory.review.list'] = [{ id: '1', action: 'create', scope: {}, origin: { author: 'claude' }, created: ext.checked, note }];
  await act(async () => review.refresh());
  assert.equal(review.pending.length, 1);
  assert.ok(dom.button('Por rever 1'));
});

test('uma falha na lista mantém a memória disponível e permite tentar de novo', async t => {
  const { dom, replies, props, render } = await mount(t);
  const failures = [];
  props.fail = e => failures.push(e.message);
  replies['memory.review.list'] = () => { throw Error('lista indisponível'); };
  props.startReview = 1;
  await render();
  assert.deepEqual(failures, ['lista indisponível']);
  assert.ok(dom.button('Hoje') && dom.button('Partilha'));
  replies['memory.review.list'] = [{ id: '1', action: 'create', scope: {}, origin: { author: 'claude' }, created: ext.checked, note }];
  props.startReview++;
  await render();
  assert.ok(dom.button('Aceitar'));
});

test('uma correção enviada para revisão atualiza a lista sem fechar o painel', async t => {
  const { dom, replies } = await mount(t, {
    'memory.list': [note], 'memory.read': { ...note, version: 'a', body: 'texto' },
    'memory.correct': { action: 'none', proposal: 'p', reason: 'Proposta enviada' },
  });
  await click(dom, 'Empresa');
  await click(dom, 'abrir');
  await click(dom, 'Pedir correção');
  const input = dom.find('TEXTAREA')[0];
  act(() => { input.value = 'corrigir'; Simulate.change(input); });
  replies['memory.review.list'] = [{ id: 'p', action: 'update', scope: {}, origin: { author: 'claude' }, created: ext.checked, note }];
  await click(dom, 'Pedir correção');
  assert.match(dom.textContent, /Proposta enviada/);
  assert.ok(dom.button('Por rever 1'));
});

test('Por rever distingue as propostas com fontes e só conta as elegíveis para Aceitar todas', async t => {
  const normal = { action: 'create', scope: {}, origin: { author: 'claude' }, created: ext.checked, note };
  const { dom, calls } = await mount(t, {
    'memory.review.list': [
      { ...normal, id: '1', flags: ['connector', 'secret'], origin: { author: 'claude', sources } },
      { ...normal, id: '2' }, { ...normal, id: '3', flags: ['guest'] }, { ...normal, id: '4' },
    ],
    'memory.review.acceptAll': { accepted: 2, failed: {} },
  });
  await click(dom, 'Ver «Por rever»');
  assert.match(dom.textContent, /«Aceitar todas» deixa de fora .*conversas que leram memória externa.*uma a uma/);
  const [marked, plain] = dom.find('DIV').filter(n => n.attrs.class === 'task');
  assert.match(marked.textContent, /Leu memória externa.*equipa\/fixo, sul\/empresa, fonte desconhecida/);
  assert.match(marked.textContent, /Confirma o conteúdo antes de aceitar/);
  assert.doesNotMatch(dom.textContent, /id-privado|outro-id/);
  assert.doesNotMatch(plain.textContent, /Leu memória externa|equipa\/fixo|fonte desconhecida/);
  assert.ok(marked.button('Aceitar'));
  await click(dom, 'Aceitar todas (2)');
  assert.ok(calls.includes('memory.review.acceptAll'));
});

test('Rejeitar pede o motivo na própria proposta (o Electron não tem window.prompt)', async t => {
  const params = [];
  const proposal = { id: 'r1', action: 'create', scope: {}, origin: { author: 'claude' }, created: ext.checked, note };
  const { dom } = await mount(t, {
    'memory.review.list': () => params.length ? [] : [proposal],
    'memory.review.reject': p => { params.push(p); return {}; },
  });
  await click(dom, 'Ver «Por rever»');
  const card = () => dom.find('DIV').find(n => n.attrs.class === 'task');
  const [open] = card().find('BUTTON').filter(b => b.textContent === 'Rejeitar');
  await act(async () => { Simulate.click(open); });
  const form = card().find('FORM')[0];
  assert.ok(form, 'campo do motivo');
  // Cancelar fecha sem pedir nada ao hub.
  await act(async () => { Simulate.click(form.button('Cancelar')); });
  assert.equal(card().find('FORM').length, 0);
  assert.equal(params.length, 0);
  await act(async () => { Simulate.click(card().find('BUTTON').find(b => b.textContent === 'Rejeitar')); });
  const input = card().find('FORM')[0].find('INPUT')[0];
  act(() => { input.value = '  não serve  '; Simulate.change(input); });
  await act(async () => { Simulate.submit(card().find('FORM')[0]); });
  assert.deepEqual(params, [{ id: 'r1', why: 'não serve' }]);
  assert.match(dom.textContent, /Nada à espera/);
});

test('Aprovação automática respeita as capacidades e muda cada opção em separado', async t => {
  const connector = 'Aceitar sozinho o que vem de conversas que leram memória externa';
  const extract = 'Aceitar sozinho o que a memória automática propõe';
  let value = { enabled: false, engine: 'claude', daily: 10 };
  const info = { allowed: true, accounts: [] };
  let external = true;
  const { dom, render } = await mount(t, {}, () => createElement(MemoryAutoSettings, {
    info, value, external, codex: null, onChange: c => { value = c; },
  }));
  assert.doesNotMatch(dom.textContent, /Aprovação automática/); // hub antigo
  value = { ...value, auto_accept_extract: false, auto_accept_connector: false };
  info.allowed = false;
  await render();
  assert.match(dom.textContent, /Aprovação automática.*sem tu veres.*histórico.*Hoje/);
  assert.ok(!dom.textContent.includes(extract));
  assert.equal(dom.field(connector).checked, false);
  dom.field(connector).checked = true;
  change(dom, connector);
  assert.equal(value.auto_accept_connector, true);
  assert.equal(value.auto_accept_extract, false);
  info.allowed = true;
  external = false;
  await render();
  assert.ok(!dom.textContent.includes(connector));
  dom.field(extract).checked = true;
  change(dom, extract);
  external = true;
  await render();
  assert.ok(dom.field(extract).checked && dom.field(connector).checked);
  dom.field(connector).checked = false;
  change(dom, connector);
  assert.equal(value.auto_accept_connector, false);
  assert.equal(value.auto_accept_extract, true);
  assert.equal(value.daily, 10);
});

test('Por rever avisa quando há aprovações automáticas e indica onde desligar', async t => {
  const { dom } = await mount(t, {
    'memory.config.get': { config: { auto_accept_connector: true }, allowed: false, accounts: [] },
    'memory.review.list': [{ id: '1', action: 'create', scope: {}, origin: { author: 'claude' }, created: ext.checked, note }],
  });
  await click(dom, 'Ver «Por rever»');
  assert.match(dom.textContent, /aceites sozinhas.*Definições → Memória automática → Aprovação automática/);
});

for (const action of ['create', 'update', 'delete']) {
  test('Hoje e histórico identificam e desfazem a aprovação automática de ' + action, async t => {
    const prev = { ...note, version: 'anterior' };
    const entry = { ts: ext.checked, scope: {}, name: note.name, action, id: 'a', prev, version: action === 'delete' ? undefined : 'nova' };
    const method = { create: 'memory.delete', update: 'memory.write', delete: 'memory.restore' }[action];
    const requests = [];
    const { dom } = await mount(t, {
      'memory.list': [note],
      'memory.journal': [
        { ...entry, origin: action === 'update' ? { author: 'extract', auto_accepted: 'extract' } : { author: 'claude', auto_accepted: 'connector', sources } },
        { ...entry, id: 'b', origin: { author: 'claude', sources } },
      ],
      [method]: params => requests.push(params),
    });
    window.confirm = () => true;
    function check() {
      assert.equal(dom.textContent.match(/aceite sozinha/g)?.length, 1);
      assert.equal(dom.find('BUTTON').filter(b => b.textContent === 'Desfazer').length, 1);
    }
    check();
    await click(dom, 'Desfazer');
    assert.deepEqual(requests, [action === 'delete' ? { id: 'a' } : {
      project: '', version: 'nova', ...(action === 'update' ? { note: prev } : { name: note.name }),
    }]);
    await click(dom, 'Empresa');
    await click(dom, 'histórico');
    check();
  });
}

test('Hoje e histórico mostram as fontes da alteração, sem atribuir as da versão anterior', async t => {
  const entry = { ts: ext.checked, scope: {}, name: note.name };
  const requests = [];
  const { dom } = await mount(t, {
    'memory.list': [note],
    'memory.journal': params => {
      requests.push(params);
      return [
        { ...entry, id: 'd', action: 'delete', origin: { author: 'user' }, prev_sources: sources },
        { ...entry, id: 'c', action: 'create', origin: { author: 'claude', sources } },
      ];
    },
  });
  function check() {
    assert.match(dom.textContent, /depois de ler equipa\/fixo, sul\/empresa, fonte desconhecida/);
    assert.equal(dom.textContent.match(/depois de ler/g).length, 1);
    assert.doesNotMatch(dom.textContent, /id-privado|outro-id/);
  }
  assert.ok(requests[0].since);
  check();
  await click(dom, 'Empresa');
  await click(dom, 'histórico');
  assert.deepEqual(requests[1], { project: '', name: 'guia' });
  check();
});

test('Procurar distingue notas homónimas, indica o corte e abre a externa com o estado atualizado', async t => {
  const external = { id: 'x', alias: 'equipa', local: 'fixo', state: 'stale', stale_at: ext.checked, reason: 'network' };
  const { dom, calls } = await mount(t, {
    'memory.search': params => {
      assert.deepEqual(params, { query: 'manual', sessions: true, external: true });
      return [{ project: 'p', note }, ...Array.from({ length: 50 }, (_, i) => ({
        project: 'p', external, note: i ? { ...note, name: 'guia-' + i } : note, external_truncated: i === 49,
      }))];
    },
    'memory.ext.read': params => {
      assert.deepEqual(params, { id: 'x', project: 'p', name: 'guia' });
      return { ...note, body: 'texto da cópia', external: { ...external, state: 'frozen', reason: 'revoked', frozen_at: ext.checked } };
    },
  });
  await click(dom, 'Procurar');
  const input = dom.find('INPUT')[0];
  act(() => { input.value = 'manual'; Simulate.change(input); });
  await act(async () => { Simulate.keyDown(input, { key: 'Enter' }); });
  assert.match(dom.textContent, /primeiros 50 resultados externos/);
  assert.match(dom.textContent, /guiaLocal.*guiaequipa\/fixo.*Desatualizada desde/);
  await click(dom, 'abrir');
  const card = dom.find('DIV').find(n => n.attrs.class === 'task' && n.button('fechar'));
  assert.match(card.textContent, /equipa\/fixo.*Revogada em .*cópia congelada.*texto da cópia/);
  assertReadOnly(card);
  assert.ok(!calls.includes('memory.read') && !calls.includes('memory.ext.notes'));
});
