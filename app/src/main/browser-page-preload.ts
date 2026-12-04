// Camada de notas das páginas do browser do COMPILOT. Corre em todas as frames
// (também nos iframes, que é onde o claude.ai mostra um artefacto), isolada do
// JavaScript da página, e só mexe na página quando as notas estão ligadas.
//
// Em qualquer frame, selecionar texto mostra «＋ Nota»; o painel com a lista
// fica só na frame principal. As notas vivem no processo principal (por
// página), e «Enviar ao COMPILOT» põe-nas na caixa de texto da conversa.
import { ipcRenderer } from 'electron';
import type { ArtifactNote } from '../shared';

interface Init {
  enabled: boolean;
  notes: ArtifactNote[];
}

const isMain = process.isMainFrame;

const CSS = `
:host { all: initial; }
* { box-sizing: border-box; font-family: system-ui, -apple-system, "Segoe UI", sans-serif; }
.add { position: fixed; z-index: 2147483647; display: none; padding: 5px 10px; border: 0; border-radius: 6px;
  background: #2f5fb3; color: #fff; font-size: 13px; cursor: pointer; box-shadow: 0 2px 8px rgba(0,0,0,.25); }
.panel { position: fixed; z-index: 2147483646; right: 14px; bottom: 14px; width: 340px; max-height: 70vh; display: flex;
  flex-direction: column; background: #1d2027; color: #e6e9ef; border-radius: 10px; box-shadow: 0 6px 24px rgba(0,0,0,.35);
  font-size: 13px; overflow: hidden; }
.panel.min { width: auto; }
.head { display: flex; align-items: center; gap: 8px; padding: 8px 10px; background: #262a33; }
.head .t { flex: 1; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
button { font: inherit; cursor: pointer; }
.head button { background: none; border: 0; color: #aab3c2; padding: 2px 6px; border-radius: 4px; }
.head button:hover { background: #343a46; color: #fff; }
.body { overflow: auto; padding: 8px 10px; display: flex; flex-direction: column; gap: 8px; }
.panel.min .body, .panel.min .foot { display: none; }
.empty { color: #8a93a3; line-height: 1.4; }
.note { background: #262a33; border-radius: 6px; padding: 7px 8px; position: relative; }
.note .q { color: #9fb7e6; font-style: italic; margin-bottom: 4px; overflow: hidden; display: -webkit-box;
  -webkit-line-clamp: 3; -webkit-box-orient: vertical; }
.note .n { white-space: pre-wrap; }
.note .x { position: absolute; top: 3px; right: 4px; background: none; border: 0; color: #8a93a3; }
.note .x:hover { color: #fff; }
textarea { width: 100%; min-height: 64px; resize: vertical; background: #14171d; color: #e6e9ef; border: 1px solid #3a4150;
  border-radius: 6px; padding: 6px; font-size: 13px; }
.row { display: flex; gap: 6px; justify-content: flex-end; }
.foot { display: flex; gap: 6px; padding: 8px 10px; border-top: 1px solid #2c313b; }
.primary { background: #2f5fb3; color: #fff; border: 0; border-radius: 6px; padding: 6px 10px; }
.primary:disabled { opacity: .45; cursor: default; }
.ghost { background: #2c313b; color: #e6e9ef; border: 0; border-radius: 6px; padding: 6px 10px; }
.foot .primary { flex: 1; }
`;

const MARK = 'background: #ffe58a; color: inherit; border-radius: 2px; box-shadow: 0 0 0 1px #e6c34a;';

let enabled = false;
let notes: ArtifactNote[] = [];
let pending: { id: string; quote: string } | null = null;
let minimized = false;
const ranges = new Map<string, Range>(); // seleções desta frame à espera de nota

let host: HTMLElement | null = null;
let add: HTMLButtonElement | null = null;
let panel: HTMLDivElement | null = null;

function el<K extends keyof HTMLElementTagNameMap>(tag: K, cls?: string, text?: string): HTMLElementTagNameMap[K] {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

/** Só cliques verdadeiros: a página não consegue carregar nos botões da camada. */
function onClick(b: HTMLElement, fn: () => void): void {
  b.addEventListener('click', (e) => {
    if (e.isTrusted) fn();
  });
}

function mount(): void {
  if (host || !document.documentElement) return;
  host = document.createElement('compilot-notes');
  const root = host.attachShadow({ mode: 'closed' });
  root.innerHTML = `<style>${CSS}</style><button class="add">＋ Nota</button>${isMain ? '<div class="panel"></div>' : ''}`;
  document.documentElement.appendChild(host);
  add = root.querySelector('.add');
  panel = root.querySelector('.panel');
  add!.addEventListener('mousedown', (e) => e.preventDefault()); // não perde a seleção
  onClick(add!, () => {
    const sel = document.getSelection();
    if (!sel || sel.rangeCount === 0) return;
    const quote = sel.toString().trim().replace(/\s+/g, ' ');
    if (!quote) return;
    const id = Math.random().toString(36).slice(2);
    ranges.set(id, sel.getRangeAt(0).cloneRange());
    sel.removeAllRanges();
    add!.style.display = 'none';
    ipcRenderer.send('bpage:quote', { id, quote: quote.length > 500 ? quote.slice(0, 500) + '…' : quote });
  });
}

function unmount(): void {
  host?.remove();
  host = add = panel = null;
}

function highlight(range: Range | undefined): void {
  if (!range) return;
  try {
    const mark = document.createElement('mark');
    mark.setAttribute('data-compilot-note', '');
    mark.style.cssText = MARK;
    range.surroundContents(mark);
  } catch {
    // A seleção atravessa vários elementos: a nota fica, sem realce.
  }
}

function render(): void {
  if (!panel) return;
  panel.className = 'panel' + (minimized ? ' min' : '');
  panel.replaceChildren();
  const head = el('div', 'head');
  head.append(el('span', 't', `Notas (${notes.length})`));
  const toggle = el('button', '', minimized ? '▴' : '▾');
  toggle.title = minimized ? 'Mostrar' : 'Esconder';
  onClick(toggle, () => {
    minimized = !minimized;
    render();
  });
  head.append(toggle);
  panel.append(head);

  const body = el('div', 'body');
  if (pending) {
    const p = pending;
    const box = el('div', 'note');
    if (p.quote) box.append(el('div', 'q', `«${p.quote}»`));
    const ta = el('textarea');
    ta.placeholder = 'O que está mal ou o que mudar?';
    const row = el('div', 'row');
    const cancel = el('button', 'ghost', 'Cancelar');
    const ok = el('button', 'primary', 'Guardar nota');
    const doCancel = () => {
      pending = null;
      render();
    };
    const doSave = () => {
      const text = ta.value.trim();
      if (!text) return;
      ipcRenderer.send('bpage:save', { id: p.id, quote: p.quote, note: text });
      pending = null;
      render();
    };
    onClick(cancel, doCancel);
    onClick(ok, doSave);
    ta.addEventListener('keydown', (e) => {
      if (!e.isTrusted) return;
      if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) doSave();
      if (e.key === 'Escape') doCancel();
    });
    row.append(cancel, ok);
    box.append(ta, row);
    body.append(box);
    setTimeout(() => ta.focus(), 0);
  }
  if (!notes.length && !pending) {
    body.append(el('div', 'empty', 'Seleciona texto na página e carrega em «＋ Nota». «Enviar ao COMPILOT» põe as notas na caixa da conversa.'));
  }
  notes.forEach((n, i) => {
    const box = el('div', 'note');
    if (n.quote) box.append(el('div', 'q', `«${n.quote}»`));
    box.append(el('div', 'n', n.note));
    const x = el('button', 'x', '×');
    x.title = 'Apagar a nota';
    onClick(x, () => ipcRenderer.send('bpage:delete', i));
    box.append(x);
    body.append(box);
  });
  if (!pending) {
    const general = el('button', 'ghost', '＋ Nota geral');
    onClick(general, () => {
      pending = { id: '', quote: '' };
      minimized = false;
      render();
    });
    body.append(general);
  }
  panel.append(body);

  const foot = el('div', 'foot');
  const send = el('button', 'primary', 'Enviar ao COMPILOT');
  send.disabled = notes.length === 0;
  onClick(send, () => ipcRenderer.send('bpage:send'));
  foot.append(send);
  panel.append(foot);
}

function setEnabled(on: boolean): void {
  enabled = on;
  if (on) {
    mount();
    render();
  } else {
    unmount();
    pending = null;
  }
}

document.addEventListener('mouseup', (e) => {
  if (!enabled || !add || (host && e.composedPath().includes(host))) return;
  setTimeout(() => {
    if (!add) return;
    const sel = document.getSelection();
    const text = sel?.toString().trim() ?? '';
    if (!sel || sel.rangeCount === 0 || !text) {
      add.style.display = 'none';
      return;
    }
    const rect = sel.getRangeAt(0).getBoundingClientRect();
    add.style.left = `${Math.min(window.innerWidth - 90, Math.max(4, rect.right - 40))}px`;
    add.style.top = `${Math.max(4, rect.top - 34)}px`;
    add.style.display = 'block';
  }, 0);
});

ipcRenderer.on('bpage:mode', (_e, on: boolean) => setEnabled(!!on));
ipcRenderer.on('bpage:saved', (_e, id: string) => {
  highlight(ranges.get(id));
  ranges.delete(id);
});
if (isMain) {
  ipcRenderer.on('bpage:notes', (_e, list: ArtifactNote[]) => {
    notes = Array.isArray(list) ? list : [];
    render();
  });
  ipcRenderer.on('bpage:pending', (_e, p: { id: string; quote: string }) => {
    pending = p;
    minimized = false;
    render();
  });
}

window.addEventListener('DOMContentLoaded', () => {
  ipcRenderer
    .invoke('bpage:init')
    .then((init: Init | null) => {
      if (!init) return;
      notes = init.notes ?? [];
      setEnabled(init.enabled);
    })
    .catch(() => {});
});
