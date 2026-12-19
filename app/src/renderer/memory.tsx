// Módulo Memória: as notas que as conversas do COMPILOT guardam no hub, da
// empresa (a instância) e de cada projeto. Aqui o utilizador vê o que mudou
// hoje, aprova o que ficou «Por rever», procura, corrige e recupera do lixo.
// Recarrega ao abrir e depois de cada ação feita aqui (sem stream).
import { useCallback, useEffect, useMemo, useState } from 'react';
import type { AccountUsage, AgentClient, ExtractInfo, MemEntry, MemNote, MemOrigin, MemProposal, MemScope, MemSessionState, Project, Session } from './agent';
import { AccountsBar, BackfillPanel, engineName } from './memauto';
import { ExternalMemory, ExternalNote, type ExternalSource, Sharing, useRequest } from './memconnectors';
import { Markdown } from './md';

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));

const TYPES: Record<string, string> = { user: 'Utilizador', feedback: 'Como trabalhar', project: 'Projeto', reference: 'Referência' };
const ACTIONS: Record<string, string> = { create: 'Criada', update: 'Alterada', delete: 'Apagada', restore: 'Recuperada', external: 'Mudou por fora' };
const PROPOSAL_ACTIONS: Record<string, string> = { create: 'Nova', update: 'Alterar', delete: 'Apagar' };
const AUTHORS: Record<string, string> = { user: 'tu', claude: 'Claude', codex: 'Codex', import: 'importação', external: 'mudou por fora', extract: 'memória automática', assessment: 'assessment (segredo → variável)' };
const CONFIDENCE: Record<string, string> = { high: 'confiança alta', medium: 'confiança média', low: 'confiança baixa' };
const FLAGS: Record<string, string> = {
  'no-quote': 'A citação não foi encontrada tal e qual na conversa: confirma antes de aceitar.',
  reread: 'De uma conversa que foi reescrita e relida: pode repetir o que já foi lido.',
  past: 'De uma conversa anterior à memória automática («Processar conversas anteriores»).',
  guest: 'Pedida por um convidado de coworking, ou de uma conversa onde um convidado escreveu: aceita-se uma a uma (fica fora de «Aceitar todas»).',
};

type Who = (o: MemOrigin) => string;
type View = { k: 'today' | 'review' | 'search' | 'trash' | 'sharing' | 'external' } | { k: 'scope'; project: string; open?: string; tab?: 'notes' | 'sessions' };

// SourceText guarda id/alias/projeto, com cada componente escapado, ou «fonte desconhecida».
function sourceLabels(sources: string): string {
  return sources.split(',').map(source => {
    const parts = source.trim().split('/');
    if (parts.length !== 3) return 'fonte desconhecida';
    try {
      return decodeURIComponent(parts[1]) + '/' + decodeURIComponent(parts[2]);
    } catch {
      return 'fonte desconhecida';
    }
  }).join(', ');
}

function fmtTime(ts: string): string {
  const d = new Date(ts);
  const today = new Date();
  const sameDay = d.toDateString() === today.toDateString();
  return sameDay ? d.toLocaleTimeString('pt-PT', { hour: '2-digit', minute: '2-digit' }) : d.toLocaleString('pt-PT', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });
}

function localMidnight(): string {
  const d = new Date();
  d.setHours(0, 0, 0, 0);
  return d.toISOString();
}

/** Texto inteiro de uma nota, para comparar versões. */
function noteText(n?: MemNote | null): string {
  if (!n) return '';
  return `${n.description}\n[${n.type}]\n\n${n.body ?? ''}`;
}

/** Diferenças linha a linha (LCS); em textos muito grandes, tudo sai e tudo entra. */
function lineDiff(a: string, b: string): { t: ' ' | '+' | '-'; l: string }[] {
  const x = a ? a.split('\n') : [];
  const y = b ? b.split('\n') : [];
  if (x.length * y.length > 400_000) return [...x.map((l) => ({ t: '-' as const, l })), ...y.map((l) => ({ t: '+' as const, l }))];
  const m = x.length;
  const n = y.length;
  const dp: number[][] = Array.from({ length: m + 1 }, () => new Array<number>(n + 1).fill(0));
  for (let i = m - 1; i >= 0; i--) for (let j = n - 1; j >= 0; j--) dp[i][j] = x[i] === y[j] ? dp[i + 1][j + 1] + 1 : Math.max(dp[i + 1][j], dp[i][j + 1]);
  const out: { t: ' ' | '+' | '-'; l: string }[] = [];
  let i = 0;
  let j = 0;
  while (i < m && j < n) {
    if (x[i] === y[j]) out.push({ t: ' ', l: x[i++] }), j++;
    else if (dp[i + 1][j] >= dp[i][j + 1]) out.push({ t: '-', l: x[i++] });
    else out.push({ t: '+', l: y[j++] });
  }
  while (i < m) out.push({ t: '-', l: x[i++] });
  while (j < n) out.push({ t: '+', l: y[j++] });
  return out;
}

function NoteDiff({ before, after }: { before?: MemNote | null; after?: MemNote | null }) {
  const lines = useMemo(() => lineDiff(noteText(before), noteText(after)), [before, after]);
  return (
    <pre className="diff">
      {lines.map((d, i) => (
        <div key={i} className={d.t === '+' ? 'add' : d.t === '-' ? 'del' : ''}>
          {d.t + ' ' + (d.l || ' ')}
        </div>
      ))}
    </pre>
  );
}

/** Formulário de uma nota (nova, alteração ou proposta). */
function NoteForm(props: {
  initial: MemNote;
  fixedName?: boolean;
  scopes?: { value: string; label: string }[];
  scope?: string;
  busy: boolean;
  onSave: (n: MemNote, scope: string) => void;
  onCancel: () => void;
}) {
  const [n, setN] = useState<MemNote>({ ...props.initial, body: props.initial.body ?? '' });
  const [scope, setScope] = useState(props.scope ?? '');
  return (
    <div className="mem-form">
      <div className="mem-form-row">
        <label className="field">
          Nome
          <input value={n.name} disabled={props.fixedName} maxLength={64} placeholder="ex.: docs-da-119" onChange={(e) => setN({ ...n, name: e.target.value.toLowerCase() })} />
        </label>
        <label className="field">
          Tipo
          <select value={n.type} onChange={(e) => setN({ ...n, type: e.target.value })}>
            {Object.entries(TYPES).map(([v, l]) => (
              <option key={v} value={v}>
                {l}
              </option>
            ))}
          </select>
        </label>
        {props.scopes && (
          <label className="field">
            Onde
            <select value={scope} onChange={(e) => setScope(e.target.value)}>
              {props.scopes.map((s) => (
                <option key={s.value} value={s.value}>
                  {s.label}
                </option>
              ))}
            </select>
          </label>
        )}
      </div>
      <label className="field">
        Descrição (uma linha, até 150 caracteres)
        <input value={n.description} maxLength={150} onChange={(e) => setN({ ...n, description: e.target.value.replace(/[\r\n]+/g, ' ') })} />
      </label>
      <label className="field">
        Texto
        <textarea rows={10} value={n.body} onChange={(e) => setN({ ...n, body: e.target.value })} />
      </label>
      <div className="actions">
        <span className="hint">Nunca guardes passwords nem chaves: escreve só onde elas estão.</span>
        <button className="secondary" onClick={props.onCancel} disabled={props.busy}>
          Cancelar
        </button>
        <button onClick={() => props.onSave(n, scope)} disabled={props.busy || !n.name || !n.description.trim()}>
          Guardar
        </button>
      </div>
    </div>
  );
}

type RefreshReview = (fail?: (e: unknown) => void) => void;
const noReview: RefreshReview = () => {};

// A barra e o módulo usam a mesma resposta, mesmo quando só muda o conteúdo.
export function useMemoryReview(client: AgentClient | null, connected: boolean) {
  const [info, setInfo] = useState<{ client: AgentClient; enabled: boolean; external?: boolean; accounts?: AccountUsage[]; refresh: RefreshReview }>();
  const [pending, setPending] = useState<MemProposal[]>([]);
  useEffect(() => {
    setInfo(undefined);
    setPending([]);
    if (!client || !connected) return;
    let active = true;
    let latest = 0;
    const refresh: RefreshReview = fail => {
      if (!active) return; // uma correção da ligação anterior pode ter acabado agora
      const request = ++latest;
      client.call<MemProposal[]>('memory.review.list', { status: 'pending' })
        .then(ps => { if (active && request === latest) setPending(ps ?? []); })
        .catch(e => { if (active && request === latest) fail?.(e); });
    };
    client.call<{ enabled: boolean; external?: boolean; accounts?: AccountUsage[] }>('memory.info')
      .then(r => { if (active) setInfo({ client, enabled: !!r?.enabled, external: r?.external === true, accounts: r?.accounts, refresh }); })
      .catch(() => { if (active) setInfo({ client, enabled: false, refresh: noReview }); });
    return () => { active = false; };
  }, [client, connected]);
  const enabled = connected && info?.client === client ? info.enabled : null;
  return { enabled, accounts: enabled !== null ? info?.accounts : undefined, external: enabled && info?.external, pending, refresh: enabled && info ? info.refresh : noReview };
}

export function MemoryView(props: {
  client: AgentClient | null;
  connected: boolean;
  projects: Project[];
  projectId: string | null;
  onProject: (p: Project) => void;
  review: ReturnType<typeof useMemoryReview>;
  /** Muda a cada clique no botão «Por rever» da barra: abre esse ecrã. */
  startReview?: number;
  fail: (e: unknown) => void;
}) {
  const { client, connected, projects, review: info, fail } = props;
  const { enabled, pending, refresh } = info;
  const [view, setView] = useState<View>(props.startReview ? { k: 'review' } : { k: 'today' });
  useEffect(() => {
    if (props.startReview) setView({ k: 'review' });
  }, [props.startReview]);
  const openReview = () => {
    setView({ k: 'review' });
    refresh(fail);
  };
  const [titles, setTitles] = useState<Record<string, string>>({});
  const [sessionsOf, setSessionsOf] = useState<Record<string, Session[]>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [tick, setTick] = useState(0); // recarregar depois de uma ação
  const reload = () => setTick((t) => t + 1);
  // A memória automática (definições, uso de hoje, contas); null = o hub não a tem.
  const [extract, setExtract] = useState<ExtractInfo | null>(null);

  const projectName = useCallback((id?: string) => (id ? (projects.find((p) => p.id === id)?.name ?? `projeto ${id}`) : 'Empresa'), [projects]);
  const scopeLabel = (s: MemScope) => projectName(s.project);
  const who: Who = (o) => {
    const author = (AUTHORS[o.author] ?? o.author) + (o.by ? ` (pedido pelo convidado ${o.by})` : '');
    if (!o.session) return author;
    return `${author} · «${titles[o.session] ?? (o.session.startsWith('fork-') ? 'fork' : o.session.slice(0, 8))}»`;
  };

  /** Corre uma ação; o erro fica à vista no módulo. */
  async function act<T>(fn: () => Promise<T>): Promise<T | undefined> {
    setBusy(true);
    setError('');
    try {
      const r = await fn();
      reload();
      return r;
    } catch (e) {
      setError(errText(e));
      return undefined;
    } finally {
      setBusy(false);
    }
  }

  useEffect(() => {
    if (enabled && !info.external) setView(v => v.k === 'sharing' || v.k === 'external' ? { k: 'today' } : v);
  }, [enabled, info.external]);
  useEffect(() => {
    if (!client || !connected || !enabled) return;
    client
      .call<ExtractInfo>('memory.config.get')
      .then((i) => setExtract(i?.config ? i : null))
      .catch(() => setExtract(null));
  }, [client, connected, enabled, tick]);
  const auto = !!extract?.allowed && !!extract.config.enabled;
  useEffect(() => {
    refresh(fail);
  }, [refresh, fail, tick, props.startReview]);
  useEffect(() => {
    if (!client || !connected || !enabled) return;
    let cancelled = false;
    Promise.all(projects.map((p) => client.call<Session[]>('session.list', { project: p.id }).then((ss) => [p.id, ss ?? []] as const)))
      .then((all) => {
        if (cancelled) return;
        const t: Record<string, string> = {};
        const by: Record<string, Session[]> = {};
        for (const [pid, ss] of all) {
          by[pid] = ss;
          for (const s of ss) t[s.id] = s.title || 'Conversa';
        }
        setTitles(t);
        setSessionsOf(by);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [client, connected, enabled, projects]);

  if (!client || !connected) return <div className="plans"><div className="empty"><p>Sem ligação ao hub.</p></div></div>;
  if (enabled === false)
    return (
      <div className="plans">
        <div className="empty">
          <p>Este hub não tem a memória ligada. Arranca o controller-hub com «--memory» (e uma instância nas Definições).</p>
        </div>
      </div>
    );
  if (enabled === null) return <div className="plans" />;

  const sel = (v: View) => JSON.stringify(v) === JSON.stringify(view);
  const scopeSel = (p: string) => view.k === 'scope' && view.project === p;

  return (
    <div className="plans memory">
      <div className="plans-side">
        <div className="plans-list">
          <button className={'item' + (sel({ k: 'today' }) ? ' sel' : '')} onClick={() => setView({ k: 'today' })}>
            Hoje
          </button>
          <button className={'item' + (sel({ k: 'review' }) ? ' sel' : '')} onClick={openReview}>
            <span>
              Por rever {pending.length > 0 && <span className="state pausado">{pending.length}</span>}
            </span>
          </button>
          <button className={'item' + (sel({ k: 'search' }) ? ' sel' : '')} onClick={() => setView({ k: 'search' })}>
            Procurar
          </button>
          <button className={'item' + (sel({ k: 'trash' }) ? ' sel' : '')} onClick={() => setView({ k: 'trash' })}>
            Lixo
          </button>
          {info?.external && <>
            <button className={'item' + (view.k === 'sharing' ? ' sel' : '')} onClick={() => setView({ k: 'sharing' })}>Partilha</button>
            <button className={'item' + (view.k === 'external' ? ' sel' : '')} onClick={() => setView({ k: 'external' })}>Memória externa</button>
          </>}
          <div className="side-head mem-head">
            <span>Notas</span>
          </div>
          <button className={'item' + (scopeSel('') ? ' sel' : '')} onClick={() => setView({ k: 'scope', project: '' })} title="Memória da empresa: todos os projetos desta instância a leem">
            Empresa
          </button>
          {projects.map((p) => (
            <button key={p.id} className={'item' + (scopeSel(p.id) ? ' sel' : '')} onClick={() => setView({ k: 'scope', project: p.id })}>
              {p.name}
            </button>
          ))}
        </div>
      </div>
      <div className="plans-main">
        <div className="plan">
          {error && <div className="plan-error">{error}</div>}
          {info?.external && view.k === 'sharing' && <Sharing client={client} projects={projects} />}
          {info?.external && view.k === 'external' && <ExternalMemory client={client} projects={projects} />}
          {view.k === 'today' && (
            <Today
              key={tick}
              client={client}
              extract={extract}
              pendingCount={pending.length}
              openReview={openReview}
              openNote={(project, name) => setView({ k: 'scope', project, open: name })}
              busy={busy}
              act={act}
              reload={reload}
              scopeLabel={scopeLabel}
              who={who}
              fail={fail}
            />
          )}
          {view.k === 'review' && (
            <Review
              client={client}
              autoAccept={!!((info?.external && extract?.config.auto_accept_connector) || (extract?.allowed && extract.config.auto_accept_extract))}
              pending={pending}
              projects={projects}
              busy={busy}
              act={act}
              scopeLabel={scopeLabel}
              who={who}
            />
          )}
          {view.k === 'search' && (
            <Search
              client={client}
              external={!!info?.external}
              scopeLabel={scopeLabel}
              open={(project, name) => setView({ k: 'scope', project, open: name })}
              openSessions={(project) => setView({ k: 'scope', project, tab: 'sessions' })}
            />
          )}
          {view.k === 'trash' && <Trash key={tick} client={client} busy={busy} act={act} scopeLabel={scopeLabel} who={who} fail={fail} />}
          {view.k === 'scope' && (
            <ScopeView
              key={view.project + ':' + tick}
              client={client}
              project={projects.find((p) => p.id === view.project) ?? null}
              projects={projects}
              sessions={sessionsOf[view.project] ?? []}
              open={view.open}
              tab={view.tab}
              auto={auto}
              reload={reload}
              refreshPending={() => refresh(fail)}
              busy={busy}
              act={act}
              who={who}
              onProject={props.onProject}
              fail={fail}
            />
          )}
        </div>
      </div>
    </div>
  );
}

type Act = <T>(fn: () => Promise<T>) => Promise<T | undefined>;

/** Lista de entradas do diário (mais recentes primeiro), cada uma com as suas diferenças. */
function EntryList(props: {
  client: AgentClient;
  entries: MemEntry[];
  scopeLabel: (s: MemScope) => string;
  who: Who;
  showScope?: boolean;
  act?: Act;
  onOpen?: (e: MemEntry) => void;
  busy?: boolean;
}) {
  const [open, setOpen] = useState<string | null>(null);
  const [current, setCurrent] = useState<Record<string, MemNote | null>>({});
  const key = (e: MemEntry) => (e.scope.project ?? '') + '/' + e.name;
  // O estado depois de cada entrada é o «antes» da entrada seguinte da mesma
  // nota; na mais recente, é a nota tal como está agora.
  const after = useMemo(() => {
    const out = new Map<string, MemNote | null | undefined>();
    const newer = new Map<string, MemEntry>();
    for (const e of props.entries) {
      const n = newer.get(key(e));
      out.set(e.id, n ? (n.prev ?? null) : e.version ? undefined : null);
      newer.set(key(e), e);
    }
    return out;
  }, [props.entries]);

  function undo(e: MemEntry) {
    const project = e.scope.project ?? '';
    if (e.action === 'delete') {
      if (window.confirm(`Recuperar a nota «${e.name}»?`)) void props.act?.(() => props.client.call('memory.restore', { id: e.id }));
    } else if (e.action === 'update' && e.prev && e.version) {
      if (window.confirm(`Repor a versão anterior de «${e.name}»?`)) void props.act?.(() => props.client.call('memory.write', { project, note: e.prev, version: e.version }));
    } else if (e.action === 'create' && e.version) {
      if (window.confirm(`Desfazer a criação de «${e.name}»? A nota fica no lixo.`)) void props.act?.(() => props.client.call('memory.delete', { project, name: e.name, version: e.version }));
    }
  }

  function toggle(e: MemEntry) {
    if (open === e.id) return setOpen(null);
    setOpen(e.id);
    if (after.get(e.id) === undefined && !(e.id in current)) {
      props.client
        .call<MemNote>('memory.read', { project: e.scope.project ?? '', name: e.name })
        .then((n) => setCurrent((c) => ({ ...c, [e.id]: n })))
        .catch(() => setCurrent((c) => ({ ...c, [e.id]: null })));
    }
  }

  if (props.entries.length === 0) return <p className="muted">Nada.</p>;
  return (
    <div className="tasks">
      {props.entries.map((e) => {
        const a = after.get(e.id);
        const afterNote = a === undefined ? current[e.id] : a;
        return (
          <div key={e.id} className="task">
            <div className="task-head">
              <span className={'state' + (e.action === 'delete' ? ' falhada' : e.action === 'create' ? ' concluida' : '')}>{ACTIONS[e.action] ?? e.action}</span>
              <span className="task-id">{e.name}</span>
              {e.origin.auto_accepted && <span className="state concluida" title={e.origin.auto_accepted === 'connector' ? 'Conversa que leu memória externa' : 'Memória automática'}>aceite sozinha</span>}
              {props.showScope !== false && <span className="muted">{props.scopeLabel(e.scope)}</span>}
              <span className="spacer" />
              <span className="muted">
                {fmtTime(e.ts)} · {props.who(e.origin)}
              </span>
              <button className="link" onClick={() => toggle(e)}>
                {open === e.id ? 'fechar' : 'diferenças'}
              </button>
              {props.onOpen && e.version && (
                <button className="link" onClick={() => props.onOpen!(e)}>
                  abrir
                </button>
              )}
              {props.act && (e.origin.auto_accepted || (e.origin.author === 'extract' && e.action === 'create' && e.version)) && (
                <button className="secondary" disabled={props.busy} onClick={() => undo(e)}>
                  Desfazer
                </button>
              )}
            </div>
            {e.origin.sources && <div className="task-note muted">depois de ler {sourceLabels(e.origin.sources)}</div>}
            {e.origin.why && <div className="task-meta mem-why">{e.origin.why}</div>}
            {open === e.id && (afterNote === undefined && !(e.id in current) ? <p className="muted">A carregar…</p> : <NoteDiff before={e.prev} after={afterNote} />)}
            {open === e.id && a === undefined && current[e.id] && current[e.id]!.version !== e.version && <p className="muted">A nota voltou a mudar depois disto: as diferenças são até à versão atual.</p>}
          </div>
        );
      })}
    </div>
  );
}

function Today(props: {
  client: AgentClient;
  extract: ExtractInfo | null;
  pendingCount: number;
  openReview: () => void;
  openNote: (project: string, name: string) => void;
  busy: boolean;
  act: Act;
  reload: () => void;
  scopeLabel: (s: MemScope) => string;
  who: Who;
  fail: (e: unknown) => void;
}) {
  const [entries, setEntries] = useState<MemEntry[] | null>(null);
  useEffect(() => {
    props.client
      .call<MemEntry[]>('memory.journal', { since: localMidnight() })
      .then((es) => setEntries(es ?? []))
      .catch(props.fail);
  }, []);
  const x = props.extract;
  const auto = !!x?.allowed && x.config.enabled;
  const saved = entries?.filter((e) => e.origin.author === 'extract').length ?? 0;
  return (
    <>
      <div className="plan-head">
        <div>
          <h2>Hoje</h2>
          <p className="muted">O que as conversas, a memória automática e tu mudaram na memória desde a meia-noite.</p>
        </div>
      </div>
      {x && (
        <div className="mem-auto-status">
          <span>
            {auto
              ? `Memória automática ligada: ${x.today.runs} de ${x.config.daily} leituras hoje` + (saved > 0 ? ` · ${saved} nota${saved === 1 ? '' : 's'} gravada${saved === 1 ? '' : 's'} sozinha${saved === 1 ? '' : 's'}` : '') + '.'
              : x.allowed
                ? 'Memória automática desligada (liga-a nas Definições).'
                : 'Este hub não tem a memória automática (--memory-extract).'}
          </span>
          <AccountsBar accounts={x.accounts} codex={x.codex} />
        </div>
      )}
      {auto && <BackfillPanel client={props.client} autoAccept={x.config.auto_accept_extract} onChange={props.reload} />}
      {props.pendingCount > 0 && (
        <div className="plan-bar">
          <span>
            {props.pendingCount} proposta{props.pendingCount === 1 ? '' : 's'} à espera de aprovação.
          </span>
          <button className="secondary" onClick={props.openReview}>
            Ver «Por rever»
          </button>
        </div>
      )}
      {entries === null ? (
        <p className="muted">A carregar…</p>
      ) : (
        <EntryList
          client={props.client}
          entries={entries}
          scopeLabel={props.scopeLabel}
          who={props.who}
          busy={props.busy}
          onOpen={(e) => props.openNote(e.scope.project ?? '', e.name)}
          act={props.act}
        />
      )}
    </>
  );
}

function Review(props: {
  client: AgentClient;
  autoAccept: boolean;
  pending: MemProposal[];
  projects: Project[];
  busy: boolean;
  act: Act;
  scopeLabel: (s: MemScope) => string;
  who: Who;
}) {
  const [editing, setEditing] = useState<string | null>(null);
  const [showDiff, setShowDiff] = useState<string | null>(null);
  // O Electron não tem window.prompt: o motivo pede-se na própria proposta.
  const [rejecting, setRejecting] = useState<{ id: string; why: string } | null>(null);
  const [current, setCurrent] = useState<Record<string, MemNote | null>>({});
  const scopes = [{ value: '', label: 'Empresa' }, ...props.projects.map((p) => ({ value: p.id, label: p.name }))];
  const batch = props.pending.filter(p => !p.flags?.includes('guest') && !p.flags?.includes('connector'));
  const secrets = batch.filter(p => p.flags?.includes('secret')).length;

  function diff(p: MemProposal) {
    if (showDiff === p.id) return setShowDiff(null);
    setShowDiff(p.id);
    if (p.action !== 'create' && !(p.id in current)) {
      props.client
        .call<MemNote>('memory.read', { project: p.scope.project ?? '', name: p.note.name })
        .then((n) => setCurrent((c) => ({ ...c, [p.id]: n })))
        .catch(() => setCurrent((c) => ({ ...c, [p.id]: null })));
    }
  }

  return (
    <>
      <div className="plan-head">
        <div>
          <h2>Por rever</h2>
          {props.autoAccept && <p className="warn">Algumas propostas são aceites sozinhas. Podes desligar esta opção em Definições → Memória automática → Aprovação automática.</p>}
          <p className="muted">As propostas que ficaram nesta lista só entram na memória com a tua aprovação.</p>
          {batch.length < props.pending.length && <p className="hint">«Aceitar todas» deixa de fora as propostas de convidados e de conversas que leram memória externa. Aceita-as uma a uma.</p>}
        </div>
        {batch.length > 1 && (
          <button
            disabled={props.busy}
            onClick={() => {
              if (secrets && !window.confirm(`${secrets} proposta(s) parecem ter um segredo. Aceitar todas na mesma?`)) return;
              void props.act(async () => {
                const r = await props.client.call<{ accepted: number; failed: Record<string, string> }>('memory.review.acceptAll');
                const f = Object.values(r.failed ?? {});
                if (f.length) throw new Error(`${r.accepted} aceite(s); ${f.length} falharam: ${f.join('; ')}`);
              });
            }}
          >
            Aceitar todas ({batch.length})
          </button>
        )}
      </div>
      {props.pending.length === 0 && <p className="muted">Nada à espera.</p>}
      <div className="tasks">
        {props.pending.map((p) => (
          <div key={p.id} className="task">
            <div className="task-head">
              <span className={'state' + (p.action === 'delete' ? ' falhada' : '')}>{PROPOSAL_ACTIONS[p.action] ?? p.action}</span>
              <span className="task-id">{p.note.name}</span>
              <span className="muted">{props.scopeLabel(p.scope)}</span>
              <span className="spacer" />
              <span className="muted">
                {fmtTime(p.created)} · {props.who(p.origin)}
              </span>
            </div>
            {p.flags?.includes('connector') && <>
              <div className="task-note"><span className="state pausado">Leu memória externa</span> {sourceLabels(p.origin.sources ?? '')}</div>
              <div className="task-note warn-note">Esta conversa leu memória externa antes de escrever. Confirma o conteúdo antes de aceitar.</div>
            </>}
            {p.flags?.includes('secret') && <div className="task-note warn-note">Parece ter um segredo (password, chave ou token). Guarda só onde ele está.</div>}
            {p.flags
              ?.filter((f) => FLAGS[f])
              .map((f) => (
                <div key={f} className={'task-note' + (f === 'no-quote' ? ' warn-note' : '')}>
                  {FLAGS[f]}
                </div>
              ))}
            {editing === p.id ? (
              <NoteForm
                initial={p.note}
                fixedName={p.action !== 'create'}
                scopes={p.action === 'create' ? scopes : undefined}
                scope={p.scope.project ?? ''}
                busy={props.busy}
                onCancel={() => setEditing(null)}
                onSave={(n, scope) =>
                  void props.act(async () => {
                    await props.client.call('memory.review.edit', { id: p.id, project: p.action === 'create' ? scope : (p.scope.project ?? ''), note: n });
                    setEditing(null);
                  })
                }
              />
            ) : (
              <>
                <div className="task-desc">{p.note.description}</div>
                {p.reason && (
                  <div className="task-meta muted">
                    Motivo: {p.reason}
                    {p.confidence && <span className={'mem-conf ' + p.confidence}>{CONFIDENCE[p.confidence]}</span>}
                  </div>
                )}
                {p.quote && <blockquote className="mem-quote">{p.quote}</blockquote>}
                {showDiff === p.id ? (
                  p.action === 'create' ? (
                    <div className="mem-body">
                      <Markdown text={p.note.body ?? ''} />
                    </div>
                  ) : p.id in current ? (
                    <NoteDiff before={current[p.id]} after={p.action === 'delete' ? null : p.note} />
                  ) : (
                    <p className="muted">A carregar…</p>
                  )
                ) : null}
                <div className="actions">
                  <button className="link" onClick={() => diff(p)}>
                    {showDiff === p.id ? 'fechar' : p.action === 'create' ? 'ver texto' : 'diferenças'}
                  </button>
                  <span className="spacer" />
                  {p.action !== 'delete' && (
                    <button className="secondary" disabled={props.busy} onClick={() => setEditing(p.id)}>
                      Editar
                    </button>
                  )}
                  <button className="secondary" disabled={props.busy} onClick={() => setRejecting({ id: p.id, why: '' })}>
                    Rejeitar
                  </button>
                  <button disabled={props.busy} onClick={() => void props.act(() => props.client.call('memory.review.accept', { id: p.id }))}>
                    Aceitar
                  </button>
                </div>
                {rejecting?.id === p.id && (
                  <form
                    className="actions mem-ask"
                    onSubmit={(ev) => {
                      ev.preventDefault();
                      const why = rejecting.why.trim();
                      void props.act(async () => {
                        await props.client.call('memory.review.reject', { id: p.id, why });
                        setRejecting(null);
                      });
                    }}
                  >
                    <input
                      autoFocus
                      placeholder="Porque não? (opcional)"
                      value={rejecting.why}
                      onChange={(ev) => setRejecting({ id: p.id, why: ev.target.value })}
                    />
                    <button type="button" className="secondary" onClick={() => setRejecting(null)}>
                      Cancelar
                    </button>
                    <button type="submit" disabled={props.busy}>
                      Rejeitar
                    </button>
                  </form>
                )}
              </>
            )}
          </div>
        ))}
      </div>
    </>
  );
}

type Hit = { project: string; note: MemNote; session?: MemSessionState; external?: ExternalSource; external_truncated?: boolean };

function Search(props: { client: AgentClient; external: boolean; scopeLabel: (s: MemScope) => string; open: (project: string, name: string) => void; openSessions: (project: string) => void }) {
  const [q, setQ] = useState('');
  const [hits, setHits] = useState<Hit[] | null>(null);
  const { busy, run: request, status } = useRequest();
  function run() {
    if (!q.trim() || busy) return;
    setHits(null);
    void request(async () => {
      setHits(await props.client.call<Hit[]>('memory.search', { query: q, sessions: true, external: props.external }) ?? []);
    });
  }
  return (
    <>
      <div className="plan-head">
        <div>
          <h2>Procurar</h2>
          <p className="muted">Nas notas da empresa e dos projetos{props.external && ', nas cópias locais das memórias externas'} e nos títulos e resumos das conversas. Todas as palavras têm de aparecer.</p>
        </div>
      </div>
      <div className="plan-bar">
        <input className="mem-search" autoFocus value={q} placeholder="ex.: documentação 119" onChange={(e) => setQ(e.target.value)} onKeyDown={(e) => e.key === 'Enter' && run()} />
        <button onClick={run} disabled={!q.trim() || busy}>
          Procurar
        </button>
      </div>
      {status}
      {hits?.some(h => h.external_truncated) && <p className="hint" role="status">São apresentados apenas os primeiros {hits.filter(h => h.external).length} resultados externos. Afina a procura para ver os restantes.</p>}
      {hits && hits.length === 0 && <p className="muted">Nada encontrado.</p>}
      <div className="tasks">
        {hits?.map((h) =>
          h.external ? (
            <ExternalNote key={h.external.id + '/' + h.project + '/' + h.note.name} client={props.client} source={h.external} project={h.project} note={h.note} />
          ) : h.session ? (
            <button key={'s/' + h.session.session} className="task mem-hit" onClick={() => props.openSessions(h.project)}>
              <div className="task-head">
                <span className="task-id">{h.session.title || 'Conversa'}</span>
                <span className="muted">{props.scopeLabel({ project: h.project || undefined })}</span>
                <span className="spacer" />
                <span className="state">Conversa</span>
              </div>
              {h.session.summary && <div className="task-desc">{h.session.summary}</div>}
            </button>
          ) : (
            <button key={h.project + '/' + h.note.name} className="task mem-hit" onClick={() => props.open(h.project, h.note.name)}>
              <div className="task-head">
                <span className="task-id">{h.note.name}</span>
                <span className="muted">{props.scopeLabel({ project: h.project || undefined })}</span>
                <span className="spacer" />
                <span className="state">{TYPES[h.note.type] ?? h.note.type}</span>
              </div>
              <div className="task-desc">{h.note.description}</div>
            </button>
          ),
        )}
      </div>
    </>
  );
}

function Trash(props: {
  client: AgentClient;
  busy: boolean;
  act: Act;
  scopeLabel: (s: MemScope) => string;
  who: Who;
  fail: (e: unknown) => void;
}) {
  const [entries, setEntries] = useState<MemEntry[] | null>(null);
  const [open, setOpen] = useState<string | null>(null);
  // Nome ocupado: o novo nome pede-se na própria entrada (o Electron não tem window.prompt).
  const [renaming, setRenaming] = useState<{ id: string; taken: string; name: string } | null>(null);
  useEffect(() => {
    props.client
      .call<MemEntry[]>('memory.trash')
      .then((es) => setEntries(es ?? []))
      .catch(props.fail);
  }, []);
  async function restore(e: MemEntry, name = '') {
    try {
      await props.client.call('memory.restore', { id: e.id, name });
      setRenaming(null);
    } catch (err) {
      if (!/já existe/.test(errText(err))) throw err;
      const taken = name || e.name;
      setRenaming({ id: e.id, taken, name: taken + '-antiga' });
    }
  }
  return (
    <>
      <div className="plan-head">
        <div>
          <h2>Lixo</h2>
          <p className="muted">Notas apagadas. Recuperar volta a gravá-las tal como estavam.</p>
        </div>
      </div>
      {entries === null ? (
        <p className="muted">A carregar…</p>
      ) : entries.length === 0 ? (
        <p className="muted">O lixo está vazio.</p>
      ) : (
        <div className="tasks">
          {entries.map((e) => (
            <div key={e.id} className="task">
              <div className="task-head">
                <span className="task-id">{e.name}</span>
                <span className="muted">{props.scopeLabel(e.scope)}</span>
                <span className="spacer" />
                <span className="muted">
                  {fmtTime(e.ts)} · {props.who(e.origin)}
                </span>
                <button className="link" onClick={() => setOpen(open === e.id ? null : e.id)}>
                  {open === e.id ? 'fechar' : 'ver'}
                </button>
                <button className="secondary" disabled={props.busy} onClick={() => void props.act(() => restore(e))}>
                  Recuperar
                </button>
              </div>
              <div className="task-desc">{e.prev?.description}</div>
              {open === e.id && (
                <div className="mem-body">
                  <Markdown text={e.prev?.body ?? ''} />
                </div>
              )}
              {renaming?.id === e.id && (
                <form
                  className="actions mem-ask"
                  onSubmit={(ev) => {
                    ev.preventDefault();
                    const name = renaming.name.trim().toLowerCase();
                    if (name) void props.act(() => restore(e, name));
                  }}
                >
                  <span className="muted">
                    Já há uma nota «{renaming.taken}» em {props.scopeLabel(e.scope)}. Recuperar com outro nome:
                  </span>
                  <input autoFocus value={renaming.name} onChange={(ev) => setRenaming({ ...renaming, name: ev.target.value })} />
                  <button type="button" className="secondary" onClick={() => setRenaming(null)}>
                    Cancelar
                  </button>
                  <button type="submit" disabled={props.busy || !renaming.name.trim()}>
                    Recuperar
                  </button>
                </form>
              )}
            </div>
          ))}
        </div>
      )}
    </>
  );
}

interface Correction {
  proposal?: string;
  applied?: boolean;
  action: 'update' | 'delete' | 'none';
  note: MemNote;
  reason: string;
  base: string;
  /** Quem corrigiu: claude ou codex (o das Definições da memória automática). */
  engine?: string;
}

/**
 * «Pedir correção»: o utilizador diz o que está errado; o Claude (no hub, só a
 * ler a memória) propõe a nota corrigida.
 */
function CorrectPanel(props: { client: AgentClient; project: string; note: MemNote; busy: boolean; act: Act; onClose: () => void; reload: () => void; refreshPending: () => void }) {
  const [text, setText] = useState('');
  const [asking, setAsking] = useState(false);
  const [error, setError] = useState('');
  const [c, setC] = useState<Correction | null>(null);
  const [editing, setEditing] = useState(false);
  async function ask() {
    setAsking(true);
    setError('');
    setC(null);
    try {
      const result = await props.client.call<Correction>('memory.correct', { project: props.project, name: props.note.name, version: props.note.version, instruction: text });
      setC(result);
      if (result.proposal) props.refreshPending();
    } catch (e) {
      setError(errText(e));
    } finally {
      setAsking(false);
    }
  }
  const apply = (n: MemNote) =>
    void props.act(() =>
      c!.action === 'delete'
        ? props.client.call('memory.delete', { project: props.project, name: props.note.name, version: c!.base })
        : props.client.call('memory.write', { project: props.project, note: n, version: c!.base }),
    );
  return (
    <div className="mem-correct">
      {!c && (
        <>
          <label className="field">
            O que está errado ou mudou?
            <textarea rows={3} autoFocus value={text} disabled={asking} placeholder="ex.: a pasta passou para D:\docs; a parte do VPN já não vale" onChange={(e) => setText(e.target.value)} />
          </label>
          <div className="actions">
            <span className="hint">{asking ? 'O modelo está a corrigir a nota (pode levar um minuto)…' : 'O modelo pode consultar outras notas e conversas. Se a conversa leu memória externa e ligaste a aprovação automática para estas conversas, a correção pode ser aplicada logo.'}</span>
            <button className="secondary" onClick={props.onClose} disabled={asking}>
              Cancelar
            </button>
            <button onClick={() => void ask()} disabled={asking || !text.trim()}>
              {asking ? 'A corrigir…' : 'Pedir correção'}
            </button>
          </div>
        </>
      )}
      {error && <div className="plan-error">{error}</div>}
      {c && !editing && (
        <>
          <div className="task-note">
            {c.engine && <b>{engineName(c.engine)}: </b>}
            {c.reason || (c.action === 'none' ? 'O modelo acha que a nota não precisa de mudar.' : '')}
          </div>
          {c.action !== 'none' && <NoteDiff before={props.note} after={c.action === 'delete' ? null : c.note} />}
          <div className="actions">
            <span className="hint">{c.action === 'delete' ? 'Proposta: apagar a nota (fica no lixo).' : c.action === 'none' ? '' : 'Proposta de correção.'}</span>
            {!c.applied && <button className="secondary" onClick={() => setC(null)} disabled={props.busy}>
              Pedir de novo
            </button>}
            <button className="secondary" onClick={c.applied ? props.reload : props.onClose} disabled={props.busy}>
              {c.action === 'none' ? 'Fechar' : 'Descartar'}
            </button>
            {c.action === 'update' && (
              <button className="secondary" onClick={() => setEditing(true)} disabled={props.busy}>
                Editar
              </button>
            )}
            {c.action !== 'none' && (
              <button className={c.action === 'delete' ? 'danger' : ''} onClick={() => apply(c.note)} disabled={props.busy}>
                {c.action === 'delete' ? 'Apagar' : 'Aplicar'}
              </button>
            )}
          </div>
        </>
      )}
      {c && editing && <NoteForm initial={c.note} fixedName busy={props.busy} onCancel={() => setEditing(false)} onSave={(n) => apply(n)} />}
    </div>
  );
}

/** Até onde a memória automática leu uma conversa, numa linha. */
function readState(st: MemSessionState): string {
  const parts: string[] = [];
  if (st.read > 0 && st.last_run) parts.push(`lida até à mensagem ${st.read}${st.read_by ? ` pelo ${engineName(st.read_by)}` : ''}, ${fmtTime(st.last_run)}`);
  else if (st.baseline) parts.push(`${st.baseline} mensage${st.baseline === 1 ? 'm' : 'ns'} anteriores à memória automática (só «Processar conversas anteriores» as lê)`);
  else if (!st.last_run) parts.push('ainda não lida');
  if (st.next_try && st.failures) parts.push(`tenta de novo às ${fmtTime(st.next_try)}`);
  return parts.join(' · ');
}

/** As notas de um scope (empresa ou projeto), as ligações e as conversas do projeto. */
function ScopeView(props: {
  client: AgentClient;
  project: Project | null;
  projects: Project[];
  sessions: Session[];
  open?: string;
  tab?: 'notes' | 'sessions';
  /** A memória automática está ligada (mostra «Ler agora»). */
  auto: boolean;
  reload: () => void;
  refreshPending: () => void;
  busy: boolean;
  act: Act;
  who: Who;
  onProject: (p: Project) => void;
  fail: (e: unknown) => void;
}) {
  const pid = props.project?.id ?? '';
  const [tab, setTab] = useState<'notes' | 'sessions'>(props.tab ?? 'notes');
  // O que a memória automática sabe de cada conversa (resumo, até onde leu).
  const [states, setStates] = useState<Record<string, MemSessionState>>({});
  const [reading, setReading] = useState<string | null>(null);
  const [readError, setReadError] = useState<Record<string, string>>({});
  useEffect(() => {
    if (!pid || tab !== 'sessions') return;
    props.client
      .call<MemSessionState[]>('memory.sessions', { project: pid })
      .then((ss) => setStates(Object.fromEntries((ss ?? []).map((x) => [x.session, x]))))
      .catch(() => {}); // hub anterior à memória automática
  }, [pid, tab]);
  async function readNow(id: string) {
    setReading(id);
    setReadError(({ [id]: _, ...rest }) => rest);
    try {
      const st = await props.client.call<MemSessionState>('memory.extract.run', { session: id });
      setStates((m) => ({ ...m, [id]: st }));
    } catch (e) {
      setReadError((m) => ({ ...m, [id]: errText(e) }));
    } finally {
      setReading(null);
    }
  }
  const [notes, setNotes] = useState<MemNote[] | null>(null);
  const [open, setOpen] = useState<Record<string, MemNote>>({});
  const [editing, setEditing] = useState<string | null>(null); // nome, ou '' para uma nova
  const [correcting, setCorrecting] = useState<string | null>(null);
  const [history, setHistory] = useState<{ name: string; entries: MemEntry[] } | null>(null);
  const [session, setSession] = useState<{ id: string; entries: MemEntry[] } | null>(null);
  const others = props.projects.filter((p) => p.id !== pid);

  useEffect(() => {
    props.client
      .call<MemNote[]>('memory.list', { project: pid })
      .then((ns) => setNotes(ns ?? []))
      .catch(props.fail);
    if (props.open) expand(props.open);
  }, []);

  function expand(name: string) {
    if (open[name]) {
      const { [name]: _, ...rest } = open;
      return setOpen(rest);
    }
    props.client
      .call<MemNote>('memory.read', { project: pid, name })
      .then((n) => setOpen((o) => ({ ...o, [name]: n })))
      .catch(props.fail);
  }
  function showHistory(name: string) {
    if (history?.name === name) return setHistory(null);
    props.client
      .call<MemEntry[]>('memory.journal', { project: pid, name })
      .then((es) => setHistory({ name, entries: es ?? [] }))
      .catch(props.fail);
  }
  function showSession(id: string) {
    if (session?.id === id) return setSession(null);
    props.client
      .call<MemEntry[]>('memory.journal', { session: id })
      .then((es) => setSession({ id, entries: es ?? [] }))
      .catch(props.fail);
  }
  function setLinks(ids: string[]) {
    if (!props.project) return;
    const p = props.project;
    void props.act(async () => {
      const r = await props.client.call<{ memory_from: string[] | null }>('project.setMemory', { project: p.id, memory_from: ids });
      props.onProject({ ...p, memory_from: r.memory_from ?? [] });
    });
  }
  const links = props.project?.memory_from ?? [];

  return (
    <>
      <div className="plan-head">
        <div>
          <h2>{props.project ? props.project.name : 'Empresa'}</h2>
          <p className="muted">
            {props.project
              ? 'Notas deste projeto: as conversas dele leem-nas e escrevem-nas.'
              : 'Notas da empresa: todos os projetos desta instância as leem. As propostas sem aprovação automática ficam em «Por rever».'}
          </p>
        </div>
        {tab === 'notes' && (
          <button disabled={props.busy} onClick={() => setEditing('')}>
            + Nova nota
          </button>
        )}
      </div>
      {props.project && (
        <>
          {others.length > 0 && (
            <div className="plan-bar mem-links">
              <span>Lê também a memória de:</span>
              {others.map((o) => (
                <label key={o.id}>
                  <input
                    type="checkbox"
                    checked={links.includes(o.id)}
                    disabled={props.busy}
                    onChange={(e) => setLinks(e.target.checked ? [...links, o.id] : links.filter((x) => x !== o.id))}
                  />
                  {o.name}
                </label>
              ))}
            </div>
          )}
          <div className="plan-bar">
            <button className={tab === 'notes' ? '' : 'secondary'} onClick={() => setTab('notes')}>
              Notas
            </button>
            <button className={tab === 'sessions' ? '' : 'secondary'} onClick={() => setTab('sessions')}>
              Por conversa
            </button>
          </div>
        </>
      )}

      {tab === 'notes' && (
        <>
          {editing === '' && (
            <div className="task">
              <NoteForm
                initial={{ name: '', description: '', type: 'project', body: '' }}
                busy={props.busy}
                onCancel={() => setEditing(null)}
                onSave={(n) =>
                  void props.act(async () => {
                    await props.client.call('memory.write', { project: pid, note: n });
                    setEditing(null);
                  })
                }
              />
            </div>
          )}
          {notes === null ? (
            <p className="muted">A carregar…</p>
          ) : notes.length === 0 && editing !== '' ? (
            <p className="muted">Ainda não há notas aqui.</p>
          ) : (
            <div className="tasks">
              {notes.map((m) => {
                const n = open[m.name];
                return (
                  <div key={m.name} className="task">
                    <div className="task-head">
                      <span className="task-id">{m.name}</span>
                      <span className="state">{TYPES[m.type] ?? m.type}</span>
                      <span className="spacer" />
                      <button className="link" onClick={() => expand(m.name)}>
                        {n ? 'fechar' : 'abrir'}
                      </button>
                      <button className="link" onClick={() => showHistory(m.name)}>
                        histórico
                      </button>
                    </div>
                    <div className="task-desc">{m.description}</div>
                    {n && editing !== m.name && correcting === m.name && (
                      <CorrectPanel client={props.client} project={pid} note={n} busy={props.busy} act={props.act} reload={props.reload} refreshPending={props.refreshPending} onClose={() => setCorrecting(null)} />
                    )}
                    {n && editing !== m.name && correcting !== m.name && (
                      <>
                        <div className="mem-body">
                          <Markdown text={n.body ?? ''} />
                        </div>
                        <div className="actions">
                          <button className="secondary" disabled={props.busy} onClick={() => setCorrecting(m.name)}>
                            Pedir correção
                          </button>
                          <button className="secondary" disabled={props.busy} onClick={() => setEditing(m.name)}>
                            Editar
                          </button>
                          <button
                            className="danger"
                            disabled={props.busy}
                            onClick={() => {
                              if (!window.confirm(`Apagar a nota «${m.name}»? Fica no lixo e pode ser recuperada.`)) return;
                              void props.act(() => props.client.call('memory.delete', { project: pid, name: m.name, version: n.version }));
                            }}
                          >
                            Apagar
                          </button>
                        </div>
                      </>
                    )}
                    {n && editing === m.name && (
                      <NoteForm
                        initial={n}
                        fixedName
                        busy={props.busy}
                        onCancel={() => setEditing(null)}
                        onSave={(x) =>
                          void props.act(async () => {
                            await props.client.call('memory.write', { project: pid, note: x, version: n.version });
                            setEditing(null);
                          })
                        }
                      />
                    )}
                    {history?.name === m.name && (
                      <div className="mem-history">
                        <EntryList client={props.client} entries={history.entries} scopeLabel={() => ''} who={props.who} showScope={false} act={props.act} busy={props.busy} />
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </>
      )}

      {tab === 'sessions' && (
        <div className="tasks">
          {props.sessions.length === 0 && <p className="muted">Este projeto ainda não tem conversas.</p>}
          {props.sessions.map((s) => {
            const st = states[s.id];
            return (
              <div key={s.id} className="task">
                <div className="task-head">
                  <span>{s.title || 'Conversa'}</span>
                  <span className="spacer" />
                  <span className="muted">{fmtTime(s.updated)}</span>
                  <button className="link" onClick={() => showSession(s.id)}>
                    {session?.id === s.id ? 'fechar' : 'o que mudou'}
                  </button>
                  {props.auto && (
                    <button className="secondary" disabled={reading !== null} onClick={() => void readNow(s.id)}>
                      {reading === s.id ? 'A ler…' : 'Ler agora'}
                    </button>
                  )}
                </div>
                {st && <div className="task-meta muted">{readState(st)}</div>}
                {st?.summary && <div className="task-desc mem-summary">{st.summary}</div>}
                {(readError[s.id] || (st?.failures && st.last_error)) && <div className="task-note warn-note">{readError[s.id] || `A última leitura falhou: ${st!.last_error}`}</div>}
                {session?.id === s.id && <EntryList client={props.client} entries={session.entries} scopeLabel={(sc) => (sc.project ? (props.projects.find((p) => p.id === sc.project)?.name ?? '') : 'Empresa')} who={props.who} />}
              </div>
            );
          })}
        </div>
      )}
    </>
  );
}

/**
 * Botão «Memória» do cabeçalho da conversa: mostra e muda de que outros
 * projetos (da mesma empresa) a conversa lê memória. own = a conversa tem a
 * sua própria escolha; senão segue a do projeto.
 */
export function MemoryLinks(props: {
  projects: Project[];
  projectId: string | null;
  links: string[];
  own: boolean;
  disabled?: boolean;
  onChange: (links: string[] | null) => void;
}) {
  const [at, setAt] = useState<{ left: number; top: number } | null>(null);
  // Fecha com um clique fora ou com Esc.
  useEffect(() => {
    if (!at) return;
    const down = (e: MouseEvent) => {
      if (!(e.target instanceof Element && e.target.closest('.mem-wrap'))) setAt(null);
    };
    const key = (e: KeyboardEvent) => e.key === 'Escape' && setAt(null);
    window.addEventListener('mousedown', down);
    window.addEventListener('keydown', key);
    return () => {
      window.removeEventListener('mousedown', down);
      window.removeEventListener('keydown', key);
    };
  }, [at]);
  const others = props.projects.filter((p) => p.id !== props.projectId);
  return (
    <span className="mem-wrap">
      <button
        className={'mem-chip' + (at ? ' on' : '') + (props.links.length ? ' linked' : '')}
        disabled={props.disabled}
        aria-expanded={!!at}
        onClick={(e) => {
          const r = e.currentTarget.getBoundingClientRect();
          setAt((m) => (m ? null : { left: r.left, top: r.bottom + 4 }));
        }}
      >
        Memória{props.links.length > 0 && <span className="mem-count">+{props.links.length}</span>}
      </button>
      {at && (
        <div className="menu mem-menu" role="menu" style={at}>
          <div className="menu-title">Ler também a memória de</div>
          {others.map((p) => (
            <label key={p.id} className="mem-row">
              <input
                type="checkbox"
                checked={props.links.includes(p.id)}
                onChange={(e) => props.onChange(e.target.checked ? [...props.links, p.id] : props.links.filter((x) => x !== p.id))}
              />
              <span>{p.name}</span>
            </label>
          ))}
          <div className="mem-menu-foot">
            <span className="muted">{props.own ? 'Escolha só desta conversa' : 'Escolha do projeto'}</span>
            {props.own && (
              <button className="link" onClick={() => props.onChange(null)}>
                Repor
              </button>
            )}
          </div>
        </div>
      )}
    </span>
  );
}
