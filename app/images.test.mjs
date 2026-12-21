// As imagens que o modelo mostra na conversa (show_image, screenshot): como
// entram nas mensagens, como se desenham e como os bytes vêm do hub.
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import ts from 'typescript';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === './md') return { shortCircuit: true, url: 'data:text/javascript,export const Markdown=({text})=>text' };
    if (specifier.startsWith('.') && context.parentURL && !/\.[a-z]+$/.test(specifier)) {
      for (const ext of ['.tsx', '.ts']) {
        const url = new URL(specifier + ext, context.parentURL);
        if (existsSync(url)) return next(specifier + ext, context);
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!/\.tsx?$/.test(url)) return next(url, context);
    const { outputText: source } = ts.transpileModule(readFileSync(new URL(url), 'utf8'), {
      fileName: 'component.tsx',
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.ReactJSX },
    });
    return { format: 'module', source, shortCircuit: true };
  },
});
const { ImageLoaderCtx, ImageTile, MessageView, addImage, applyClaudeEvent, historyMsg } = await import('./src/renderer/chat.tsx');
const { fetchImage, imageCache } = await import('./src/renderer/agent.ts');
const { Room } = await import('./src/cowork/room.ts');

const shot = { id: '0011223344556677-00112233445566778899aabbccddeeff', name: 'screenshot-20261221-005501.png', media_type: 'image/png', size: 5, width: 1920, height: 1080, host: 'ALS' };

test('o histórico põe as imagens antes do texto da resposta; o pedido do utilizador não as leva', () => {
  const m = historyMsg({ role: 'assistant', text: 'Aqui está.', images: [shot, { name: 'sem id' }] });
  assert.deepEqual(m, { role: 'assistant', parts: [{ kind: 'image', image: shot }, { kind: 'text', text: 'Aqui está.' }] });
  assert.deepEqual(historyMsg({ role: 'assistant', text: 'Só texto.' }).parts, [{ kind: 'text', text: 'Só texto.' }]);
  const u = historyMsg({ role: 'user', text: '<file name="a.txt">\nx\n</file>\nvê', images: [shot] });
  assert.deepEqual(u, { role: 'user', parts: [{ kind: 'text', text: '[anexo: a.txt]\nvê' }] });
});

test('o evento compilot_image entra na resposta em curso uma só vez e não parte o texto seguinte', () => {
  let m = { role: 'assistant', parts: [{ kind: 'text', text: 'Vou tirar.' }], streaming: true };
  const update = (fn) => (m = fn(m));
  const ev = { type: 'compilot_image', image: shot, tool_use_id: 'toolu_1' };
  assert.equal(applyClaudeEvent(ev, update, () => {}), true);
  assert.equal(applyClaudeEvent(ev, update, () => {}), true); // ao retomar o pedido, o hub repete os eventos
  assert.deepEqual(m.parts, [{ kind: 'text', text: 'Vou tirar.' }, { kind: 'image', image: shot }]);
  applyClaudeEvent({ type: 'stream_event', event: { type: 'content_block_delta', delta: { type: 'text_delta', text: 'Pronto.' } } }, update, () => {});
  assert.deepEqual(m.parts.map((p) => p.kind), ['text', 'image', 'text']);
  assert.equal(addImage(m, {}), m);
  assert.equal(addImage(m, undefined), m);
  const other = addImage(m, { ...shot, id: 'outra' });
  assert.equal(other.parts.length, 4);
  // Um agente lançado depois não confunde a imagem com a etiqueta de uma ferramenta.
  applyClaudeEvent({ type: 'assistant', message: { content: [{ type: 'tool_use', id: 'toolu_2', name: 'Read', input: { file_path: 'a.go' } }] } }, update, () => {});
  assert.deepEqual(m.parts.map((p) => p.kind), ['text', 'image', 'text', 'tool']);
});

test('a imagem reserva o espaço e diz de onde veio; sem carregador fica só o nome', () => {
  const tile = (load) => renderToStaticMarkup(createElement(ImageLoaderCtx.Provider, { value: load }, createElement(ImageTile, { image: shot })));
  const waiting = tile(() => new Promise(() => {}));
  assert.match(waiting, /A carregar a imagem…/);
  assert.match(waiting, /aspect-ratio:1920 \/ 1080/);
  assert.match(waiting, /screenshot-20261221-005501\.png · 1920 × 1080 · ALS/);
  assert.doesNotMatch(waiting, /<img/);
  // Larga: fica pela largura da conversa. Pequena: não é esticada. Minúscula: tem um mínimo.
  const width = (w) => /class="shown-image" style="max-width:([^"]+)"/.exec(renderToStaticMarkup(createElement(ImageTile, { image: { ...shot, width: w, height: w } })))?.[1];
  assert.equal(width(1920), 'min(100%, 640px)');
  assert.equal(width(256), 'min(100%, 256px)');
  assert.equal(width(16), 'min(100%, 120px)');
  const guest = tile(null);
  assert.match(guest, /Imagem: screenshot-20261221-005501\.png/);
  assert.doesNotMatch(guest, /A carregar/);
  const bare = renderToStaticMarkup(createElement(ImageTile, { image: { id: 'x', name: '', media_type: 'image/png', size: 1 } }));
  assert.match(bare, /aspect-ratio:16 \/ 10/);
  assert.match(bare, /class="shown-image">/);
  assert.match(bare, /class="shown-image-caption">imagem</);
  // Dentro de uma resposta, entre o texto e o cursor.
  const msg = renderToStaticMarkup(createElement(MessageView, { m: { role: 'assistant', parts: [{ kind: 'text', text: 'antes' }, { kind: 'image', image: shot }], streaming: true } }));
  assert.match(msg, /antes.*shown-image.*typing/s);
});

function hub(bytes, block, twist = (b) => b) {
  const calls = [];
  return {
    calls,
    call(method, params) {
      calls.push([method, params]);
      const part = bytes.subarray(params.offset, params.offset + block);
      const end = params.offset + part.length;
      return Promise.resolve(twist({ id: params.id, offset: params.offset, size: bytes.length, data: Buffer.from(part).toString('base64'), eof: end >= bytes.length }, calls.length));
    },
  };
}

test('fetchImage junta os blocos pela ordem e recusa respostas que não batem certo', async () => {
  const bytes = Uint8Array.from({ length: 1000 }, (_, i) => (i * 7) % 256);
  const h = hub(bytes, 300);
  const blob = await fetchImage(h, shot);
  assert.equal(blob.type, 'image/png');
  assert.deepEqual(new Uint8Array(await blob.arrayBuffer()), bytes);
  assert.deepEqual(h.calls.map(([m, p]) => [m, p.id, p.offset]), [0, 300, 600, 900].map((o) => ['image.get', shot.id, o]));

  // Um hub que não marque o fim: o tamanho chega para parar.
  const noEof = hub(bytes, 500, (b) => ({ ...b, eof: false }));
  assert.equal((await fetchImage(noEof, { ...shot, media_type: '' })).type, 'image/png');
  assert.equal(noEof.calls.length, 2);

  await assert.rejects(fetchImage(hub(bytes, 300, (b, n) => (n === 2 ? { ...b, offset: 0 } : b)), shot), /outra parte da imagem/);
  await assert.rejects(fetchImage(hub(bytes, 300, (b, n) => (n === 2 ? { ...b, data: '', eof: false } : b)), shot), /a meio/);
  await assert.rejects(fetchImage(hub(new Uint8Array(0), 300), shot), /veio vazia/);
  await assert.rejects(fetchImage({ call: () => Promise.reject(new Error('imagem desconhecida')) }, shot), /imagem desconhecida/);
});

test('um convidado pede a imagem por guest.image', async () => {
  const bytes = Uint8Array.from({ length: 700 }, (_, i) => i % 251);
  const h = hub(bytes, 300);
  assert.deepEqual(new Uint8Array(await (await fetchImage(h, shot, 'guest.image')).arrayBuffer()), bytes);
  assert.deepEqual(h.calls.map(([m, p]) => [m, p.offset]), [['guest.image', 0], ['guest.image', 300], ['guest.image', 600]]);
});

test('cada imagem vem do hub uma vez; um erro não fica guardado', async () => {
  let asked = 0;
  let fail = true;
  const cache = imageCache(async (image) => {
    asked++;
    if (fail) throw new Error('Sem ligação ao hub.');
    return new Blob([image.id], { type: 'image/png' });
  });
  await assert.rejects(cache.load(shot), /Sem ligação/);
  fail = false;
  const [a, b] = await Promise.all([cache.load(shot), cache.load(shot)]);
  assert.match(a, /^blob:/);
  assert.equal(a, b);
  assert.equal(asked, 2); // a falhada e uma boa
  const other = await cache.load({ ...shot, id: 'outra' });
  assert.notEqual(other, a);
  assert.equal(asked, 3);

  // Um erro síncrono de quem vai buscar (sem ligação) também chega como rejeição.
  const broken = imageCache(() => {
    throw new Error('Sem ligação ao hub.');
  });
  await assert.rejects(broken.load(shot), /Sem ligação/);

  // clear larga os endereços: a seguir pede-se outra vez.
  const revoked = [];
  const revoke = URL.revokeObjectURL;
  URL.revokeObjectURL = (u) => revoked.push(u);
  try {
    cache.clear();
    await new Promise((r) => setTimeout(r, 0));
  } finally {
    URL.revokeObjectURL = revoke;
  }
  assert.deepEqual(revoked.sort(), [a, other].sort());
  await cache.load(shot);
  assert.equal(asked, 4);
});

test('a conversa de um convidado traz as imagens: no histórico e a meio de um pedido', () => {
  const room = new Room();
  room.event({
    type: 'cowork_history',
    messages: [
      { role: 'user', text: 'tira um print' },
      { role: 'assistant', text: 'Aqui está.', images: [shot] },
      { role: 'assistant', text: '  ' },
    ],
  });
  assert.deepEqual(room.msgs, [
    { role: 'user', parts: [{ kind: 'text', text: 'tira um print' }] },
    { role: 'assistant', parts: [{ kind: 'image', image: shot }, { kind: 'text', text: 'Aqui está.' }] },
  ]);
  const other = { ...shot, id: 'outra', name: 'logo.png' };
  room.event({ type: 'cowork_turn', turn: 't1', prompt: 'mostra o logo' });
  room.event({ type: 'compilot_image', image: other });
  const last = room.msgs[room.msgs.length - 1];
  assert.equal(last.streaming, true);
  assert.deepEqual(last.parts, [{ kind: 'image', image: other }]);
});
