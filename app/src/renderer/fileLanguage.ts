import type { Extension } from '@codemirror/state';
import { StreamLanguage } from '@codemirror/language';
import { javascript } from '@codemirror/lang-javascript';
import { json } from '@codemirror/lang-json';
import { html } from '@codemirror/lang-html';
import { css } from '@codemirror/lang-css';
import { markdown } from '@codemirror/lang-markdown';
import { python } from '@codemirror/lang-python';
import { go } from '@codemirror/lang-go';
import { xml } from '@codemirror/lang-xml';
import { yaml } from '@codemirror/lang-yaml';
import { sql } from '@codemirror/lang-sql';
import { java } from '@codemirror/lang-java';
import { cpp } from '@codemirror/lang-cpp';
import { rust } from '@codemirror/lang-rust';
import { php } from '@codemirror/lang-php';
import { csharp } from '@codemirror/legacy-modes/mode/clike';
import { shell } from '@codemirror/legacy-modes/mode/shell';
import { powerShell } from '@codemirror/legacy-modes/mode/powershell';
import { toml } from '@codemirror/legacy-modes/mode/toml';
import { dockerFile } from '@codemirror/legacy-modes/mode/dockerfile';
import { properties } from '@codemirror/legacy-modes/mode/properties';

const modes: [string, string, () => Extension][] = [
  ['JavaScript', 'js mjs cjs', javascript],
  ['TypeScript', 'ts mts cts', () => javascript({ typescript: true })],
  ['JSX', 'jsx', () => javascript({ jsx: true })],
  ['TSX', 'tsx', () => javascript({ typescript: true, jsx: true })],
  ['JSON', 'json jsonc jsonl', json],
  ['HTML', 'html htm', html],
  ['CSS', 'css', css],
  ['Markdown', 'md markdown', markdown],
  ['Python', 'py pyw pyi', python],
  ['Go', 'go', go],
  ['XML', 'xml svg csproj props xaml', xml],
  ['YAML', 'yaml yml', yaml],
  ['SQL', 'sql', sql],
  ['Java', 'java', java],
  ['C/C++', 'c h cpp cxx cc hpp hxx hh', cpp],
  ['Rust', 'rs', rust],
  ['PHP', 'php', php],
  ['C#', 'cs csx', () => StreamLanguage.define(csharp)],
  ['Shell', 'sh bash zsh bashrc zshrc', () => StreamLanguage.define(shell)],
  ['PowerShell', 'ps1 psd1 psm1', () => StreamLanguage.define(powerShell)],
  ['TOML', 'toml', () => StreamLanguage.define(toml)],
  ['Dockerfile', 'dockerfile', () => StreamLanguage.define(dockerFile)],
  ['INI', 'ini cfg properties env', () => StreamLanguage.define(properties)],
];

export function fileLanguage(path: string) {
  const name = path.split(/[\\/]/).pop()!.toLowerCase();
  const ext = /^dockerfile(\.|$)/.test(name) ? 'dockerfile' : name.includes('.') ? name.split('.').pop()! : '';
  const mode = modes.find(([, extensions]) => extensions.split(' ').includes(ext));
  return mode ? { name: mode[0], extension: mode[2]() } : { name: 'Texto simples', extension: [] };
}
