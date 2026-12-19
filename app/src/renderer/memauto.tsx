// Memória automática (fase 2): as definições por instância (na janela de
// Definições), o uso das contas do Claude e do Codex, e «Processar conversas
// anteriores» (no «Hoje» do módulo Memória). As definições vivem no hub.
import { useEffect, useState } from 'react';
import type { AccountUsage, AgentClient, BackfillEstimate, BackfillStatus, CodexInfo, ExtractConfig, ExtractInfo } from './agent';
import { EFFORTS, MODELS } from './chat';

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));

/** A sugestão (igual à omissão do hub): testada em conversas reais. */
export const SUGGESTED: Pick<ExtractConfig, 'claude_model' | 'claude_effort' | 'codex_model' | 'codex_effort' | 'past_claude_model' | 'past_claude_effort' | 'past_codex_model' | 'past_codex_effort'> = {
  claude_model: 'sonnet',
  claude_effort: 'medium',
  codex_model: 'gpt-6.2-sol',
  codex_effort: 'medium',
  past_claude_model: 'sonnet',
  past_claude_effort: 'low',
  past_codex_model: 'gpt-6.2-sol',
  past_codex_effort: 'low',
};

const ENGINES: {
  value: ExtractConfig['engine'];
  label: string;
  codex: boolean;
}[] = [
  { value: 'claude', label: 'Só o Claude', codex: false },
  { value: 'split', label: 'Cada motor as suas conversas', codex: true },
  { value: 'codex', label: 'Só o Codex', codex: true },
  {
    value: 'auto',
    label: 'O Claude; o Codex acima de N %',
    codex: true,
  },
];

export const engineName = (e?: string) => (e === 'codex' ? 'Codex' : e === 'claude' ? 'Claude' : (e ?? ''));

const WINDOWS: Record<string, string> = {
  seven_day: 'semana',
  five_hour: '5 h',
  seven_day_opus: 'semana, Opus',
  seven_day_sonnet: 'semana, Sonnet',
  seven_day_overage_included: 'semana, com o uso extra',
};

/** O nome de uma janela de uso em português; as que não se conhecem ficam legíveis (sem «_»). */
function windowLabel(name: string): string {
  const known = WINDOWS[name];
  if (known) return known;
  const min = /^(\d+)_min$/.exec(name);
  if (min) return `${min[1]} min`;
  return name.replace(/_/g, ' ');
}

function seenText(iso: string): { text: string; stale: boolean } {
  const d = new Date(iso);
  const stale = Date.now() - d.getTime() > 6 * 3600_000;
  const sameDay = d.toDateString() === new Date().toDateString();
  const t = sameDay
    ? d.toLocaleTimeString('pt-PT', { hour: '2-digit', minute: '2-digit' })
    : d.toLocaleString('pt-PT', {
        day: '2-digit',
        month: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
      });
  return { text: t, stale };
}

export function accountTitle(a: AccountUsage): string {
  const seen = seenText(a.seen);
  const windows = a.windows.map((w) => `${windowLabel(w.name)}: ${Math.round(w.used)}%` + (w.resets_at ? ` (renova ${new Date(w.resets_at).toLocaleString('pt-PT', { weekday: 'short', hour: '2-digit', minute: '2-digit' })})` : ''));
  return [...windows, `visto às ${seen.text}${seen.stale ? ' (velho)' : ''}`].join('\n');
}

/** O uso das contas: o último valor visto em cada motor (sem chamadas extra). */
export function AccountsBar(props: { accounts: AccountUsage[]; codex?: boolean }) {
  const byEngine = new Map(props.accounts.map((a) => [a.engine, a]));
  const engines = props.codex === false ? ['claude'] : ['claude', 'codex'];
  return (
    <div className="mem-accounts">
      {engines.map((e) => {
        const a = byEngine.get(e);
        if (!a)
          return (
            <span key={e} className="mem-account muted">
              {engineName(e)}: sem dados (ainda não foi usado desde que o hub arrancou)
            </span>
          );
        const seen = seenText(a.seen);
        const worst = Math.max(0, ...a.windows.map((w) => w.used));
        return (
          <span
            key={e}
            className={'mem-account' + (a.status === 'rejected' || worst >= 90 ? ' hot' : '')}
            title={accountTitle(a)}
          >
            <b>{engineName(e)}</b>
            {a.plan ? ` ${a.plan}` : ''}: {a.status === 'rejected' ? 'esgotada' : a.windows.map((w) => `${Math.round(w.used)}% (${windowLabel(w.name)})`).join(' · ') || '—'}
            <span className="muted">
              {' '}
              · visto às {seen.text}
              {seen.stale ? ' (velho)' : ''}
            </span>
          </span>
        );
      })}
    </div>
  );
}

function ModelPick(props: { engine: 'claude' | 'codex'; model?: string; effort?: string; codex: CodexInfo | null; inherit?: { model?: string; effort?: string }; disabled?: boolean; onChange: (model: string, effort: string) => void }) {
  const models = props.engine === 'claude' ? MODELS : (props.codex?.models ?? []).map((m) => m.slug);
  const shownModel = props.model || props.inherit?.model || '';
  const efforts = props.engine === 'claude' ? EFFORTS : (props.codex?.models.find((m) => m.slug === (shownModel || props.codex?.default))?.efforts ?? []);
  const omit = props.inherit ? 'como todos os dias' : props.engine === 'claude' ? 'o do Claude Code' : 'o do Codex';
  // Um modelo guardado que a lista já não tem continua a aparecer.
  const list = props.model && !models.includes(props.model) ? [...models, props.model] : models;
  return (
    <>
      <td>
        <select value={props.model ?? ''} disabled={props.disabled} onChange={(e) => props.onChange(e.target.value, props.effort ?? '')}>
          <option value="">{omit}</option>
          {list.map((m) => (
            <option key={m} value={m}>
              {m}
            </option>
          ))}
        </select>
      </td>
      <td>
        <select value={props.effort ?? ''} disabled={props.disabled} onChange={(e) => props.onChange(props.model ?? '', e.target.value)}>
          <option value="">{omit}</option>
          {(props.effort && !efforts.includes(props.effort) ? [...efforts, props.effort] : efforts).map((m) => (
            <option key={m} value={m}>
              {m}
            </option>
          ))}
        </select>
      </td>
    </>
  );
}

/**
 * Secção «Memória automática» da janela de Definições. Controlada: a janela
 * guarda-a no hub (memory.config.set) ao carregar em Guardar.
 */
export function MemoryAutoSettings(props: { info: ExtractInfo; value: ExtractConfig; external: boolean; codex: CodexInfo | null; onChange: (c: ExtractConfig) => void }) {
  const c = props.value;
  const set = (patch: Partial<ExtractConfig>) => props.onChange({ ...c, ...patch });
  const hasCodex = props.info.codex && !!props.codex;
  const usesCodex = c.engine !== 'claude';
  const off = !props.info.allowed;
  const connector = props.external && c.auto_accept_connector !== undefined;
  const extract = !off && c.auto_accept_extract !== undefined;
  const isSuggested = (Object.keys(SUGGESTED) as (keyof typeof SUGGESTED)[]).every((k) => (c[k] ?? '') === SUGGESTED[k]);
  return (
    <>
      <h3>Memória automática</h3>
      <p className="hint">
        Quando uma conversa fica parada 20 minutos, um modelo lê o que é novo e guarda o que ficou por guardar. Por omissão, só grava sozinho notas novas do projeto com confiança alta e citação confirmada na conversa. O resto vai para «Por rever». Vale para
        esta instância e é guardado no hub.
      </p>
      {off && <p className="warn">O hub não permite a memória automática: arranca o controller-hub com «--memory-extract».</p>}
      <div className="row even">
        <label className="check">
          <input type="checkbox" checked={c.enabled} disabled={off} onChange={(e) => set({ enabled: e.target.checked })} />
          Ligada nesta instância
        </label>
        <label>
          Leituras por dia (no máximo)
          <input
            type="number"
            min={0}
            max={500}
            value={c.daily}
            disabled={off}
            onChange={(e) =>
              set({
                daily: Math.max(0, Math.min(500, Number(e.target.value) || 0)),
              })
            }
          />
        </label>
      </div>
      <div className="row even">
        <label>
          Quem lê as conversas
          <select value={c.engine} disabled={off} onChange={(e) => set({ engine: e.target.value as ExtractConfig['engine'] })}>
            {ENGINES.filter((o) => hasCodex || !o.codex || o.value === c.engine).map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </select>
        </label>
        {c.engine === 'auto' ? (
          <label>
            N: uso do Claude (%)
            <input
              type="number"
              min={1}
              max={100}
              value={c.threshold}
              disabled={off}
              onChange={(e) =>
                set({
                  threshold: Math.max(1, Math.min(100, Number(e.target.value) || 90)),
                })
              }
            />
          </label>
        ) : (
          <span />
        )}
      </div>
      <table className="mem-models">
        <thead>
          <tr>
            <th />
            <th colSpan={2}>Todos os dias</th>
            <th colSpan={2}>Conversas anteriores</th>
          </tr>
        </thead>
        <tbody>
          {c.engine !== 'codex' && (
            <tr>
              <td>Claude</td>
              <ModelPick engine="claude" model={c.claude_model} effort={c.claude_effort} codex={props.codex} disabled={off} onChange={(m, e) => set({ claude_model: m, claude_effort: e })} />
              <ModelPick
                engine="claude"
                model={c.past_claude_model}
                effort={c.past_claude_effort}
                codex={props.codex}
                inherit={{ model: c.claude_model, effort: c.claude_effort }}
                disabled={off}
                onChange={(m, e) => set({ past_claude_model: m, past_claude_effort: e })}
              />
            </tr>
          )}
          {usesCodex && hasCodex && (
            <tr>
              <td>Codex</td>
              <ModelPick engine="codex" model={c.codex_model} effort={c.codex_effort} codex={props.codex} disabled={off} onChange={(m, e) => set({ codex_model: m, codex_effort: e })} />
              <ModelPick
                engine="codex"
                model={c.past_codex_model}
                effort={c.past_codex_effort}
                codex={props.codex}
                inherit={{ model: c.codex_model, effort: c.codex_effort }}
                disabled={off}
                onChange={(m, e) => set({ past_codex_model: m, past_codex_effort: e })}
              />
            </tr>
          )}
        </tbody>
      </table>
      <p className="hint">
        Sugestão: Sonnet · medium e gpt-6.2-sol · medium todos os dias; low nas conversas anteriores, que são muito texto. Testado em conversas reais: as mesmas notas e citações, sem gastar mais conta. «Pedir correção»
        usa o modelo de todos os dias.{' '}
        {!isSuggested && (
          <button type="button" className="link" disabled={off} onClick={() => set(SUGGESTED)}>
            usar a sugestão
          </button>
        )}
      </p>
      <AccountsBar accounts={props.info.accounts} codex={hasCodex} />
      {(connector || extract) && (
        <>
          <h3>Aprovação automática</h3>
          <p className="warn">Texto de terceiros ou conclusões do modelo podem entrar na memória sem tu veres. As alterações ficam no histórico e podes desfazê-las em «Hoje».</p>
          {connector && (
            <label className="check">
              <input type="checkbox" checked={c.auto_accept_connector} onChange={(e) => set({ auto_accept_connector: e.target.checked })} />
              Aceitar sozinho o que vem de conversas que leram memória externa
            </label>
          )}
          {extract && (
            <label className="check">
              <input type="checkbox" checked={c.auto_accept_extract} onChange={(e) => set({ auto_accept_extract: e.target.checked })} />
              Aceitar sozinho o que a memória automática propõe
            </label>
          )}
          <p className="hint">Possíveis segredos, propostas de convidados sem permissão para corrigir a memória e conflitos continuam em «Por rever».</p>
        </>
      )}
    </>
  );
}

/** «Processar conversas anteriores»: estimativa, confirmar, progresso e parar. */
export function BackfillPanel(props: { client: AgentClient; autoAccept?: boolean; onChange?: () => void }) {
  const [status, setStatus] = useState<BackfillStatus | null>(null);
  const [est, setEst] = useState<BackfillEstimate | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    let stop = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const poll = () =>
      props.client
        .call<BackfillStatus>('memory.backfill.status')
        .then((s) => {
          if (stop) return;
          setStatus((prev) => {
            if (prev?.running && !s.running) props.onChange?.();
            return s;
          });
          if (s.running) timer = setTimeout(poll, 3000);
        })
        .catch(() => {});
    void poll();
    return () => {
      stop = true;
      if (timer) clearTimeout(timer);
    };
  }, [props.client, status?.running]);

  async function run(fn: () => Promise<void>) {
    setBusy(true);
    setError('');
    try {
      await fn();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  }

  const s = status;
  const mine = s?.instance; // só o desta instância vem com o código
  if (s?.running && !mine) return <div className="plan-bar mem-backfill">Outra instância está a processar as conversas anteriores dela.</div>;
  if (s?.running)
    return (
      <div className="plan-bar mem-backfill">
        <div className="mem-progress">
          <div
            style={{
              width: `${s.chunks ? Math.round((100 * s.chunks_done) / s.chunks) : 0}%`,
            }}
          />
        </div>
        <span>
          Conversas anteriores: {s.chunks_done} de {s.chunks} bocado
          {s.chunks === 1 ? '' : 's'} · {s.done} de {s.conversations} conversa
          {s.conversations === 1 ? '' : 's'}
          {s.current ? ` · a ler «${s.current}»` : ''}
          {s.waiting ? ' · à espera (o hub está a ser usado)' : ''}
        </span>
        <span className="spacer" />
        <button className="secondary" disabled={busy} onClick={() => void run(async () => setStatus(await props.client.call<BackfillStatus>('memory.backfill.stop')))}>
          Parar
        </button>
      </div>
    );
  return (
    <div className="mem-backfill-box">
      {!est ? (
        <div className="plan-bar mem-backfill">
          <span className="muted">
            {s?.finished && mine
              ? s.error
                ? `As conversas anteriores pararam com um erro: ${s.error}`
                : s.stopped
                  ? `Parado a meio (${s.chunks_done} de ${s.chunks} bocados). Começar de novo continua onde ficou.`
                  : `Conversas anteriores lidas: ${s.chunks_done} bocado${s.chunks_done === 1 ? '' : 's'} em ${s.conversations} conversa${s.conversations === 1 ? '' : 's'}. Consulta o histórico e «Por rever».`
              : 'As conversas que já existiam quando a memória automática foi ligada só são lidas com este botão.'}
          </span>
          <span className="spacer" />
          <button className="secondary" disabled={busy} onClick={() => void run(async () => setEst(await props.client.call<BackfillEstimate>('memory.backfill.estimate')))}>
            Processar conversas anteriores…
          </button>
        </div>
      ) : (
        <div className="plan-bar mem-backfill">
          {est.conversations === 0 ? (
            <span>Não há conversas anteriores por ler.</span>
          ) : (
            <span>
              {est.conversations} conversa{est.conversations === 1 ? '' : 's'}, {est.kb >= 1024 ? `${(est.kb / 1024).toLocaleString('pt-PT', { maximumFractionDigits: 1 })} MB` : `${est.kb} KB`} de texto, {est.chunks} leitura
              {est.chunks === 1 ? '' : 's'}, com {est.models.join(' e ')}. Usa a conta {est.engines.map((e) => `do ${engineName(e)}`).join(' e a ')} e não conta para o limite diário. {props.autoAccept ? 'A aprovação automática está ligada.' : 'Tudo vai para «Por rever».'}
            </span>
          )}
          <span className="spacer" />
          <button className="secondary" disabled={busy} onClick={() => setEst(null)}>
            {est.conversations === 0 ? 'Fechar' : 'Cancelar'}
          </button>
          {est.conversations > 0 && (
            <button
              disabled={busy}
              onClick={() =>
                void run(async () => {
                  setStatus(await props.client.call<BackfillStatus>('memory.backfill.start'));
                  setEst(null);
                })
              }
            >
              Começar
            </button>
          )}
        </div>
      )}
      {error && <div className="plan-error">{error}</div>}
    </div>
  );
}
