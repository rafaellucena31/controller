// Browser do COMPILOT: uma janela que navega através do hub.
//
// Cada pedido da página vai para um proxy local (controller-agent --proxy, um
// processo à parte, lançado quando a janela abre e parado quando fecha), que o
// leva pelo canal cifrado até ao hub. Numa rede pública, essa rede só vê a
// ligação ao relay: nem os nomes dos sites (resolvidos no hub) nem o conteúdo.
//
// Para não haver fugas:
//   - o proxy é a única saída da sessão: sem DIRECT, e a sessão cancela todos os
//     pedidos de rede enquanto o túnel não está de pé;
//   - o WebRTC só usa o proxy (disable_non_proxied_udp), e o QUIC não passa num
//     proxy HTTP;
//   - a senha do proxy fica neste processo: a página e a barra nunca a veem.
import { app, BrowserWindow, ipcMain, session, shell, WebContentsView, type Session } from 'electron';
import { spawn, type ChildProcess } from 'node:child_process';
import { join } from 'node:path';
import { createInterface } from 'node:readline';
import { ARTIFACT_URL_RE, type ArtifactNote, type ArtifactNotes, type BrowserState, type TunnelState } from '../shared';

export interface BrowserDeps {
  /** Caminho do controller-agent. */
  agentPath(): string;
  /** Argumentos e ambiente para ligar ao hub, ou o motivo para não poder. */
  linkArgs(): { args: string[]; env: NodeJS.ProcessEnv } | { error: string };
  log(line: string): void;
  /** Põe as notas de uma página na caixa de texto da conversa. */
  toChat(n: ArtifactNotes): void;
  /** Abre a cópia do artefacto guardada no hub (a janela sem rede). */
  openCopy(url: string): void;
}

const PARTITION = 'persist:compilot-browser';
const BAR = 46; // altura da barra, em px
const SEARCH = 'https://duckduckgo.com/?q=';

interface ProxyInfo {
  port: number;
  user: string;
  pass: string;
}

let deps: BrowserDeps;
let win: BrowserWindow | null = null;
let view: WebContentsView | null = null;
let proc: ChildProcess | null = null;
let proxy: ProxyInfo | null = null;
let starting: Promise<void> | null = null;
let tunnel: TunnelState = 'down';
let tunnelError = '';
let note = '';
let pendingUrl = '';
let ses: Session | null = null;
let annotate = false; // camada de notas ligada nas páginas
const pageNotes = new Map<string, ArtifactNote[]>(); // por página (sem #)
const popups = new Set<number>(); // janelas abertas pelas páginas (logins)

const pageKey = (url: string) => url.split('#')[0];
const currentUrl = () => (view && !view.webContents.isDestroyed() ? view.webContents.getURL() : '');

function notesHere(): ArtifactNote[] {
  const k = pageKey(currentUrl());
  let n = pageNotes.get(k);
  if (!n) pageNotes.set(k, (n = []));
  return n;
}

/** Envia para todas as frames da página (os iframes também têm a camada). */
function toFrames(channel: string, data: unknown): void {
  const wc = view?.webContents;
  if (!wc || wc.isDestroyed()) return;
  for (const f of wc.mainFrame.framesInSubtree) {
    try {
      f.send(channel, data);
    } catch {
      // a frame foi-se entretanto
    }
  }
}

function sendNotes(): void {
  const wc = view?.webContents;
  if (wc && !wc.isDestroyed()) wc.mainFrame.send('bpage:notes', notesHere());
  push();
}

function setAnnotate(on: boolean): void {
  annotate = on;
  toFrames('bpage:mode', on);
  push();
}

function browserSession(): Session {
  if (ses) return ses;
  ses = session.fromPartition(PARTITION);
  // Sem «Electron/…» nem «COMPILOT/…» no user agent: alguns sites recusam-nos.
  ses.setUserAgent(ses.getUserAgent().replace(/\s+(Electron|compilot)\/\S+/gi, ''));
  ses.setSpellCheckerEnabled(false); // os dicionários vinham da internet
  ses.webRequest.onBeforeRequest((d, cb) => {
    const net = /^(https?|wss?):/i.test(d.url);
    const local = /^(data|blob|about|devtools):/i.test(d.url);
    cb({ cancel: net ? !proxy : !local });
  });
  const allowed = new Set(['fullscreen', 'clipboard-sanitized-write']);
  ses.setPermissionRequestHandler((_wc, perm, cb) => cb(allowed.has(perm)));
  ses.setPermissionCheckHandler((_wc, perm) => allowed.has(perm));
  ses.on('will-download', (_e, item) => {
    note = `A transferir ${item.getFilename()}…`;
    push();
    item.once('done', (_ev, state) => {
      if (state === 'completed') {
        const path = item.getSavePath();
        note = `Transferido: ${item.getFilename()}`;
        shell.showItemInFolder(path);
      } else if (state !== 'cancelled') {
        note = `A transferência de ${item.getFilename()} falhou`;
      } else note = '';
      push();
    });
  });
  return ses;
}

// ------------------------------------------------------------------ túnel

function setTunnel(t: TunnelState, err = ''): void {
  tunnel = t;
  tunnelError = err;
  push();
}

function stopProxy(): void {
  proxy = null;
  starting = null;
  if (proc) {
    const p = proc;
    proc = null;
    p.kill();
  }
}

/** Lança o proxy e aponta a sessão para ele. */
function startProxy(): Promise<void> {
  if (proxy) return Promise.resolve();
  if (starting) return starting;
  const link = deps.linkArgs();
  if ('error' in link) {
    setTunnel('down', link.error);
    return Promise.resolve();
  }
  setTunnel('starting');
  const p = spawn(deps.agentPath(), ['--proxy', '127.0.0.1:0', ...link.args], { env: link.env, windowsHide: true, stdio: ['ignore', 'pipe', 'pipe'] });
  proc = p;
  let lastErr = '';
  starting = new Promise<void>((resolve) => {
    let settled = false;
    const settle = (err?: string) => {
      if (settled) return;
      settled = true;
      if (proc === p) starting = null;
      if (err) {
        if (proc === p) proc = null;
        p.kill();
        setTunnel('down', err);
      }
      resolve();
    };
    const timer = setTimeout(() => settle('O hub não respondeu a tempo.'), 60_000);
    createInterface({ input: p.stdout! }).on('line', async (line) => {
      const m = /^proxy: http:\/\/([^:@]+):([^@]+)@127\.0\.0\.1:(\d+)\s*$/.exec(line);
      if (!m || settled || proc !== p) return;
      clearTimeout(timer);
      const info = { user: m[1], pass: m[2], port: Number(m[3]) };
      const s = browserSession();
      await s.setProxy({ mode: 'fixed_servers', proxyRules: `127.0.0.1:${info.port}`, proxyBypassRules: '<-loopback>' });
      await s.closeAllConnections();
      proxy = info;
      setTunnel('up');
      settle();
      if (pendingUrl) {
        const u = pendingUrl;
        pendingUrl = '';
        void view?.webContents.loadURL(u);
      }
    });
    createInterface({ input: p.stderr! }).on('line', (line) => {
      if (/^erro:/.test(line)) lastErr = line;
      deps.log(`[browser] ${line}`);
    });
    p.on('error', (err) => {
      clearTimeout(timer);
      settle(`Não consegui lançar o agent: ${err.message}`);
    });
    p.on('exit', (code) => {
      clearTimeout(timer);
      const why = lastErr.replace(/^erro:\s*/, '') || `O túnel parou${code != null && code < 256 ? ` (código ${code})` : ''}.`;
      if (!settled) settle(why);
      else if (proc === p) {
        // Caiu depois de arrancar: a sessão deixa de ter saída.
        proc = null;
        proxy = null;
        setTunnel('down', why);
      }
    });
  });
  return starting;
}

// ------------------------------------------------------------------ janela

function state(): BrowserState {
  const wc = view?.webContents;
  const url = wc && !wc.isDestroyed() ? wc.getURL() : '';
  return {
    url: url === 'about:blank' ? '' : url,
    title: wc && !wc.isDestroyed() ? wc.getTitle() : '',
    canBack: !!wc && !wc.isDestroyed() && wc.navigationHistory.canGoBack(),
    canForward: !!wc && !wc.isDestroyed() && wc.navigationHistory.canGoForward(),
    loading: !!wc && !wc.isDestroyed() && wc.isLoading(),
    tunnel,
    error: tunnelError,
    note,
    annotate,
    notes: notesHere().length,
    artifact: ARTIFACT_URL_RE.test(url) || ARTIFACT_URL_RE.test(pendingUrl),
  };
}

function push(): void {
  if (win && !win.isDestroyed()) win.webContents.send('browser:state', state());
}

/** Texto da barra de endereço → URL (ou pesquisa). */
function toUrl(text: string): string {
  const t = text.trim();
  if (!t) return '';
  if (/^https?:\/\//i.test(t)) return t;
  if (/^[a-z][a-z0-9+.-]*:/i.test(t) && !/^[^\s:/]+:\d+(\/|$)/.test(t)) return ''; // outros esquemas não
  if (!/\s/.test(t) && /^[^\s/]+\.[^\s/]{2,}(\/.*)?$|^[^\s/]+:\d+(\/.*)?$/.test(t)) return 'https://' + t;
  return SEARCH + encodeURIComponent(t);
}

function navigate(text: string): void {
  const url = toUrl(text);
  if (!url || !view) return;
  note = '';
  if (!proxy) {
    pendingUrl = url;
    void startProxy();
    push();
    return;
  }
  void view.webContents.loadURL(url).catch(() => {});
}

function layout(): void {
  if (!win || !view) return;
  const [w, h] = win.getContentSize();
  view.setBounds({ x: 0, y: BAR, width: w, height: Math.max(0, h - BAR) });
}

function keys(input: Electron.Input): boolean {
  if (input.type !== 'keyDown' || !view) return false;
  const wc = view.webContents;
  const ctrl = input.control || input.meta;
  if (input.key === 'F5' || (ctrl && input.key.toLowerCase() === 'r')) wc.reload();
  else if (input.key === 'F12') wc.toggleDevTools();
  else if (input.alt && input.key === 'ArrowLeft') wc.navigationHistory.goBack();
  else if (input.alt && input.key === 'ArrowRight') wc.navigationHistory.goForward();
  else if ((ctrl && input.key.toLowerCase() === 'l') || input.key === 'F6') {
    win?.webContents.focus();
    win?.webContents.send('browser:focus-address');
  } else if (input.key === 'Escape') wc.stop();
  else return false;
  return true;
}

/** Abre o browser (ou traz a janela para a frente) e navega para url, se houver. */
export function openBrowser(url?: string): void {
  // Um artefacto abre com as notas ligadas: é para isso que se abre.
  if (url && ARTIFACT_URL_RE.test(url)) setAnnotate(true);
  if (win && !win.isDestroyed()) {
    if (win.isMinimized()) win.restore();
    win.focus();
    if (url) navigate(url);
    void startProxy();
    return;
  }
  const s = browserSession();
  win = new BrowserWindow({
    width: 1280,
    height: 860,
    minWidth: 520,
    minHeight: 360,
    title: 'Browser — COMPILOT',
    autoHideMenuBar: true,
    backgroundColor: '#15171c',
    webPreferences: {
      preload: join(__dirname, 'browser-preload.js'),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
    },
  });
  win.removeMenu();
  const pagePrefs = {
    session: s,
    preload: join(__dirname, 'browser-page-preload.js'),
    nodeIntegrationInSubFrames: true, // a camada de notas também corre nos iframes
    contextIsolation: true,
    nodeIntegration: false,
    sandbox: true,
    spellcheck: false,
  };
  view = new WebContentsView({ webPreferences: pagePrefs });
  view.setBackgroundColor('#ffffff');
  win.contentView.addChildView(view);
  layout();
  const w = win;
  const wc = view.webContents;
  wc.setWebRTCIPHandlingPolicy('disable_non_proxied_udp');
  // Uma janela só, por agora: o que abriria um separador abre aqui. Uma
  // janela pedida pela página (window.open com tamanho, típico dos logins)
  // abre à parte, na mesma sessão: também só sai pelo túnel.
  wc.setWindowOpenHandler(({ url, disposition }) => {
    if (!/^(https?:|about:blank)/i.test(url)) return { action: 'deny' };
    if (disposition === 'new-window') {
      return {
        action: 'allow',
        overrideBrowserWindowOptions: { width: 560, height: 720, autoHideMenuBar: true, parent: w, webPreferences: pagePrefs },
      };
    }
    void wc.loadURL(url).catch(() => {});
    return { action: 'deny' };
  });
  wc.on('did-create-window', (child) => {
    const cwc = child.webContents;
    const id = cwc.id;
    popups.add(id);
    child.removeMenu();
    cwc.setWebRTCIPHandlingPolicy('disable_non_proxied_udp');
    cwc.setWindowOpenHandler(() => ({ action: 'deny' }));
    cwc.on('will-navigate', (e, u) => {
      if (!/^(https?:|about:blank)/i.test(u)) e.preventDefault();
    });
    child.on('closed', () => popups.delete(id));
  });
  wc.on('will-navigate', (e, url) => {
    if (!/^(https?:|about:blank)/i.test(url)) e.preventDefault();
  });
  wc.on('did-navigate', () => {
    note = '';
  });
  for (const ev of ['did-navigate', 'did-navigate-in-page', 'did-start-loading', 'did-stop-loading', 'page-title-updated'] as const) {
    wc.on(ev as 'did-start-loading', () => push());
  }
  wc.on('did-fail-load', (_e, code, desc, url, isMain) => {
    if (!isMain || code === -3) return; // -3: cancelado (outra navegação)
    note = tunnel === 'up' ? `Não abriu ${url}: ${desc}` : 'Sem túnel ao hub: nada sai desta janela.';
    push();
  });
  wc.on('before-input-event', (e, input) => {
    if (keys(input)) e.preventDefault();
  });
  w.webContents.on('before-input-event', (e, input) => {
    if (input.key !== 'Escape' && keys(input)) e.preventDefault();
  });
  w.webContents.setWindowOpenHandler(() => ({ action: 'deny' }));
  w.webContents.on('will-navigate', (e) => e.preventDefault());
  w.on('resize', layout);
  w.on('page-title-updated', (e) => e.preventDefault());
  wc.on('page-title-updated', (_e, title) => w.setTitle(`${title || 'Browser'} — COMPILOT`));
  w.on('closed', () => {
    annotate = false;
    win = null;
    view = null;
    pendingUrl = '';
    note = '';
    stopProxy();
    setTunnel('down');
  });
  void w.loadFile(join(__dirname, 'browser.html'));
  if (url) navigate(url);
  void startProxy();
}

/** As definições mudaram: o túnel recomeça com as novas, se a janela estiver aberta. */
export function browserSettingsChanged(): void {
  if (!proc && !proxy) return;
  stopProxy();
  if (win) void startProxy();
}

export function stopBrowser(): void {
  stopProxy();
}

export function initBrowser(d: BrowserDeps): void {
  deps = d;
  // A senha do proxy só é dada ao próprio proxy, e só a pedidos desta sessão.
  app.on('login', (event, wc, _details, auth, cb) => {
    if (!auth.isProxy || !proxy || auth.host !== '127.0.0.1' || auth.port !== proxy.port) return;
    if (wc && view && wc.id !== view.webContents.id && !popups.has(wc.id)) return;
    event.preventDefault();
    cb(proxy.user, proxy.pass);
  });
  const fromBar = (e: Electron.IpcMainEvent | Electron.IpcMainInvokeEvent) => !!win && !win.isDestroyed() && e.sender.id === win.webContents.id;
  ipcMain.handle('browser:state', (e) => (fromBar(e) ? state() : null));
  ipcMain.on('browser:go', (e, text: string) => {
    if (fromBar(e) && typeof text === 'string') navigate(text);
  });
  ipcMain.on('browser:cmd', (e, cmd: string) => {
    if (!fromBar(e) || !view) return;
    const wc = view.webContents;
    if (cmd === 'back') wc.navigationHistory.goBack();
    else if (cmd === 'forward') wc.navigationHistory.goForward();
    else if (cmd === 'reload') wc.reload();
    else if (cmd === 'stop') wc.stop();
    else if (cmd === 'retry') void startProxy().then(() => tunnel === 'up' && wc.getURL() && wc.reload());
    else if (cmd === 'focus-page') wc.focus();
    else if (cmd === 'notes') setAnnotate(!annotate);
    else if (cmd === 'copy') {
      const u = ARTIFACT_URL_RE.test(wc.getURL()) ? wc.getURL() : pendingUrl;
      if (ARTIFACT_URL_RE.test(u)) deps.openCopy(u.match(ARTIFACT_URL_RE)![0]);
    }
  });

  // Camada de notas das páginas (browser-page-preload), em qualquer frame.
  const fromView = (e: Electron.IpcMainEvent | Electron.IpcMainInvokeEvent) => !!view && !view.webContents.isDestroyed() && e.sender.id === view.webContents.id;
  ipcMain.handle('bpage:init', (e) => (fromView(e) ? { enabled: annotate, notes: e.senderFrame === view!.webContents.mainFrame ? notesHere() : [] } : null));
  ipcMain.on('bpage:quote', (e, q: { id: string; quote: string }) => {
    if (!fromView(e) || !q || typeof q.id !== 'string' || typeof q.quote !== 'string') return;
    view!.webContents.mainFrame.send('bpage:pending', { id: q.id.slice(0, 40), quote: q.quote.slice(0, 600) });
  });
  ipcMain.on('bpage:save', (e, n: { id: string; quote: string; note: string }) => {
    if (!fromView(e) || e.senderFrame !== view!.webContents.mainFrame || !n || typeof n.note !== 'string' || !n.note.trim()) return;
    const list = notesHere();
    if (list.length >= 200) return;
    list.push({ quote: String(n.quote ?? '').slice(0, 600), note: n.note.trim().slice(0, 4000) });
    if (n.id) toFrames('bpage:saved', String(n.id));
    sendNotes();
  });
  ipcMain.on('bpage:delete', (e, i: number) => {
    if (!fromView(e) || e.senderFrame !== view!.webContents.mainFrame || !Number.isInteger(i)) return;
    notesHere().splice(i, 1);
    sendNotes();
  });
  ipcMain.on('bpage:send', (e) => {
    if (!fromView(e) || e.senderFrame !== view!.webContents.mainFrame) return;
    const list = notesHere();
    if (!list.length) return;
    const url = currentUrl();
    deps.toChat({ url, title: view!.webContents.getTitle(), notes: list.slice(), kind: ARTIFACT_URL_RE.test(url) ? 'artifact' : 'page' });
    list.length = 0;
    sendNotes();
  });
}
