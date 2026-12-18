// node --experimental-strip-types cowork.test.mjs
import assert from 'node:assert/strict';
import test from 'node:test';
import { setImmediate as tick } from 'node:timers/promises';
import { Session, pageLifetime } from './src/cowork/conn.ts';

const api = {};
// Módulo vazio. O cliente WASM real é exercitado em TestCoworkWASM.
globalThis.Go = class {
  run() { globalThis.coworkReady(api); }
};
globalThis.document = Object.assign(new EventTarget(), {
  visibilityState: 'visible',
  getElementById: () => ({ textContent: 'AGFzbQEAAAA=', remove() {} }),
});

function page() {
  const events = [];
  globalThis.window = new EventTarget();
  globalThis.location = { origin: 'https://relay', reload: () => events.push('reload') };
  api.derive = async () => 1;
  api.forget = key => events.push('forget ' + key);
  const life = pageLifetime(() => events.push('unmount'));
  return { events, ...life };
}

for (const event of ['hashchange', 'popstate', 'pagehide', 'exit']) {
  test(event + ' interrompe a sessão antes de sair', { timeout: 2000 }, async t => {
    const p = page();
    api.connect = async () => ({
      hello: '{}',
      call: () => new Promise(() => {}),
      close: () => p.events.push('close'),
    });
    const { session } = await Session.open('a', 'p', p.signal);
    const running = session.run();
    t.after(() => session.close());
    const pending = assert.rejects(session.call('guest.send'));
    if (event === 'exit') p.exit();
    else window.dispatchEvent(new Event(event));
    if (event === 'pagehide') {
      assert.ok(!p.events.includes('reload'));
      window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: true }));
    }
    assert.deepEqual(p.events, ['forget 1', 'close', 'unmount', 'reload']);
    await running;
    await pending;
    await assert.rejects(session.call('guest.send'));
  });
}

test('mudar de link durante a abertura descarta uma resposta atrasada', { timeout: 2000 }, async () => {
  const p = page();
  let resolve;
  api.connect = () => new Promise(r => { resolve = r; });
  const opening = Session.open('a', 'p', p.signal);
  await tick();
  window.dispatchEvent(new Event('hashchange'));
  resolve({ hello: '{}', close: () => p.events.push('close') });
  await assert.rejects(opening);
  assert.deepEqual(p.events, ['forget 1', 'unmount', 'reload', 'close']);
});

test('cada pedido concluído sai dos pendentes', async () => {
  const p = page();
  api.connect = async () => ({ hello: '{}', call: async () => '{}', close() {} });
  const { session } = await Session.open('a', 'p', p.signal);
  for (let i = 0; i < 100; i++) await session.call('guest.file');
  assert.equal(session.pending.size, 0);
  p.exit();
});

test('uma tentativa falhada perde a chave', async () => {
  const p = page();
  api.connect = async () => { throw new Error('recusa'); };
  await assert.rejects(Session.open('a', 'p', p.signal));
  assert.deepEqual(p.events, ['forget 1']);
});

for (const code of ['sem-link', 'password', 'incerta']) {
  test('reconexão após ' + code, async t => {
    const p = page();
    let attempts = 0;
    api.connect = async () => {
      if (!attempts++) return { hello: '{}', call: async () => '{}', close() {} };
      // As primeiras quatro falhas, anteriores ao envio, não gastam tentativas.
      throw Object.assign(new Error('recusa'), { code: attempts <= 5 ? 'rede' : code });
    };
    t.mock.method(globalThis, 'setTimeout', fn => setImmediate(fn));
    const { session } = await Session.open('a', 'p', p.signal);
    let stopped = false;
    session.onState = s => { stopped = typeof s === 'object'; };
    const running = session.run();
    try {
      for (let i = 0; i < 30 && !stopped; i++) await tick();
      assert.ok(stopped);
      const n = code === 'incerta' ? 8 : 6;
      for (let i = 0; i < 5; i++) {
        window.dispatchEvent(new Event('online'));
        document.dispatchEvent(new Event('visibilitychange'));
        await tick();
      }
      assert.equal(attempts, n);
      session.retry();
      for (let i = 0; i < 5; i++) await tick();
      assert.ok(attempts > n);
    } finally {
      p.exit();
      await running;
    }
  });
}

test('a queda rejeita os pedidos mesmo antes de o túnel responder', { timeout: 2000 }, async t => {
  const p = page();
  const watch = Promise.withResolvers();
  api.connect = async () => ({
    hello: '{}',
    call: method => method === 'guest.watch' ? watch.promise : new Promise(() => {}),
    close() {},
  });
  const { session } = await Session.open('a', 'p', p.signal);
  const running = session.run();
  t.after(() => { p.exit(); return running; });
  const pending = assert.rejects(session.call('guest.send'), /ligação caiu/);
  watch.reject(new Error('queda'));
  await tick();
  assert.equal(session.pending.size, 0);
  await pending;
});
