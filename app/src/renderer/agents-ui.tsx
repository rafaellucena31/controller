// Agentes de uma conversa: o bloco na resposta, o contador no cabeçalho e o
// painel onde se vê o que cada um está a fazer.
import { createContext, useContext, useEffect, useRef, useState } from 'react';
import { PRODUCT_NAME } from '../shared';
import { fmtDuration, fmtTokens, type AgentRun, type AgentStatus } from './agents';
import { Markdown } from './md';

/** Os agentes da conversa aberta. Os blocos das respostas leem daqui, por id. */
export const AgentsCtx = createContext<AgentRun[]>([]);

const STATUS: Record<AgentStatus, string> = { running: 'A correr', completed: 'Terminou', failed: 'Falhou', stopped: 'Interrompido' };
const ENGINE: Record<string, string> = { claude: 'Claude', codex: 'Codex' };

const svg = { viewBox: '0 0 16 16', fill: 'none', stroke: 'currentColor', strokeWidth: 1.6, strokeLinecap: 'round' as const, strokeLinejoin: 'round' as const, 'aria-hidden': true };

function Mark({ status }: { status: AgentStatus }) {
  if (status === 'running') return <span className="ag-spin" />;
  return (
    <svg className={'ag-mark ' + status} {...svg}>
      {status === 'completed' ? <path d="M3.5 8.5l3 3 6-7" /> : status === 'failed' ? <path d="M4 4l8 8M12 4l-8 8" /> : <rect x="4.5" y="4.5" width="7" height="7" rx="1" />}
    </svg>
  );
}

const IconAgents = () => (
  <svg className="ico" {...svg}>
    <rect x="3" y="5.5" width="10" height="7.5" rx="2" />
    <path d="M8 5.5V3M6.2 9.2v.6M9.8 9.2v.6" />
    <circle cx="8" cy="2.4" r=".6" />
  </svg>
);

const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;

/** Um agente: uma linha com o estado, que abre para mostrar as ferramentas, o resumo e o pedido. */
export function AgentCard({ a, parentName, defaultOpen = false }: { a: AgentRun; parentName?: string; defaultOpen?: boolean }) {
  const [open, setOpen] = useState(defaultOpen);
  const running = a.status === 'running';
  const uses = Math.max(a.toolUses, a.tools.length);
  const meta = [uses ? plural(uses, 'ferramenta', 'ferramentas') : '', a.durationMs ? fmtDuration(a.durationMs) : '', a.tokens ? `${fmtTokens(a.tokens)} tokens` : ''].filter(Boolean).join(' · ');
  const now = running ? a.activity || 'A começar…' : STATUS[a.status];
  return (
    <div className={`agent st-${a.status}${open ? ' open' : ''}`}>
      <button type="button" className="agent-head" onClick={() => setOpen(!open)} aria-expanded={open} title={open ? 'Fechar' : 'Ver o que este agente fez'}>
        <Mark status={a.status} />
        <span className="agent-main">
          <span className="agent-title">{a.description || 'Agente'}</span>
          <span className="agent-sub">
            <span className={running ? 'agent-now' : ''}>{now}</span>
            {meta && <span> · {meta}</span>}
          </span>
        </span>
        <span className="agent-tags">
          <span className={'agent-tag engine ' + a.engine}>{ENGINE[a.engine] ?? a.engine}</span>
          {/* «general-purpose» é o tipo por omissão: só ocupava espaço. */}
          {a.type && a.type !== 'general-purpose' && <span className="agent-tag">{a.type}</span>}
          {a.background && (
            <span className="agent-tag" title="Corre em segundo plano: a conversa continua sem esperar por ele">
              2.º plano
            </span>
          )}
        </span>
        <svg className="ag-chev" {...svg}>
          <path d="M6 4l4 4-4 4" />
        </svg>
      </button>
      {open && (
        <div className="agent-body">
          {parentName && <div className="agent-note">Lançado pelo agente «{parentName}».</div>}
          {a.tools.length > 0 ? (
            <ol className="agent-tools">
              {a.tools.map((t) => (
                <li key={t.id} className={'t-' + t.state}>
                  <span className="tool-name">{t.name}</span>
                  {t.detail && <span className="tool-detail">{t.detail}</span>}
                  {t.state === 'running' && <span className="ag-spin small" />}
                  {t.state === 'error' && <span className="agent-err">erro</span>}
                </li>
              ))}
            </ol>
          ) : (
            <div className="agent-note">{running ? 'Ainda não usou ferramentas.' : 'Não usou ferramentas.'}</div>
          )}
          {running && a.said && (
            <div className="agent-said">
              <div className="agent-label">A dizer</div>
              <Markdown text={a.said} />
            </div>
          )}
          {!running && (a.summary || a.said) && (
            <div className="agent-said">
              <div className="agent-label">O que devolveu</div>
              <Markdown text={a.summary || a.said} />
            </div>
          )}
          {a.prompt && (
            <details className="agent-prompt">
              <summary>Pedido que recebeu</summary>
              <pre>{a.prompt}</pre>
            </details>
          )}
        </div>
      )}
    </div>
  );
}

/** O bloco de um agente dentro da resposta que o lançou. */
export function AgentInline({ id }: { id: string }) {
  const a = useContext(AgentsCtx).find((x) => x.id === id);
  if (!a) {
    return (
      <div className="tool">
        <span className="tool-name">Agent</span>
      </div>
    );
  }
  return <AgentCard a={a} />;
}

/** Contador «N agentes» do cabeçalho; ao clicar abre o painel com todos os agentes da conversa. */
export function AgentsBadge({ agents }: { agents: AgentRun[] }) {
  const [at, setAt] = useState<{ left: number; top: number } | null>(null);
  const wrap = useRef<HTMLSpanElement>(null);
  const running = agents.filter((a) => a.status === 'running');
  const done = agents.length - running.length;

  useEffect(() => {
    if (!at) return;
    const down = (e: MouseEvent) => {
      if (!wrap.current?.contains(e.target as Node)) setAt(null);
    };
    const key = (e: KeyboardEvent) => e.key === 'Escape' && setAt(null);
    const close = () => setAt(null);
    document.addEventListener('mousedown', down);
    document.addEventListener('keydown', key);
    window.addEventListener('resize', close);
    return () => {
      document.removeEventListener('mousedown', down);
      document.removeEventListener('keydown', key);
      window.removeEventListener('resize', close);
    };
  }, [at]);

  // Primeiro os que estão a correr (pela ordem em que foram lançados), depois os outros, do mais recente para o mais antigo.
  const sorted = [...running, ...agents.filter((a) => a.status !== 'running').reverse()];
  const nameOf = (id: string) => agents.find((x) => x.id === id)?.description || 'agente';
  const title =
    running.length > 0
      ? `${plural(running.length, 'agente a correr', 'agentes a correr')} nesta conversa. Carrega para ver o que cada um está a fazer.`
      : agents.length > 0
        ? `Nenhum agente a correr. ${plural(agents.length, 'agente já terminou', 'agentes já terminaram')} nesta conversa: carrega para ver.`
        : `Nenhum agente nesta conversa. Quando o ${PRODUCT_NAME} lançar agentes, aparecem aqui.`;

  return (
    <span className="agents-wrap" ref={wrap}>
      <button
        type="button"
        className={'agents-pill' + (running.length ? ' on' : '') + (at ? ' open' : '')}
        onClick={(e) => {
          const r = e.currentTarget.getBoundingClientRect();
          setAt((cur) => (cur ? null : { left: Math.max(12, Math.min(r.left, window.innerWidth - 492)), top: r.bottom + 6 }));
        }}
        title={title}
        aria-expanded={!!at}
        aria-haspopup="dialog"
      >
        {running.length > 0 ? <span className="ag-spin" /> : <IconAgents />}
        {plural(running.length, 'agente', 'agentes')}
      </button>
      {at && (
        <div className="agents-panel" role="dialog" aria-label="Agentes desta conversa" style={{ left: at.left, top: at.top, maxHeight: `calc(100vh - ${at.top + 16}px)` }}>
          <div className="agents-panel-head">
            <strong>Agentes</strong>
            <span className="muted">
              {running.length} a correr · {plural(done, 'terminado', 'terminados')}
            </span>
          </div>
          {agents.length === 0 ? (
            <p className="agents-empty">Nenhum agente foi lançado nesta conversa. Quando o {PRODUCT_NAME} dividir o trabalho por agentes, aparecem aqui, cada um com o que está a fazer.</p>
          ) : (
            <div className="agents-list">
              {sorted.map((a) => (
                <AgentCard key={a.id} a={a} parentName={a.parent ? nameOf(a.parent) : undefined} defaultOpen={a.status === 'running' && running.length <= 3} />
              ))}
            </div>
          )}
        </div>
      )}
    </span>
  );
}
