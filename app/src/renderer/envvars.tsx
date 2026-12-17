// Definições → Variáveis de ambiente: as desta máquina (a do COMPILOT), com as
// que a memória refere. Os valores ficam no processo principal: aqui só se veem
// com «mostrar» ou ao editar. Ao hub só vão os nomes.
import { useCallback, useEffect, useMemo, useState } from 'react';
import type { CompilotApi, EnvVar } from '../shared';
import type { AgentClient, Project } from './agent';

interface EnvRef {
  project?: string;
  note: string;
  description: string;
}
interface EnvRefs {
  refs: Record<string, EnvRef[]>;
  missing: Record<string, EnvRef[]>;
}

/** Variáveis que mudam o comportamento de todos os programas: aviso antes de mexer. */
const SENSITIVE = new Set(['PATH', 'PATHEXT', 'TEMP', 'TMP', 'USERPROFILE', 'APPDATA', 'LOCALAPPDATA', 'HOME', 'COMSPEC', 'PSMODULEPATH', 'ONEDRIVE']);
const key = (v: { scope: string; name: string }) => v.scope + ':' + v.name;

export function EnvView(props: { api: CompilotApi; client: AgentClient | null; connected: boolean; projects: Project[]; onRestartAgent: () => void }) {
  const { api } = props;
  const [vars, setVars] = useState<EnvVar[] | null>(null);
  const [refs, setRefs] = useState<EnvRefs | null>(null);
  const [error, setError] = useState('');
  const [filter, setFilter] = useState('');
  const [onlyMemory, setOnlyMemory] = useState(false);
  const [shown, setShown] = useState<Record<string, string>>({}); // valores à vista
  const [open, setOpen] = useState<string | null>(null); // variável com as notas abertas
  const [edit, setEdit] = useState<{ name: string; value: string; isNew: boolean } | null>(null);
  const [confirmDel, setConfirmDel] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [changed, setChanged] = useState(false); // houve mudanças: o agent só as vê ao reiniciar

  const load = useCallback(async () => {
    setError('');
    try {
      const v = await api.envList();
      setVars(v);
      if (props.client && props.connected) {
        const r = await props.client.call<EnvRefs>('memory.envrefs', { names: [...new Set(v.map((x) => x.name))] }).catch(() => null);
        setRefs(r);
      } else setRefs(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [api, props.client, props.connected]);
  useEffect(() => void load(), [load]);

  const projectName = (id?: string) => (id ? props.projects.find((p) => p.id === id)?.name ?? id : 'Empresa');
  const notesOf = (name: string) => refs?.refs[name] ?? [];
  const list = useMemo(() => {
    const f = filter.trim().toLowerCase();
    return (vars ?? []).filter((v) => (!f || v.name.toLowerCase().includes(f)) && (!onlyMemory || notesOf(v.name).length > 0));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [vars, refs, filter, onlyMemory]);
  const inMemory = (vars ?? []).filter((v) => notesOf(v.name).length > 0).length;
  const missing = Object.entries(refs?.missing ?? {}).sort(([a], [b]) => a.localeCompare(b));

  async function toggleShow(v: EnvVar) {
    const k = key(v);
    if (k in shown) {
      const { [k]: _, ...rest } = shown;
      setShown(rest);
      return;
    }
    try {
      const value = await api.envReveal(v.scope, v.name);
      setShown((s) => ({ ...s, [k]: value }));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function startEdit(v: EnvVar) {
    try {
      setEdit({ name: v.name, value: await api.envReveal(v.scope, v.name), isNew: false });
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function save() {
    if (!edit) return;
    setBusy(true);
    setError('');
    try {
      await api.envSet(edit.name.trim(), edit.value);
      setEdit(null);
      setShown({});
      setChanged(true);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function remove(name: string) {
    setBusy(true);
    setError('');
    try {
      await api.envDelete(name);
      setConfirmDel(null);
      setShown({});
      setChanged(true);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  const notesList = (rs: EnvRef[]) => (
    <ul className="env-notes">
      {rs.map((r) => (
        <li key={(r.project ?? '') + '/' + r.note}>
          <span className="muted">{projectName(r.project)}</span> · <strong>{r.note}</strong> — {r.description}
        </li>
      ))}
    </ul>
  );

  const editor = edit && (
    <div className="env-edit">
      <label>
        Nome
        <input value={edit.name} onChange={(e) => setEdit({ ...edit, name: e.target.value })} disabled={!edit.isNew} spellCheck={false} autoFocus={edit.isNew} placeholder="ex.: ADO_PAT" />
      </label>
      <label>
        Valor
        <textarea value={edit.value} onChange={(e) => setEdit({ ...edit, value: e.target.value })} rows={3} spellCheck={false} autoFocus={!edit.isNew} />
      </label>
      {SENSITIVE.has(edit.name.trim().toUpperCase()) && <p className="warn">Esta variável muda o comportamento de todos os programas desta máquina. Confirma o valor antes de guardar.</p>}
      <div className="env-edit-actions">
        <button type="button" className="secondary" onClick={() => setEdit(null)} disabled={busy}>
          Cancelar
        </button>
        <button type="button" onClick={() => void save()} disabled={busy || !edit.name.trim()}>
          {busy ? 'A guardar…' : 'Guardar'}
        </button>
      </div>
    </div>
  );

  return (
    <div className="settings-module env-view">
      <h2>Variáveis de ambiente</h2>
      <p className="hint">
        As desta máquina. As do utilizador editam-se aqui; as do sistema só se leem (mudá-las exige administrador). Os valores só aparecem com «mostrar»; ao hub só vão os nomes, para saber que notas da memória os referem.
      </p>
      <div className="env-bar">
        <input value={filter} onChange={(e) => setFilter(e.target.value)} placeholder="Procurar pelo nome" spellCheck={false} />
        <label className="check">
          <input type="checkbox" checked={onlyMemory} onChange={(e) => setOnlyMemory(e.target.checked)} disabled={!refs} />
          Só as da memória{refs ? ` (${inMemory})` : ''}
        </label>
        <div className="spacer" />
        <button type="button" className="secondary" onClick={() => void load()} disabled={busy}>
          Recarregar
        </button>
        <button type="button" onClick={() => setEdit({ name: '', value: '', isNew: true })} disabled={busy}>
          Nova variável
        </button>
      </div>
      {!props.connected && <p className="hint">Sem ligação ao hub: não se sabe que variáveis a memória refere.</p>}
      {changed && (
        <p className="env-note">
          Os programas abertos a partir de agora veem as mudanças. O agent do COMPILOT, que corre os comandos do Claude e do Codex nesta máquina, só as vê depois de reiniciar.{' '}
          <button type="button" className="link" onClick={props.onRestartAgent}>
            Reiniciar o agent
          </button>
        </p>
      )}
      {error && <p className="warn">{error}</p>}
      {edit?.isNew && editor}

      {missing.length > 0 && (
        <div className="env-missing">
          <h3>Referidas na memória, mas não existem nesta máquina</h3>
          {missing.map(([name, rs]) => (
            <div key={name} className="env-missing-row">
              <div>
                <code>{name}</code>
                {notesList(rs)}
              </div>
              <button type="button" className="secondary" onClick={() => setEdit({ name, value: '', isNew: true })} disabled={busy}>
                Criar
              </button>
            </div>
          ))}
        </div>
      )}

      <div className="env-table">
        {vars === null && !error && <p className="muted">A ler…</p>}
        {list.map((v) => {
          const k = key(v);
          const rs = notesOf(v.name);
          return (
            <div key={k} className="env-row-wrap">
              <div className="env-row">
                <code className="env-name" title={v.name}>
                  {v.name}
                </code>
                <span className={'env-scope ' + v.scope}>{v.scope === 'user' ? 'utilizador' : 'sistema'}</span>
                <span className="env-value">{k in shown ? <code>{shown[k] || '(vazio)'}</code> : <span className="muted">{'•'.repeat(Math.min(12, Math.max(4, v.length)))} {v.length} car.</span>}</span>
                {rs.length > 0 ? (
                  <button type="button" className="env-mem" onClick={() => setOpen(open === k ? null : k)}>
                    em {rs.length} nota{rs.length === 1 ? '' : 's'}
                  </button>
                ) : (
                  <span />
                )}
                <span className="env-actions">
                  <button type="button" className="link" onClick={() => void toggleShow(v)}>
                    {k in shown ? 'esconder' : 'mostrar'}
                  </button>
                  {v.scope === 'user' &&
                    (confirmDel === k ? (
                      <>
                        <span className="warn-inline">Apagar?</span>
                        <button type="button" className="link danger" onClick={() => void remove(v.name)} disabled={busy}>
                          sim
                        </button>
                        <button type="button" className="link" onClick={() => setConfirmDel(null)}>
                          não
                        </button>
                      </>
                    ) : (
                      <>
                        <button type="button" className="link" onClick={() => void startEdit(v)} disabled={busy}>
                          editar
                        </button>
                        <button type="button" className="link" onClick={() => setConfirmDel(k)} disabled={busy}>
                          apagar
                        </button>
                      </>
                    ))}
                </span>
              </div>
              {open === k && notesList(rs)}
              {edit && !edit.isNew && edit.name === v.name && v.scope === 'user' && editor}
            </div>
          );
        })}
        {vars !== null && list.length === 0 && <p className="muted">Nenhuma variável com esse filtro.</p>}
      </div>
    </div>
  );
}
