// As mensagens de uma conversa: como se guardam, como os eventos do Claude (e do
// Codex, que o hub traduz para a mesma forma) entram nelas, e como se desenham.
// Usado pelo COMPILOT e pela página dos links de coworking (src/cowork).
import { createContext, memo, useContext, useEffect, useState } from 'react';
import { EVENT_PREFIX, PRODUCT_NAME } from '../shared';
import type { ChatImage, HistoryMessage } from './agent';
import { agentEvent, isAgentTool, toolDetail, toolName, type AgentRun } from './agents';
import { AgentInline } from './agents-ui';
import { Markdown } from './md';

// Um agente lançado pela resposta fica como { kind: 'agent' }: o que ele faz está
// na conversa (Chat.agents), para não se perder nem redesenhar a mensagem toda.
// Uma imagem que o modelo mostrou fica como { kind: 'image' }, no ponto da resposta em que apareceu.
export type Part =
  | { kind: 'text'; text: string }
  | { kind: 'tool'; id: string; name: string; detail: string }
  | { kind: 'agent'; id: string }
  | { kind: 'image'; image: ChatImage };

/**
 * Vai buscar ao hub os bytes de uma imagem da conversa e devolve um endereço
 * que um <img> abre. Sem ele (a página dos links de coworking) fica só o nome.
 */
export const ImageLoaderCtx = createContext<((image: ChatImage) => Promise<string>) | null>(null);

/** Anexo de um pedido: o conteúdo vai em base64 até ao hub. */
export interface Att {
  name: string;
  mediaType: string;
  data: string;
  size: number;
  url?: string; // pré-visualização, só para imagens
}

/** Quem conduz uma conversa: o Claude Code ou o Codex CLI. Fica decidido no primeiro pedido. */
export type Engine = 'claude' | 'codex';

/** O motor da conversa que a mensagem mostra (para o nome por cima da resposta). */
export const EngineCtx = createContext<Engine>('claude');

export const MODELS = ['fable', 'opus', 'sonnet', 'haiku'];

export const EFFORTS = ['low', 'medium', 'high', 'xhigh', 'max'];
export const MAX_ATTACHMENTS = 10;
export const MAX_ATTACH_BYTES = 12 * 1024 * 1024;

export function toBase64(buf: ArrayBuffer): string {
  const bytes = new Uint8Array(buf);
  let s = '';
  for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(s);
}

export const fmtSize = (n: number) => (n >= 1024 * 1024 ? `${(n / 1024 / 1024).toFixed(1)} MB` : `${Math.max(1, Math.round(n / 1024))} KB`);

export interface Msg {
  role: 'user' | 'assistant';
  parts: Part[];
  attachments?: { name: string; url?: string }[];
  streaming?: boolean;
  error?: string;
  /** Aviso que não é erro (a ligação caiu e o pedido continua no hub, por exemplo). */
  note?: string;
  /** Dispositivo onde foi escrita, se veio de um link de coworking. */
  by?: string;
}

export const textMsg = (role: Msg['role'], text: string, by?: string): Msg => ({ role, parts: [{ kind: 'text', text }], ...(by ? { by } : {}) });

/** Uma mensagem do histórico; as imagens foram mostradas antes de o modelo escrever a resposta. */
export function historyMsg(m: HistoryMessage): Msg {
  if (m.role === 'user') return textMsg('user', tidyPrompt(m.text));
  const images: Part[] = (m.images ?? []).filter((i) => i?.id).map((image) => ({ kind: 'image', image }));
  return { role: 'assistant', parts: [...images, { kind: 'text', text: m.text }] };
}

/** Põe na resposta uma imagem que o modelo mostrou. Ao retomar um pedido os eventos repetem-se: entra uma vez. */
export function addImage(m: Msg, image: ChatImage): Msg {
  if (!image?.id || m.parts.some((p) => p.kind === 'image' && p.image.id === image.id)) return m;
  return { ...m, parts: [...m.parts, { kind: 'image', image }] };
}

/** Os ficheiros de texto anexados ficam na conversa por extenso: mostra só o nome. */
export const tidyPrompt = (t: string) => t.replace(/<file name="([^"]*)">\n[\s\S]*?\n<\/file>\s*/g, '[anexo: $1]\n');

export function appendText(m: Msg, text: string): Msg {
  const parts = m.parts.slice();
  const last = parts[parts.length - 1];
  if (last?.kind === 'text') parts[parts.length - 1] = { kind: 'text', text: last.text + text };
  else parts.push({ kind: 'text', text });
  return { ...m, parts };
}

export function upsertTool(m: Msg, id: string, name: string, detail: string): Msg {
  const i = m.parts.findIndex((p) => p.kind === 'tool' && p.id === id);
  const part: Part = { kind: 'tool', id, name, detail };
  if (i < 0) return { ...m, parts: [...m.parts, part] };
  const parts = m.parts.slice();
  const old = parts[i] as Extract<Part, { kind: 'tool' }>;
  parts[i] = { ...part, detail: detail || old.detail };
  return { ...m, parts };
}

/** Põe na resposta o bloco do agente id (no lugar da etiqueta da ferramenta que o lançou, se já lá estiver). */
export function agentPart(m: Msg, id: string): Msg {
  const i = m.parts.findIndex((p) => (p.kind === 'tool' || p.kind === 'agent') && p.id === id);
  if (i >= 0 && m.parts[i].kind === 'agent') return m;
  const parts = m.parts.slice();
  if (i >= 0) parts[i] = { kind: 'agent', id };
  else parts.push({ kind: 'agent', id });
  return { ...m, parts };
}

// Memo: as mensagens antigas mantêm o mesmo objeto, por isso só se redesenha
// (e só se volta a converter o markdown) a que mudou.
export const MessageView = memo(function MessageView({ m }: { m: Msg }) {
  const engine = useContext(EngineCtx);
  if (m.role === 'user') {
    return (
      <div className="msg user">
        <div className="bubble">
          {m.by && <div className="by">{m.by}</div>}
          {m.attachments && m.attachments.length > 0 && (
            <div className="sent-atts">
              {m.attachments.map((a, i) => (a.url ? <img key={i} src={a.url} alt={a.name} title={a.name} /> : <span key={i} className="chip">{a.name}</span>))}
            </div>
          )}
          {m.parts.map((p) => (p.kind === 'text' ? p.text : '')).join('')}
        </div>
      </div>
    );
  }
  const empty = m.parts.length === 0;
  // Duas mensagens seguidas a meio de um pedido deixam uma resposta sem nada entre elas.
  if (empty && !m.streaming && !m.note && !m.error) return null;
  return (
    <div className="msg assistant">
      <div className="who">{engine === 'codex' ? 'CODEX' : PRODUCT_NAME}</div>
      {m.parts.map((p, i) =>
        p.kind === 'text' ? (
          <Markdown key={i} text={p.text} />
        ) : p.kind === 'agent' ? (
          <AgentInline key={p.id} id={p.id} />
        ) : p.kind === 'image' ? (
          <ImageTile key={p.image.id} image={p.image} />
        ) : (
          <div key={i} className="tool" title={`O ${PRODUCT_NAME} usou isto nesta máquina`}>
            <span className="tool-name">{p.name}</span>
            {p.detail && <span className="tool-detail">{p.detail}</span>}
          </div>
        ),
      )}
      {m.streaming && <div className="typing">{empty ? 'A pensar…' : '▍'}</div>}
      {m.note && <div className="msg-note">{m.note}</div>}
      {m.error && <div className="msg-error">{m.error}</div>}
    </div>
  );
});

/** Uma imagem que o modelo mostrou. O espaço fica reservado pelas dimensões; clicar abre-a inteira. */
export function ImageTile({ image }: { image: ChatImage }) {
  const load = useContext(ImageLoaderCtx);
  const [url, setUrl] = useState('');
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);
  const [open, setOpen] = useState(false);
  useEffect(() => {
    if (!load) return;
    let alive = true;
    setError('');
    load(image).then(
      (u) => alive && setUrl(u),
      (e) => alive && setError(e instanceof Error ? e.message : String(e)),
    );
    return () => {
      alive = false;
    };
  }, [load, image.id, attempt]);
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && setOpen(false);
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [open]);
  const name = image.name || 'imagem';
  const caption = [name, image.width ? `${image.width} × ${image.height}` : '', image.host ?? ''].filter(Boolean).join(' · ');
  const ratio = image.width && image.height ? `${image.width} / ${image.height}` : '16 / 10';
  // Uma imagem pequena não é esticada (mas fica com tamanho para se lhe clicar).
  const fit = image.width ? { maxWidth: `min(100%, ${Math.max(120, Math.min(image.width, 640))}px)` } : undefined;
  return (
    <div className="shown-image" style={fit}>
      {url ? (
        <img src={url} alt={name} title="Clicar para ver inteira" style={{ aspectRatio: ratio }} onClick={() => setOpen(true)} />
      ) : (
        <div className="shown-image-wait" style={{ aspectRatio: ratio }}>
          {!load ? (
            `Imagem: ${name} (vê-se no ${PRODUCT_NAME})`
          ) : error ? (
            <>
              <span className="msg-error">{error}</span>
              <button className="link" onClick={() => setAttempt((n) => n + 1)}>
                Tentar outra vez
              </button>
            </>
          ) : (
            'A carregar a imagem…'
          )}
        </div>
      )}
      <div className="shown-image-caption">{caption}</div>
      {open && url && (
        <div className="image-full" onClick={() => setOpen(false)}>
          <div className="image-full-bar" onClick={(e) => e.stopPropagation()}>
            <span>{caption}</span>
            <a href={url} download={name}>
              Guardar
            </a>
            <button onClick={() => setOpen(false)}>Fechar</button>
          </div>
          <img src={url} alt={name} onClick={(e) => e.stopPropagation()} />
        </div>
      )}
    </div>
  );
}

/** Texto de uma mensagem do utilizador repetida pelo Claude (string ou blocos). */
export function replayText(content: unknown): string {
  if (typeof content === 'string') return content.trim();
  if (!Array.isArray(content)) return '';
  return content
    .filter((b) => b?.type === 'text' && typeof b.text === 'string')
    .map((b) => b.text)
    .join('\n')
    .trim();
}

/** Mensagem escrita no telemóvel ou no claude.ai (o Claude repete-a com origin human). */
export const fromPhone = (ev: any) => ev?.type === 'user' && ev.isReplay && ev.origin?.kind === 'human';

/**
 * Junta à conversa um evento do Claude: texto e ferramentas vão para a resposta
 * em curso (update); o que é de um agente vai para a lista de agentes (agents),
 * e a resposta só ganha o bloco de cada agente que lança. Diz se havia algo.
 */
export function applyClaudeEvent(ev: any, update: (fn: (m: Msg) => Msg) => void, agents: (fn: (list: AgentRun[]) => AgentRun[]) => void): boolean {
  const op = agentEvent(ev);
  if (op) {
    agents(op.apply);
    for (const id of op.launched) update((m) => agentPart(m, id));
    if (op.only) return true;
  }
  if (ev?.type === EVENT_PREFIX + 'image') {
    update((m) => addImage(m, ev.image));
    return true;
  }
  if (ev?.type === 'stream_event') {
    const e = ev.event;
    if (e?.type === 'content_block_delta' && e.delta?.type === 'text_delta') {
      update((m) => appendText(m, e.delta.text));
      return true;
    }
    if (e?.type === 'content_block_start' && e.content_block?.type === 'tool_use') {
      update((m) => upsertTool(m, e.content_block.id, toolName(e.content_block.name), ''));
      return true;
    }
    if (e?.type === 'message_start') {
      // Outra mensagem do Claude no mesmo pedido (por exemplo depois de um agente
      // em segundo plano acabar): o texto dela começa noutro parágrafo.
      update((m) => {
        const last = m.parts[m.parts.length - 1];
        return last?.kind === 'text' && last.text.trim() !== '' && !last.text.endsWith('\n\n') ? appendText(m, '\n\n') : m;
      });
      return false;
    }
  } else if (ev?.type === 'assistant') {
    let any = !!op;
    for (const b of ev.message?.content ?? []) {
      if (b?.type === 'tool_use' && !isAgentTool(b.name)) {
        update((m) => upsertTool(m, b.id, toolName(b.name), toolDetail(b.input)));
        any = true;
      }
    }
    return any;
  }
  return false;
}

/** Fecha a resposta em curso com o resultado (se ela não tiver texto, fica o do resultado). */
export function closeReply(m: Msg, text: string, isError: boolean): Msg {
  const hasText = m.parts.some((p) => p.kind === 'text' && p.text.trim() !== '');
  const withText = hasText || !text ? m : appendText(m, text);
  return { ...withText, streaming: false, error: isError ? `O ${PRODUCT_NAME} terminou este pedido com erro.` : undefined };
}

/** Separa a resposta em curso: a mensagem enviada a meio fica a seguir ao que já chegou. */
export function splitForInject(msgs: Msg[], shown: Msg): Msg[] {
  const out = msgs.slice();
  const i = out.length - 1;
  if (i >= 0 && out[i].role === 'assistant') out[i] = { ...out[i], streaming: false };
  return [...out, shown, { role: 'assistant', parts: [], streaming: true }];
}
