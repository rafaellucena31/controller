// Conectores da instância. A app só recebe vistas do hub, salvo os dois
// segredos devolvidos uma única vez por memory.conn.create.
import { useCallback, useEffect, useRef, useState } from 'react';
import type { MemoryRelayInfo } from '../shared';
import type { AgentClient, MemNote, Project } from './agent';

type Props = { client: AgentClient; projects: Project[] };
type Named = { id: string; name: string };
type Held = { project: string; project_name: string; name: string; reason: string; version: string; allowed: boolean };
type Preview = {
  relay?: string;
  future: boolean;
  items: (Named & { sending: number; held: Pick<Held, 'name' | 'reason'>[] })[];
};
type Connector = Named & {
  relay: string;
  all: boolean;
  projects: Named[];
  company: boolean;
  state: 'registering' | 'registered' | 'published' | 'revoking' | 'revoked';
  published?: string;
  pending?: boolean;
  halted?: boolean;
  error?: string;
};
type Created = { connector: Connector; link: string; password: string; warning?: string };

function date(ts: string) {
  return new Date(ts).toLocaleString('pt-PT', { day: '2-digit', month: '2-digit', year: 'numeric', hour: '2-digit', minute: '2-digit' });
}

function time(ts: string) {
  const d = new Date(ts);
  return d.toLocaleTimeString('pt-PT', { timeStyle: 'short' }) +
    (d.toDateString() === new Date().toDateString() ? '' : ' de ' + d.toLocaleDateString('pt-PT'));
}

function toggle(ids: string[], id: string) {
  return ids.includes(id) ? ids.filter(x => x !== id) : [...ids, id];
}

// Campos não controlados. Nunca pôr o segredo em props, no estado ou em
// atributos HTML. Limpar também ao sair, mesmo com um pedido em curso.
function useSecret() {
  const field = useRef<HTMLInputElement | null>(null);
  const ref = useCallback((node: HTMLInputElement | null) => {
    if (field.current) field.current.value = '';
    field.current = node;
  }, []);
  return {
    ref,
    read: () => field.current?.value ?? '',
    write: (value: string) => { if (field.current) field.current.value = value; },
  };
}

export function useRequest() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');
  const run = useCallback(async (action: () => Promise<void>) => {
    setBusy(true);
    setError('');
    setMessage('');
    try {
      await action();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }, []);
  const status = error ? <div className="plan-error" role="alert">{error}</div>
    : (busy || message) && <div className="hint" role="status">{busy ? 'A comunicar com o hub…' : message}</div>;
  return { busy, run, status, setMessage };
}

function connectorState(c: Connector) {
  if (c.state === 'revoked') return 'Revogado';
  if (c.state === 'revoking') return c.halted ? 'A revogar · parado' : 'A revogar · por confirmar';
  if (c.halted) return 'Parado';
  if (c.pending) return 'Por confirmar';
  if (c.state === 'registering') return 'A registar';
  if (c.state === 'registered') return 'Registado · a aguardar publicação';
  return c.published ? 'Publicado em ' + date(c.published) : 'Publicado';
}

function coverage(c: Connector) {
  const parts = c.all ? ['Todos os projetos, incluindo os futuros'] : c.projects.map(p => p.name || 'Projeto apagado');
  if (c.company) parts.push('Empresa');
  return parts.join(' · ');
}

const relayHelp = 'Consulta Definições → Relay das memórias.';

export function Sharing({ client, projects }: Props) {
  const [list, setList] = useState<Connector[]>();
  const [relay, setRelay] = useState<MemoryRelayInfo>();
  const [creating, setCreating] = useState(false);
  const [held, setHeld] = useState<{ id: string; notes: Held[] }>();
  const { busy, run, status, setMessage } = useRequest();

  const load = useCallback(() => run(async () => {
    // Um erro nas definições do hub não deve esconder a lista da instância.
    const [info, connectors] = await Promise.allSettled([
      client.call<MemoryRelayInfo>('memory.relay.get'),
      client.call<Connector[]>('memory.conn.list'),
    ]);
    setRelay(info.status === 'fulfilled' ? info.value : undefined);
    setHeld(undefined);
    if (connectors.status === 'rejected') throw connectors.reason;
    setList(connectors.value);
    if (info.status === 'rejected') throw info.reason;
  }), [client, run]);
  useEffect(() => { void load(); }, [load]);

  function update(c: Connector) {
    setList(prev => prev?.map(x => x.id === c.id ? c : x));
  }

  function sync(id: string) {
    void run(async () => {
      update(await client.call<Connector>('memory.conn.sync', { id }));
      setMessage('Sincronização pedida. Atualiza a lista para ver o resultado.');
    });
  }

  function revoke({ id, name }: Connector) {
    if (!window.confirm(`Revogar «${name}»? É definitivo. Quem já descarregou notas mantém a sua cópia.`)) return;
    void run(async () => {
      const r = await client.call<{ connector: Connector; revoked: boolean }>('memory.conn.revoke', { id });
      update(r.connector);
      setHeld(undefined);
      if (!r.revoked) setMessage('O relay ainda não confirmou a revogação.');
    });
  }

  function remove({ id, name }: Connector) {
    if (!window.confirm(`Apagar o registo local do conector revogado «${name}»?`)) return;
    void run(async () => {
      await client.call('memory.conn.delete', { id });
      setList(prev => prev?.filter(x => x.id !== id));
    });
  }

  function showHeld(id: string) {
    void run(async () => {
      setHeld({ id, notes: await client.call<Held[]>('memory.conn.held', { id }) });
    });
  }

  function allow(c: Connector, n: Held) {
    if (!n.allowed && !window.confirm(`Enviar «${n.name}» mesmo assim? A nota ${n.reason}. Quem tiver acesso a «${c.name}» poderá ler esta versão.`)) return;
    void run(async () => {
      const r = await client.call<{ connector: Connector; held: Held[] }>('memory.conn.allow', {
        id: c.id, project: n.project, name: n.name, version: n.version, allow: !n.allowed,
      });
      update(r.connector);
      setHeld({ id: c.id, notes: r.held });
    });
  }

  if (creating) return <NewConnector client={client} projects={projects} close={() => { setCreating(false); void load(); }} />;

  const ready = relay && relay.url && relay.hasToken && !relay.unreadable;
  return <>
    <div className="plan-head">
      <h2>Partilha</h2>
      <div className="plan-bar">
        <button className="secondary" disabled={busy} onClick={load}>Atualizar lista</button>
        <button disabled={busy || !ready} onClick={() => setCreating(true)}>Novo conector</button>
      </div>
    </div>
    {status}
    {!busy && !ready && <div className="warn" role="alert">Não foi possível confirmar um relay utilizável para partilhar memórias. {relayHelp}</div>}
    {list?.length === 0 && <p className="hint">Ainda não há conectores nesta instância.</p>}
    {list?.map(c => <section key={c.id} className="task mem-form">
      <strong>{c.name}</strong>
      <div>{coverage(c)}</div>
      <div className="hint">{connectorState(c)} · {c.relay}</div>
      {c.error && <div className="warn" role="alert">{c.error}</div>}
      <div className="plan-bar">
        {c.state === 'revoked' ? <button className="danger" disabled={busy} onClick={() => remove(c)}>Apagar</button> : <>
          <button className="secondary" disabled={busy} onClick={() => sync(c.id)}>Sincronizar agora</button>
          {c.state !== 'revoking' && <>
            <button className="secondary" disabled={busy} onClick={() => held?.id === c.id ? setHeld(undefined) : showHeld(c.id)}>
              {held?.id === c.id ? 'Fechar retidas' : 'Notas retidas'}
            </button>
            <button className="danger" disabled={busy} onClick={() => revoke(c)}>Revogar</button>
          </>}
        </>}
      </div>
      {held?.id === c.id && <>
        {!held.notes.length && <span className="hint">Não há notas retidas.</span>}
        {held.notes.map(n => <div key={n.project + '/' + n.name} className="mem-body">
          <div>{n.project_name} · <strong>{n.name}</strong> — {n.reason}</div>
          {n.allowed && <span className="hint">Envio autorizado para esta versão. </span>}
          <button className="secondary" disabled={busy} onClick={() => allow(c, n)}>{n.allowed ? 'Voltar a reter' : 'Enviar mesmo assim'}</button>
        </div>)}
      </>}
    </section>)}
  </>;
}

function NewConnector({ client, projects, close }: Props & { close: () => void }) {
  const [name, setName] = useState('');
  const [scope, setScope] = useState({ all: false, projects: [] as string[], company: false });
  const [preview, setPreview] = useState<Preview>();
  const [created, setCreated] = useState<Pick<Created, 'connector' | 'warning'>>();
  const password = useSecret();
  const linkOut = useSecret();
  const passwordOut = useSecret();
  const { busy, run, status, setMessage } = useRequest();

  function change(next: typeof scope) {
    setPreview(undefined);
    setScope(next);
  }

  function check() {
    void run(async () => setPreview(await client.call<Preview>('memory.conn.preview', scope)));
  }

  function create() {
    if (!preview?.relay) return;
    void run(async () => {
      const request = client.call<Created>('memory.conn.create', { ...scope, name: name.trim(), password: password.read() });
      password.write('');
      const r = await request;
      linkOut.write(r.link);
      passwordOut.write(r.password);
      setCreated({ connector: r.connector, warning: r.warning });
    });
  }

  function copy(value: string) {
    void run(async () => {
      await navigator.clipboard.writeText(value);
      setMessage('Copiado.');
    });
  }

  return <>
    <h2>{created ? created.connector.name : 'Novo conector'}</h2>
    {status}
    {!created && <div className="mem-form">
      <label className="field">Nome do conector
        <input disabled={busy} maxLength={80} value={name} onChange={e => setName(e.target.value)} />
      </label>
      <div className="hint">Que projetos partilhar</div>
      <div className="mem-pick" role="radiogroup" aria-label="Que projetos partilhar">
        <label><input type="radio" name="conn-scope" disabled={busy} checked={!scope.all}
          onChange={() => change({ ...scope, all: false, projects: [] })} />Só os que eu escolher</label>
        <label><input type="radio" name="conn-scope" disabled={busy} checked={scope.all}
          onChange={() => change({ ...scope, all: true, projects: [] })} />Todos os projetos, incluindo os futuros</label>
      </div>
      {!scope.all && !projects.length && <div className="hint">Esta empresa ainda não tem projetos.</div>}
      {!scope.all && <div className="mem-pick mem-pick-sub">{projects.map(p => <label key={p.id}>
        <input type="checkbox" disabled={busy} checked={scope.projects.includes(p.id)}
          onChange={() => change({ ...scope, projects: toggle(scope.projects, p.id) })} />{p.name}
      </label>)}</div>}
      <div className="mem-pick"><label><input type="checkbox" disabled={busy} checked={scope.company}
        onChange={() => change({ ...scope, company: !scope.company })} />Incluir a memória da empresa</label></div>
      {preview && <section className="task mem-form">
        <strong>Pré-visualização</strong>
        {preview.relay ? <span className="hint">{preview.relay}</span> : <div className="warn" role="alert">Sem relay utilizável. {relayHelp}</div>}
        {preview.future && <div className="warn" role="status">Também vais partilhar os projetos que criares no futuro.</div>}
        {preview.items.map(p => <div key={p.id}>
          <strong>{p.name}</strong> · A enviar: {p.sending} · Retidas: {p.held.length}
          {!!p.held.length && <ul>{p.held.map(n => <li key={n.name}>{n.name} — {n.reason}</li>)}</ul>}
        </div>)}
        <label className="field">Password opcional (mínimo de 12 caracteres)
          <input type="password" autoComplete="new-password" ref={password.ref} disabled={busy} placeholder="Deixa vazio para o hub gerar" />
        </label>
        {preview.relay && <span className="hint">Podes configurar o relay em Definições → Relay das memórias.</span>}
      </section>}
      <div className="plan-bar">
        <button className="secondary" disabled={busy} onClick={close}>Cancelar</button>
        {preview?.relay ? <button disabled={busy || !name.trim()} onClick={create}>Criar</button>
          : <button disabled={busy || !(scope.all || scope.company || scope.projects.length)} onClick={check}>Pré-visualizar</button>}
      </div>
    </div>}
    <div hidden={!created}>
      <div className="task mem-form">
        {created?.warning && <div className="warn" role="alert">{created.warning}</div>}
        <strong>Guarda o link e a password agora. Não voltam a ser mostrados.</strong>
        <label className="field">Link<input readOnly autoComplete="off" ref={linkOut.ref} /></label>
        <div className="plan-bar"><button className="secondary" disabled={busy} onClick={() => copy(linkOut.read())}>Copiar link</button></div>
        <label className="field">Password<input readOnly autoComplete="off" ref={passwordOut.ref} /></label>
        <div className="plan-bar">
          <button className="secondary" disabled={busy} onClick={() => copy(passwordOut.read())}>Copiar password</button>
          <button disabled={busy} onClick={close}>Fechar</button>
        </div>
      </div>
    </div>
  </>;
}

type ExternalProject = Named & {
  notes: number;
  local?: string;
  suggest?: string;
  mirrored?: boolean;
  pending?: boolean;
  gone?: boolean;
};
type Probe = Named & { relay: string; projects: ExternalProject[]; own?: boolean; added?: string };
type Links = Record<string, string[]>;
type ExternalState =
  | { state: 'current'; checked?: string }
  | { state: 'stale'; stale_at: string; reason: string }
  | { state: 'frozen'; frozen_at: string; reason: 'revoked' | 'bad_token' };
type External = Probe & ExternalState & {
  alias: string;
  links: Links;
  error?: string;
};
export type ExternalSource = ExternalState & { id: string; alias: string; local: string };

function externalState(e: ExternalState) {
  if (e.state === 'frozen') {
    const label = e.reason === 'revoked' ? 'Revogada em ' : 'Sem acesso desde ';
    return label + date(e.frozen_at) + ' · cópia congelada';
  }
  if (e.state === 'stale') return 'Desatualizada desde ' + time(e.stale_at);
  return 'Em dia' + (e.checked ? ', verificada às ' + time(e.checked) : '');
}

const allProjects = { id: '*', name: 'Todos os meus projetos' };

function canLink(p: ExternalProject, frozen: boolean) {
  return frozen ? !!p.mirrored : !p.gone;
}

// Id da memória → id externo → rótulo, para identificar a escolha mesmo
// que a memória desapareça antes de se criar o projeto.
export type ExternalPicks = Record<string, Record<string, string>>;

export function ProjectExternalPicker({ client, picks, onChange, fail }: {
  client: AgentClient; picks: ExternalPicks; onChange: (picks: ExternalPicks) => void; fail: (e: unknown) => void;
}) {
  const [list, setList] = useState<External[]>([]);
  useEffect(() => {
    let active = true;
    client.call<External[]>('memory.ext.list')
      .then(items => { if (active) setList(items); })
      .catch(err => { if (active) fail(err); });
    return () => { active = false; };
  }, [client, fail]);

  function change(id: string, project: string, label: string, checked: boolean) {
    const next = { ...picks, [id]: { ...picks[id] } };
    if (checked) next[id][project] = label;
    else delete next[id][project];
    if (!Object.keys(next[id]).length) delete next[id];
    onChange(next);
  }

  const options = list.flatMap(e => e.projects
    .filter(p => p.mirrored && p.local && canLink(p, e.state === 'frozen'))
    .map(p => {
      const all = e.links[allProjects.id]?.includes(p.id) ?? false;
      const label = e.alias + '/' + p.local;
      return <label key={e.id + '/' + p.id}>
        <input type="checkbox" disabled={all} checked={all || !!picks[e.id]?.[p.id]}
          onChange={event => change(e.id, p.id, label, event.target.checked)} />
        {label}{all && ' (todos os projetos)'}
      </label>;
    }));
  if (!options.length) return null;
  return <div className="mem-pick" onMouseDown={e => e.preventDefault()}>
    <span className="muted">Ler memória externa de:</span>
    {options}
  </div>;
}

export async function createProjectWithMemory(client: AgentClient, name: string, own: string[], picks: ExternalPicks,
  created: (project: Project) => void) {
  const project = await client.call<Project>('project.create', { name, memory_from: own.length ? own : undefined });
  created(project);

  const failures: string[] = [];
  for (const [id, selected] of Object.entries(picks)) {
    let ids = Object.keys(selected);
    try {
      // setLinks substitui o de-para inteiro. Reler antes de cada escrita,
      // pois a anterior pode ter esperado por uma sincronização.
      const list = await client.call<External[]>('memory.ext.list');
      const memory = list.find(e => e.id === id);
      if (!memory) throw new Error('a memória externa já não existe');
      const current = memory.links[project.id] ?? [];
      ids = ids.filter(pid => !memory.links[allProjects.id]?.includes(pid) && !current.includes(pid));
      if (!ids.length) continue;
      const links = { ...memory.links, [project.id]: [...current, ...ids] };
      // Os projetos na cópia já têm nome local fixo.
      await client.call('memory.ext.setLinks', { id, links, names: {} });
    } catch (err) {
      failures.push(ids.map(pid => selected[pid]).join(', ') + ' — ' + (err instanceof Error ? err.message : String(err)));
    }
  }
  if (failures.length) {
    return `Projeto «${project.name}» criado. Falha ao ligar ${failures.join(' · ')}. Podes ligar em Memória → Memória externa → «Mudar ligações».`;
  }
}

function projectLabel(p: ExternalProject) {
  return [p.name || p.id, p.local, p.pending && (p.mirrored ? 'atualização por descarregar' : 'por descarregar'), p.gone && 'já não é partilhado'].filter(Boolean).join(' · ');
}

// O mesmo leitor na lista e na procura. O texto de terceiros fica em texto simples.
export function ExternalNote({ client, source, project, note }: {
  client: AgentClient; source: ExternalSource; project: string; note: MemNote;
}) {
  const [open, setOpen] = useState<MemNote & { external?: ExternalSource }>();
  const { busy, run, status } = useRequest();
  const origin = open?.external ?? source;
  const label = origin.alias + '/' + origin.local;
  function toggleNote() {
    if (open) return setOpen(undefined);
    void run(async () => {
      setOpen(await client.call<MemNote & { external?: ExternalSource }>('memory.ext.read', { id: source.id, project, name: note.name }));
    });
  }
  return <div className="task">
    <div className="task-meta">
      <span className="task-id">{note.name}</span>
      <span className="state">{label}</span>
      <span className="muted">{externalState(origin)} · Só de leitura</span>
      <span className="spacer" />
      <button className="link" disabled={busy} aria-expanded={!!open}
        aria-label={`${open ? 'Fechar' : 'Abrir'} ${note.name} de ${label}`} onClick={toggleNote}>
        {open ? 'fechar' : 'abrir'}
      </button>
    </div>
    <div className="task-note">{open?.description ?? note.description}</div>
    {status}
    {open && <div className="mem-body task-note">{open.body}</div>}
  </div>;
}

function ExternalNotes({ client, memory, project }: { client: AgentClient; memory: External; project: ExternalProject }) {
  const [notes, setNotes] = useState<MemNote[]>();
  const { busy, run, status } = useRequest();
  const source = { ...memory, local: project.local ?? project.id };
  function toggleList() {
    if (notes) return setNotes(undefined);
    void run(async () => {
      setNotes(await client.call<MemNote[]>('memory.ext.notes', { id: memory.id, project: project.id }));
    });
  }
  return <div>
    <button className="link" disabled={busy} aria-expanded={!!notes} onClick={toggleList}>
      {notes ? 'Fechar notas' : 'Ver notas'} de {source.alias}/{source.local}
    </button>
    {status}
    {notes?.length === 0 && <p className="hint">Ainda não há notas aqui.</p>}
    {notes && <div className="tasks">
      {notes.map(note => <ExternalNote key={note.name} client={client} source={source} project={project.id} note={note} />)}
    </div>}
  </div>;
}

export function ExternalMemory({ client, projects }: Props) {
  const [list, setList] = useState<External[]>();
  const [editing, setEditing] = useState<External | 'new'>();
  const { busy, run, status } = useRequest();

  const load = useCallback(() => run(async () => {
    setList(await client.call<External[]>('memory.ext.list'));
  }), [client, run]);
  useEffect(() => { void load(); }, [load]);

  function update(memory: External) {
    setList(prev => prev?.some(e => e.id === memory.id)
      ? prev.map(e => e.id === memory.id ? memory : e)
      : [memory, ...(prev ?? [])]);
    setEditing(undefined);
  }

  function remove({ id, alias }: External) {
    if (!window.confirm(`Remover «${alias}»? O hub apaga a cópia local e as ligações aos teus projetos.`)) return;
    void run(async () => {
      await client.call('memory.ext.remove', { id });
      setList(prev => prev?.filter(e => e.id !== id));
    });
  }

  const mine = [allProjects, ...projects];
  return <>
    <div className="plan-head">
      <h2>Memória externa</h2>
      {!editing && <div className="plan-bar">
        <button className="secondary" disabled={busy} onClick={load}>Atualizar lista</button>
        <button disabled={busy} onClick={() => setEditing('new')}>Adicionar memória</button>
      </div>}
    </div>
    <div className="hint">As conversas dos projetos ligados leem estas notas. Depois de as ler, o que a conversa quiser gravar vai para «Por rever», salvo se for aceite automaticamente. Consultar ou procurar notas no painel não marca nenhuma conversa.</div>
    {editing ? <ExternalForm client={client} projects={mine} initial={editing === 'new' ? undefined : editing}
      cancel={() => setEditing(undefined)} save={update} /> : <>
      {status}
      {list?.length === 0 && <p className="hint">Ainda não há memórias externas nesta instância.</p>}
      {list?.map(e => <section key={e.id} className="task mem-form">
        <strong>{e.alias} · {e.name}</strong>
        <div className="hint">{e.relay}</div>
        <div>{externalState(e)}</div>
        {e.error && <div className="warn" role="alert">{e.error}</div>}
        {Object.keys(e.links).length === 0 && <span className="hint">Sem projetos ligados.</span>}
        {Object.entries(e.links).map(([id, ids]) => <div key={id} className="mem-body">
          {mine.find(p => p.id === id)?.name ?? 'Projeto apagado'} → {ids.map(pid => {
            const p = e.projects.find(p => p.id === pid);
            return p ? projectLabel(p) : pid;
          }).join(', ')}
        </div>)}
        <div className="plan-bar">
          {(e.state !== 'frozen' || e.reason !== 'revoked') && <button className="secondary" disabled={busy}
            onClick={() => run(async () => update(await client.call<External>('memory.ext.sync', { id: e.id })))}>
            {e.state === 'frozen' ? 'Verificar de novo' : 'Atualizar agora'}
          </button>}
          <button className="secondary" disabled={busy} onClick={() => setEditing(e)}>Mudar ligações</button>
          <button className="danger" disabled={busy} onClick={() => remove(e)}>Remover</button>
        </div>
        {!busy && e.projects.filter(p => p.mirrored).map(p =>
          <ExternalNotes key={p.id} client={client} memory={e} project={p} />
        )}
      </section>)}
    </>}
  </>;
}

const aliasPattern = /^[a-z0-9][a-z0-9-]{0,31}$/;

function ExternalForm({ client, projects, initial, cancel, save }: {
  client: AgentClient;
  projects: Named[];
  initial?: External;
  cancel: () => void;
  save: (e: External) => void;
}) {
  const link = useSecret();
  const password = useSecret();
  const [probe, setProbe] = useState<Probe>();
  const [alias, setAlias] = useState('');
  const [links, setLinks] = useState<Links>(initial?.links ?? {});
  const [names, setNames] = useState<Record<string, string>>({});
  const { busy, run, status } = useRequest();
  const source = initial ?? probe;
  const frozen = initial?.state === 'frozen';
  const blocked = source?.own || source?.added;

  function credentials() {
    return { link: link.read().trim(), password: password.read() };
  }

  function check() {
    setProbe(undefined);
    setNames({});
    setLinks({});
    void run(async () => setProbe(await client.call<Probe>('memory.ext.probe', credentials())));
  }

  function change(mine: string, id: string) {
    const next = { ...links, [mine]: toggle(links[mine] ?? [], id) };
    if (!next[mine].length) delete next[mine];
    setLinks(next);
  }

  function localName(p: ExternalProject) {
    if (p.local) return p.local;
    return Object.hasOwn(names, p.id) ? names[p.id] : p.suggest ?? '';
  }

  function submit() {
    if (!source || blocked) return;
    const local = Object.fromEntries(source.projects.filter(p => !p.local && p.suggest).map(p => [p.id, localName(p)]));
    void run(async () => {
      const result = initial
        ? await client.call<External>('memory.ext.setLinks', { id: initial.id, names: local, links })
        : await client.call<External>('memory.ext.add', { ...credentials(), alias, names: local, links });
      save(result);
    });
  }

  // Permitir desligar também projetos que entretanto desapareceram.
  const rows = [...projects];
  for (const id of Object.keys(links)) {
    if (!projects.some(p => p.id === id)) rows.push({ id, name: 'Projeto apagado' });
  }

  return <div className="mem-form">
    {!initial && <>
      <label className="field">Link da memória
        <input ref={link.ref} type="password" autoComplete="off" disabled={busy} onChange={() => setProbe(undefined)} />
      </label>
      <label className="field">Password
        <input ref={password.ref} type="password" autoComplete="off" disabled={busy} onChange={() => setProbe(undefined)} />
      </label>
      <div className="plan-bar"><button disabled={busy} onClick={check}>Ver</button></div>
    </>}
    {source && <>
      <strong>{initial && initial.alias + ' · '}{source.name}</strong>
      <span className="hint">{source.relay}</span>
      {blocked ? <div className="warn" role="alert">
        {source.own ? 'Esta memória pertence à própria instância.' : `Já adicionaste esta memória como «${source.added}».`}
      </div> : <>
        {!initial && <label className="field">Alias
          <input disabled={busy} value={alias} maxLength={32} placeholder="ex.: equipa-1" onChange={e => setAlias(e.target.value)} />
        </label>}
        {!initial && <div className="hint">Usa minúsculas, algarismos e hífenes (até 32). Começa por uma letra ou um algarismo. O hub só guarda os nomes dos projetos ligados. Depois ficam fixos.</div>}
        {frozen && <div className="warn">Cópia congelada. Só podes ligar projetos que já estão na cópia ou desligar projetos.</div>}
        <div className="mem-form-row">
          {source.projects.map(p => initial
            ? <div className="task" key={p.id}>{projectLabel(p)}{!p.local && p.suggest && ' · ' + p.suggest}</div>
            : p.local || p.id === 'empresa'
            ? <label key={p.id} className="field">{p.name || p.id} · Nome local (fixo)
              <input disabled readOnly value={p.local || p.suggest || p.id} />
            </label>
            : <label key={p.id} className="field">{p.name} ({p.notes}) · Nome local
              <input disabled={busy} maxLength={32} value={localName(p)}
                onChange={e => setNames({ ...names, [p.id]: e.target.value })} />
            </label>)}
        </div>
        {!source.projects.length && <span className="hint">Esta memória não tem projetos.</span>}
        {!!source.projects.length && <strong>Que projetos externos queres ligar a cada projeto teu?</strong>}
        {!!source.projects.length && rows.map(row => <div key={row.id} className="task">
          <strong>{row.name}</strong>
          <div className="mem-pick">
            {source.projects.map(p => {
              const checked = links[row.id]?.includes(p.id) ?? false;
              const unavailable = !canLink(p, frozen) || !projects.some(x => x.id === row.id);
              return <label key={p.id}>
                <input type="checkbox" checked={checked} disabled={busy || (!checked && unavailable)}
                  onChange={() => change(row.id, p.id)} />
                {p.name || p.id}{localName(p) && ' · ' + localName(p)}{unavailable && ' (indisponível)'}
              </label>;
            })}
          </div>
        </div>)}
      </>}
    </>}
    {status}
    <div className="plan-bar">
      <button className="secondary" disabled={busy} onClick={cancel}>Cancelar</button>
      {source && !blocked && <button disabled={busy || (!initial && !aliasPattern.test(alias))} onClick={submit}>
        {initial ? 'Guardar ligações' : 'Adicionar'}
      </button>}
    </div>
  </div>;
}
