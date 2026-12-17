// Definições → Assessment: encontrar segredos guardados na memória e passá-los
// para variáveis de ambiente desta máquina (a do COMPILOT). Na memória fica só
// a referência à variável, e o segredo sai de todo o lado (histórico, lixo,
// propostas, resumos).
//
// Aplicar um achado: o hub dá o valor (pelo canal cifrado) → a variável é
// criada aqui → o hub troca o segredo pela referência. Se a variável não ficar
// criada, a memória não muda.
import { useCallback, useEffect, useState } from 'react';
import type { CompilotApi } from '../shared';
import type { AgentClient, CodexInfo, Project } from './agent';
import { EFFORTS, MODELS } from './chat';

interface Finding {
  id: string;
  project?: string;
  note: string;
  version: string;
  kind: string;
  masked: string;
  length: number;
  var: string;
  source: string;
  reason?: string;
  context: string;
  description: string;
  body: string;
}
interface ScanReply {
  findings: Finding[] | null;
  notes: number;
  engine?: string;
  model_error?: string;
}

type Engine = '' | 'claude' | 'codex';
interface Prefs {
  engine: Engine;
  claudeModel: string;
  claudeEffort: string;
  codexModel: string;
  codexEffort: string;
}
const PREFS_KEY = 'compilot.assessment';
const DEFAULT_PREFS: Prefs = { engine: 'claude', claudeModel: 'sonnet', claudeEffort: '', codexModel: '', codexEffort: '' };
function loadPrefs(): Prefs {
  try {
    return { ...DEFAULT_PREFS, ...JSON.parse(localStorage.getItem(PREFS_KEY) ?? '{}') };
  } catch {
    return DEFAULT_PREFS;
  }
}

const VAR_RE = /^[A-Z_][A-Z0-9_]{1,63}$/;
const KINDS: Record<string, string> = {
  password: 'password',
  'url-password': 'password num endereço',
  'github-token': 'token do GitHub',
  'azure-pat': 'PAT do Azure DevOps',
  'api-key': 'chave de API',
  'aws-key': 'chave da AWS',
  'slack-token': 'token do Slack',
  jwt: 'JWT',
  'private-key': 'chave privada',
  token: 'token',
  'connection-string': 'connection string',
};
const SOURCES: Record<string, string> = { rules: 'regras', claude: 'Claude', codex: 'Codex' };
const sourceLabel = (s: string) => s.split('+').map((x) => SOURCES[x] ?? x).join(' + ');

export function AssessmentView(props: { api: CompilotApi; client: AgentClient | null; connected: boolean; projects: Project[]; codex: CodexInfo | null; onRestartAgent: () => void }) {
  const { api, client } = props;
  const [prefs, setPrefs] = useState<Prefs>(loadPrefs);
  const [scan, setScan] = useState<Omit<ScanReply, 'findings'> | null>(null);
  const [findings, setFindings] = useState<Finding[] | null>(null);
  const [vars, setVars] = useState<Record<string, string>>({}); // id → nome editado
  const [bodies, setBodies] = useState<Record<string, string>>({}); // id → corpo editado
  const [open, setOpen] = useState<string | null>(null);
  const [ignored, setIgnored] = useState<Set<string>>(new Set());
  const [busy, setBusy] = useState<string>(''); // o que está a correr
  const [error, setError] = useState('');
  const [done, setDone] = useState<string[]>([]);

  const savePrefs = (p: Prefs) => {
    setPrefs(p);
    localStorage.setItem(PREFS_KEY, JSON.stringify(p));
  };
  const projectName = (id?: string) => (id ? props.projects.find((p) => p.id === id)?.name ?? id : 'Empresa');
  const codexModels = props.codex?.models ?? [];
  const codexModel = codexModels.find((m) => m.slug === (prefs.codexModel || props.codex?.default));

  // Achados de uma procura anterior (o hub guarda-os até à próxima).
  const refresh = useCallback(async () => {
    if (!client || !props.connected) return;
    const r = await client.call<{ findings: Finding[] }>('memory.secrets.list');
    setFindings(r.findings ?? []);
  }, [client, props.connected]);
  useEffect(() => {
    refresh().catch(() => setFindings(null));
  }, [refresh]);

  async function run(what: string, fn: () => Promise<void>) {
    setBusy(what);
    setError('');
    try {
      await fn();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy('');
    }
  }

  const search = () =>
    run('scan', async () => {
      if (!client) return;
      const e = prefs.engine;
      const r = await client.call<ScanReply>('memory.secrets.scan', {
        engine: e,
        model: e === 'claude' ? prefs.claudeModel : e === 'codex' ? prefs.codexModel : '',
        effort: e === 'claude' ? prefs.claudeEffort : e === 'codex' ? prefs.codexEffort : '',
      });
      const { findings: fs, ...rest } = r;
      setScan(rest);
      setFindings(fs ?? []);
      setVars({});
      setBodies({});
      setIgnored(new Set());
      setDone([]);
      setOpen(null);
    });

  /** Aplica um achado; devolve false se parou com erro. */
  async function applyOne(f: Finding): Promise<boolean> {
    if (!client) return false;
    const name = (vars[f.id] ?? f.var).trim();
    if (!VAR_RE.test(name)) throw new Error(`«${name}»: o nome da variável só leva maiúsculas, dígitos e _ (até 64).`);
    const { value } = await client.call<{ value: string }>('memory.secrets.take', { id: f.id });
    // Uma variável com o mesmo nome e outro valor não se apaga sem querer.
    const existing = await api.envReveal('user', name).catch(() => null);
    if (existing !== null && existing !== value) throw new Error(`A variável ${name} já existe com outro valor. Escolhe outro nome para o segredo da nota ${f.note}.`);
    if (existing === null) await api.envSet(name, value);
    const params: Record<string, unknown> = { id: f.id, var: name };
    if (f.id in bodies) params.body = bodies[f.id];
    await client.call('memory.secrets.apply', params);
    setDone((d) => [...d, `${f.note} → ${name}`]);
    return true;
  }

  const apply = (f: Finding) =>
    run(f.id, async () => {
      try {
        await applyOne(f);
      } finally {
        await refresh();
      }
    });

  const applyAll = () =>
    run('all', async () => {
      try {
        // Um de cada vez, com a lista refeita entre cada um: aplicar um resolve
        // os outros achados do mesmo segredo e muda as notas.
        for (;;) {
          const r = await client!.call<{ findings: Finding[] }>('memory.secrets.list');
          const next = (r.findings ?? []).find((x) => !ignored.has(x.id));
          if (!next) break;
          await applyOne(next);
        }
      } finally {
        await refresh();
      }
    });

  if (!props.connected || !client) return <div className="settings-module"><h2>Assessment</h2><p className="hint">Liga-te ao hub para procurar segredos na memória.</p></div>;

  const visible = (findings ?? []).filter((f) => !ignored.has(f.id));
  const engineHint =
    prefs.engine === ''
      ? 'Só as regras: encontram tokens, chaves e «password: …». Rápido e sem gastar a conta, mas não vê um segredo escrito em texto corrido.'
      : prefs.engine === 'claude'
        ? 'As regras e uma leitura pelo Claude, que vê também segredos escritos em texto corrido. Se o Claude falhar (limite, erro) e o hub tiver o Codex, lê o Codex.'
        : 'As regras e uma leitura pelo Codex.';

  return (
    <div className="settings-module env-view sec-view">
      <h2>Assessment</h2>
      <p className="hint">
        Procura segredos (passwords, tokens, chaves) guardados nas notas da memória desta empresa. Ao aplicar, o segredo passa para uma variável de ambiente desta máquina e a nota fica só com o nome da variável; o segredo sai também do histórico, do lixo, das propostas e dos resumos. É o passo a
        dar antes de partilhar a memória com alguém.
      </p>

      <div className="sec-engine">
        <label>
          Quem lê
          <select value={prefs.engine} onChange={(e) => savePrefs({ ...prefs, engine: e.target.value as Engine })} disabled={!!busy}>
            <option value="">só as regras</option>
            <option value="claude">regras + Claude</option>
            <option value="codex" disabled={!props.codex}>
              regras + Codex{props.codex ? '' : ' (o hub não tem o Codex)'}
            </option>
          </select>
        </label>
        {prefs.engine === 'claude' && (
          <>
            <label>
              Modelo
              <select value={prefs.claudeModel} onChange={(e) => savePrefs({ ...prefs, claudeModel: e.target.value })} disabled={!!busy}>
                {MODELS.map((m) => (
                  <option key={m} value={m}>
                    {m}
                  </option>
                ))}
              </select>
            </label>
            <label>
              Esforço
              <select value={prefs.claudeEffort} onChange={(e) => savePrefs({ ...prefs, claudeEffort: e.target.value })} disabled={!!busy}>
                <option value="">o da memória automática</option>
                {EFFORTS.map((m) => (
                  <option key={m} value={m}>
                    {m}
                  </option>
                ))}
              </select>
            </label>
          </>
        )}
        {prefs.engine === 'codex' && (
          <>
            <label>
              Modelo
              <select value={prefs.codexModel} onChange={(e) => savePrefs({ ...prefs, codexModel: e.target.value, codexEffort: '' })} disabled={!!busy}>
                <option value="">o da memória automática</option>
                {codexModels.map((m) => (
                  <option key={m.slug} value={m.slug}>
                    {m.slug}
                  </option>
                ))}
              </select>
            </label>
            <label>
              Esforço
              <select value={prefs.codexEffort} onChange={(e) => savePrefs({ ...prefs, codexEffort: e.target.value })} disabled={!!busy}>
                <option value="">o da memória automática</option>
                {(codexModel?.efforts ?? []).map((m) => (
                  <option key={m} value={m}>
                    {m}
                  </option>
                ))}
              </select>
            </label>
          </>
        )}
        <button type="button" onClick={() => void search()} disabled={!!busy}>
          {busy === 'scan' ? 'A procurar…' : 'Procurar segredos'}
        </button>
      </div>
      <p className="hint">{engineHint}</p>
      {busy === 'scan' && prefs.engine !== '' && <p className="hint">A leitura pelo modelo pode levar alguns minutos.</p>}

      {error && <p className="warn">{error}</p>}
      {scan?.model_error && (
        <p className="warn">
          A leitura pelo modelo falhou: {scan.model_error}. Os achados abaixo são só os das regras.
        </p>
      )}
      {done.length > 0 && (
        <div className="env-note">
          Passados para variáveis de ambiente: {done.join(', ')}. O agent do COMPILOT só vê variáveis novas depois de reiniciar.{' '}
          <button type="button" className="link" onClick={props.onRestartAgent}>
            Reiniciar o agent
          </button>
        </div>
      )}

      {scan && (
        <p className="muted">
          {scan.notes} nota{scan.notes === 1 ? '' : 's'} lida{scan.notes === 1 ? '' : 's'}
          {scan.engine ? ` (regras + ${SOURCES[scan.engine] ?? scan.engine})` : ' (só regras)'}.
        </p>
      )}
      {findings !== null && visible.length === 0 && (scan || findings.length > 0 || ignored.size > 0) && <p className="sec-clean">Nenhum segredo por tratar.</p>}

      {visible.length > 0 && (
        <>
          <div className="env-bar">
            <strong>
              {visible.length} segredo{visible.length === 1 ? '' : 's'} encontrado{visible.length === 1 ? '' : 's'}
            </strong>
            <div className="spacer" />
            <button type="button" onClick={() => void applyAll()} disabled={!!busy}>
              {busy === 'all' ? 'A aplicar…' : 'Aplicar todos'}
            </button>
          </div>
          <div className="sec-list">
            {visible.map((f) => {
              const name = vars[f.id] ?? f.var;
              const bad = !VAR_RE.test(name.trim());
              return (
                <div key={f.id} className="sec-item">
                  <div className="sec-head">
                    <span className="muted">{projectName(f.project)}</span> · <strong>{f.note}</strong>
                    <span className="sec-kind">{KINDS[f.kind] ?? f.kind}</span>
                    <code className="sec-masked" title={`${f.length} caracteres`}>
                      {f.masked}
                    </code>
                    <span className="sec-source">{sourceLabel(f.source)}</span>
                  </div>
                  <div className="sec-context">
                    <code>{f.context}</code>
                  </div>
                  {f.reason && <p className="hint">{f.reason}</p>}
                  <div className="sec-actions">
                    <label>
                      Variável
                      <input value={name} onChange={(e) => setVars((v) => ({ ...v, [f.id]: e.target.value.toUpperCase() }))} spellCheck={false} className={bad ? 'invalid' : ''} disabled={!!busy} />
                    </label>
                    <button type="button" className="link" onClick={() => setOpen(open === f.id ? null : f.id)}>
                      {open === f.id ? 'esconder a nota nova' : 'ver a nota nova'}
                    </button>
                    <div className="spacer" />
                    <button type="button" className="secondary" onClick={() => setIgnored((s) => new Set(s).add(f.id))} disabled={!!busy}>
                      Ignorar
                    </button>
                    <button type="button" onClick={() => void apply(f)} disabled={!!busy || bad}>
                      {busy === f.id ? 'A aplicar…' : 'Aplicar'}
                    </button>
                  </div>
                  {open === f.id && (
                    <label className="sec-body">
                      Como a nota fica (podes editar)
                      <textarea
                        value={bodies[f.id] ?? f.body.split(`\`${f.var}\``).join(`\`${name}\``)}
                        onChange={(e) => setBodies((b) => ({ ...b, [f.id]: e.target.value }))}
                        rows={Math.min(14, Math.max(4, f.body.split('\n').length + 1))}
                        spellCheck={false}
                        disabled={!!busy}
                      />
                    </label>
                  )}
                </div>
              );
            })}
          </div>
        </>
      )}
    </div>
  );
}
