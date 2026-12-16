// A página de um link de coworking. Abre em branco e não diz o que é: só com
// Shift+A durante 5 segundos, ou um dedo no ecrã durante 5 segundos, aparece a
// caixa da password; e só com ela certa é que há conversa.
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { createRoot } from 'react-dom/client';
import { api, readLink, Session, type Hello } from './conn';
import { ChatView } from './view';
import './cowork.css';

const HOLD = 5000;
const MOVE = 30; // quanto o dedo se pode mexer sem contar como outro gesto

/** Chama done quando o gesto estiver feito. */
function useGesture(on: boolean, done: () => void): void {
  useEffect(() => {
    if (!on) return;
    let timer = 0;
    let at = { x: 0, y: 0 };
    const stop = () => {
      clearTimeout(timer);
      timer = 0;
    };
    const start = () => {
      timer ||= window.setTimeout(done, HOLD);
    };
    const on_ = {
      keydown: (e: KeyboardEvent) => {
        if (e.code === 'KeyA' && e.shiftKey && !e.ctrlKey && !e.altKey && !e.metaKey) start();
        else if (e.key !== 'Shift') stop();
      },
      keyup: (e: KeyboardEvent) => {
        if (e.code === 'KeyA' || e.key === 'Shift') stop();
      },
      pointerdown: (e: PointerEvent) => {
        if (e.pointerType === 'mouse') return;
        if (!e.isPrimary) return stop(); // dois dedos são outro gesto
        at = { x: e.clientX, y: e.clientY };
        start();
      },
      pointermove: (e: PointerEvent) => {
        if (e.pointerType !== 'mouse' && Math.hypot(e.clientX - at.x, e.clientY - at.y) > MOVE) stop();
      },
      pointerup: stop,
      pointercancel: stop,
      blur: stop,
      contextmenu: (e: Event) => e.preventDefault(), // o menu do toque longo acabava com o gesto
    } as Record<string, (e: any) => void>;
    for (const [name, fn] of Object.entries(on_)) window.addEventListener(name, fn);
    return () => {
      stop();
      for (const [name, fn] of Object.entries(on_)) window.removeEventListener(name, fn);
    };
  }, [on, done]);
}

/** Deixa o browser desenhar antes de um cálculo que prende a página. */
const painted = () => new Promise<void>((r) => requestAnimationFrame(() => setTimeout(r, 0)));

function Door({ onOpen }: { onOpen: (s: Session, h: Hello) => void }) {
  const [password, setPassword] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const fails = useRef(0);
  const input = useRef<HTMLInputElement>(null);

  useEffect(() => {
    // No telemóvel o teclado só abre por causa de um toque: aproveita-se o
    // levantar do dedo que fez o gesto.
    const focus = () => input.current?.focus();
    window.addEventListener('pointerup', focus, { once: true });
    // A tecla A do gesto ainda está em baixo: não é para a password.
    let held = true;
    const keyup = () => {
      held = false;
    };
    const keydown = (e: KeyboardEvent) => {
      if (held && e.repeat) e.preventDefault();
    };
    window.addEventListener('keyup', keyup);
    window.addEventListener('keydown', keydown, true);
    return () => {
      window.removeEventListener('pointerup', focus);
      window.removeEventListener('keyup', keyup);
      window.removeEventListener('keydown', keydown, true);
    };
  }, []);
  useEffect(() => {
    if (!busy) input.current?.focus();
  }, [busy]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (busy || !password) return;
    setBusy(true);
    setError('');
    try {
      const link = readLink();
      if (!link) throw new Error('O endereço está incompleto: abre o link inteiro.');
      await painted();
      const { session, hello } = await Session.open(link, password);
      onOpen(session, hello);
    } catch (err: any) {
      setPassword('');
      if (err?.code === 'password') {
        fails.current++;
        setError(fails.current < 3 ? 'Password errada.' : 'Password errada. Com várias erradas seguidas, o link fica um tempo sem aceitar ninguém.');
      } else if (err?.code === 'sem-link') setError('Este link não está disponível.');
      else setError(err instanceof Error ? err.message : String(err));
      setBusy(false);
    }
  }

  return (
    <div className="lock">
      <form className="lock-card" onSubmit={submit}>
        <input ref={input} type="password" value={password} onChange={(e) => setPassword(e.target.value)} placeholder="Password" aria-label="Password" autoComplete="off" disabled={busy} />
        <button type="submit" disabled={busy || password === ''}>
          {busy ? 'A abrir…' : 'Abrir'}
        </button>
        <div className="lock-error" role="alert">
          {error}
        </div>
      </form>
    </div>
  );
}

function Page() {
  const [step, setStep] = useState<'blank' | 'door'>('blank');
  const [open, setOpen] = useState<{ session: Session; hello: Hello } | null>(null);
  const [show] = useState(() => () => setStep('door'));
  useGesture(step === 'blank', show);

  useEffect(() => {
    api().catch(() => {}); // fica pronto enquanto a página está em branco
  }, []);
  useEffect(() => {
    document.documentElement.classList.toggle('blank', step === 'blank');
  }, [step]);

  if (step === 'blank') return null;
  if (!open) return <Door onOpen={(session, hello) => setOpen({ session, hello })} />;
  // Sair recarrega a página: a chave desaparece da memória com ela.
  return <ChatView session={open.session} hello={open.hello} onExit={() => location.reload()} />;
}

createRoot(document.getElementById('root')!).render(<Page />);
