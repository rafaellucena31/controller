// Links de coworking de uma conversa: criar, copiar, ver quem está ligado e
// revogar. O link e a password abrem a conversa no browser de outra máquina ou
// do telemóvel (a página está em src/cowork); quem trata de tudo é o hub.
import { useEffect, useState, type FormEvent } from 'react';
import type { AgentClient } from './agent';

export interface Share {
  id: string;
  url: string;
  pending: boolean;
  session: string;
  project: string;
  title: string;
  engine?: string;
  level: 'full' | 'view';
  /** «Pode corrigir a memória»: o convidado grava na memória como o dono. */
  memory_write?: boolean;
  created: string;
  /** Tem as ferramentas de um COMPILOT ligado (esta máquina). */
  online: boolean;
  /** Dispositivos ligados agora. */
  guests: string[];
  /** Pedido a correr feito por um destes links. */
  turn?: string;
}

export interface ShareList {
  /** O hub está ligado a um relay: pode criar links. */
  enabled: boolean;
  shares: Share[];
}

// Cada watch começa sem lista e com um registo próprio de pedidos de attach.
export function useCoworkLinks(
  client: AgentClient | null,
  owner: ((s: Share) => object) | null,
  saveHasShares: (on: boolean) => void,
  fail: (e: unknown) => void,
) {
  type Given = Map<string, { key: string }>;
  const [current, setCurrent] = useState<{ client: AgentClient; list: ShareList; given: Given } | null>(null);
  useEffect(() => {
    setCurrent(null);
    if (!client) return;
    const given: Given = new Map();
    let stale = false;
    client
      .call('cowork.watch', {}, (list: ShareList) => {
        if (stale) return;
        setCurrent({ client, list, given });
        saveHasShares(list.shares.length > 0);
      })
      .catch(() => !stale && setCurrent(null));
    return () => {
      stale = true;
      given.clear();
    };
  }, [client, saveHasShares]);

  useEffect(() => {
    if (!client || current?.client !== client || !owner) return;
    const { given, list } = current;
    for (const s of list.shares) {
      if (s.pending) continue;
      const own = owner(s);
      const key = JSON.stringify(own);
      if (given.get(s.id)?.key === key) continue;
      const request = { key };
      given.set(s.id, request);
      client.call('cowork.attach', { id: s.id, ...own }).catch((e) => {
        if (given.get(s.id) !== request) return;
        given.delete(s.id);
        fail(e);
      });
    }
  }, [client, current, owner, fail]);
  return current?.client === client ? current.list : null;
}

const MIN_PASSWORD = 8;

/** Password fácil de ditar: sem letras que se confundem (0/O, 1/l/I). */
function suggest(): string {
  const abc = 'abcdefghjkmnpqrstuvwxyz23456789';
  const b = crypto.getRandomValues(new Uint32Array(16));
  const s = [...b].map((n) => abc[n % abc.length]).join('');
  return `${s.slice(0, 4)}-${s.slice(4, 8)}-${s.slice(8, 12)}-${s.slice(12)}`;
}

const when = (iso: string) => new Date(iso).toLocaleString('pt-PT', { day: '2-digit', month: 'short', hour: '2-digit', minute: '2-digit' });

export const IconPeople = () => (
  <svg className="ico" width={14} height={14} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={2} strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <circle cx="9" cy="8" r="3.5" />
    <path d="M2.5 20c.6-3.6 3.2-5.5 6.5-5.5s5.9 1.9 6.5 5.5" />
    <path d="M16 4.8a3.5 3.5 0 0 1 0 6.4M18 14.8c1.9.8 3.1 2.5 3.5 5.2" />
  </svg>
);

export function CoworkDialog({
  client,
  session,
  title,
  list,
  /** O que cada link leva desta máquina: a pasta principal e os modelos por omissão. */
  owner,
  onClose,
  note,
  fail,
}: {
  client: AgentClient;
  session: string;
  title: string;
  list: ShareList;
  owner: { root?: string; model?: string; effort?: string };
  onClose: () => void;
  note: (text: string) => void;
  fail: (e: unknown) => void;
}) {
  const mine = list.shares.filter((s) => s.session === session);
  const others = list.shares.filter((s) => s.session !== session);
  const [password, setPassword] = useState(suggest);
  const [level, setLevel] = useState<Share['level']>('full');
  const [memWrite, setMemWrite] = useState(false);
  const [busy, setBusy] = useState(false);
  const [another, setAnother] = useState(false);
  // A password dos links criados agora: o hub não a guarda, por isso só se vê aqui.
  const [fresh, setFresh] = useState<Record<string, string>>({});

  const copy = (text: string, what: string) => void navigator.clipboard.writeText(text).then(() => note(what), fail);

  async function create(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    try {
      const s = await client.call<Share>('cowork.create', { session, password, level, memory_write: level === 'full' && memWrite, ...owner });
      setFresh((f) => ({ ...f, [s.id]: password }));
      setPassword(suggest());
      setAnother(false);
    } catch (err) {
      fail(err);
    } finally {
      setBusy(false);
    }
  }

  async function setMemory(s: Share, on: boolean) {
    if (on && !window.confirm('Dar a este link «pode corrigir a memória»?\n\nO que o convidado pedir passa a gravar, alterar e apagar notas da memória deste projeto como tu, sem passar por «Por rever». Fica no histórico com o nome dele. Para alguém de confiança.')) return;
    try {
      await client.call('cowork.setMemory', { id: s.id, memory_write: on });
    } catch (err) {
      fail(err);
    }
  }

  async function revoke(s: Share) {
    if (!window.confirm(`Revogar este link${s.title ? ` de «${s.title}»` : ''}?\n\nDeixa de funcionar já, e quem estiver ligado por ele sai.`)) return;
    try {
      await client.call('cowork.revoke', { id: s.id });
    } catch (err) {
      fail(err);
    }
  }

  const row = (s: Share, own: boolean) => (
    <div key={s.id} className="cw-share">
      <div className="cw-share-top">
        <span className={'cw-state' + (s.guests.length ? ' on' : '')}>
          {s.pending ? 'A aguardar registo no relay' : s.guests.length ? `Ligado agora: ${s.guests.join(', ')}` : 'Ninguém ligado'}
        </span>
        <span className="muted">
          {s.level === 'view' ? 'só ver' : 'acesso completo'}
          {s.level === 'full' && s.memory_write ? ' · pode corrigir a memória' : ''} · criado a {when(s.created)}
        </span>
      </div>
      {!own && <div className="cw-share-title">{s.title || 'Conversa'}</div>}
      {own && !s.pending && <input readOnly value={s.url} onFocus={(e) => e.currentTarget.select()} aria-label="Link" />}
      {fresh[s.id] && (
        <div className="cw-pass">
          Password: <code>{fresh[s.id]}</code>
          <span className="muted">Guarda-a agora: não volta a aparecer.</span>
        </div>
      )}
      <div className="cw-actions">
        <button type="button" className="secondary" disabled={s.pending} onClick={() => copy(s.url, 'Link copiado.')}>
          Copiar link
        </button>
        {fresh[s.id] && (
          <button type="button" className="secondary" onClick={() => copy(fresh[s.id], 'Password copiada.')}>
            Copiar password
          </button>
        )}
        <div className="spacer" />
        {own && !s.pending && s.level === 'full' && (
          <button type="button" className="link" onClick={() => void setMemory(s, !s.memory_write)} title="Com isto, o que o convidado pedir grava na memória como tu; sem isto, fica em «Por rever».">
            {s.memory_write ? 'tirar «pode corrigir a memória»' : 'dar «pode corrigir a memória»'}
          </button>
        )}
        <button type="button" className="danger" onClick={() => void revoke(s)}>
          Revogar
        </button>
      </div>
    </div>
  );

  return (
    <div className="overlay" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="modal cowork" role="dialog" aria-modal="true" aria-label="Coworking" onKeyDown={(e) => e.key === 'Escape' && onClose()}>
        <div className="cw-head">
          <h2>Coworking</h2>
          <button type="button" className="secondary" onClick={onClose}>
            Fechar
          </button>
        </div>
        <p className="hint">
          Um link secreto que abre «{title || 'esta conversa'}» noutro computador ou no telemóvel. A página abre em branco: mantém <strong>Shift+A</strong> (ou um dedo no ecrã) durante 5 segundos e escreve a password. Funciona enquanto o
          COMPILOT estiver aberto e ligado nesta máquina, mesmo bloqueado. Não tem prazo: vale até o revogares.
        </p>
        {mine.map((s) => row(s, true))}
        {list.enabled && (mine.length === 0 || another) && (
          <form onSubmit={create}>
            <div className="label-row">
              <label htmlFor="cw-password">Password do link (pelo menos {MIN_PASSWORD} caracteres)</label>
              <button type="button" className="link" onClick={() => setPassword(suggest())}>
                gerar outra
              </button>
            </div>
            <input id="cw-password" value={password} onChange={(e) => setPassword(e.target.value)} spellCheck={false} autoComplete="off" />
            <div className="cw-levels">
              <label className="radio">
                <input type="radio" name="cw-level" checked={level === 'full'} onChange={() => setLevel('full')} />
                Acesso completo: conversar, e mexer em ficheiros e comandos desta máquina, como tu aqui
              </label>
              <label className="radio">
                <input type="radio" name="cw-level" checked={level === 'view'} onChange={() => setLevel('view')} />
                Só ver a conversa
              </label>
            </div>
            {level === 'full' && (
              <label className="check cw-memory">
                <input type="checkbox" checked={memWrite} onChange={(e) => setMemWrite(e.target.checked)} />
                <span>
                  Pode corrigir a memória: o que o convidado pedir grava na memória como tu (para alguém de confiança, como um chefe). Sem isto, lê a memória toda e o que pedir para guardar fica em «Por rever».
                </span>
              </label>
            )}
            <button type="submit" disabled={busy || [...password].length < MIN_PASSWORD}>
              {busy ? 'A criar…' : 'Criar link'}
            </button>
          </form>
        )}
        {list.enabled && mine.length > 0 && !another && (
          <button type="button" className="link" onClick={() => setAnother(true)}>
            criar outro link para esta conversa
          </button>
        )}
        {others.length > 0 && (
          <>
            <h3>Noutras conversas</h3>
            {others.map((s) => row(s, false))}
          </>
        )}
      </div>
    </div>
  );
}
