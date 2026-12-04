// Camada de anotações da janela de um artefacto. Corre isolada da página (o
// JavaScript do artefacto não a vê nem lhe mexe) e desenha a sua interface
// dentro de uma Shadow DOM, para o CSS da página não a afetar.
//
// Selecionar texto mostra «＋ Nota»; as notas ficam numa lista e «Enviar ao
// COMPILOT» põe-nas na caixa de texto da conversa, para o Claude corrigir o
// artefacto. «Atualizar» volta a carregar a cópia que está no hub.
import { ipcRenderer } from 'electron';
import type { ArtifactNote } from '../shared';

interface Init {
  url: string;
  title: string;
  source: string;
  notes: ArtifactNote[];
}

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
.src { color: #8a93a3; font-size: 11px; padding: 0 10px 6px; }
`;

const MARK = 'background: #ffe58a; color: inherit; border-radius: 2px; box-shadow: 0 0 0 1px #e6c34a;';

function start(init: Init): void {
  let notes: ArtifactNote[] = init.notes ?? [];
  let pending: { quote: string; range: Range | null } | null = null;
  let minimized = false;

  const host = document.createElement('compilot-notes');
  const root = host.attachShadow({ mode: 'closed' });
  root.innerHTML = `<style>${CSS}</style><button class="add">＋ Nota</button><div class="panel"></div>`;
  document.documentElement.appendChild(host);
  const add = root.querySelector('.add') as HTMLButtonElement;
  const panel = root.querySelector('.panel') as HTMLDivElement;

  const save = () => ipcRenderer.send('viewer:notes', notes);

  function highlight(range: Range | null) {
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

  function el<K extends keyof HTMLElementTagNameMap>(tag: K, cls?: string, text?: string): HTMLElementTagNameMap[K] {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    return e;
  }

  function render() {
    panel.className = 'panel' + (minimized ? ' min' : '');
    panel.replaceChildren();
    const head = el('div', 'head');
    head.append(el('span', 't', `Notas (${notes.length})`));
    const refresh = el('button', '', '⟳ Atualizar');
    refresh.title = 'Voltar a carregar a cópia que está no hub';
    refresh.onclick = () => ipcRenderer.send('viewer:refresh');
    const toggle = el('button', '', minimized ? '▴' : '▾');
    toggle.title = minimized ? 'Mostrar' : 'Esconder';
    toggle.onclick = () => {
      minimized = !minimized;
      render();
    };
    head.append(refresh, toggle);
    panel.append(head);

    const body = el('div', 'body');
    if (pending) {
      const box = el('div', 'note');
      box.append(el('div', 'q', `«${pending.quote}»`));
      const ta = el('textarea');
      ta.placeholder = 'O que está mal ou o que mudar?';
      const row = el('div', 'row');
      const cancel = el('button', 'ghost', 'Cancelar');
      const ok = el('button', 'primary', 'Guardar nota');
      cancel.onclick = () => {
        pending = null;
        render();
      };
      ok.onclick = () => {
        const text = ta.value.trim();
        if (!text || !pending) return;
        highlight(pending.range);
        notes.push({ quote: pending.quote, note: text });
        pending = null;
        save();
        render();
      };
      ta.onkeydown = (e) => {
        if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) ok.click();
        if (e.key === 'Escape') cancel.click();
      };
      row.append(cancel, ok);
      box.append(ta, row);
      body.append(box);
      setTimeout(() => ta.focus(), 0);
    }
    if (!notes.length && !pending) {
      body.append(el('div', 'empty', 'Seleciona texto na página e carrega em «＋ Nota». As notas vão para a conversa no COMPILOT, para o Claude corrigir o artefacto.'));
    }
    notes.forEach((n, i) => {
      const box = el('div', 'note');
      if (n.quote) box.append(el('div', 'q', `«${n.quote}»`));
      box.append(el('div', 'n', n.note));
      const x = el('button', 'x', '×');
      x.title = 'Apagar a nota';
      x.onclick = () => {
        notes.splice(i, 1);
        save();
        render();
      };
      box.append(x);
      body.append(box);
    });
    // Uma nota geral, sem texto selecionado.
    if (!pending) {
      const general = el('button', 'ghost', '＋ Nota geral');
      general.onclick = () => {
        pending = { quote: '', range: null };
        render();
      };
      body.append(general);
    }
    panel.append(body);

    const foot = el('div', 'foot');
    const send = el('button', 'primary', 'Enviar ao COMPILOT');
    send.disabled = notes.length === 0;
    send.onclick = () => {
      ipcRenderer.send('viewer:send', notes);
      notes = [];
      render();
    };
    foot.append(send);
    panel.append(foot);
    panel.append(el('div', 'src', init.source === 'fetch' ? 'Cópia buscada ao claude.ai, guardada no hub.' : 'Cópia guardada no hub quando foi publicado.'));
  }

  // Mostra «＋ Nota» junto ao texto selecionado (fora da própria camada).
  document.addEventListener('mouseup', (e) => {
    if (e.composedPath().includes(host)) return;
    setTimeout(() => {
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
  add.addEventListener('mousedown', (e) => e.preventDefault()); // não perde a seleção
  add.addEventListener('click', () => {
    const sel = document.getSelection();
    if (!sel || sel.rangeCount === 0) return;
    const quote = sel.toString().trim().replace(/\s+/g, ' ');
    if (!quote) return;
    pending = { quote: quote.length > 500 ? quote.slice(0, 500) + '…' : quote, range: sel.getRangeAt(0).cloneRange() };
    sel.removeAllRanges();
    add.style.display = 'none';
    minimized = false;
    render();
  });

  render();
}

window.addEventListener('DOMContentLoaded', () => {
  ipcRenderer
    .invoke('viewer:init')
    .then((init: Init | null) => {
      if (init) start(init);
    })
    .catch(() => {});
});
