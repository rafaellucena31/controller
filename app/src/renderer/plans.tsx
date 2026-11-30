// Ecrã de planos: o COMPILOT planeia e audita; o executor de cada tarefa
// (COMPILOT ou Copilot) escreve o código numa worktree à parte.
import { useCallback, useEffect, useRef, useState } from 'react';
import type { AgentClient, Plan, PlanDiff, PlanTask, Project, ProjectConfig } from './agent';
import { Markdown } from './md';

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));

const PLAN_STATE: Record<string, string> = { rascunho: 'Rascunho', a_correr: 'A correr', pausado: 'Em pausa', concluido: 'Concluído', cancelado: 'Cancelado' };
const TASK_STATE: Record<string, string> = {
  pendente: 'Pendente',
  a_executar: 'A implementar',
  a_verificar: 'A verificar',
  a_auditar: 'A auditar',
  concluida: 'Aprovada',
  falhada: 'Falhou',
};
const EXEC_LABEL: Record<string, string> = { claude: 'COMPILOT', copilot: 'Copilot' };

function loadRoot(roots: string[]): string {
  try {
    const r = localStorage.getItem('compilot.planRoot') ?? '';
    if (roots.includes(r)) return r;
  } catch {
    /* sem armazenamento */
  }
  return roots[0] ?? '';
}

function checksToText(c: Record<string, string>): string {
  return Object.entries(c)
    .map(([k, v]) => `${k}=${v}`)
    .join('\n');
}

function textToChecks(t: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const line of t.split('\n')) {
    const i = line.indexOf('=');
    if (line.trim() === '') continue;
    if (i <= 0) throw new Error(`Linha sem «nome=comando»: ${line}`);
    out[line.slice(0, i).trim()] = line.slice(i + 1).trim();
  }
  return out;
}

/** Só a definição das tarefas, para editar à mão. */
function definition(p: Plan): string {
  return JSON.stringify(
    {
      titulo: p.titulo,
      resumo: p.resumo ?? '',
      tarefas: p.tarefas.map((t) => ({
        id: t.id,
        descricao: t.descricao,
        ficheiros: t.ficheiros ?? [],
        criterios_de_aceitacao: t.criterios_de_aceitacao ?? [],
        checks: t.checks ?? [],
        depende_de: t.depende_de ?? [],
        executor: t.executor || undefined,
      })),
    },
    null,
    2,
  );
}

function ExecSelect(p: { value: string; onChange: (v: string) => void; copilot: boolean; inherit: string; disabled?: boolean }) {
  return (
    <select value={p.value} disabled={p.disabled} onChange={(e) => p.onChange(e.target.value)} title="Quem escreve o código">
      <option value="">{p.inherit}</option>
      <option value="claude">COMPILOT</option>
      <option value="copilot" disabled={!p.copilot && p.value !== 'copilot'}>
        Copilot{p.copilot ? '' : ' (não instalado)'}
      </option>
    </select>
  );
}

function DiffView({ text }: { text: string }) {
  return (
    <pre className="diff">
      {text.split('\n').map((l, i) => {
        const c = l.startsWith('+++') || l.startsWith('---') || l.startsWith('diff ') ? 'file' : l.startsWith('@@') ? 'hunk' : l.startsWith('+') ? 'add' : l.startsWith('-') ? 'del' : '';
        return (
          <div key={i} className={c}>
            {l || ' '}
          </div>
        );
      })}
    </pre>
  );
}

export function PlansView(props: {
  client: AgentClient | null;
  connected: boolean;
  roots: string[];
  projects: Project[];
  projectId: string | null;
  sessionId: string | null;
  sessionTitle: string;
  model: string;
  effort: string;
  defaultExecutor: string;
  copilot: boolean;
  /** Plano a abrir (criado a partir de uma conversa). */
  focus: { root: string; id: string } | null;
  subscribe: (fn: (name: string, data: any) => void) => () => void;
  fail: (e: unknown) => void;
}) {
  const { client, fail } = props;
  const [root, setRootState] = useState(() => loadRoot(props.roots));
  const [plans, setPlans] = useState<Plan[]>([]);
  const [selId, setSelId] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);
  const [request, setRequest] = useState('');
  const [useSession, setUseSession] = useState(false);
  const [planning, setPlanning] = useState<string | null>(null); // progresso do pedido de plano
  const [log, setLog] = useState<string[]>([]);
  const [diff, setDiff] = useState<PlanDiff | null>(null);
  const [editing, setEditing] = useState<string | null>(null);
  const [cfg, setCfg] = useState<ProjectConfig>({ checks: {} });
  const [cfgText, setCfgText] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const logEl = useRef<HTMLDivElement>(null);
  const sel = useRef<string | null>(null);
  const rootRef = useRef(root);
  sel.current = selId;
  rootRef.current = root;

  function setRoot(r: string) {
    setRootState(r);
    setSelId(null);
    setCreating(false);
    setDiff(null);
    try {
      localStorage.setItem('compilot.planRoot', r);
    } catch {
      /* sem armazenamento */
    }
  }

  useEffect(() => {
    if (!props.roots.includes(root)) setRoot(props.roots[0] ?? '');
  }, [props.roots, root]);

  useEffect(() => {
    if (!props.focus || !props.roots.includes(props.focus.root)) return;
    setRootState(props.focus.root);
    setSelId(props.focus.id);
    setCreating(false);
  }, [props.focus]);

  const reload = useCallback(() => {
    if (!client || !root) {
      setPlans([]);
      return;
    }
    client
      .call<Plan[]>('orch.plan.list', { root })
      .then((ps) => rootRef.current === root && setPlans(ps ?? []))
      .catch(fail);
    client
      .call<ProjectConfig>('orch.config.get', { root })
      .then((c) => rootRef.current === root && setCfg({ ...c, checks: c.checks ?? {} }))
      .catch(fail);
  }, [client, root, fail]);

  useEffect(reload, [reload]);

  useEffect(
    () =>
      props.subscribe((name, data) => {
        if (name === 'plan.update' && data?.root === rootRef.current) {
          setPlans((ps) => (ps.some((p) => p.id === data.id) ? ps.map((p) => (p.id === data.id ? data : p)) : [data, ...ps]));
        } else if (name === 'plan.log' && data?.root === rootRef.current && data.id === sel.current) {
          setLog((l) => (l.length >= 800 ? [...l.slice(-799), data.line] : [...l, data.line]));
        }
      }),
    [props.subscribe],
  );

  useEffect(() => {
    setLog([]);
    setDiff(null);
    setEditing(null);
    if (!client || !selId || !root) return;
    client
      .call<string[]>('orch.plan.log', { root, id: selId })
      .then((l) => sel.current === selId && setLog(l ?? []))
      .catch(() => {});
  }, [client, selId, root]);

  useEffect(() => {
    const el = logEl.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [log]);

  const plan = plans.find((p) => p.id === selId) ?? null;
  const project = props.projects.find((p) => p.id === props.projectId) ?? null;
  const inheritProject = `Omissão (${EXEC_LABEL[cfg.executor || props.defaultExecutor] ?? 'COMPILOT'})`;

  async function act(method: string, extra: Record<string, unknown> = {}) {
    if (!client || !plan) return;
    setBusy(true);
    try {
      const p = await client.call<Plan | null>(method, { root, id: plan.id, ...extra });
      if (method === 'orch.plan.delete') {
        setPlans((ps) => ps.filter((x) => x.id !== plan.id));
        setSelId(null);
      } else if (p) {
        setPlans((ps) => ps.map((x) => (x.id === p.id ? p : x)));
      }
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  }

  async function createPlan() {
    if (!client || !project || planning !== null) return;
    let tools = 0;
    let text = '';
    setPlanning('A enviar o pedido…');
    try {
      const p = await client.call<Plan>(
        'orch.plan.create',
        { root, project: project.id, session: useSession && props.sessionId ? props.sessionId : undefined, request, model: props.model || undefined, effort: props.effort || undefined },
        (ev) => {
          if (ev?.type === 'stream_event' && ev.event?.delta?.type === 'text_delta') text += ev.event.delta.text;
          else if (ev?.type === 'assistant') tools += (ev.message?.content ?? []).filter((b: any) => b?.type === 'tool_use').length;
          else return;
          setPlanning(text.trim() ? 'A escrever o plano…' : `A ler o código… (${tools} consulta${tools === 1 ? '' : 's'})`);
        },
      );
      setPlans((ps) => [p, ...ps.filter((x) => x.id !== p.id)]);
      setSelId(p.id);
      setCreating(false);
      setRequest('');
    } catch (e) {
      fail(e);
    } finally {
      setPlanning(null);
    }
  }

  async function saveEdit() {
    if (!client || !plan || editing === null) return;
    try {
      const p = await client.call<Plan>('orch.plan.save', { root, id: plan.id, plan: JSON.parse(editing) });
      setPlans((ps) => ps.map((x) => (x.id === p.id ? p : x)));
      setEditing(null);
    } catch (e) {
      fail(e);
    }
  }

  async function saveCfg(next: ProjectConfig) {
    if (!client) return;
    try {
      const c = await client.call<ProjectConfig>('orch.config.set', { root, config: next });
      setCfg({ ...c, checks: c.checks ?? {} });
      setCfgText(null);
    } catch (e) {
      fail(e);
    }
  }

  async function showDiff(task: string) {
    if (!client || !plan) return;
    try {
      setDiff(await client.call<PlanDiff>('orch.plan.diff', { root, id: plan.id, task }));
    } catch (e) {
      fail(e);
    }
  }

  if (props.roots.length === 0) {
    return (
      <div className="plans">
        <div className="empty">
          <p>Para usar planos, adiciona nas Definições a pasta do projeto (tem de ser um repositório git).</p>
        </div>
      </div>
    );
  }

  const running = plan?.estado === 'a_correr';
  const canStart = !!plan && (plan.estado === 'rascunho' || plan.estado === 'pausado');

  return (
    <div className="plans">
      <div className="plans-side">
        <label className="field">
          Pasta do projeto
          <select value={root} onChange={(e) => setRoot(e.target.value)}>
            {props.roots.map((r) => (
              <option key={r} value={r}>
                {r}
              </option>
            ))}
          </select>
        </label>
        <button
          onClick={() => {
            setCreating(true);
            setSelId(null);
          }}
        >
          + Novo plano
        </button>
        <div className="plans-list">
          {plans.map((p) => (
            <button key={p.id} className={'item' + (p.id === selId && !creating ? ' sel' : '')} onClick={() => (setCreating(false), setSelId(p.id))} title={p.titulo}>
              <span className="title">{p.titulo}</span>
              <span className={'state ' + p.estado}>{PLAN_STATE[p.estado] ?? p.estado}</span>
            </button>
          ))}
          {plans.length === 0 && <div className="muted pad">Ainda não há planos nesta pasta.</div>}
        </div>
        <div className="plans-cfg">
          <div className="side-head">
            <span>Projeto</span>
            {cfgText === null ? (
              <button className="link" onClick={() => setCfgText(checksToText(cfg.checks))}>
                verificações…
              </button>
            ) : (
              <button className="link" onClick={() => setCfgText(null)}>
                fechar
              </button>
            )}
          </div>
          <label className="field">
            Quem escreve o código
            <ExecSelect value={cfg.executor ?? ''} copilot={props.copilot} inherit={`Omissão (${EXEC_LABEL[props.defaultExecutor] ?? 'COMPILOT'})`} onChange={(v) => void saveCfg({ ...cfg, executor: v })} />
          </label>
          {cfgText !== null && (
            <>
              <p className="hint">Comandos de build/teste que os planos podem correr depois de cada tarefa. Um por linha: nome=comando (PowerShell).</p>
              <textarea value={cfgText} onChange={(e) => setCfgText(e.target.value)} rows={4} spellCheck={false} placeholder={'build=dotnet build\ntest=dotnet test'} />
              <button
                className="secondary"
                onClick={() => {
                  try {
                    void saveCfg({ ...cfg, checks: textToChecks(cfgText) });
                  } catch (e) {
                    fail(e);
                  }
                }}
              >
                Guardar verificações
              </button>
            </>
          )}
          {cfgText === null && <p className="hint">{Object.keys(cfg.checks).length ? `Verificações: ${Object.keys(cfg.checks).join(', ')}` : 'Sem verificações definidas.'}</p>}
        </div>
      </div>

      <div className="plans-main">
        {creating && (
          <div className="plan-new">
            <h2>Novo plano</h2>
            <p className="hint">
              O COMPILOT lê o código em {root} e devolve um plano em tarefas. Nada é alterado até aprovares. Depois, cada tarefa é implementada num ramo próprio, verificada e auditada; a tua pasta de trabalho não é tocada.
            </p>
            <textarea value={request} onChange={(e) => setRequest(e.target.value)} rows={7} placeholder="O que queres fazer?" disabled={planning !== null} autoFocus />
            {props.sessionId && (
              <label className="check">
                <input type="checkbox" checked={useSession} onChange={(e) => setUseSession(e.target.checked)} disabled={planning !== null} />
                Continuar a conversa aberta («{props.sessionTitle || 'conversa'}»), para o plano aproveitar o que já foi discutido
              </label>
            )}
            <div className="actions">
              <span className="hint">{!props.connected ? 'Liga-te ao relay para pedir um plano.' : !project ? 'Escolhe um projeto na vista de conversas.' : (planning ?? `As conversas do plano ficam no projeto «${project.name}».`)}</span>
              <button className="secondary" onClick={() => setCreating(false)} disabled={planning !== null}>
                Cancelar
              </button>
              <button onClick={() => void createPlan()} disabled={!props.connected || !project || planning !== null || (request.trim() === '' && !(useSession && props.sessionId))}>
                {planning !== null ? 'A planear…' : 'Pedir plano'}
              </button>
            </div>
          </div>
        )}

        {!creating && !plan && (
          <div className="empty">
            <h1>Planos</h1>
            <p>O COMPILOT planeia e audita. Quem escreve o código é o executor que escolheres: o próprio COMPILOT ou o Copilot.</p>
          </div>
        )}

        {!creating && plan && (
          <div className="plan">
            <div className="plan-head">
              <div>
                <h2>{plan.titulo}</h2>
                {plan.resumo && <p className="muted">{plan.resumo}</p>}
              </div>
              <span className={'state ' + plan.estado}>{PLAN_STATE[plan.estado] ?? plan.estado}</span>
            </div>
            <div className="plan-bar">
              <label>
                Executor
                <ExecSelect value={plan.executor ?? ''} copilot={props.copilot} inherit={inheritProject} disabled={running || busy || plan.estado === 'concluido'} onChange={(v) => void act('orch.plan.save', { plan: { executor: v } })} />
              </label>
              <div className="spacer" />
              {plan.estado === 'rascunho' && editing === null && (
                <button className="secondary" onClick={() => setEditing(definition(plan))}>
                  Editar
                </button>
              )}
              {canStart && editing === null && (
                <button onClick={() => void act('orch.plan.start')} disabled={busy || !props.connected} title={props.connected ? '' : 'Liga-te ao relay primeiro'}>
                  {plan.estado === 'rascunho' ? 'Aprovar e executar' : 'Retomar'}
                </button>
              )}
              {running && (
                <button className="danger" onClick={() => void act('orch.plan.stop')} disabled={busy}>
                  Parar
                </button>
              )}
              {plan.estado === 'pausado' && (
                <button className="secondary" onClick={() => void act('orch.plan.cancel')} disabled={busy}>
                  Cancelar plano
                </button>
              )}
              {!running && (
                <button className="secondary" onClick={() => confirm('Eliminar o plano e a sua worktree? Os ramos ctl/… ficam no repositório.') && void act('orch.plan.delete')} disabled={busy}>
                  Eliminar
                </button>
              )}
            </div>
            {plan.erro && plan.estado !== 'a_correr' && <div className="plan-error">{plan.erro}</div>}

            {editing !== null ? (
              <div className="plan-edit">
                <p className="hint">Definição do plano em JSON. Podes alterar, juntar ou tirar tarefas antes de aprovar.</p>
                <textarea value={editing} onChange={(e) => setEditing(e.target.value)} spellCheck={false} rows={18} />
                <div className="actions">
                  <button className="secondary" onClick={() => setEditing(null)}>
                    Cancelar
                  </button>
                  <button onClick={() => void saveEdit()}>Guardar</button>
                </div>
              </div>
            ) : (
              <div className="tasks">
                {plan.tarefas.map((t) => (
                  <TaskCard
                    key={t.id}
                    t={t}
                    locked={running || busy || plan.estado === 'concluido' || plan.estado === 'cancelado'}
                    copilot={props.copilot}
                    inherit={`Omissão (${EXEC_LABEL[plan.executor || cfg.executor || props.defaultExecutor] ?? 'COMPILOT'})`}
                    onExecutor={(v) => void act('orch.plan.save', { plan: { executores: { [t.id]: v } } })}
                    onDiff={() => void showDiff(t.id)}
                  />
                ))}
              </div>
            )}

            {plan.base_commit && editing === null && (
              <p className="hint">
                Worktree: {plan.worktree} · a partir de {plan.base_branch} ·{' '}
                <button className="link" onClick={() => void showDiff('')}>
                  ver todas as alterações aprovadas
                </button>
              </p>
            )}
            {plan.relatorio && (
              <div className="plan-report">
                <h3>Relatório</h3>
                <Markdown text={plan.relatorio} />
              </div>
            )}
            {diff && (
              <div className="plan-diff">
                <div className="side-head">
                  <span>
                    Alterações {diff.task ? `da tarefa ${diff.task}` : 'do plano'} {diff.branch && <span className="muted">({diff.branch})</span>}
                  </span>
                  <button className="link" onClick={() => setDiff(null)}>
                    fechar
                  </button>
                </div>
                {diff.text ? <DiffView text={diff.text} /> : <div className="muted pad">Sem alterações registadas ainda.</div>}
              </div>
            )}
            <div className="plan-log">
              <div className="side-head">
                <span>Registo</span>
              </div>
              <div className="log" ref={logEl}>
                {log.length === 0 && <div className="muted pad">Sem registos.</div>}
                {log.map((l, i) => (
                  <div key={i}>{l}</div>
                ))}
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}

function TaskCard(p: { t: PlanTask; locked: boolean; copilot: boolean; inherit: string; onExecutor: (v: string) => void; onDiff: () => void }) {
  const t = p.t;
  const estado = t.estado || 'pendente';
  return (
    <div className={'task ' + estado}>
      <div className="task-head">
        <span className="task-id">{t.id}</span>
        <span className={'state ' + estado}>{TASK_STATE[estado] ?? estado}</span>
        {!!t.tentativas && <span className="muted">tentativa {t.tentativas} de 3</span>}
        <div className="spacer" />
        {t.base && (
          <button className="link" onClick={p.onDiff}>
            ver alterações
          </button>
        )}
        <ExecSelect value={t.executor ?? ''} copilot={p.copilot} inherit={p.inherit} disabled={p.locked || estado === 'concluida'} onChange={p.onExecutor} />
      </div>
      <div className="task-desc">{t.descricao}</div>
      <ul>
        {(t.criterios_de_aceitacao ?? []).map((c, i) => (
          <li key={i}>{c}</li>
        ))}
      </ul>
      {((t.ficheiros?.length ?? 0) > 0 || (t.checks?.length ?? 0) > 0 || (t.depende_de?.length ?? 0) > 0) && (
        <div className="task-meta muted">
          {t.ficheiros?.length ? <span>Ficheiros: {t.ficheiros.join(', ')}</span> : null}
          {t.checks?.length ? <span>Verificações: {t.checks.join(', ')}</span> : null}
          {t.depende_de?.length ? <span>Depende de: {t.depende_de.join(', ')}</span> : null}
        </div>
      )}
      {t.resumo && <div className="task-note">Auditoria: {t.resumo}</div>}
      {t.nota && estado !== 'concluida' && <div className="task-note warn-note">Por corrigir: {t.nota}</div>}
    </div>
  );
}
