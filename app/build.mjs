// Compila o processo principal, o preload e a interface para app/build.
import { build } from 'esbuild';
import { cpSync, mkdirSync, rmSync } from 'node:fs';

rmSync('build', { recursive: true, force: true });
mkdirSync('build', { recursive: true });

const common = { bundle: true, sourcemap: true, logLevel: 'info' };

await build({
  ...common,
  entryPoints: { main: 'src/main/main.ts', preload: 'src/main/preload.ts', 'viewer-preload': 'src/main/viewer-preload.ts', 'browser-preload': 'src/main/browser-preload.ts', 'browser-page-preload': 'src/main/browser-page-preload.ts' },
  outdir: 'build',
  platform: 'node',
  format: 'cjs',
  target: 'node20',
  external: ['electron'],
});

await build({
  ...common,
  entryPoints: { renderer: 'src/renderer/app.tsx', 'browser-ui': 'src/renderer/browser-ui.ts' },
  outdir: 'build',
  platform: 'browser',
  format: 'iife',
  target: 'chrome130',
  minify: true,
  define: { 'process.env.NODE_ENV': '"production"' },
});

cpSync('src/renderer/index.html', 'build/index.html');
cpSync('src/renderer/browser.html', 'build/browser.html');
