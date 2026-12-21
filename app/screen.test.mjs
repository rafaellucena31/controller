// O aviso «Ecrã partilhado com …» do COMPILOT desktop: o que mostra e onde fica.
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';
import ts from 'typescript';

registerHooks({
  resolve(specifier, context, next) {
    // A janela é do Electron; aqui só se testam as contas e o texto.
    if (specifier === 'electron') return { shortCircuit: true, url: 'data:text/javascript,export const BrowserWindow=null,screen=null' };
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
      fileName: 'module.ts',
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
    });
    return { format: 'module', source, shortCircuit: true };
  },
});

const { bannerBounds, bannerHtml, bannerViewer, escapeHtml } = await import('./src/main/screen-banner.ts');
const { screenViewer } = await import('./src/shared.ts');

test('quem está a ver, pelo estado que o agent dá', () => {
  assert.equal(screenViewer({ active: true, viewer: 'Tablet' }), 'Tablet');
  assert.equal(screenViewer({ active: true }), 'outro dispositivo');
  assert.equal(screenViewer({ active: true, viewer: '   ' }), 'outro dispositivo');
  assert.equal(screenViewer({ active: true, viewer: 7 }), 'outro dispositivo');
  // Sem sessão não há aviso, mesmo que venha um nome.
  assert.equal(screenViewer({ active: false, viewer: 'Tablet' }), null);
  assert.equal(screenViewer({ viewer: 'Tablet' }), null);
  assert.equal(screenViewer({ active: 'true', viewer: 'Tablet' }), null);
  assert.equal(screenViewer({}), null);
  assert.equal(screenViewer(null), null);
  assert.equal(screenViewer(undefined), null);
});

test('o nome no aviso: uma linha, com limite', () => {
  assert.equal(bannerViewer('  Tablet\n do   Rafael '), 'Tablet do Rafael');
  assert.equal(bannerViewer(''), 'outro dispositivo');
  assert.equal(bannerViewer(' \t'), 'outro dispositivo');
  const forty = 'a'.repeat(40);
  assert.equal(bannerViewer(forty), forty);
  assert.equal(bannerViewer(forty + 'b'), 'a'.repeat(39) + '…');
  // Corta por caracteres, não a meio de um emoji.
  assert.equal(bannerViewer('😀'.repeat(41)), '😀'.repeat(39) + '…');
});

test('o aviso não deixa o nome virar HTML e não leva código', () => {
  assert.equal(escapeHtml(`<a href="x" id='y'>&`), '&lt;a href=&quot;x&quot; id=&#39;y&#39;&gt;&amp;');
  const html = bannerHtml('<img src=x onerror=alert(1)>');
  assert.ok(html.includes('Ecrã partilhado com «&lt;img src=x onerror=alert(1)&gt;»'));
  assert.ok(!html.includes('<img'));
  assert.ok(!/<script/i.test(html));
  assert.ok(html.includes(`default-src 'none'`));
  // O «Parar» é a única ligação.
  assert.deepEqual(html.match(/href="[^"]*"/g), ['href="compilot-banner://stop/"']);
  assert.ok(html.includes('>Parar</a>'));
  // O nome que vai no aviso é o já arrumado: uma linha, sem o encher.
  assert.ok(bannerHtml('  Tablet\n da   sala ').includes('com «Tablet da sala»'));
  assert.ok(bannerHtml('x'.repeat(60)).includes(`com «${'x'.repeat(39)}…»`));
  assert.ok(bannerHtml('').includes('com «outro dispositivo»'));
});

test('o aviso fica no cimo do ecrã principal, ao centro', () => {
  assert.deepEqual(bannerBounds({ x: 0, y: 0, width: 1920, height: 1040 }), { x: 730, y: 0, width: 460, height: 44 });
  // Um ecrã principal que não começa no zero (barra de tarefas em cima ou à esquerda).
  assert.deepEqual(bannerBounds({ x: 60, y: 48, width: 1001, height: 700 }), { x: 331, y: 48, width: 460, height: 44 });
  // Um ecrã mais estreito do que o aviso.
  assert.deepEqual(bannerBounds({ x: 0, y: 0, width: 300, height: 600 }), { x: 0, y: 0, width: 300, height: 44 });
});
