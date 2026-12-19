import { Fragment, useCallback, useEffect, useState } from 'react';
import type { AccountUsage, AgentClient, SessionUsage } from './agent';
import { accountTitle, engineName } from './memauto';

/** As contas são comuns a todas as conversas. O contexto pertence só à que está à vista. */
export function useSessionUsage(client: AgentClient | null, session: string | null, enabled: boolean) {
  const [last, setLast] = useState<{ session: string; data: SessionUsage }>();
  const [revision, setRevision] = useState(0);
  const refresh = useCallback(() => setRevision(n => n + 1), []);

  useEffect(() => setLast(undefined), [client]);
  useEffect(() => {
    if (!enabled || !client || !session) return;
    let active = true;
    client.call<SessionUsage>('session.usage', { session })
      .then(data => { if (active) setLast({ session, data }); })
      .catch(() => {}); // Numa falha de ligação fica a última leitura.
    const visible = () => { if (document.visibilityState === 'visible') refresh(); };
    const timer = setInterval(visible, 60_000);
    document.addEventListener('visibilitychange', visible);
    return () => {
      active = false;
      clearInterval(timer);
      document.removeEventListener('visibilitychange', visible);
    };
  }, [client, session, enabled, revision, refresh]);

  return { refresh, accounts: last?.data.accounts, usage: last?.session === session ? last.data : undefined };
}

/** Alguns pedidos (em particular os do Codex) terminam sem emitir result. */
export function trackUsage(refresh: () => void) {
  let result = false;
  return {
    event(ev: { type?: string; subtype?: string }) {
      if (ev?.type === 'result') {
        result = true;
        refresh();
      } else if (ev?.type === 'system' && ev.subtype === 'compact_boundary') refresh();
    },
    finish() { if (!result) refresh(); },
  };
}

function tokens(n: number) {
  if (n < 1000) return String(n);
  if (n < 999_500) return Math.round(n / 1000) + 'k';
  return (Math.round(n / 100_000) / 10).toLocaleString('pt-PT') + 'M';
}

function tone(percent: number) {
  return percent > 95 ? 'bad' : percent > 80 ? 'warn' : undefined;
}

function Context({ usage }: { usage: SessionUsage }) {
  const { context: c, total: t, compactions, engine } = usage;
  const unknown = c.compacted && engine === 'codex';
  const percent = c.window && !unknown ? 100 * c.used / c.window : 0;
  const size = unknown ? '—' : c.window ? `${tokens(c.used)} / ${tokens(c.window)} (${Math.round(percent)}%)` : `${tokens(c.used)} tokens`;
  const title = [
    unknown ? 'Contexto desconhecido após compactação' : `Contexto: ${c.used}${c.window ? ' / ' + c.window : ''} tokens`,
    c.compacted && `compactada: ${tokens(c.pre)} → ${unknown ? 'desconhecido' : tokens(c.used)}`,
    `Compactações: ${compactions}`,
    `Total da conversa: ${t.input} de entrada, ${t.output} de saída`,
    `Cache: ${t.cache_read} lidos, ${t.cache_write} escritos`,
  ].filter(Boolean).join('\n');
  return <span className={tone(percent)} title={title}>Conversa {size}{c.compacted && ' ↘'}</span>;
}

export function UsageLine({ accounts, usage }: { accounts: AccountUsage[]; usage?: SessionUsage }) {
  if (!accounts.length && !usage) return null;
  return (
    <span className="chat-usage">
      {accounts.map((a, i) => {
        const worst = Math.max(0, ...a.windows.map(w => w.used));
        return (
          <Fragment key={a.engine}>
            {i > 0 && ' · '}
            <span className={tone(worst)} title={a.windows.length ? accountTitle(a) : undefined}>
              {engineName(a.engine)} {a.windows.length ? Math.round(worst) + '%' : 'sem dados'}
            </span>
          </Fragment>
        );
      })}
      {usage && accounts.length > 0 && ' · '}
      {usage && <Context usage={usage} />}
    </span>
  );
}
