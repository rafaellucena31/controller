// Ficheiros: ver as pastas da máquina da conversa, trazer e levar ficheiros.
// Cada cópia vai em blocos pelo canal cifrado e só fica feita se o SHA-256 bater
// certo dos dois lados.
import { useEffect, useRef, useState } from 'react';
import { fmtSize, toBase64 } from '../renderer/chat';
import type { Session } from './conn';

const BLOCK = 256 * 1024; // o mesmo do agent
const MAX = 100 * 1024 * 1024;
const PARALLEL = 4;

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));
const hex = (b: ArrayBuffer | Uint8Array) => [...new Uint8Array(b as ArrayBuffer)].map((x) => x.toString(16).padStart(2, '0')).join('');
const sha256 = async (b: ArrayBuffer) => hex(await crypto.subtle.digest('SHA-256', b));

function fromBase64(s: string): Uint8Array {
  const bin = atob(s);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

interface Entry {
  name: string;
  dir: boolean;
  size: number;
}

/** Lê a listagem do agent: a primeira linha é a pasta, as outras são «[dir]  nome» ou «tamanho  nome». */
export function parseListing(text: string): { dir: string; entries: Entry[]; more: string } {
  const [dir = '', ...rest] = text.split('\n');
  const entries: Entry[] = [];
  let more = '';
  for (const line of rest) {
    const m = /^ {2}(\[dir\]| *\d+) {2}(.+)$/.exec(line);
    if (m) entries.push({ name: m[2], dir: m[1] === '[dir]', size: m[1] === '[dir]' ? 0 : Number(m[1]) });
    else if (line.startsWith('... ')) more = `Há mais ${/\d+/.exec(line)?.[0] ?? ''} que não cabem aqui: escreve o caminho.`;
  }
  entries.sort((a, b) => Number(b.dir) - Number(a.dir) || a.name.localeCompare(b.name));
  return { dir, entries, more };
}

const sepOf = (dir: string) => (dir.includes('\\') ? '\\' : '/');
export const join = (dir: string, name: string) => (/[\\/]$/.test(dir) ? dir + name : dir + sepOf(dir) + name);
/** A pasta de cima, ou null se já for a raiz. */
export function parent(dir: string): string | null {
  const d = dir.replace(/[\\/]+$/, '');
  const i = Math.max(d.lastIndexOf('\\'), d.lastIndexOf('/'));
  if (i < 0 || (i === 1 && d.startsWith('\\\\'))) return null;
  const up = d.slice(0, i);
  return up === '' ? '/' : /^[A-Za-z]:$/.test(up) ? up + '\\' : up;
}

interface Job {
  id: number;
  name: string;
  up: boolean;
  done: number;
  size: number;
  state: 'run' | 'ok' | 'error';
  text?: string;
}

let seq = 0;

/** Faz fn para cada bloco de um ficheiro, alguns ao mesmo tempo. */
async function blocks(size: number, stop: () => boolean, fn: (offset: number) => Promise<void>): Promise<void> {
  let next = 0;
  const worker = async () => {
    while (next < size) {
      if (stop()) throw new Error('Cancelado.');
      const at = next;
      next += BLOCK;
      await fn(at);
    }
  };
  await Promise.all(Array.from({ length: PARALLEL }, worker));
}

export function FilesPanel({ session, online, onClose }: { session: Session; online: boolean; onClose: () => void }) {
  const [list, setList] = useState<ReturnType<typeof parseListing> | null>(null);
  const [path, setPath] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [jobs, setJobs] = useState<Job[]>([]);
  const cancelled = useRef(new Set<number>());
  const picker = useRef<HTMLInputElement>(null);
  const file = <T,>(op: string, args: Record<string, unknown>) => session.call<T>('guest.file', { op, args });

  async function open(dir: string) {
    setBusy(true);
    setError('');
    try {
      const r = await file<{ text: string }>('list', dir ? { path: dir } : {});
      const l = parseListing(r.text);
      setList(l);
      setPath(l.dir);
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  }
  useEffect(() => {
    if (online) void open('');
  }, []);

  const patch = (id: number, p: Partial<Job>) => setJobs((js) => js.map((j) => (j.id === id ? { ...j, ...p } : j)));
  function start(name: string, up: boolean, size: number): Job {
    const j: Job = { id: ++seq, name, up, done: 0, size, state: 'run' };
    setJobs((js) => [j, ...js]);
    return j;
  }

  async function download(p: string, name: string, size: number) {
    const j = start(name, false, size);
    const stop = () => cancelled.current.has(j.id);
    try {
      const st = await file<{ size?: number; sha256: string }>('stat', { path: p });
      const total = st.size ?? 0;
      patch(j.id, { size: total });
      const buf = new Uint8Array(total);
      let done = 0;
      await blocks(total, stop, async (offset) => {
        const b = fromBase64((await file<{ data?: string }>('read', { path: p, offset })).data ?? '');
        if (b.length !== Math.min(BLOCK, total - offset)) {
          cancelled.current.add(j.id);
          throw new Error('O ficheiro mudou enquanto era copiado. Tenta outra vez.');
        }
        buf.set(b, offset);
        done += b.length;
        patch(j.id, { done });
      });
      if ((await sha256(buf.buffer)) !== st.sha256) throw new Error('A cópia não ficou igual ao original (SHA-256). Tenta outra vez.');
      const url = URL.createObjectURL(new Blob([buf]));
      const a = document.createElement('a');
      a.href = url;
      a.download = name;
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 60000);
      patch(j.id, { state: 'ok', text: 'Trazido e confirmado.' });
    } catch (e) {
      patch(j.id, { state: 'error', text: errText(e) });
    }
  }

  async function upload(f: File, dir: string, exists: boolean) {
    if (f.size > MAX) {
      patch(start(f.name, true, f.size).id, { state: 'error', text: 'É grande demais: o limite é 100 MB.' });
      return;
    }
    if (exists && !window.confirm(`Já existe «${f.name}» em ${dir}. Substituir?`)) return;
    const j = start(f.name, true, f.size);
    const p = join(dir, f.name);
    const id = hex(crypto.getRandomValues(new Uint8Array(16)));
    const stop = () => cancelled.current.has(j.id);
    let begun = false;
    try {
      const data = await f.arrayBuffer();
      const sum = await sha256(data);
      await file('begin', { path: p, id, size: data.byteLength, sha256: sum, overwrite: exists });
      begun = true;
      let done = 0;
      await blocks(data.byteLength, stop, async (offset) => {
        const b = data.slice(offset, offset + BLOCK);
        await file('write', { path: p, id, offset, data: toBase64(b) });
        done += b.byteLength;
        patch(j.id, { done });
      });
      if (stop()) throw new Error('Cancelado.');
      await file('commit', { path: p, id, size: data.byteLength, sha256: sum, overwrite: exists });
      patch(j.id, { state: 'ok', text: `Gravado e confirmado em ${dir}` });
    } catch (e) {
      cancelled.current.add(j.id); // os blocos que ainda estejam a seguir param
      if (begun) void file('abort', { path: p, id }).catch(() => {});
      patch(j.id, { state: 'error', text: errText(e) });
    }
  }

  async function uploadAll(files: File[]) {
    if (!list) return;
    const { dir, entries } = list;
    for (const f of files) {
      const same = entries.some((e) => !e.dir && e.name.toLowerCase() === f.name.toLowerCase());
      await upload(f, dir, same);
    }
    void open(dir);
  }

  const up = list ? parent(list.dir) : null;
  return (
    <div className="overlay" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="modal files" role="dialog" aria-modal="true" aria-label="Ficheiros">
        <div className="files-head">
          <h2>Ficheiros</h2>
          <button className="secondary" onClick={onClose}>
            Fechar
          </button>
        </div>
        <form
          className="files-path"
          onSubmit={(e) => {
            e.preventDefault();
            void open(path.trim());
          }}
        >
          <button type="button" className="secondary" disabled={!up || busy || !online} onClick={() => up && void open(up)} aria-label="Pasta de cima" title="Pasta de cima">
            ↑
          </button>
          <input value={path} onChange={(e) => setPath(e.target.value)} aria-label="Pasta" spellCheck={false} autoCapitalize="off" autoCorrect="off" />
          <button type="submit" disabled={busy || !online}>
            Abrir
          </button>
        </form>
        {!online && <p className="warn">A máquina desta conversa está desligada.</p>}
        {error && <p className="msg-error">{error}</p>}
        <div className="files-list" aria-busy={busy}>
          {list?.entries.length === 0 && <div className="muted pad">Pasta vazia.</div>}
          {list?.entries.map((e) => (
            <button
              key={e.name}
              className="item"
              disabled={busy || !online}
              onClick={() => void (e.dir ? open(join(list.dir, e.name)) : download(join(list.dir, e.name), e.name, e.size))}
              title={e.dir ? 'Abrir a pasta' : 'Trazer este ficheiro para este dispositivo'}
            >
              <span className="files-name">{e.dir ? `${e.name}${sepOf(list.dir)}` : e.name}</span>
              <span className="muted">{e.dir ? '' : `${e.size ? fmtSize(e.size) : 'vazio'} ↓`}</span>
            </button>
          ))}
          {list?.more && <div className="muted pad">{list.more}</div>}
        </div>
        <div className="files-send">
          <input
            ref={picker}
            type="file"
            multiple
            hidden
            onChange={(e) => {
              const fs = [...(e.target.files ?? [])];
              e.target.value = '';
              if (fs.length) void uploadAll(fs);
            }}
          />
          <button disabled={!list || !online} onClick={() => picker.current?.click()}>
            Enviar para esta pasta
          </button>
          <span className="muted">Até 100 MB por ficheiro.</span>
        </div>
        {jobs.map((j) => (
          <div key={j.id} className={'files-job ' + j.state}>
            <span className="files-name">
              {j.up ? '↑' : '↓'} {j.name}
            </span>
            <span className={j.state === 'error' ? 'msg-error' : 'muted'}>{j.state === 'run' ? `${j.size ? Math.round((j.done / j.size) * 100) : 0}% de ${fmtSize(j.size)}` : j.text}</span>
            {j.state === 'run' && (
              <button className="link" onClick={() => cancelled.current.add(j.id)}>
                cancelar
              </button>
            )}
          </div>
        ))}
      </div>
    </div>
  );
}
