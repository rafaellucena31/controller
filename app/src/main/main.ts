// Processo principal do COMPILOT: guarda as definições, lança o controller-agent
// e abre a janela. A interface fala com o agent por WebSocket em 127.0.0.1.
//
// O agent arranca com a app, mas NÃO se liga ao relay: isso só acontece quando
// o utilizador carrega em "Ligar" na interface.
import { app, BrowserWindow, dialog, ipcMain, safeStorage, shell } from 'electron';
import { spawn, execFile, type ChildProcess } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { createInterface } from 'node:readline';
import type { AgentState, CopilotInfo, Executor, PublicSettings, SettingsPatch } from '../shared';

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

/** Lança o agent com as definições atuais. Resolve quando ele diz onde escuta, ou falha. */
function startAgent(): Promise<AgentState> {
  stopAgent();
  const gen = generation;
  const done = (s: AgentState) => {
    if (gen === generation) setAgentState(s);
    return s;
  };

  const token = decrypt(settings.tokenEnc);
  const password = decrypt(settings.passwordEnc);
  const missing: string[] = [];
  if (!settings.relayUrl) missing.push('endereço do relay');
  if (!token) missing.push('token do relay');
  if (!password) missing.push('password do link');
  if (missing.length) {
    return Promise.resolve(done({ running: false, error: `Falta configurar: ${missing.join(', ')}.` }));
  }
  const bin = agentPath();
  if (!existsSync(bin)) {
    return Promise.resolve(done({ running: false, error: `Não encontro o controller-agent em ${bin}.` }));
  }

  const args = ['--serve', '--relay-room', settings.relayRoom, '--admin-room', settings.adminRoom, '--admin-target', settings.adminTarget, '--executor', settings.executor, '--unrestricted', '--instance', settings.instanceId];
  for (const r of settings.roots) args.push('--root', r);

  // Os segredos vão por variáveis de ambiente, não pela linha de comandos.
  const env = {
    ...process.env,
    CONTROLLER_RELAY: settings.relayUrl,
    CONTROLLER_RELAY_TOKEN: token,
    CONTROLLER_PASSWORD: password,
  };
  delete (env as Record<string, string | undefined>).CONTROLLER_HUB;
  delete (env as Record<string, string | undefined>).CONTROLLER_RELAY_PIN;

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
  // Ligações nas respostas do Claude abrem no browser, nunca dentro da app.
  win.webContents.setWindowOpenHandler(({ url }) => {
    if (/^https?:\/\//i.test(url)) shell.openExternal(url);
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

    createWindow();
    void startAgent();
  });

  app.on('window-all-closed', () => app.quit());
  app.on('before-quit', () => stopAgent());
}
