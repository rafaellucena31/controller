// Empacota o COMPILOT para Windows em app/dist, com o controller-agent ao lado.
import { packager } from '@electron/packager';
import { existsSync } from 'node:fs';
import { resolve } from 'node:path';

const agent = resolve('..', 'bin', 'windows', 'controller-agent.exe');
if (!existsSync(agent)) {
  console.error(`falta ${agent}: corra primeiro scripts\\build.ps1`);
  process.exit(1);
}

const out = await packager({
  dir: '.',
  name: 'COMPILOT',
  platform: 'win32',
  arch: 'x64',
  out: 'dist',
  overwrite: true,
  asar: true,
  prune: true,
  extraResource: [agent],
  ignore: [/^\/src/, /^\/dist/, /^\/node_modules/, /^\/build\.mjs$/, /^\/package\.mjs$/, /^\/icons\.mjs$/, /^\/tsconfig\.json$/, /\.map$/],
});
console.log('empacotado em', out.join(', '));
