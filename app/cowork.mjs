// Compila a página dos links de coworking para internal/relay/web, onde o
// controller-relay a vai buscar (go:embed). Precisa do Go: a cifra é o mesmo
// código do COMPILOT, em WebAssembly. Uso: npm run cowork
import { build } from 'esbuild';
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { gzipSync } from 'node:zlib';

const app = fileURLToPath(new URL('.', import.meta.url));
const repo = resolve(app, '..');
const out = join(repo, 'internal', 'relay', 'web');
const tmp = mkdtempSync(join(tmpdir(), 'cowork-'));

const go = (args, env = {}) => execFileSync('go', args, { cwd: repo, env: { ...process.env, ...env }, encoding: 'utf8', stdio: ['ignore', 'pipe', 'inherit'] });

try {
  const wasm = join(tmp, 'app.wasm');
  go(['build', '-trimpath', '-ldflags', '-s -w', '-o', wasm, './cmd/cowork-wasm'], { GOOS: 'js', GOARCH: 'wasm' });
  // Tem de ser o da mesma versão do Go que compilou o .wasm.
  const glue = join(go(['env', 'GOROOT']).trim(), 'lib', 'wasm', 'wasm_exec.js');

  await build({
    absWorkingDir: app,
    entryPoints: { app: 'src/cowork/main.tsx' },
    outdir: tmp,
    bundle: true,
    minify: true,
    platform: 'browser',
    format: 'iife',
    target: ['chrome109', 'safari16', 'firefox115'],
    charset: 'utf8',
    alias: { 'wasm-exec': glue },
    define: { 'process.env.NODE_ENV': '"production"' },
    logLevel: 'warning',
  });

  mkdirSync(out, { recursive: true });
  const files = { 'index.html': join(app, 'src', 'cowork', 'index.html'), 'app.js': join(tmp, 'app.js'), 'app.css': join(tmp, 'app.css'), 'app.wasm': wasm };
  for (const [name, from] of Object.entries(files)) {
    const raw = readFileSync(from);
    const gz = gzipSync(raw, { level: 9 });
    writeFileSync(join(out, name + '.gz'), gz);
    console.log(`  ${name.padEnd(11)} ${(raw.length / 1024).toFixed(0)} KB, ${(gz.length / 1024).toFixed(0)} KB comprimido`);
  }
} finally {
  rmSync(tmp, { recursive: true, force: true });
}
