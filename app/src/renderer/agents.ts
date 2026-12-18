// Agentes lançados numa conversa: o que cada um está a fazer, a partir dos
// eventos que o Claude Code emite (stream-json).
//
// O Claude marca tudo o que vem de um subagente com parent_tool_use_id (o id da
// chamada «Agent» que o lançou) e acompanha-o com eventos system/task_*:
//   task_started       descrição, tipo e pedido
//   task_progress      o que está a fazer agora, ferramentas usadas, tokens, tempo
//   task_updated       mudança de estado
//   task_notification  fim, com o resumo que devolveu
//
// Um agente do Codex é lançado pela ferramenta mcp__agents__codex e corre no
// hub, que conta o que ele faz em eventos compilot_agent (started, tool, said,
// done) com o id da chamada que o lançou.
// Aqui só se transforma isso em estado; quem desenha é agents-ui.tsx.
import { EVENT_PREFIX } from '../shared';

/** Ferramenta usada por um agente. */
export interface AgentTool {
  id: string;
  name: string;
  detail: string;
  state: 'running' | 'ok' | 'error';
}

export type AgentStatus = 'running' | 'completed' | 'failed' | 'stopped';

/** Um agente lançado numa conversa. */
export interface AgentRun {
  /** Id da chamada que o lançou (é por ele que os eventos o referem). */
  id: string;
  taskId: string;
  /** Quem o corre: 'claude' (um subagente do Claude Code) ou 'codex'. */
  engine: string;
  /** Tipo de subagente (general-purpose, Explore, …); num agente do Codex, o modelo. */
  type: string;
  description: string;
  prompt: string;
  /** Agente que o lançou; vazio se foi a própria conversa. */
  parent: string;
  background: boolean;
  status: AgentStatus;
  /** O que está a fazer agora, nas palavras do Claude Code. */
  activity: string;
  tools: AgentTool[];
  /** O último texto que escreveu. */
  said: string;
  /** O que devolveu ao acabar. */
  summary: string;
  tokens: number;
  toolUses: number;
  durationMs: number;
  startedAt: number;
}

/** Ferramentas do Claude Code que lançam um subagente. */
export const AGENT_TOOLS = new Set(['Agent', 'Task']);
/** Ferramenta do hub que lança um agente do Codex. */
const CODEX_TOOL = 'mcp__agents__codex';
/** A ferramenta lança um agente (do Claude ou do Codex)? */
export const isAgentTool = (name: unknown) => typeof name === 'string' && (AGENT_TOOLS.has(name) || name === CODEX_TOOL);

export const toolName = (n: string) => String(n ?? '').replace(/^mcp__[^_]+(?:_[^_]+)*__/, '');

/** Uma linha com o essencial dos argumentos de uma ferramenta. */
export function toolDetail(input: any): string {
  if (!input || typeof input !== 'object') return '';
  const bits: string[] = [];
  if (Array.isArray(input.args)) bits.push(input.args.join(' '));
  for (const k of ['name', 'pattern', 'path', 'file_path', 'glob', 'command', 'url', 'query', 'skill']) {
    if (typeof input[k] !== 'string' || !input[k]) continue;
    const v = input[k].replace(/\s+/g, ' ');
    // Num caminho comprido o que interessa é o fim (o nome do ficheiro).
    bits.push((k === 'path' || k === 'file_path') && v.length > 70 ? '…' + v.slice(-68) : v);
  }
  const s = bits.join(' · ');
  return s.length > 140 ? s.slice(0, 140) + '…' : s;
}

const str = (v: unknown) => (typeof v === 'string' ? v : '');
const num = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? v : 0);

const newAgent = (id: string): AgentRun => ({
  id,
  taskId: '',
  engine: 'claude',
  type: '',
  description: '',
  prompt: '',
  parent: '',
  background: false,
  status: 'running',
  activity: '',
  tools: [],
  said: '',
  summary: '',
  tokens: 0,
  toolUses: 0,
  durationMs: 0,
  startedAt: Date.now(),
});

/** Muda o agente id, criando-o se ainda não existir. */
function upsert(list: AgentRun[], id: string, fn: (a: AgentRun) => AgentRun): AgentRun[] {
  const i = list.findIndex((a) => a.id === id);
  if (i < 0) return [...list, fn(newAgent(id))];
  const out = list.slice();
  out[i] = fn(list[i]);
  return out;
}

/** Muda o agente que satisfaz match; se não houver, a lista fica como está (o mesmo objeto). */
function patch(list: AgentRun[], match: (a: AgentRun) => boolean, fn: (a: AgentRun) => AgentRun): AgentRun[] {
  const i = list.findIndex(match);
  if (i < 0) return list;
  const out = list.slice();
  out[i] = fn(list[i]);
  return out;
}

/** O que a chamada que lança um agente diz dele. */
function launch(a0: AgentRun, name: unknown, input: any): AgentRun {
  const codex = name === CODEX_TOOL;
  const a = codex && a0.engine !== 'codex' ? { ...a0, engine: 'codex' } : a0;
  if (!input || typeof input !== 'object') return a;
  return {
    ...a,
    description: str(input.description) || a.description,
    type: str(codex ? input.model : input.subagent_type) || a.type,
    prompt: str(input.prompt) || a.prompt,
    background: input.run_in_background === true || a.background,
  };
}

/** Um evento do hub sobre um agente do Codex. */
function codexEvent(ev: any): AgentOp {
  const id = str(ev.id);
  const op = (apply: AgentOp['apply']): AgentOp => ({ apply, launched: [], only: true });
  if (!id) return op((l) => l);
  const match = (a: AgentRun) => a.id === id || (a.engine === 'codex' && a.taskId === id);
  const counts = (a: AgentRun): AgentRun => ({ ...a, tokens: num(ev.tokens) || a.tokens, toolUses: num(ev.tool_uses) || a.toolUses, durationMs: num(ev.duration_ms) || a.durationMs });
  switch (ev.event) {
    case 'started': {
      const fill = (a: AgentRun): AgentRun => ({
        ...a,
        engine: 'codex',
        taskId: id,
        description: str(ev.description) || a.description,
        prompt: str(ev.prompt) || a.prompt,
        type: str(ev.model) || a.type,
        status: 'running',
      });
      return op((l) => {
        if (l.some(match)) return patch(l, match, fill);
        // O hub não soube o id da chamada: é o agente do Codex que ainda espera, com este pedido.
        const waiting = (a: AgentRun) => a.engine === 'codex' && a.taskId === '' && a.status === 'running' && a.prompt === str(ev.prompt);
        return l.some(waiting) ? patch(l, waiting, fill) : upsert(l, id, fill);
      });
    }
    case 'tool': {
      const t = ev.tool;
      if (!t || !str(t.id)) return op((l) => l);
      const state: AgentTool['state'] = t.state === 'ok' || t.state === 'error' ? t.state : 'running';
      const tool: AgentTool = { id: t.id, name: str(t.name), detail: str(t.detail), state };
      const now = state === 'running' ? [tool.name, tool.detail].filter(Boolean).join(' ') : '';
      return op((l) =>
        patch(l, match, (a) => {
          const i = a.tools.findIndex((x) => x.id === tool.id);
          const tools = i < 0 ? [...a.tools, tool] : a.tools.map((x, j) => (j === i ? { ...tool, detail: tool.detail || x.detail } : x));
          return counts({ ...a, tools, activity: now || a.activity });
        }),
      );
    }
    case 'said':
      return op((l) => patch(l, match, (a) => counts({ ...a, said: str(ev.text) || a.said })));
    case 'done':
      return op((l) => patch(l, match, (a) => counts({ ...settle(a, taskStatus(ev.status) ?? 'completed'), summary: str(ev.summary) || a.summary })));
    default:
      return op((l) => l);
  }
}

function upsertTool(tools: AgentTool[], t: AgentTool): AgentTool[] {
  const i = tools.findIndex((x) => x.id === t.id);
  if (i < 0) return [...tools, t];
  const out = tools.slice();
  out[i] = { ...t, detail: t.detail || tools[i].detail, state: tools[i].state === 'running' ? t.state : tools[i].state };
  return out;
}

function taskStatus(s: unknown): AgentStatus | null {
  switch (s) {
    case 'running':
    case 'pending':
      return 'running';
    case 'completed':
      return 'completed';
    case 'failed':
      return 'failed';
    case 'killed':
    case 'stopped':
    case 'cancelled':
    case 'canceled':
      return 'stopped';
    default:
      return null;
  }
}

/** Fecha o agente: as ferramentas que ficaram a meio deixam de aparecer como a correr. */
function settle(a: AgentRun, status: AgentStatus): AgentRun {
  if (status === 'running') return { ...a, status };
  const end = status === 'completed' ? 'ok' : 'error';
  return { ...a, status, tools: a.tools.some((t) => t.state === 'running') ? a.tools.map((t) => (t.state === 'running' ? { ...t, state: end } : t)) : a.tools };
}

function usage(a: AgentRun, u: any): AgentRun {
  if (!u || typeof u !== 'object') return a;
  return { ...a, tokens: num(u.total_tokens) || a.tokens, toolUses: num(u.tool_uses) || a.toolUses, durationMs: num(u.duration_ms) || a.durationMs };
}

/** O texto de um resultado de ferramenta (string ou lista de blocos). */
function resultText(content: unknown): string {
  if (typeof content === 'string') return content;
  if (!Array.isArray(content)) return '';
  return content
    .map((b) => (b?.type === 'text' ? str(b.text) : ''))
    .filter(Boolean)
    .join('\n');
}

/** O que um evento muda nos agentes de uma conversa. */
export interface AgentOp {
  /** A lista nova (a mesma, se nada mudou). */
  apply: (list: AgentRun[]) => AgentRun[];
  /** Agentes que a própria conversa lançou neste evento: ganham um bloco na resposta. */
  launched: string[];
  /** O evento é só sobre agentes: não tem texto nem ferramentas da resposta. */
  only: boolean;
}

/** Lê um evento do Claude Code; devolve null se ele não tem nada a ver com agentes. */
export function agentEvent(ev: any): AgentOp | null {
  if (ev?.type === EVENT_PREFIX + 'agent') return codexEvent(ev);
  const parent = str(ev?.parent_tool_use_id);

  if (ev?.type === 'stream_event') {
    if (parent) return { apply: (l) => l, launched: [], only: true }; // texto a meio de um agente: não é da resposta
    const b = ev.event?.type === 'content_block_start' ? ev.event.content_block : null;
    if (b?.type === 'tool_use' && isAgentTool(b.name) && str(b.id)) {
      return { apply: (l) => upsert(l, b.id, (a) => launch(a, b.name, null)), launched: [b.id], only: true };
    }
    return null;
  }

  if (ev?.type === 'assistant') {
    const blocks: any[] = Array.isArray(ev.message?.content) ? ev.message.content : [];
    if (parent) {
      // Um agente a trabalhar: as ferramentas que usa e o que vai escrevendo.
      return {
        only: true,
        launched: [],
        apply: (l) => {
          let out = l;
          for (const b of blocks) {
            if (b?.type === 'tool_use' && str(b.id)) {
              const nested = isAgentTool(b.name);
              const t: AgentTool = { id: b.id, name: toolName(b.name), detail: nested ? str(b.input?.description) : toolDetail(b.input), state: 'running' };
              out = patch(out, (a) => a.id === parent, (a) => ({ ...a, tools: upsertTool(a.tools, t) }));
              if (nested) out = upsert(out, b.id, (a) => ({ ...launch(a, b.name, b.input), parent }));
            } else if (b?.type === 'text' && str(b.text).trim()) {
              out = patch(out, (a) => a.id === parent, (a) => ({ ...a, said: b.text }));
            }
          }
          return out;
        },
      };
    }
    const mine = blocks.filter((b) => b?.type === 'tool_use' && isAgentTool(b.name) && str(b.id));
    if (mine.length === 0) return null;
    return {
      only: blocks.every((b) => mine.includes(b)),
      launched: mine.map((b) => b.id),
      apply: (l) => mine.reduce((out, b) => upsert(out, b.id, (a) => launch(a, b.name, b.input)), l),
    };
  }

  if (ev?.type === 'user' && parent) {
    // Resultados das ferramentas de um agente (e o pedido que recebeu, que já temos).
    const blocks: any[] = Array.isArray(ev.message?.content) ? ev.message.content : [];
    const results = blocks.filter((b) => b?.type === 'tool_result' && str(b.tool_use_id));
    return {
      only: true,
      launched: [],
      apply: (l) =>
        results.length === 0
          ? l
          : patch(l, (a) => a.id === parent, (a) => ({
              ...a,
              tools: a.tools.map((t) => {
                const r = results.find((x) => x.tool_use_id === t.id);
                return r ? { ...t, state: r.is_error ? 'error' : 'ok' } : t;
              }),
            })),
    };
  }

  if (ev?.type === 'user' && !ev.isReplay) {
    // O resultado da chamada que lançou um agente do Codex: se o hub não chegou a
    // dizer que ele acabou (a chamada foi recusada, por exemplo), acaba aqui.
    const blocks: any[] = Array.isArray(ev.message?.content) ? ev.message.content : [];
    const results = blocks.filter((b) => b?.type === 'tool_result' && str(b.tool_use_id));
    if (results.length === 0) return null;
    return {
      only: false,
      launched: [],
      apply: (l) =>
        results.reduce(
          (out, r) =>
            patch(
              out,
              (a) => a.id === r.tool_use_id && a.engine === 'codex' && a.status === 'running',
              (a) => ({ ...settle(a, r.is_error ? 'failed' : 'completed'), summary: a.summary || resultText(r.content) }),
            ),
          l,
        ),
    };
  }

  if (ev?.type === 'system' && str(ev.subtype).startsWith('task_')) {
    const taskId = str(ev.task_id);
    const callId = str(ev.tool_use_id);
    const match = (a: AgentRun) => (callId !== '' && a.id === callId) || (taskId !== '' && a.taskId === taskId);
    const op = (apply: AgentOp['apply']): AgentOp => ({ apply, launched: [], only: true });
    switch (ev.subtype) {
      case 'task_started': {
        const fill = (a: AgentRun): AgentRun => ({
          ...a,
          taskId: taskId || a.taskId,
          description: str(ev.description) || a.description,
          type: str(ev.subagent_type) || a.type,
          prompt: str(ev.prompt) || a.prompt,
          background: ev.is_backgrounded === true || a.background,
          status: 'running',
        });
        // Só os agentes entram na lista; outras tarefas (comandos em segundo plano) não.
        const isAgent = callId !== '' && (ev.task_type === undefined || ev.task_type === 'local_agent');
        return op((l) => (isAgent ? upsert(l, callId, fill) : patch(l, match, fill)));
      }
      case 'task_progress':
        return op((l) => patch(l, match, (a) => usage({ ...a, activity: str(ev.description) || a.activity }, ev.usage)));
      case 'task_updated': {
        const st = taskStatus(ev.patch?.status);
        const bg = ev.patch?.is_backgrounded;
        return op((l) =>
          patch(l, match, (a) => {
            const x = st ? settle(a, st) : a;
            return typeof bg === 'boolean' && bg !== x.background ? { ...x, background: bg } : x;
          }),
        );
      }
      case 'task_notification':
        return op((l) => patch(l, match, (a) => usage({ ...settle(a, taskStatus(ev.status) ?? 'completed'), summary: str(ev.summary) || a.summary }, ev.usage)));
      default:
        return op((l) => l);
    }
  }
  return null;
}

/**
 * Fim de um pedido: o que ainda aparece a correr foi interrompido. Um agente
 * em segundo plano só continua se o processo do Claude ficar vivo (conversa em
 * controlo remoto); senão acabou com o pedido.
 */
export function settleAgents(list: AgentRun[], processStaysAlive: boolean): AgentRun[] {
  if (!list.some((a) => a.status === 'running' && !(a.background && processStaysAlive))) return list;
  return list.map((a) => (a.status === 'running' && !(a.background && processStaysAlive) ? settle(a, 'stopped') : a));
}

/** «1m 12s», «8s». */
export function fmtDuration(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  return s >= 60 ? `${Math.floor(s / 60)}m ${s % 60}s` : `${s}s`;
}

/** «41,7 mil», «950». */
export function fmtTokens(n: number): string {
  return n >= 1000 ? `${(n / 1000).toFixed(1).replace('.', ',')} mil` : String(n);
}
