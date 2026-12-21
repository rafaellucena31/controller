// Cliente do WebSocket local do controller-agent.
//
// Pedido:   {id, method, params}
// Resposta: {id, chunk}* seguido de {id, result | error, done: true}
// Evento:   {event, data}

interface Pending {
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
  onChunk?: (chunk: any) => void;
}

export class AgentClient {
  private nextId = 1;
  private pending = new Map<number, Pending>();
  private closed = false;
  onEvent: (name: string, data: any) => void = () => {};
  onClose: () => void = () => {};

  private constructor(private ws: WebSocket) {
    ws.onmessage = (ev) => this.receive(String(ev.data));
    ws.onclose = () => this.shutdown();
  }

  static connect(url: string, token: string): Promise<AgentClient> {
    return new Promise((resolve, reject) => {
      const ws = new WebSocket(`${url}?token=${encodeURIComponent(token)}`);
      ws.onopen = () => resolve(new AgentClient(ws));
      ws.onerror = () => reject(new Error('Não consegui falar com o agent local.'));
    });
  }

  private receive(raw: string): void {
    let m: any;
    try {
      m = JSON.parse(raw);
    } catch {
      return;
    }
    if (m.event) {
      this.onEvent(m.event, m.data);
      return;
    }
    const p = this.pending.get(m.id);
    if (!p) return;
    if (!m.done) {
      if (m.chunk !== undefined) p.onChunk?.(m.chunk);
      return;
    }
    this.pending.delete(m.id);
    if (m.error) p.reject(new Error(m.error));
    else p.resolve(m.result);
  }

  private shutdown(): void {
    if (this.closed) return;
    this.closed = true;
    for (const p of this.pending.values()) p.reject(new Error('A ligação ao agent local fechou.'));
    this.pending.clear();
    this.onClose();
  }

  call<T = unknown>(method: string, params?: unknown, onChunk?: (chunk: any) => void): Promise<T> {
    if (this.closed) return Promise.reject(new Error('Sem ligação ao agent local.'));
    const id = this.nextId++;
    return new Promise<T>((resolve, reject) => {
      this.pending.set(id, { resolve: resolve as (v: unknown) => void, reject, onChunk });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }

  close(): void {
    this.onClose = () => {};
    this.onEvent = () => {};
    this.ws.close();
    this.shutdown();
  }
}

export interface LinkStatus {
  connected: boolean;
  target: string;
  /** A ligação caiu e o agent está a tentar de novo. */
  reconnecting?: boolean;
  attempts?: number;
  last_error?: string;
}

export interface AdminStatus {
  available: boolean;
  active: boolean;
  until?: string;
  room?: string;
  target?: string;
}

export interface Project {
  id: string;
  name: string;
  dir: string;
  created: string;
  /** Projetos (da mesma instância) cuja memória as conversas deste projeto leem. */
  memory_from?: string[];
}

export interface Session {
  id: string;
  project: string;
  title: string;
  created: string;
  updated: string;
  /** Controlo remoto ligado: a conversa está aberta no claude.ai e na app do telemóvel. */
  remote?: { url: string; model?: string; effort?: string; mode?: string };
  /** Motor da conversa: ausente = Claude Code, 'codex' = Codex CLI. */
  engine?: string;
  context_window?: number;
  /** Um pedido desta conversa está a correr no hub e pode ser retomado (chat.attach). */
  running?: { turn: string; prompt: string; started: string; write?: boolean; by?: string };
  /** Memórias ligadas só desta conversa; ausente = as do projeto. */
  memory_from?: string[];
}

/** Uma nota da memória do hub. */
export interface MemNote {
  name: string;
  description: string;
  type: string;
  body?: string;
  version?: string;
}

/** Onde fica uma nota: sem project é a memória da empresa (a instância). */
export interface MemScope {
  project?: string;
}

/** Uma linha do diário da memória: o que mudou, quando e por quem. */
export interface MemEntry {
  id: string;
  ts: string;
  scope: MemScope;
  name: string;
  action: string;
  origin: MemOrigin;
  version?: string;
  prev_version?: string;
  /** O conteúdo antes desta ação. */
  prev?: MemNote;
}

/** Uma proposta à espera em «Por rever». */
export interface MemProposal {
  id: string;
  created: string;
  scope: MemScope;
  action: string;
  note: MemNote;
  base?: string;
  origin: MemOrigin;
  reason?: string;
  /** secret, no-quote, reread, past, guest ou connector (leu memória externa). */
  flags?: string[];
  /** Da memória automática: a frase da conversa que justifica a nota, e a confiança. */
  quote?: string;
  confidence?: 'high' | 'medium' | 'low';
  status: string;
}

/** Quem mudou: a conversa e o autor (user, claude, codex, import, extract, external). */
export interface MemOrigin {
  auto_accepted?: 'connector' | 'extract';
  session?: string;
  author: string;
  /** Na memória automática: o porquê e a citação. */
  why?: string;
  /** O convidado de coworking em nome de quem o modelo mexeu na memória. */
  by?: string;
  /** Fontes externas consultadas pela conversa (ConnectorMark.SourceText). */
  sources?: string;
}

/** Definições da memória automática de uma instância (no hub). */
export interface ExtractConfig {
  auto_accept_connector?: boolean;
  auto_accept_extract?: boolean;
  enabled: boolean;
  /** Quem lê as conversas: claude, split (cada motor as suas), codex, auto (Claude, e o Codex acima de threshold %). */
  engine: 'claude' | 'split' | 'codex' | 'auto';
  threshold: number;
  claude_model?: string;
  claude_effort?: string;
  codex_model?: string;
  codex_effort?: string;
  past_claude_model?: string;
  past_claude_effort?: string;
  past_codex_model?: string;
  past_codex_effort?: string;
  daily: number;
  enabled_at?: string;
}

/** O último uso visto de uma conta (Claude ou Codex). */
export interface AccountUsage {
  engine: string;
  plan?: string;
  status?: string;
  windows: { name: string; used: number; resets_at?: string }[];
  seen: string;
}

/** Uso atual do contexto e totais da conversa (session.usage). */
export interface SessionUsage {
  engine: 'claude' | 'codex';
  context: { used: number; window: number; compacted: boolean; pre: number; at: string };
  total: { input: number; output: number; cache_read: number; cache_write: number };
  compactions: number;
  accounts: AccountUsage[];
}

/** Resposta de memory.config.get e memory.config.set. */
export interface ExtractInfo {
  /** O hub arrancou com --memory-extract. */
  allowed: boolean;
  config: ExtractConfig;
  today: { day: string; runs: number; kb: number };
  accounts: AccountUsage[];
  /** O hub tem o Codex. */
  codex: boolean;
}

/** Uma conversa vista pela memória automática (memory.sessions). */
export interface MemSessionState {
  session: string;
  project: string;
  title: string;
  engine: string;
  updated: string;
  summary?: string;
  /** Mensagens lidas (cursor). */
  read: number;
  /** Mensagens que já lá estavam quando a memória automática foi ligada. */
  baseline?: number;
  read_by?: string;
  last_run?: string;
  failures?: number;
  next_try?: string;
  last_error?: string;
}

export interface BackfillEstimate {
  conversations: number;
  kb: number;
  chunks: number;
  engines: string[];
  models: string[];
}

export interface BackfillStatus {
  instance?: string;
  running: boolean;
  waiting?: boolean;
  conversations: number;
  done: number;
  chunks: number;
  chunks_done: number;
  current?: string;
  started?: string;
  finished?: string;
  stopped?: boolean;
  error?: string;
}

/** Resposta de chat.attach: o fim de um pedido retomado. */
export interface AttachResult {
  state: 'done' | 'failed' | 'replaced' | 'none';
  result?: TurnResult;
  error?: string;
}

/** Um modelo do Codex, como o hub o anuncia (codex.info). */
export interface CodexModel {
  slug: string;
  description: string;
  default_effort: string;
  efforts: string[];
}

/** O Codex do hub: só existe se o hub correr com --codex. */
export interface CodexInfo {
  version: string;
  /** Modelo usado em «omissão». */
  default: string;
  models: CodexModel[];
}

export interface HistoryMessage {
  role: 'user' | 'assistant';
  text: string;
  /** As imagens mostradas antes desta resposta (hubs com images). */
  images?: ChatImage[];
}

/**
 * Uma imagem que o modelo mostrou na conversa: um ficheiro da máquina
 * (show_image) ou uma captura do ecrã dela (screenshot). Os bytes ficam no hub
 * e vêm por image.get.
 */
export interface ChatImage {
  id: string;
  name: string;
  media_type: string;
  size: number;
  width?: number;
  height?: number;
  time?: string;
  /** A máquina de onde veio. */
  host?: string;
}

/** O hub manda as imagens em blocos (image.get), para caberem nas mensagens da ligação. */
interface ImageBlock {
  offset: number;
  size: number;
  data?: string;
  eof?: boolean;
}

/** Quem sabe pedir ao hub: o agent local, ou a ligação de um convidado. */
export interface Caller {
  call<T = any>(method: string, params?: any): Promise<T>;
}

/** Vai buscar ao hub, bloco a bloco, os bytes de uma imagem da conversa. Um convidado pede-a por guest.image. */
export async function fetchImage(client: Caller, image: ChatImage, method = 'image.get'): Promise<Blob> {
  const parts: BlobPart[] = [];
  let offset = 0;
  for (;;) {
    const b = await client.call<ImageBlock>(method, { id: image.id, offset });
    if (b.offset !== offset) throw new Error('O hub respondeu com outra parte da imagem.');
    const bin = atob(b.data ?? '');
    const bytes = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    parts.push(bytes);
    offset += bytes.length;
    if (b.eof || offset >= b.size) break;
    if (bytes.length === 0) throw new Error('O hub deixou de mandar a imagem a meio.');
  }
  if (offset === 0) throw new Error('A imagem veio vazia.');
  return new Blob(parts, { type: image.media_type || 'image/png' });
}

/**
 * As imagens já vistas: cada uma vem do hub uma vez e fica (num endereço
 * blob:) até clear. Um erro não fica guardado, para o «Tentar outra vez»
 * pedir de novo.
 */
export function imageCache(fetch: (image: ChatImage) => Promise<Blob>): { load: (image: ChatImage) => Promise<string>; clear: () => void } {
  const urls = new Map<string, Promise<string>>();
  return {
    load(image) {
      const had = urls.get(image.id);
      if (had) return had;
      const p = Promise.resolve()
        .then(() => fetch(image))
        .then((blob) => URL.createObjectURL(blob));
      urls.set(image.id, p);
      p.catch(() => urls.get(image.id) === p && urls.delete(image.id));
      return p;
    },
    clear() {
      for (const p of urls.values()) p.then((u) => URL.revokeObjectURL(u), () => {});
      urls.clear();
    },
  };
}

export interface TurnResult {
  session_id: string;
  text: string;
  is_error: boolean;
}

export interface PlanTask {
  id: string;
  descricao: string;
  ficheiros?: string[];
  criterios_de_aceitacao?: string[];
  checks?: string[];
  depende_de?: string[];
  executor?: string;
  estado?: string;
  tentativas?: number;
  branch?: string;
  base?: string;
  commit?: string;
  resumo?: string;
  nota?: string;
}

export interface Plan {
  id: string;
  titulo: string;
  resumo?: string;
  pedido?: string;
  project: string;
  root: string;
  executor?: string;
  sessao?: string;
  estado: string;
  erro?: string;
  worktree?: string;
  base_branch?: string;
  base_commit?: string;
  relatorio?: string;
  criado: string;
  atualizado: string;
  tarefas: PlanTask[];
}

export interface ProjectConfig {
  executor?: string;
  checks: Record<string, string>;
}

export interface PlanDiff {
  task: string;
  branch: string;
  text: string;
}
