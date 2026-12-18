// Compila a página dos links de coworking para internal/relay/web, onde o
// controller-relay a vai buscar (go:embed). Precisa do Go: a cifra é o mesmo
// código do COMPILOT, em WebAssembly. Uso: npm run cowork
import { createRequire } from 'node:module';
import { execFileSync } from 'node:child_process';
import { closeSync, openSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { gzipSync } from 'node:zlib';

const app = fileURLToPath(new URL('.', import.meta.url));
const repo = resolve(app, '..');
const out = join(repo, 'internal', 'relay', 'web');
const tmp = mkdtempSync(join(tmpdir(), 'cowork-'));

try {
  const wasm = join(tmp, 'app.wasm');
  // O build ID inclui a versão anterior do embed do relay. Omiti-lo para
  // que recompilar a mesma página não altere o ETag.
  execFileSync('go', ['build', '-trimpath', '-buildvcs=false', '-ldflags', '-s -w -buildid=', '-o', wasm, './cmd/cowork-wasm'], {
    cwd: repo, env: { ...process.env, GOOS: 'js', GOARCH: 'wasm' }, stdio: 'inherit',
  });
  // O wasm_exec.js tem de ser o do Go que compilou o .wasm. Usar ficheiros
  // e a CLI do esbuild também em ambientes que não permitem pipes do Node.
  const root = join(tmp, 'goroot');
  const fd = openSync(root, 'w');
  try {
    execFileSync('go', ['env', 'GOROOT'], { cwd: repo, stdio: ['inherit', fd, 'inherit'] });
  } finally {
    closeSync(fd);
  }
  const glue = join(readFileSync(root, 'utf8').trim(), 'lib', 'wasm', 'wasm_exec.js');
  const cli = createRequire(import.meta.url).resolve('esbuild/bin/esbuild');
  const [bin, ...args] = process.platform === 'win32' ? [process.execPath, cli] : [cli];
  execFileSync(bin, [
    ...args, 'src/cowork/main.tsx', '--outfile=' + join(tmp, 'app.js'), '--bundle', '--minify',
    '--platform=browser', '--format=iife', '--target=chrome109,safari16,firefox115',
    '--charset=utf8', '--alias:wasm-exec=' + glue, '--define:process.env.NODE_ENV="production"',
    '--define:__GUEST_PAGE__=true', '--log-level=warning',
  ], { cwd: app, stdio: 'inherit' });

  const js = readFileSync(join(tmp, 'app.js'), 'utf8');
  const css = readFileSync(join(tmp, 'app.css'), 'utf8');
  const binary = readFileSync(wasm);
  const template = readFileSync(join(app, 'src', 'cowork', 'index.html'), 'utf8');
  const html = template
    .replace('<!-- CSS -->', () => css)
    .replace('<!-- WASM -->', () => binary.toString('base64'))
    .replace('<!-- JS -->', () => js)
    .replace(/\r\n?/g, '\n'); // os hashes da CSP têm de coincidir com o texto no DOM
  const gz = gzipSync(html, { level: 9 });
  mkdirSync(out, { recursive: true });
  writeFileSync(join(out, 'index.html.gz'), gz);
  for (const name of ['app.js.gz', 'app.css.gz', 'app.wasm.gz']) rmSync(join(out, name), { force: true });
  console.log(`  index.html: ${Buffer.byteLength(html)} bytes, ${gz.length} bytes comprimido. WASM: ${binary.length} bytes.`);
} finally {
  rmSync(tmp, { recursive: true, force: true });
}
