// A ligação de um convidado ao hub. O canal cifrado é feito pelo WebAssembly
// (cmd/cowork-wasm), o mesmo código do COMPILOT; aqui carrega-se esse código,
// dá-se-lhe a password uma vez e mantém-se a ligação de pé.

declare const Go: new () => { importObject: WebAssembly.Imports; run(i: WebAssembly.Instance): Promise<void> };

export interface Wire {
  hello: string;
  call(method: string, json: string, onChunk?: (json: string) => void): Promise<string>;
  close(): void;
}

interface Api {
  derive(password: string, secret: string): Promise<number>;
  connect(url: string, key: number, hello: string, timeout: number): Promise<Wire>;
  forget(key: number): void;
}

/** Carrega o WebAssembly. Chama-se ao abrir a página, para estar pronto quando for preciso. */
async function load(): Promise<Api> {
  const ready = new Promise<Api>((resolve) => ((globalThis as any).coworkReady = resolve));
  const go = new Go();
  const wasm = document.getElementById('wasm')!;
  const raw = atob(wasm.textContent!);
  const bytes = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) bytes[i] = raw.charCodeAt(i);
  const { instance } = await WebAssembly.instantiate(bytes, go.importObject);
  wasm.remove();
  void go.run(instance);
  return ready;
}

let loading: Promise<Api> | null = null;
export function api(): Promise<Api> {
  loading ??= load().catch((e) => {
    loading = null;
    throw e;
  });
  return loading;
}

/** Só o fragmento identifica o link. Nunca chega ao servidor. */
export function readLink(): string | null {
  const secret = location.hash.slice(1);
  return location.pathname === '/' && !location.search && /^[A-Za-z0-9_-]{43}$/.test(secret) ? secret : null;
}

/** O que o browser diz de si, para o dono saber quem está ligado. */
export function deviceName(): string {
  const ua = navigator.userAgent;
  // Um iPad recente apresenta-se como Mac, mas tem ecrã tátil.
  const what = /iPhone/.test(ua)
    ? 'iPhone'
    : /iPad/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1)
      ? 'iPad'
      : /Android/.test(ua)
        ? 'Android'
        : /Windows/.test(ua)
          ? 'Windows'
          : /Macintosh/.test(ua)
            ? 'Mac'
            : /Linux/.test(ua)
              ? 'Linux'
              : '';
  const who = /Edg\//.test(ua) ? 'Edge' : /Firefox|FxiOS/.test(ua) ? 'Firefox' : /Chrome|CriOS/.test(ua) ? 'Chrome' : /Safari/.test(ua) ? 'Safari' : '';
  return [who, what].filter(Boolean).join(' · ') || 'browser';
}

export interface Hello {
  engine: 'claude' | 'codex';
  level: 'full' | 'view';
  codex?: { default: string; models: { slug: string; description: string; default_effort: string; efforts: string[] }[] };
}

export type LinkState = 'on' | 'retry' | { refused: string };

/** O documento e a fila pertencem a um único link, incluindo no histórico. */
export function pageLifetime(unmount: () => void) {
  const life = new AbortController();
  const close = () => {
    if (life.signal.aborted) return;
    life.abort();
    unmount();
  };
  const exit = () => {
    if (life.signal.aborted) return;
    close();
    location.reload();
  };
  window.addEventListener('hashchange', exit);
  window.addEventListener('popstate', exit);
  window.addEventListener('pagehide', close);
  window.addEventListener('pageshow', (e) => {
    if (e.persisted) location.reload();
  });
  return { signal: life.signal, exit };
}

const CHECK = 20000; // de quanto em quanto tempo se confirma que a ligação está viva
const ANSWER = 8000; // quanto se espera pela resposta

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

/**
 * Mantém um convidado ligado: volta a ligar-se sozinho quando a rede falha ou
 * o telemóvel esteve com o ecrã apagado, e retoma a conversa de onde ficou.
 */
export class Session {
  private wire: Wire | null = null;
  private ended = false;
  private wake: (() => void) | null = null;
  private drop: () => void = () => {}; // dá a ligação atual por perdida
  private gone: Promise<void> = new Promise(() => {}); // quando isso aconteceu
  private pending = new Set<() => void>();

  private rejectPending(): void {
    for (const reject of this.pending) reject();
    this.pending.clear();
  }

  private since = 0; // quando a ligação atual começou
  private got = 0; // eventos recebidos nela
  private bytes = 0; // por atravessar, dos pedidos à espera de resposta
  onState: (s: LinkState) => void = () => {};
  onEvent: (ev: any) => void = () => {};
  /** De onde retomar: o pedido em curso e quantos eventos dele já chegaram. */
  resume: () => { turn?: string; from?: number } = () => ({});

  private api: Api;
  private key: number;

  private constructor(a: Api, key: number) {
    this.api = a;
    this.key = key;
  }

  /** A saída também cancela uma entrada ainda a decorrer. */
  static async open(secret: string, password: string, signal: AbortSignal): Promise<{ session: Session; hello: Hello }> {
    const a = await api();
    signal.throwIfAborted();
    const key = await a.derive(password, secret);
    const s = new Session(a, key);
    const close = () => s.close();
    signal.addEventListener('abort', close, { once: true });
    try {
      signal.throwIfAborted();
      const hello = await s.dial();
      return { session: s, hello };
    } catch (e) {
      signal.removeEventListener('abort', close);
      s.close();
      throw e;
    }
  }

  private async dial(): Promise<Hello> {
    const w = await this.api.connect(location.origin, this.key, JSON.stringify({ device: deviceName() }), 30000);
    try {
      if (this.ended) throw new Error('Sessão terminada.');
      const hello = JSON.parse(w.hello) as Hello;
      this.wire = w;
      return hello;
    } catch (e) {
      w.close();
      throw e;
    }
  }

  /** Só uma queda de rede depois da entrada dá lugar a novas tentativas. */
  async run(): Promise<void> {
    const poke = () => {
      if (document.visibilityState !== 'visible') return;
      void this.check();
    };
    document.addEventListener('visibilitychange', poke);
    window.addEventListener('online', poke);
    const timer = setInterval(poke, CHECK);
    let delay = 1000;
    let uncertain = 0;
    while (!this.ended) {
      const w = this.wire;
      if (w) {
        this.onState('on');
        this.gone = new Promise((r) => (this.drop = r));
        this.since = Date.now();
        this.got = 0;
        const watch = w.call('guest.watch', JSON.stringify(this.resume()), (b) => {
          if (this.wire !== w) return;
          this.got++;
          this.onEvent(JSON.parse(b));
        });
        await Promise.race([watch.catch(() => {}), this.gone]);
        if (this.wire === w) this.wire = null;
        this.rejectPending();
        w.close();
        if (this.ended) break;
        if (Date.now() - this.since >= CHECK) delay = 1000;
      }
      this.onState('retry');
      await this.pause(delay);
      if (this.ended) break;
      delay = Math.min(delay * 2, 15000);
      try {
        await this.dial();
        uncertain = 0;
      } catch (e: any) {
        if (this.ended) break;
        // Cada chave recusada conta no limite do IP. Nem o relógio nem
        // voltar a pôr a página em primeiro plano autorizam outra tentativa.
        if (e?.code === 'incerta' && ++uncertain < 3) continue;
        if (e?.code !== 'rede') {
          this.onState({ refused: e?.message || 'Não foi possível voltar a entrar.' });
          await new Promise<void>((resolve) => (this.wake = resolve));
          this.wake = null;
          uncertain = 0;
          delay = 1000;
        }
      }
    }
    clearInterval(timer);
    document.removeEventListener('visibilitychange', poke);
    window.removeEventListener('online', poke);
  }

  /** Espera interrompida ao sair. */
  private async pause(ms: number): Promise<void> {
    await Promise.race([sleep(ms), new Promise<void>((r) => (this.wake = r))]);
    this.wake = null;
  }

  /**
   * Um telemóvel que muda de rede pode ficar com a ligação morta sem o browser
   * dar por isso: se o hub não responder a tempo, liga-se outra vez.
   */
  private async check(): Promise<void> {
    const w = this.wire;
    // Ainda a receber a conversa: numa rede lenta demora, e a resposta vem depois dela.
    if (!w || (this.got < 2 && Date.now() - this.since < 60000)) return;
    // O que estiver a seguir passa à frente da resposta: conta-se com 50 KB por segundo.
    const limit = ANSWER + this.bytes / 50;
    const ok = await Promise.race([w.call('guest.ping', '{}').then(() => true, () => false), sleep(limit)]);
    if (!ok && this.wire === w) this.drop();
  }

  retry(): void {
    this.wake?.();
  }

  async call<T = any>(method: string, params: unknown = {}): Promise<T> {
    const w = this.wire;
    if (!w) throw new Error('Sem ligação. Tenta outra vez quando ela voltar.');
    const body = JSON.stringify(params);
    const size = body.length + (method === 'guest.file' || method === 'guest.image' ? 350000 : 0); // um bloco lido vem na resposta
    this.bytes += size;
    let fail!: () => void;
    const lost = new Promise<never>((_, reject) => {
      fail = () => reject(new Error('A ligação caiu. Não sei se isto chegou a seguir.'));
      this.pending.add(fail);
    });
    try {
      return JSON.parse(await Promise.race([w.call(method, body), lost]));
    } finally {
      this.pending.delete(fail);
      this.bytes -= size;
    }
  }

  close(): void {
    if (this.ended) return;
    this.ended = true;
    const w = this.wire;
    this.wire = null;
    this.rejectPending();
    this.api.forget(this.key);
    w?.close();
    this.onEvent = this.onState = () => {};
    this.resume = () => ({});
    this.drop();
    this.wake?.();
  }
}
