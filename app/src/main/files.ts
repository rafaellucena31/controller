import { createHash, randomUUID } from 'node:crypto';
import { lstat, open, realpath, rename, unlink, type FileHandle } from 'node:fs/promises';
import { setTimeout as delay } from 'node:timers/promises';
import { hostname } from 'node:os';
import { basename, dirname, isAbsolute, join, normalize, resolve } from 'node:path';
import type { AgentState, ConversationFile, FileInfo, FileText } from '../shared';

const limit = 2 * 1024 * 1024;
const hash = (bytes: Buffer) => createHash('sha256').update(bytes).digest('hex');
const missing = (e: unknown) => ['ENOENT', 'ENOTDIR'].includes((e as NodeJS.ErrnoException).code ?? '');

function key(path: string) {
  const clean = normalize(path);
  return process.platform === 'win32' ? clean.toLowerCase() : clean;
}

// O renderer só escolhe uma entrada. A lista vem diretamente do agent local.
export class FileAccess {
  private sessions = new Map<string, Map<string, string>>();

  register(session: string, files: ConversationFile[], instance: string) {
    const allowed = new Map<string, string>();
    const result = files.map(f => {
      const local = !!f.host && f.host.toLowerCase() === hostname().toLowerCase() && isAbsolute(f.path)
        && (f.machine === 'hub' || (f.machine === 'compilot' && f.instance === instance));
      if (local) allowed.set(key(f.path), normalize(f.path));
      return { ...f, local };
    });
    this.sessions.set(session, allowed);
    return result;
  }

  path(session: string, path: string) {
    const allowed = isAbsolute(path) && this.sessions.get(session)?.get(key(path));
    if (!allowed) throw new Error('O ficheiro não pertence a esta conversa nesta máquina.');
    return allowed;
  }
}

export async function fetchFiles(agent: AgentState, session: string, details: boolean): Promise<ConversationFile[]> {
  if (!agent.running || !agent.url || !agent.token) throw new Error('O agent não está ligado.');
  const url = new URL(agent.url);
  url.protocol = 'http:';
  url.pathname = '/ui/files';
  url.searchParams.set('token', agent.token);
  url.searchParams.set('session', session);
  if (details) url.searchParams.set('details', '1');
  const response = await fetch(url, { signal: AbortSignal.timeout(15000), redirect: 'error' });
  if (!response.ok) throw new Error('Não foi possível obter os ficheiros da conversa.');
  return await response.json() as ConversationFile[];
}

async function gitLine(path: string) {
  const info = await lstat(path);
  if (!info.isFile() || info.size > 8192) return '';
  const file = await open(path, 'r');
  try {
    const buffer = Buffer.alloc(8192);
    const { bytesRead } = await file.read(buffer);
    return buffer.toString('utf8', 0, bytesRead).trim();
  } finally { await file.close(); }
}

const isHash = (s: string) => /^(?:[a-f0-9]{40}|[a-f0-9]{64})$/i.test(s);

// O commit de um ramo está em refs/heads/<ramo> ou, depois de um gc, em
// packed-refs. Numa worktree os ramos ficam na pasta comum (commondir).
async function branchCommit(git: string, branch: string) {
  const common = await gitLine(join(git, 'commondir')).catch(() => '');
  const dir = common ? resolve(git, common) : git;
  const loose = await gitLine(join(dir, 'refs', 'heads', ...branch.split('/'))).catch(() => '');
  if (isHash(loose)) return loose.slice(0, 7).toLowerCase();
  try {
    const file = await open(join(dir, 'packed-refs'), 'r');
    try {
      const info = await file.stat();
      if (!info.isFile() || info.size > 8 * 1024 * 1024) return '';
      const hit = new RegExp('^([a-fA-F0-9]{40}|[a-fA-F0-9]{64}) refs/heads/' + branch.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '$', 'm')
        .exec(await file.readFile('utf8'));
      return hit ? hit[1].slice(0, 7).toLowerCase() : '';
    } finally { await file.close(); }
  } catch { return ''; }
}

export async function repository(path: string): Promise<FileInfo['repo']> {
  for (let root = dirname(path); ; root = dirname(root)) {
    let git = join(root, '.git');
    try {
      const info = await lstat(git);
      if (info.isFile()) {
        const match = /^gitdir:\s*(.+)$/.exec(await gitLine(git));
        if (!match) return;
        git = resolve(root, match[1]);
      } else if (!info.isDirectory()) return;
      const head = await gitLine(join(git, 'HEAD')).catch(() => '');
      const branch = /^ref: refs\/heads\/(.+)$/.exec(head)?.[1];
      if (branch) return { name: basename(root), branch, commit: await branchCommit(git, branch) };
      if (isHash(head)) return { name: basename(root), branch: '', commit: head.slice(0, 7).toLowerCase() };
      return;
    } catch (e) {
      if (!missing(e) || root === dirname(root)) return;
    }
  }
}

export function decodeFile(bytes: Buffer): FileText | null {
  if (bytes.includes(0)) return null;
  let text: string;
  try { text = new TextDecoder('utf-8', { fatal: true }).decode(bytes); } catch { return null; }
  const bom = bytes.subarray(0, 3).equals(Buffer.from([0xef, 0xbb, 0xbf]));
  const eol = text.match(/\r?\n/)?.[0] === '\r\n' ? '\r\n' : '\n';
  // Para ficheiros mistos conserva o fim de cada linha pela sua posição.
  let mixed: string | undefined;
  if (text.includes('\r\n') && /(^|[^\r])\n/.test(text)) {
    mixed = text.replace(/[^\r\n]/g, '').replace(/\r\n/g, 'C').replace(/\n/g, 'L');
  }
  return { text: text.replace(/\r\n/g, '\n'), bom, eol, mixed, version: hash(bytes) };
}

export function encodeFile(data: FileText) {
  let index = 0;
  const eol = data.eol === '\r\n' ? '\r\n' : '\n';
  const text = data.text.replace(/\r?\n/g, () => {
    const original = data.mixed?.[index++];
    return original === 'C' ? '\r\n' : original === 'L' ? '\n' : eol;
  });
  const bytes = Buffer.from((data.bom ? '\ufeff' : '') + text);
  if (bytes.length > limit || bytes.includes(0)) throw new Error('Só é possível guardar texto até 2 MiB.');
  return bytes;
}

// Recusa um caminho entretanto redirecionado para fora do registo.
async function checked(path: string) {
  const info = await lstat(path);
  if (!info.isFile() || key(await realpath(path)) !== key(path)) throw new Error('Ficheiro indisponível.');
  return info;
}

async function readBytes(file: FileHandle) {
  const info = await file.stat();
  if (!info.isFile() || info.size > limit) throw new Error('O ficheiro excede 2 MiB.');
  const bytes = Buffer.alloc(info.size);
  let offset = 0;
  while (offset < bytes.length) {
    const { bytesRead } = await file.read(bytes, offset, bytes.length - offset, offset);
    if (!bytesRead) throw new Error('O ficheiro mudou durante a leitura.');
    offset += bytesRead;
  }
  return bytes;
}

export async function openText(path: string) {
  await checked(path);
  const file = await open(path, 'r');
  try {
    const data = decodeFile(await readBytes(file));
    if (!data) throw new Error('O ficheiro é binário.');
    return data;
  } finally { await file.close(); }
}

export async function fileInfo(path: string): Promise<FileInfo> {
  const repo = await repository(path);
  try {
    const { size } = await checked(path);
    const file = await open(path, 'r');
    try {
      const large = size > limit;
      const bytes = large ? Buffer.alloc(8192) : await readBytes(file);
      if (large) await file.read(bytes);
      try {
        new TextDecoder('utf-8', { fatal: true }).decode(bytes, { stream: large });
      } catch { return { repo, size, kind: 'binary' }; }
      return { repo, size, kind: bytes.includes(0) ? 'binary' : large ? 'large' : 'text' };
    } finally { await file.close(); }
  } catch (e) { return { repo, kind: missing(e) ? 'missing' : 'unavailable' }; }
}

async function destination(path: string) {
  try {
    const { mode } = await checked(path);
    const file = await open(path, 'r+');
    try {
      const current = decodeFile(await readBytes(file));
      if (!current) throw new Error('O ficheiro é binário.');
      return { version: current.version, mode };
    } finally { await file.close(); }
  } catch (e) {
    if (!missing(e)) throw e;
    if (key(await realpath(dirname(path))) !== key(dirname(path))) throw new Error('Pasta indisponível.');
    return { version: 'missing', mode: undefined };
  }
}

const saves = new Map<string, Promise<void>>();

export async function saveText(path: string, data: FileText) {
  const id = key(path);
  const previous = saves.get(id);
  let release!: () => void;
  const done = new Promise<void>(resolve => { release = resolve; });
  saves.set(id, done);
  try {
    await previous;
    return await saveAtomic(path, data);
  } finally {
    release();
    if (saves.get(id) === done) saves.delete(id);
  }
}

async function saveAtomic(path: string, data: FileText) {
  const bytes = encodeFile(data);
  const original = await destination(path);
  if (original.version !== data.version) return { version: original.version, conflict: true };
  const tmp = join(dirname(path), '.compilot-' + randomUUID() + '.tmp');
  const file = await open(tmp, 'wx', original.mode === undefined ? 0o666 : 0o600);
  let saved = false;
  try {
    try {
      await file.writeFile(bytes);
      if (original.mode !== undefined && process.platform !== 'win32') await file.chmod(original.mode & 0o7777);
      await file.sync();
    } finally { await file.close(); }
    // A confirmação só vale para a versão vista. Conferir também depois de cada espera.
    for (let attempt = 0; ; attempt++) {
      const current = await destination(path);
      if (current.version !== data.version) return { version: current.version, conflict: true };
      try {
        await rename(tmp, path);
        saved = true;
        return { version: hash(bytes), conflict: false };
      } catch (e) {
        const code = (e as NodeJS.ErrnoException).code;
        if (process.platform !== 'win32' || attempt >= 5 || !['EPERM', 'EBUSY', 'EACCES'].includes(code ?? '')) throw e;
        await delay(10 * 2 ** attempt);
      }
    }
  } finally {
    if (!saved) await unlink(tmp);
  }
}
