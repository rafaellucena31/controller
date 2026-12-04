// Processo principal do COMPILOT: guarda as definições, lança o controller-agent
// e abre a janela. A interface fala com o agent por WebSocket em 127.0.0.1.
//
// O agent arranca com a app, mas NÃO se liga ao relay: isso só acontece quando
// o utilizador carrega em "Ligar" na interface.
import { app, BrowserWindow, dialog, ipcMain, protocol, safeStorage, session, type IpcMainEvent, type IpcMainInvokeEvent } from 'electron';
import { spawn, execFile, type ChildProcess } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { createInterface } from 'node:readline';
import { browserSettingsChanged, initBrowser, openBrowser, stopBrowser } from './browser';
import type { ArtifactNotes } from '../shared';
import type { AgentState, ArtifactNote, ArtifactPayload, CopilotInfo, Executor, PublicSettings, SettingsPatch } from '../shared';

interface StoredSettings {
  relayUrl: string;
  relayRoom: string;
  adminRoom: string;
  adminTarget: string;
  adminMinutes: number;
  roots: string[];
  executor: Executor;
  /** Código da instância; gerado na primeira execução. */
  instanceId: string;
  /** Segredos cifrados com safeStorage, em base64. */
  tokenEnc?: string;
  passwordEnc?: string;
}

const defaults: StoredSettings = {
  relayUrl: '',
  relayRoom: 'compilot',
  adminRoom: 'admin',
  adminTarget: '127.0.0.1:3000',
  adminMinutes: 30,
  roots: [],
  executor: 'claude',
  instanceId: '',
};

/** O formato que o hub aceita: 8 a 64 letras, dígitos ou hífenes. */
const instanceRe = /^[A-Za-z0-9-]{8,64}$/;

let win: BrowserWindow | null = null;
let settings: StoredSettings = { ...defaults };
let child: ChildProcess | null = null;
let agentState: AgentState = { running: false };
let generation = 0; // distingue o agent atual de um que já foi substituído
const logLines: string[] = [];

const settingsPath = () => join(app.getPath('userData'), 'settings.json');

function loadSettings(): void {
  try {
    const raw = JSON.parse(readFileSync(settingsPath(), 'utf8'));
    settings = { ...defaults, ...raw };
    if (!Array.isArray(settings.roots)) settings.roots = [];
  } catch {
    settings = { ...defaults };
  }
  // Cada instalação nasce com o seu código; para partilhar projetos com outra
  // máquina, copia-se o código de uma para a outra nas Definições.
  if (typeof settings.instanceId !== 'string' || !instanceRe.test(settings.instanceId)) {
    settings.instanceId = randomUUID();
    try {
      saveSettings();
    } catch {
      // sem disco para gravar: o código vale só para esta execução
    }
  }
}

function saveSettings(): void {
  mkdirSync(dirname(settingsPath()), { recursive: true });
  writeFileSync(settingsPath(), JSON.stringify(settings, null, 2), { mode: 0o600 });
}

function encrypt(v: string): string {
  return safeStorage.encryptString(v).toString('base64');
}

function decrypt(enc?: string): string {
  if (!enc) return '';
  try {
    return safeStorage.decryptString(Buffer.from(enc, 'base64'));
  } catch {
    return '';
  }
}

function publicSettings(): PublicSettings {
  const { tokenEnc, passwordEnc, ...rest } = settings;
  return {
    ...rest,
    hasToken: !!tokenEnc,
    hasPassword: !!passwordEnc,
    canEncrypt: safeStorage.isEncryptionAvailable(),
  };
}

function applyPatch(p: SettingsPatch): void {
  const str = (v: unknown, cur: string) => (typeof v === 'string' ? v.trim() : cur);
  settings.relayUrl = str(p.relayUrl, settings.relayUrl);
  settings.relayRoom = str(p.relayRoom, settings.relayRoom) || defaults.relayRoom;
  settings.adminRoom = str(p.adminRoom, settings.adminRoom) || defaults.adminRoom;
  settings.adminTarget = str(p.adminTarget, settings.adminTarget) || defaults.adminTarget;
  if (typeof p.adminMinutes === 'number' && Number.isFinite(p.adminMinutes)) {
    settings.adminMinutes = Math.min(240, Math.max(1, Math.round(p.adminMinutes)));
  }
  if (Array.isArray(p.roots)) {
    settings.roots = [...new Set(p.roots.filter((r) => typeof r === 'string' && r.trim() !== '').map((r) => r.trim()))];
  }
  if (p.executor === 'claude' || p.executor === 'copilot') settings.executor = p.executor;
  if (typeof p.instanceId === 'string' && p.instanceId.trim() !== settings.instanceId) {
    const id = p.instanceId.trim();
    if (!instanceRe.test(id)) throw new Error('O código da instância tem de ter 8 a 64 letras, dígitos ou hífenes.');
    settings.instanceId = id;
  }
  if (p.relayToken || p.linkPassword) {
    if (!safeStorage.isEncryptionAvailable()) {
      throw new Error('O Windows não disponibilizou cifra para guardar os segredos.');
    }
    if (p.relayToken) settings.tokenEnc = encrypt(p.relayToken.trim());
    if (p.linkPassword) settings.passwordEnc = encrypt(p.linkPassword.trim());
  }
}

function agentPath(): string {
  const exe = process.platform === 'win32' ? 'controller-agent.exe' : 'controller-agent';
  if (app.isPackaged) return join(process.resourcesPath, exe);
  const os = process.platform === 'win32' ? 'windows' : process.platform;
  return join(app.getAppPath(), '..', 'bin', os, exe);
}

function pushLog(line: string): void {
  logLines.push(line);
  if (logLines.length > 500) logLines.splice(0, logLines.length - 500);
  win?.webContents.send('agent:log', line);
}

function setAgentState(s: AgentState): void {
  agentState = s;
  win?.webContents.send('agent:state', s);
}

function stopAgent(): void {
  generation++;
  if (child) {
    child.kill();
    child = null;
  }
}

/** Sala do relay e segredos para ligar ao hub, ou o que falta configurar. */
function linkArgs(): { args: string[]; env: NodeJS.ProcessEnv } | { error: string } {
  const token = decrypt(settings.tokenEnc);
  const password = decrypt(settings.passwordEnc);
  const missing: string[] = [];
  if (!settings.relayUrl) missing.push('endereço do relay');
  if (!token) missing.push('token do relay');
  if (!password) missing.push('password do link');
  if (missing.length) return { error: `Falta configurar: ${missing.join(', ')}.` };
  // Os segredos vão por variáveis de ambiente, não pela linha de comandos.
  const env: NodeJS.ProcessEnv = {
    ...process.env,
    CONTROLLER_RELAY: settings.relayUrl,
    CONTROLLER_RELAY_TOKEN: token,
    CONTROLLER_PASSWORD: password,
  };
  delete env.CONTROLLER_HUB;
  delete env.CONTROLLER_RELAY_PIN;
  return { args: ['--relay-room', settings.relayRoom], env };
}

/** Lança o agent com as definições atuais. Resolve quando ele diz onde escuta, ou falha. */
function startAgent(): Promise<AgentState> {
  stopAgent();
  const gen = generation;
  const done = (s: AgentState) => {
    if (gen === generation) setAgentState(s);
    return s;
  };

  const link = linkArgs();
  if ('error' in link) return Promise.resolve(done({ running: false, error: link.error }));
  const bin = agentPath();
  if (!existsSync(bin)) {
    return Promise.resolve(done({ running: false, error: `Não encontro o controller-agent em ${bin}.` }));
  }

  const args = ['--serve', ...link.args, '--admin-room', settings.adminRoom, '--admin-target', settings.adminTarget, '--executor', settings.executor, '--unrestricted', '--instance', settings.instanceId];
  for (const r of settings.roots) args.push('--root', r);
  const env = link.env;

  return new Promise((resolve) => {
    let settled = false;
    let lastErr = '';
    const proc = spawn(bin, args, { env, windowsHide: true, stdio: ['ignore', 'pipe', 'pipe'] });
    child = proc;

    createInterface({ input: proc.stdout! }).on('line', (line) => {
      if (settled) return;
      try {
        const info = JSON.parse(line);
        if (info.url && info.token) {
          settled = true;
          resolve(done({ running: true, url: info.url, token: info.token, version: info.version }));
        }
      } catch {
        /* não é a linha de arranque */
      }
    });
    createInterface({ input: proc.stderr! }).on('line', (line) => {
      lastErr = line;
      if (gen === generation) pushLog(line);
    });
    proc.on('error', (err) => {
      if (settled) return;
      settled = true;
      resolve(done({ running: false, error: `Não consegui lançar o agent: ${err.message}` }));
    });
    proc.on('exit', (code) => {
      if (child === proc) child = null;
      const reason = lastErr.replace(/^erro:\s*/, '') || `o agent terminou (código ${code})`;
      if (!settled) {
        settled = true;
        resolve(done({ running: false, error: reason }));
      } else if (gen === generation) {
        setAgentState({ running: false, error: `O agent parou: ${reason}` });
      }
    });
  });
}

function detectCopilot(): Promise<CopilotInfo> {
  return new Promise((resolve) => {
    // shell: o Copilot CLI instalado por npm é um .cmd no Windows.
    execFile('copilot', ['--version'], { shell: true, windowsHide: true, timeout: 15000 }, (err, stdout) => {
      if (err) return resolve({ installed: false });
      resolve({ installed: true, version: String(stdout).trim().split(/\r?\n/)[0] });
    });
  });
}

// ---------------------------------------------------------------- artefactos
//
// Os artefactos do claude.ai chegam do hub pelo relay e são mostrados numa
// janela própria, servidos da memória pelo esquema compilot-art://. A janela
// não tem rede: tudo o que não venha desse esquema é cancelado, por isso a
// máquina onde o COMPILOT corre nunca fala com o claude.ai. O JavaScript da
// página corre; o que depende do claude.ai (dados, conectores) não.

const ART_SCHEME = 'compilot-art';
protocol.registerSchemesAsPrivileged([{ scheme: ART_SCHEME, privileges: { standard: true, secure: true, supportFetchAPI: true, corsEnabled: true } }]);

interface Viewer {
  host: string; // em minúsculas: os esquemas standard baixam a caixa do host
  win: BrowserWindow;
  payload: ArtifactPayload;
  files: Map<string, { type: string; data: Buffer }>;
  notes: ArtifactNote[];
}
const viewers = new Map<string, Viewer>(); // por id de artefacto
let viewerSeq = 0;
let viewerSessionReady = false;

function viewerSession() {
  const ses = session.fromPartition('artifact-viewer'); // sem persist: nada fica em disco
  if (viewerSessionReady) return ses;
  viewerSessionReady = true;
  ses.protocol.handle(ART_SCHEME, (req) => {
    const u = new URL(req.url);
    const v = [...viewers.values()].find((x) => x.host === u.hostname);
    let p = decodeURIComponent(u.pathname.replace(/^\/+/, ''));
    if (p === '') p = 'index.html';
    const f = v?.files.get(p);
    if (!f) return new Response('não encontrado', { status: 404 });
    return new Response(new Uint8Array(f.data), { headers: { 'content-type': f.type } });
  });
  ses.webRequest.onBeforeRequest((d, cb) => cb({ cancel: !/^(compilot-art|data|blob|devtools):/i.test(d.url) }));
  ses.setPermissionRequestHandler((_wc, _perm, cb) => cb(false));
  return ses;
}

function viewerFor(e: IpcMainEvent | IpcMainInvokeEvent): Viewer | undefined {
  return [...viewers.values()].find((v) => !v.win.isDestroyed() && v.win.webContents.id === e.sender.id);
}

function showArtifact(a: ArtifactPayload): void {
  const files = new Map<string, { type: string; data: Buffer }>();
  for (const f of a.files) files.set(f.path, { type: f.mediaType || 'application/octet-stream', data: Buffer.from(f.data, 'base64') });
  let v = viewers.get(a.id);
  if (v && !v.win.isDestroyed()) {
    v.payload = a;
    v.files = files;
    v.win.setTitle(`${a.title || 'Artefacto'} — COMPILOT`);
    v.win.webContents.reloadIgnoringCache();
    if (v.win.isMinimized()) v.win.restore();
    v.win.focus();
    return;
  }
  const host = `a${++viewerSeq}`;
  const win = new BrowserWindow({
    width: 1100,
    height: 820,
    title: `${a.title || 'Artefacto'} — COMPILOT`,
    autoHideMenuBar: true,
    backgroundColor: '#ffffff',
    webPreferences: {
      session: viewerSession(),
      preload: join(__dirname, 'viewer-preload.js'),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
    },
  });
  win.removeMenu();
  v = { host, win, payload: a, files, notes: v?.notes ?? [] };
  viewers.set(a.id, v);
  win.webContents.setWindowOpenHandler(() => ({ action: 'deny' }));
  win.webContents.on('will-navigate', (e, url) => {
    if (!url.startsWith(`${ART_SCHEME}://${host}/`)) e.preventDefault();
  });
  win.webContents.on('before-input-event', (_e, input) => {
    if (input.type === 'keyDown' && input.key === 'F12') win.webContents.toggleDevTools();
  });
  win.on('closed', () => {
    if (viewers.get(a.id)?.win === win) viewers.delete(a.id);
  });
  win.setTitle(`${a.title || 'Artefacto'} — COMPILOT`);
  win.on('page-title-updated', (e) => e.preventDefault());
  void win.loadURL(`${ART_SCHEME}://${host}/index.html`);
}

function createWindow(): void {
  win = new BrowserWindow({
    width: 1240,
    height: 820,
    minWidth: 820,
    minHeight: 520,
    backgroundColor: '#15171c',
    title: 'COMPILOT',
    autoHideMenuBar: true,
    webPreferences: {
      preload: join(__dirname, 'preload.js'),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
    },
  });
  win.removeMenu();
  win.loadFile(join(__dirname, 'index.html'));
  // Ligações nas respostas do Claude (artefactos incluídos) abrem no browser
  // do COMPILOT, que navega pelo hub: nunca na rede local.
  win.webContents.setWindowOpenHandler(({ url }) => {
    if (/^https?:\/\//i.test(url)) openBrowser(url);
    return { action: 'deny' };
  });
  win.webContents.on('will-navigate', (e) => e.preventDefault());
  win.webContents.on('before-input-event', (_e, input) => {
    if (input.type === 'keyDown' && input.key === 'F12') win?.webContents.toggleDevTools();
  });
  win.on('closed', () => {
    win = null;
  });
}

if (!app.requestSingleInstanceLock()) {
  app.quit();
} else {
  app.on('second-instance', () => {
    if (!win) return;
    if (win.isMinimized()) win.restore();
    win.focus();
  });

  app.whenReady().then(() => {
    loadSettings();

    ipcMain.handle('settings:get', () => publicSettings());
    ipcMain.handle('settings:set', async (_e, patch: SettingsPatch) => {
      applyPatch(patch ?? {});
      saveSettings();
      // A lista de pastas é só uma lista de pontos de partida que a interface
      // mostra: mudá-la não precisa de um agent novo.
      const keys = Object.keys(patch ?? {});
      if (agentState.running && keys.length > 0 && keys.every((k) => k === 'roots')) return publicSettings();
      await startAgent(); // as definições só valem num agent novo; a ligação ao relay cai
      browserSettingsChanged();
      return publicSettings();
    });
    ipcMain.handle('agent:get', () => agentState);
    ipcMain.handle('agent:restart', () => startAgent());
    ipcMain.handle('copilot:get', () => detectCopilot());
    ipcMain.handle('log:get', () => logLines);
    ipcMain.handle('dialog:pickFolder', async () => {
      if (!win) return null;
      const r = await dialog.showOpenDialog(win, { properties: ['openDirectory'], title: 'Pasta do projeto que o COMPILOT pode usar' });
      return r.canceled || !r.filePaths.length ? null : r.filePaths[0];
    });

    // Lê um segredo de um ficheiro escolhido pelo utilizador, para preencher o campo.
    ipcMain.handle('dialog:readSecretFile', async () => {
      if (!win) return null;
      const r = await dialog.showOpenDialog(win, { properties: ['openFile'], title: 'Ficheiro com o segredo' });
      if (r.canceled || !r.filePaths.length) return null;
      const text = readFileSync(r.filePaths[0], 'utf8').replace(/^﻿/, '').trim();
      if (!text || text.length > 4096 || /[\r\n]/.test(text)) {
        throw new Error('O ficheiro tem de ter o segredo numa única linha.');
      }
      return text;
    });

    const toMain = (channel: string, data: unknown) => {
      if (!win) return;
      win.webContents.send(channel, data);
      if (win.isMinimized()) win.restore();
      win.focus();
    };
    initBrowser({
      agentPath,
      linkArgs,
      log: pushLog,
      toChat: (n: ArtifactNotes) => toMain('artifact:notes', n),
      openCopy: (url) => toMain('artifact:open', url),
    });
    ipcMain.handle('browser:open', (_e, url?: string) => openBrowser(typeof url === 'string' ? url : undefined));
    ipcMain.handle('artifact:show', (_e, a: ArtifactPayload) => showArtifact(a));
    // Pedidos da janela do artefacto (do seu preload).
    ipcMain.handle('viewer:init', (e) => {
      const v = viewerFor(e);
      return v ? { url: v.payload.url, title: v.payload.title, source: v.payload.source, notes: v.notes } : null;
    });
    ipcMain.on('viewer:notes', (e, notes: ArtifactNote[]) => {
      const v = viewerFor(e);
      if (v && Array.isArray(notes)) v.notes = notes.slice(0, 200);
    });
    ipcMain.on('viewer:send', (e, notes: ArtifactNote[]) => {
      const v = viewerFor(e);
      if (!v || !win || !Array.isArray(notes) || !notes.length) return;
      win.webContents.send('artifact:notes', { url: v.payload.url, title: v.payload.title, notes });
      v.notes = [];
      if (win.isMinimized()) win.restore();
      win.focus();
    });
    ipcMain.on('viewer:refresh', (e) => {
      const v = viewerFor(e);
      if (v && win) win.webContents.send('artifact:refresh', v.payload.url);
    });

    createWindow();
    void startAgent();
  });

  app.on('window-all-closed', () => app.quit());
  app.on('before-quit', () => {
    stopAgent();
    stopBrowser();
  });
}
