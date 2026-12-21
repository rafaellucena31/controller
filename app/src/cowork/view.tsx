// A conversa aberta por um link: mensagens, compositor e ficheiros.
import { useEffect, useRef, useState, type KeyboardEvent } from 'react';
import { PRODUCT_NAME } from '../shared';
import { AgentsBadge, AgentsCtx } from '../renderer/agents-ui';
import { fetchImage, imageCache } from '../renderer/agent';
import { EFFORTS, EngineCtx, ImageLoaderCtx, MAX_ATTACHMENTS, MAX_ATTACH_BYTES, MODELS, MessageView, fmtSize, toBase64, type Att } from '../renderer/chat';
import type { Hello, LinkState, Session } from './conn';
import { FilesPanel } from './files';
import { Room } from './room';

const PAGE = 40; // mensagens desenhadas de cada vez
const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));
const touch = window.matchMedia('(pointer: coarse)').matches;

type Mode = 'bypassPermissions' | 'readonly' | 'plan';

/** Um pedido escrito que ainda não seguiu. */
interface Waiting {
  id: number;
  prompt: string;
  atts: Att[];
  model: string;
  effort: string;
  mode: Mode;
  state: 'wait' | 'going' | 'error';
  error?: string;
}

let seq = 0;
const wireAtts = (atts: Att[]) => (atts.length ? atts.map((a) => ({ name: a.name, media_type: a.mediaType, data: a.data })) : undefined);

/** Estado da conversa, fora do React: os eventos chegam aos milhares e só se desenha uma vez por imagem. */
function useRoom(session: Session, onState: (s: LinkState) => void): Room {
  const [room] = useState(() => new Room());
  const [, draw] = useState(0);
  useEffect(() => {
    let frame = 0;
    room.changed = () => {
      frame ||= requestAnimationFrame(() => {
        frame = 0;
        draw((n) => n + 1);
      });
    };
    session.onEvent = (ev) => room.event(ev);
    session.onState = onState;
    session.resume = () => room.resume();
    void session.run();
    return () => {
      cancelAnimationFrame(frame);
      session.close();
    };
  }, [session, room]);
  return room;
}

export function ChatView({ session, hello, onExit }: { session: Session; hello: Hello; onExit: () => void }) {
  const [linkState, setLinkState] = useState<LinkState>('on');
  const room = useRoom(session, setLinkState);
  const [waiting, setWaiting] = useState<Waiting[]>([]);
  const [files, setFiles] = useState(false);
  const [shown, setShown] = useState(PAGE);
  const [toast, setToast] = useState('');
  // As imagens que o modelo mostrou: vêm do hub pela ligação do link, uma vez cada.
  const [images] = useState(() => imageCache((image) => fetchImage(session, image, 'guest.image')));
  useEffect(() => images.clear, [images]);
  const scroller = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  const full = hello.level === 'full';
  const up = linkState === 'on';
  const can = full && up && room.state.online;

  useEffect(() => {
    const el = scroller.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [room.msgs]);
  // Com o teclado do telemóvel a abrir, a conversa fica no fim, onde estava.
  useEffect(() => {
    const el = scroller.current;
    if (!el) return;
    const o = new ResizeObserver(() => {
      if (stick.current) el.scrollTop = el.scrollHeight;
    });
    o.observe(el);
    return () => o.disconnect();
  }, []);
  useEffect(() => {
    if (!toast) return;
    const t = setTimeout(() => setToast(''), 9000);
    return () => clearTimeout(t);
  }, [toast]);

  // A fila: um pedido de cada vez. Com um a correr, o seguinte entra nele a meio
  // (só no Claude); se o hub não o aceitar, espera pelo fim.
  const refused = useRef(0); // o que o hub não aceitou a meio: só segue com a conversa livre
  const patch = (id: number, p: Partial<Waiting>) => setWaiting((q) => q.map((w) => (w.id === id ? { ...w, ...p } : w)));
  async function deliver(w: Waiting) {
    patch(w.id, { state: 'going', error: undefined });
    const body = { prompt: w.prompt, attachments: wireAtts(w.atts) };
    try {
      room.remember(w.prompt, w.atts);
      if (room.busy) {
        const r = await session.call<{ accepted?: boolean }>('guest.inject', { ...body, mode: w.mode });
        if (!r?.accepted) {
          refused.current = room.busy ? w.id : 0;
          patch(w.id, { state: 'wait' });
          return;
        }
      } else {
        await session.call('guest.send', { ...body, model: w.model || undefined, effort: w.effort || undefined, mode: w.mode });
      }
      setWaiting((q) => q.filter((x) => x.id !== w.id));
    } catch (e) {
      const text = errText(e);
      // Outro dispositivo adiantou-se: segue quando o pedido dele acabar, ou entra nele.
      if (/já tem um pedido em curso/.test(text)) setTimeout(() => patch(w.id, { state: 'wait' }), 500);
      else patch(w.id, { state: 'error', error: text });
    }
  }
  useEffect(() => {
    if (!can || waiting.some((w) => w.state !== 'wait')) return;
    const next = waiting[0];
    if (!next) return;
    if (!room.busy) refused.current = 0;
    if (room.busy && (hello.engine === 'codex' || refused.current === next.id)) return;
    void deliver(next);
  }, [can, waiting, room.busy]);

  function send(prompt: string, atts: Att[], o: { model: string; effort: string; mode: Mode }) {
    stick.current = true;
    setWaiting((q) => [...q, { id: ++seq, prompt, atts, ...o, state: 'wait' }]);
  }

  const hidden = Math.max(0, room.msgs.length - shown);
  const others = room.state.guests - 1;
  let notice = '';
  if (typeof linkState === 'object') notice = linkState.refused;
  else if (!up) notice = 'Sem ligação. A tentar de novo…';
  else if (room.error) notice = room.error;
  else if (room.loaded && !room.state.online) notice = `A máquina desta conversa está desligada. Podes ler a conversa, mas só podes fazer pedidos quando o ${PRODUCT_NAME} voltar a estar ligado.`;

  return (
    <div className="app room">
      <header className="top">
        <span className={'cw-dot ' + (up ? (room.state.online ? 'on' : 'wait') : 'bad')} title={up ? (room.state.online ? 'Ligado' : 'Máquina desligada') : 'Sem ligação'} />
        <strong className="cw-title">{room.state.title || 'Conversa'}</strong>
        {hello.engine === 'codex' && <span className="engine-tag">Codex</span>}
        {!full && <span className="engine-tag">só ver</span>}
        {others > 0 && (
          <span className="muted cw-others" title="Outros dispositivos ligados por este link">
            +{others}
          </span>
        )}
        <div className="spacer" />
        {room.agents.length > 0 && <AgentsBadge agents={room.agents} />}
        {full && (
          <button className="secondary" onClick={() => setFiles(true)} disabled={!up}>
            Ficheiros
          </button>
        )}
        <button className="secondary" onClick={onExit} title="Fecha a conversa e volta ao ecrã em branco">
          Sair
        </button>
      </header>
      {notice && (
        <div className="banner" role="status">
          <span>{notice}</span>
          {typeof linkState === 'object' && <button onClick={() => session.retry()}>Tentar de novo</button>}
        </div>
      )}

      <div
        className="messages"
        ref={scroller}
        onScroll={() => {
          const el = scroller.current;
          if (el) stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
        }}
      >
        {!room.loaded && <div className="muted center">A carregar a conversa…</div>}
        {hidden > 0 && (
          <div className="earlier">
            <button
              className="secondary"
              onClick={() => {
                const el = scroller.current;
                const before = el ? el.scrollHeight - el.scrollTop : 0;
                setShown(shown + PAGE);
                requestAnimationFrame(() => el && (el.scrollTop = el.scrollHeight - before));
              }}
            >
              Mostrar {Math.min(PAGE, hidden)} mensagens anteriores
            </button>
          </div>
        )}
        <EngineCtx.Provider value={hello.engine}>
          <AgentsCtx.Provider value={room.agents}>
            <ImageLoaderCtx.Provider value={images.load}>
              {room.msgs.slice(hidden).map((m, i) => (
                <MessageView key={hidden + i} m={m} />
              ))}
            </ImageLoaderCtx.Provider>
          </AgentsCtx.Provider>
        </EngineCtx.Provider>
      </div>

      {full && (
        <Composer
          hello={hello}
          model={room.state.model}
          effort={room.state.effort}
          disabled={!can}
          offline={up && !room.state.online}
          busy={room.busy}
          waiting={waiting}
          onDrop={(id) => setWaiting((q) => q.filter((w) => w.id !== id))}
          onRetry={(id) => patch(id, { state: 'wait', error: undefined })}
          onSend={send}
          onCancel={() => void session.call('guest.cancel').catch((e) => setToast(errText(e)))}
        />
      )}
      {files && <FilesPanel session={session} online={can} onClose={() => setFiles(false)} />}
      {toast && (
        <div className="toast error" role="alert" onClick={() => setToast('')}>
          <span>{toast}</span>
        </div>
      )}
    </div>
  );
}

function Composer(p: {
  hello: Hello;
  /** Os modelos do dono, usados em «omissão». */
  model: string;
  effort: string;
  disabled: boolean;
  offline: boolean;
  busy: boolean;
  waiting: Waiting[];
  onDrop: (id: number) => void;
  onRetry: (id: number) => void;
  onSend: (prompt: string, atts: Att[], o: { model: string; effort: string; mode: Mode }) => void;
  onCancel: () => void;
}) {
  const [draft, setDraft] = useState('');
  const [atts, setAtts] = useState<Att[]>([]);
  const [note, setNote] = useState('');
  const [over, setOver] = useState(false);
  const [mode, setMode] = useState<Mode>('bypassPermissions');
  const [model, setModel] = useState('');
  const [effort, setEffort] = useState('');
  const ta = useRef<HTMLTextAreaElement>(null);
  const picker = useRef<HTMLInputElement>(null);

  const isCodex = p.hello.engine === 'codex';
  const codex = isCodex ? p.hello.codex : undefined;
  const models = isCodex ? (codex?.models ?? []).map((m) => m.slug) : MODELS;
  const usual = p.model || codex?.default || '';
  const codexModel = codex?.models.find((m) => m.slug === (model || usual));
  const efforts = isCodex ? (codexModel?.efforts ?? []) : EFFORTS;
  const usualEffort = p.effort || codexModel?.default_effort || '';

  useEffect(() => {
    const el = ta.current;
    if (!el) return;
    el.style.height = 'auto';
    el.style.height = Math.min(el.scrollHeight, 220) + 'px';
  }, [draft]);
  useEffect(() => {
    if (!note) return;
    const t = setTimeout(() => setNote(''), 6000);
    return () => clearTimeout(t);
  }, [note]);

  async function addFiles(list: File[]) {
    const next = atts.slice();
    let total = next.reduce((n, a) => n + a.size, 0);
    for (const f of list) {
      if (next.length >= MAX_ATTACHMENTS) {
        setNote(`No máximo ${MAX_ATTACHMENTS} anexos por pedido.`);
        break;
      }
      if (total + f.size > MAX_ATTACH_BYTES) {
        setNote(`${f.name} não cabe (limite ${fmtSize(MAX_ATTACH_BYTES)}): usa «Ficheiros».`);
        continue;
      }
      if (f.size === 0) continue;
      total += f.size;
      const isImage = /^image\/(png|jpeg|gif|webp)$/.test(f.type);
      next.push({ name: f.name || 'anexo', mediaType: f.type, data: toBase64(await f.arrayBuffer()), size: f.size, url: isImage ? URL.createObjectURL(f) : undefined });
    }
    setAtts(next);
  }

  function submit() {
    const text = draft.trim();
    if (p.disabled || (!text && atts.length === 0)) return;
    p.onSend(text || 'Vê os anexos.', atts, { model, effort: efforts.includes(effort) ? effort : '', mode });
    setDraft('');
    setAtts([]);
    ta.current?.focus();
  }

  function onKey(e: KeyboardEvent<HTMLTextAreaElement>) {
    // No telemóvel o Enter muda de linha; envia-se no botão.
    if (e.key === 'Enter' && !e.shiftKey && !touch && !e.nativeEvent.isComposing) {
      e.preventDefault();
      submit();
    }
  }

  return (
    <div className="composer">
      {p.waiting.length > 0 && (
        <div className="queue">
          {p.waiting.map((w) => (
            <div key={w.id} className="queued">
              <span className={w.state === 'error' ? 'cw-bad' : 'muted'}>{w.state === 'going' ? 'A enviar…' : w.state === 'error' ? `Não seguiu: ${w.error}` : 'A seguir'}</span>
              <span className="queued-text">{w.prompt}</span>
              {w.state === 'error' && (
                <button className="link" onClick={() => p.onRetry(w.id)}>
                  tentar de novo
                </button>
              )}
              {w.state !== 'going' && (
                <button className="link" aria-label="Tirar da fila" title="Tirar da fila" onClick={() => p.onDrop(w.id)}>
                  ×
                </button>
              )}
            </div>
          ))}
        </div>
      )}
      <div
        className={'box' + (over ? ' over' : '') + (p.disabled ? ' disabled' : '')}
        onDragOver={(e) => {
          if (p.disabled) return;
          e.preventDefault();
          setOver(true);
        }}
        onDragLeave={() => setOver(false)}
        onDrop={(e) => {
          e.preventDefault();
          setOver(false);
          if (!p.disabled && e.dataTransfer.files.length) void addFiles([...e.dataTransfer.files]);
        }}
      >
        {atts.length > 0 && (
          <div className="atts">
            {atts.map((a, i) => (
              <div key={i} className="att" title={`${a.name} · ${fmtSize(a.size)}`}>
                {a.url ? <img src={a.url} alt="" /> : <span className="att-icon">📄</span>}
                <span className="att-name">{a.name}</span>
                <button className="link" aria-label={`Remover ${a.name}`} onClick={() => setAtts(atts.filter((_, j) => j !== i))}>
                  ×
                </button>
              </div>
            ))}
          </div>
        )}
        <textarea
          ref={ta}
          value={draft}
          rows={1}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={onKey}
          onPaste={(e) => {
            const list = [...e.clipboardData.files];
            if (list.length) {
              e.preventDefault();
              void addFiles(list);
            }
          }}
          placeholder={p.offline ? 'Máquina desligada' : p.disabled ? 'Sem ligação' : `Escreve ao ${isCodex ? 'Codex' : PRODUCT_NAME}…`}
          disabled={p.disabled}
          aria-label="Mensagem"
        />
        <div className="bar">
          <input
            ref={picker}
            type="file"
            multiple
            hidden
            onChange={(e) => {
              const list = [...(e.target.files ?? [])];
              e.target.value = '';
              if (list.length) void addFiles(list);
            }}
          />
          <button className="icon" title="Anexar ficheiros ao pedido" aria-label="Anexar ficheiros" disabled={p.disabled} onClick={() => picker.current?.click()}>
            +
          </button>
          <div className="cw-opts">
            <select className={mode === 'plan' ? 'plan' : ''} value={mode} onChange={(e) => setMode(e.target.value as Mode)} aria-label="Modo">
              <option value="bypassPermissions">Bypass permissions</option>
              <option value="readonly">Só leitura</option>
              <option value="plan">Plan mode</option>
            </select>
            <select value={model} onChange={(e) => setModel(e.target.value)} aria-label="Modelo">
              <option value="">{usual ? `Modelo: omissão (${usual})` : 'Modelo: omissão'}</option>
              {models.map((m) => (
                <option key={m} value={m}>
                  {m}
                </option>
              ))}
            </select>
            <select value={efforts.includes(effort) ? effort : ''} onChange={(e) => setEffort(e.target.value)} aria-label="Esforço">
              <option value="">{usualEffort ? `Esforço: omissão (${usualEffort})` : 'Esforço: omissão'}</option>
              {efforts.map((m) => (
                <option key={m} value={m}>
                  {m}
                </option>
              ))}
            </select>
          </div>
          <span className="note">{note}</span>
          {p.busy && (
            <button className="send stop" title="Parar o pedido em curso" aria-label="Parar" disabled={p.disabled} onClick={p.onCancel}>
              ■
            </button>
          )}
          {(!p.busy || draft.trim() !== '' || atts.length > 0) && (
            <button className="send" title="Enviar" aria-label="Enviar" onClick={submit} disabled={p.disabled || (draft.trim() === '' && atts.length === 0)}>
              ↑
            </button>
          )}
        </div>
      </div>
    </div>
  );
}
