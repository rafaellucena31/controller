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
  origin: { session?: string; author: string };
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
  origin: { session?: string; author: string };
  reason?: string;
  flags?: string[];
  status: string;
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