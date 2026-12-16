// Ecrã de bloqueio: tapa a janela inteira e só sai com a password.
//
// O estado (bloqueado ou não) vive no processo principal, que também confere a
// password; aqui só se desenha. A aplicação continua montada por baixo, por
// isso os pedidos em curso, as filas e o controlo remoto seguem como estavam.
import { useEffect, useRef, useState, type CSSProperties, type FormEvent } from 'react';
import { createPortal } from 'react-dom';
import { LOCK_BACKGROUNDS, LOCK_REVEAL_CLICKS, type CompilotApi, type LockImage, type PublicSettings } from '../shared';

/** Cliques mais espaçados do que isto recomeçam a contagem. */
const REVEAL_GAP_MS = 3000;

/** A imagem carregada, num URL blob: (a Content-Security-Policy deixa, e não fica uma string enorme no style). */
export function lockImageUrl(img: LockImage): string {
  const bytes = Uint8Array.from(atob(img.data), (c) => c.charCodeAt(0));
  return URL.createObjectURL(new Blob([bytes], { type: img.mime }));
}

/** O estilo do fundo: um dos que vêm com a app, a imagem carregada, ou o do tema (undefined). */
export function lockBackgroundStyle(id: string, customUrl: string): CSSProperties | undefined {
  if (id === 'custom') return customUrl ? { background: `#000 center / cover no-repeat url("${customUrl}")` } : undefined;
  const preset = LOCK_BACKGROUNDS.find((b) => b.id === id);
  return preset ? { background: preset.css } : undefined;
}

const svg = { width: 28, height: 28, viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', strokeWidth: 1.6, strokeLinecap: 'round' as const, strokeLinejoin: 'round' as const };

export function IconLock({ size = 16 }: { size?: number }) {
  return (
    <svg {...svg} width={size} height={size} className="ico" aria-hidden="true">
      <rect x="5" y="11" width="14" height="9" rx="2" />
      <path d="M8 11V8a4 4 0 0 1 8 0v3" />
    </svg>
  );
}

/**
 * Tapa a aplicação enquanto estiver bloqueada. Fica fora de #root (que passa a
 * inerte: sem foco nem teclado), para ser a única coisa com que se pode mexer.
 * Mostra só a caixa da password e o botão: nada sobre o que está por baixo.
 * Com lockHideForm, nem isso: só o fundo, até LOCK_REVEAL_CLICKS cliques nele.
 */
export function LockScreen({ api, settings, onUnlocked }: { api: CompilotApi; settings: PublicSettings; onUnlocked: (s: PublicSettings) => void }) {
  const [password, setPassword] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [waitUntil, setWaitUntil] = useState(0);
  const [now, setNow] = useState(Date.now());
  const input = useRef<HTMLInputElement>(null);
  const [revealed, setRevealed] = useState(!settings.lockHideForm);
  const clicks = useRef({ n: 0, at: 0 });
  const [customUrl, setCustomUrl] = useState('');

  // A imagem carregada vem do processo principal; até chegar, fica o fundo do tema.
  useEffect(() => {
    if (settings.lockBackground !== 'custom') return;
    let url = '';
    let gone = false;
    void api.getLockBackground().then((img) => {
      if (!img || gone) return;
      url = lockImageUrl(img);
      setCustomUrl(url);
    });
    return () => {
      gone = true;
      if (url) URL.revokeObjectURL(url);
    };
  }, [api, settings.lockBackground]);

  useEffect(() => {
    if (revealed) input.current?.focus();
  }, [revealed]);

  function onBackgroundClick() {
    if (revealed) return;
    const now = Date.now();
    const c = clicks.current;
    c.n = now - c.at > REVEAL_GAP_MS ? 1 : c.n + 1;
    c.at = now;
    if (c.n >= LOCK_REVEAL_CLICKS) setRevealed(true);
  }

  useEffect(() => {
    const root = document.getElementById('root');
    root?.setAttribute('inert', '');
    (document.activeElement as HTMLElement | null)?.blur?.();
    input.current?.focus();
    const refocus = () => input.current?.focus();
    window.addEventListener('focus', refocus);
    return () => {
      root?.removeAttribute('inert');
      window.removeEventListener('focus', refocus);
    };
  }, []);

  // Com tentativas a mais, conta o tempo que falta para a seguinte.
  const waiting = waitUntil > now;
  useEffect(() => {
    if (!waiting) return;
    const t = setInterval(() => setNow(Date.now()), 500);
    return () => clearInterval(t);
  }, [waiting]);
  useEffect(() => {
    if (!waiting) input.current?.focus();
  }, [waiting]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (busy || waiting || password === '') return;
    setBusy(true);
    setError('');
    try {
      const r = await api.unlock(password);
      if (r.ok) {
        onUnlocked(r.settings);
        return;
      }
      setPassword('');
      if (r.waitMs && r.waitMs > 0) {
        setNow(Date.now());
        setWaitUntil(Date.now() + r.waitMs);
        setError('Demasiadas tentativas erradas.');
      } else {
        setError('Password errada.');
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  const left = Math.ceil((waitUntil - now) / 1000);
  const bg = lockBackgroundStyle(settings.lockBackground, customUrl);
  return createPortal(
    <div className={'lock' + (bg ? ' has-bg' : '') + (revealed ? '' : ' hidden-form')} style={bg} role="dialog" aria-modal="true" aria-label="Bloqueado" onClick={onBackgroundClick}>
      {revealed && (
        <form className="lock-card" onSubmit={submit}>
          <input
            ref={input}
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            placeholder="Password"
            aria-label="Password"
            autoComplete="off"
            disabled={busy || waiting}
            autoFocus
          />
          <button type="submit" disabled={busy || waiting || password === ''}>
            {waiting ? `Espera ${left} s` : 'Desbloquear'}
          </button>
          <div className="lock-error" role="alert">
            {error}
          </div>
        </form>
      )}
    </div>,
    document.body,
  );
}
