// A ligação de um convidado ao hub. O canal cifrado é feito pelo WebAssembly
// (cmd/cowork-wasm), o mesmo código do COMPILOT; aqui carrega-se esse código,
// dá-se-lhe a password uma vez e mantém-se a ligação de pé.
import 'wasm-exec'; // o wasm_exec.js do Go que compilou o app.wasm (ver cowork.mjs)

declare const Go: new () => { importObject: WebAssembly.Imports; run(i: WebAssembly.Instance): Promise<void> };

export interface Wire {
  call(method: string, json: string, onChunk?: (json: string) => void): Promise<string>;
  close(): void;
}

interface Api {
  derive(password: string, secret: string): Promise<number>;
  connect(url: string, key: number, onClose: () => void): Promise<Wire>;
}

/** Carrega o WebAssembly. Chama-se ao abrir a página, para estar pronto quando for preciso. */
async function load(): Promise<Api> {
  const ready = new Promise<Api>((resolve) => ((globalThis as any).coworkReady = resolve));
  const go = new Go();
  const res = await fetch('/s/app.wasm');
  if (!res.ok) throw new Error('não consegui carregar a página toda');
  const { instance } = await WebAssembly.instantiate(await res.arrayBuffer(), go.importObject);
  void go.run(instance);
  return ready;
}

let loading: Promise<Api> | null = null;
export function api(): Promise<Api> {
  loading ??= load().catch((e) => {
    loading = null; // a próxima tentativa volta a descarregar
    throw e;
  });
  return loading;
}

/** O link: o id vai no caminho, o segredo depois do # (nunca chega ao servidor). */
export function readLink(): { id: string; secret: string } | null {
  const id = /^\/s\/([0-9a-f]{32})$/.exec(location.pathname)?.[1];
  const secret = location.hash.slice(1);
  return id && /^[A-Za-z0-9_-]{43}$/.test(secret) ? { id, secret } : null;
}

export const doorOf = (id: string) => `${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/v1/guest/${id}`;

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

export type LinkState = 'on' | 'retry' | 'gone';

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
  private tries = 0;
  private drop: () => void = () => {}; // dá a ligação atual por perdida
  private gone: Promise<void> = new Promise(() => {}); // quando isso aconteceu
  private since = 0; // quando a ligação atual começou
  private got = 0; // eventos recebidos nela
  private bytes = 0; // por atravessar, dos pedidos à espera de resposta
  onState: (s: LinkState) => void = () => {};
  onEvent: (ev: any) => void = () => {};
  /** De onde retomar: o pedido em curso e quantos eventos dele já chegaram. */
  resume: () => { turn?: string; from?: number } = () => ({});

  private constructor(
    private api: Api,
    private url: string,
    private key: number,
  ) {}

  /** Abre o link pela primeira vez. Falha com error.code se não der. */
  static async open(link: { id: string; secret: string }, password: string): Promise<{ session: Session; hello: Hello }> {
    const a = await api();
    const key = await a.derive(password, link.secret);
    const s = new Session(a, doorOf(link.id), key);
    const hello = await s.dial();
    return { session: s, hello };
  }

  private async dial(): Promise<Hello> {
    const w = await this.api.connect(this.url, this.key, () => {
      if (this.wire === w) this.wire = null;
      this.poke();
    });
    const hello = JSON.parse(await w.call('guest.hello', JSON.stringify({ device: deviceName() }))) as Hello;
    this.wire = w;
    return hello;
  }

  /** Segue a conversa até close(), religando as vezes que forem precisas. */
  async run(): Promise<void> {
    const poke = () => {
      if (document.visibilityState !== 'visible') return;
      this.poke();
      void this.check();
    };
    document.addEventListener('visibilitychange', poke);
    window.addEventListener('online', poke);
    const timer = setInterval(poke, CHECK);
    while (!this.ended) {
      const w = this.wire;
      if (w) {
        this.tries = 0;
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
        w.close();
        if (this.ended) break;
        this.onState('retry');
      }
      try {
        await this.dial();
      } catch (e: any) {
        this.tries++;
        // A chave já serviu: uma recusa agora é o link cheio ou à espera, não a password.
        this.onState(e?.code === 'sem-link' ? 'gone' : 'retry');
        await this.pause(Math.min(1000 * 2 ** Math.min(this.tries - 1, 4), 15000));
      }
    }
    clearInterval(timer);
    document.removeEventListener('visibilitychange', poke);
    window.removeEventListener('online', poke);
  }

  /** Espera, a não ser que entretanto haja razão para tentar já. */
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

  private poke(): void {
    this.wake?.();
  }

  async call<T = any>(method: string, params: unknown = {}): Promise<T> {
    const w = this.wire;
    if (!w) throw new Error('Sem ligação. Tenta outra vez quando ela voltar.');
    const body = JSON.stringify(params);
    const size = body.length + (method === 'guest.file' ? 350000 : 0); // um bloco lido vem na resposta
    this.bytes += size;
    try {
      const lost = this.gone.then(() => Promise.reject(new Error('A ligação caiu. Não sei se isto chegou a seguir.')));
      return JSON.parse(await Promise.race([w.call(method, body), lost]));
    } finally {
      this.bytes -= size;
    }
  }

  close(): void {
    this.ended = true;
    this.wire?.close();
    this.drop();
    this.poke();
  }
}
