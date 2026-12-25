// Processo principal do COMPILOT: guarda as definições, lança o controller-agent
// e abre a janela. A interface fala com o agent por WebSocket em 127.0.0.1.
//
// O agent arranca com a app, mas NÃO se liga ao hub: é a interface que o pede,
// quando o utilizador carrega em "Ligar" ou, ao abrir, se ficou ligada e com
// conversas em controlo remoto.
import { app, BrowserWindow, dialog, ipcMain, Menu, nativeImage, powerMonitor, protocol, safeStorage, session, Tray, type NativeImage } from 'electron';
import { spawn, execFile, type ChildProcess } from 'node:child_process';
import { randomBytes, randomUUID, scryptSync, timingSafeEqual } from 'node:crypto';
import { accessSync, appendFileSync, closeSync, constants, existsSync, ftruncateSync, mkdirSync, openSync, readFileSync, renameSync, statSync, writeFileSync, writeSync } from 'node:fs';
import { homedir, hostname } from 'node:os';
import { dirname, join } from 'node:path';
import { createInterface } from 'node:readline';
import { initPinned, stopPinned, syncPinned, nameIdentity, taskbarIcon } from './pinned';
import { deleteEnv, listEnv, revealEnv, setEnv } from './envvars';
import { confirmFileClose, registerFiles } from './files-ipc';
import { deliverSealedRelay, readSealedPub, sealedRelayFile, sealedRelayReady } from './sealedrelay';
import { browserSettingsChanged, browserTitleChanged, initBrowser, openBrowser, stopBrowser } from './browser';
import { hubAddressError, ICON_PRESETS, LOCK_BACKGROUNDS, MAX_MACHINE_NAME, NOTIFY_SOUNDS, type MachineShare, type AgentState, type AppearanceInfo, type ArtifactPayload, type CopilotInfo, type Executor, type HubMode, type LockImage, type PublicSettings, type SettingsPatch, type UnlockResult } from '../shared';

interface StoredSettings {
  hubMode: HubMode;
  hubAddr: string;
  relayUrl: string;
  relayRoom: string;
  adminRoom: string;
  adminTarget: string;
  adminMinutes: number;
  /** O controller-server desta máquina usa o relay daqui (ver writeServerRelay). */
  serverRelay: boolean;
  serverRoom: string;
  roots: string[];
  executor: Executor;
  /** Código da instância; gerado na primeira execução. */
  instanceId: string;
  /** Prefixo do título das conversas novas. */
  sessionPrefix: string;
  /** Esta máquina no hub: o id (gerado na primeira execução), o nome e o que aceita de outros dispositivos. */
  machineId: string;
  machineName: string;
  machineShare: MachineShare;
  machineVisible: boolean;
  machineScreen: boolean;
  /** A bandeja e o arranque com o Windows: ver a secção «bandeja». */
  closeToTray: boolean;
  openAtLogin: boolean;
  /** Já se avisou que fechar a janela não fecha a app. */
  trayHint?: boolean;
  /** Modelo e esforço quando o compositor está em «omissão» (vazio = os do Claude Code). */
  defaultModel: string;
  defaultEffort: string;
  /** Segredos cifrados com safeStorage, em base64. */
  tokenEnc?: string;
  passwordEnc?: string;
  /** Password de bloqueio: sal e resumo scrypt, em base64 («sal$resumo»). */
  lockHash?: string;
  /** Bloqueado: fica gravado, para fechar e reabrir a app não o tirar. */
  locked: boolean;
  /** Minutos sem ninguém ao computador até bloquear sozinho (0 = nunca). */
  autoLockMinutes: number;
  /** Aparência: ver a secção «aparência» e PublicSettings. */
  windowTitle: string;
  appIcon: string;
  lockBackground: string;
  lockHideForm: boolean;
  /** Aviso sonoro de pedido respondido: ver PublicSettings. */
  notifySound: string;
  notifyOnlyAway: boolean;
  notifyVolume: number;
}

const defaults: StoredSettings = {
  hubMode: 'relay',
  hubAddr: '',
  relayUrl: '',
  relayRoom: 'compilot',
  adminRoom: 'admin',
  adminTarget: '127.0.0.1:3000',
  adminMinutes: 30,
  serverRelay: false,
  serverRoom: '',
  roots: [],
  executor: 'claude',
  instanceId: '',
  sessionPrefix: '',
  machineId: '',
  machineName: '',
  machineShare: 'read',
  machineVisible: true,
  machineScreen: false,
  closeToTray: true,
  openAtLogin: true,
  defaultModel: '',
  defaultEffort: '',
  locked: false,
  autoLockMinutes: 0,
  windowTitle: '',
  appIcon: 'compilot',
  lockBackground: '',
  lockHideForm: false,
  notifySound: '',
  notifyOnlyAway: false,
  notifyVolume: 50,
};

/** O que o hub aceita (internal/hub/hub.go: modelRe e efforts). */
const modelRe = /^[A-Za-z0-9][A-Za-z0-9._[\]-]{0,63}$/;
const EFFORTS = ['low', 'medium', 'high', 'xhigh', 'max'];

/** Tamanho máximo do prefixo (o hub recusa mais). */
const MAX_PREFIX = 40;

/** O formato que o hub aceita: 8 a 64 letras, dígitos ou hífenes. */
const instanceRe = /^[A-Za-z0-9-]{8,64}$/;

let win: BrowserWindow | null = null;
/** A janela principal (dentro de funções onde win é outra janela). */
const mainWin = () => win;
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
    if (settings.hubMode !== 'direct') settings.hubMode = defaults.hubMode;
    settings.hubAddr = typeof settings.hubAddr === 'string' ? settings.hubAddr.trim() : '';
    if (!Array.isArray(settings.roots)) settings.roots = [];
    if (typeof settings.defaultModel !== 'string' || (settings.defaultModel && !modelRe.test(settings.defaultModel))) settings.defaultModel = '';
    if (!EFFORTS.includes(settings.defaultEffort)) settings.defaultEffort = '';
    if (typeof settings.lockHash !== 'string' || !settings.lockHash.includes('$')) delete settings.lockHash;
    // Com password de bloqueio, a app abre sempre bloqueada.
    settings.locked = !!settings.lockHash;
    settings.autoLockMinutes = clampAutoLock(settings.autoLockMinutes);
    if (typeof settings.windowTitle !== 'string') settings.windowTitle = '';
    settings.windowTitle = [...settings.windowTitle.replace(/\s+/g, ' ').trim()].slice(0, MAX_TITLE).join('');
    if (settings.appIcon !== 'custom' && !ICON_PRESETS.some((i) => i.id === settings.appIcon)) settings.appIcon = defaults.appIcon;
    if (!validLockBackground(settings.lockBackground)) settings.lockBackground = '';
    settings.lockHideForm = settings.lockHideForm === true;
    if (!validNotifySound(settings.notifySound)) settings.notifySound = '';
    settings.notifyOnlyAway = settings.notifyOnlyAway === true;
    settings.notifyVolume = clampVolume(settings.notifyVolume);
  } catch {
    settings = { ...defaults };
  }
  // Cada instalação nasce com o seu código; para partilhar projetos com outra
  // máquina, copia-se o código de uma para a outra nas Definições.
  if (typeof settings.machineName !== 'string') settings.machineName = '';
  if (settings.machineShare !== '' && settings.machineShare !== 'read' && settings.machineShare !== 'write') settings.machineShare = defaults.machineShare;
  settings.machineVisible = settings.machineVisible !== false;
  settings.machineScreen = settings.machineScreen === true;
  settings.closeToTray = settings.closeToTray !== false;
  settings.openAtLogin = settings.openAtLogin !== false;
  // O id da máquina também nasce com a instalação e não muda: é por ele que o
  // hub sabe de que máquina são as conversas, mesmo que o nome mude.
  if (typeof settings.machineId !== 'string' || !instanceRe.test(settings.machineId)) {
    settings.machineId = randomUUID();
    try {
      saveSettings();
    } catch {
      // sem disco para gravar: o id vale só para esta execução
    }
  }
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

// ------------------------------------------------- relay do controller-server
//
// O controller-server desta máquina (--relay-config) vigia um ficheiro com o
// endereço, a sala e o token do relay: sem endereço fica só na rede local, e
// quando o ficheiro muda passa para o relay novo sem reiniciar. É por aqui que
// as Definições mandam no relay do servidor. O caminho é o mesmo que o
// instalador usa (deploy/install-server.ps1, deploy/controller.service).
//
// Um servidor selado traz o relay dentro do executável e não lê esse ficheiro:
// o relay daqui vai-lhe cifrado para a chave pública que ele deixa na mesma
// pasta (ver sealedrelay.ts), e só fica a valer se for diferente do dele.

const roomRe = /^[A-Za-z0-9._-]{1,64}$/;

function serverRelayFile(): string {
  if (process.platform === 'win32') return join(process.env.ProgramData || 'C:\\ProgramData', 'controller', 'relay.json');
  if (process.platform === 'darwin') return join(homedir(), 'Library', 'Application Support', 'controller', 'relay.json');
  return join(process.env.XDG_CONFIG_HOME || join(homedir(), '.config'), 'controller', 'relay.json');
}

/** A chave pública do servidor selado desta máquina; '' se não é selado. */
function serverSealedPub(): string {
  return readSealedPub(dirname(serverRelayFile()));
}

/** A sala por omissão do servidor: o nome da máquina, como no controller-server (hostRoom). */
function serverRoomDefault(): string {
  return hostname().toLowerCase().replace(/[^a-z0-9._-]/g, '-').slice(0, 64) || 'servidor';
}

/**
 * No Windows o servidor corre como SYSTEM e o ficheiro tem o token: é o
 * instalador que o cria, só com acesso para esta conta. Criá-lo aqui deixava-o
 * legível por qualquer conta da máquina. Nos outros sistemas o servidor corre
 * nesta conta e o ficheiro pode nascer aqui.
 */
function serverRelayReady(): boolean {
  if (serverSealedPub()) return sealedRelayReady(dirname(serverRelayFile()));
  if (process.platform !== 'win32') return true;
  try {
    accessSync(serverRelayFile(), constants.W_OK);
    return true;
  } catch {
    return false;
  }
}

/** O que vai para o ficheiro; muda quando o servidor tem de mudar de relay. */
function serverRelayJson(): string {
  if (!settings.serverRelay) return '{}';
  return JSON.stringify({ url: settings.relayUrl, room: settings.serverRoom || serverRoomDefault(), token: decrypt(settings.tokenEnc) });
}

function readServerRelay(): string | null {
  try {
    return readFileSync(serverRelayFile(), 'utf8');
  } catch {
    return null;
  }
}

function writeServerRelay(): void {
  const file = serverRelayFile();
  if (settings.serverRelay) {
    const room = settings.serverRoom || serverRoomDefault();
    if (!settings.relayUrl) throw new Error('Para ligar o servidor ao relay falta o endereço do relay.');
    if (!decrypt(settings.tokenEnc)) throw new Error('Para ligar o servidor ao relay falta o token do relay.');
    if (!roomRe.test(room)) throw new Error('A sala do servidor só pode ter letras, dígitos, «.», «_» e «-» (até 64).');
    if (room === settings.relayRoom || room === settings.adminRoom) {
      throw new Error('A sala do servidor tem de ser diferente da sala do relay e da do modo administração.');
    }
  }
  const pub = serverSealedPub();
  if (pub) {
    deliverSealedRelay(dirname(file), pub, settings.serverRelay ? serverRelayJson() : null);
    return;
  }
  if (process.platform !== 'win32') {
    mkdirSync(dirname(file), { recursive: true, mode: 0o700 });
    if (!existsSync(file)) writeFileSync(file, '{}', { mode: 0o600 });
  }
  let fd: number;
  try {
    // Abre o que existe, sem criar: mantém as permissões postas pelo instalador.
    fd = openSync(file, 'r+');
  } catch (err) {
    const code = (err as NodeJS.ErrnoException).code;
    if (code === 'ENOENT') {
      throw new Error(`Não encontro ${file}: o controller-server desta máquina tem de ser instalado (ou reinstalado) com o install-server.ps1 atual.`);
    }
    throw new Error(`Não consigo escrever em ${file} (${code ?? err}): o controller-server foi instalado para outra conta? Reinstala-o com -RelayUser.`);
  }
  try {
    ftruncateSync(fd);
    writeSync(fd, serverRelayJson());
  } finally {
    closeSync(fd);
  }
}

function publicSettings(): PublicSettings {
  const { tokenEnc, passwordEnc, lockHash, trayHint, ...rest } = settings;
  return {
    ...rest,
    serverRoomDefault: serverRoomDefault(),
    serverRelayFile: serverSealedPub() ? sealedRelayFile(dirname(serverRelayFile())) : serverRelayFile(),
    serverSealed: !!serverSealedPub(),
    serverRelayReady: serverRelayReady(),
    hostName: hostname(),
    hasToken: !!tokenEnc,
    hasPassword: !!passwordEnc,
    canEncrypt: safeStorage.isEncryptionAvailable(),
    hasLock: !!lockHash,
  };
}

// ---------------------------------------------------------------- bloqueio
//
// O bloqueio tapa a janela e pede a password para a destapar. É uma proteção de
// ecrã: o agent, os pedidos em curso e o controlo remoto continuam a trabalhar.
// O estado vive aqui (e no ficheiro de definições), não na interface, por isso
// recarregar a janela ou reabrir a app não o tira. Não cifra nada: quem tiver
// acesso aos ficheiros desta conta do Windows não precisa da password.

const MAX_AUTO_LOCK = 24 * 60;
function clampAutoLock(v: unknown): number {
  return typeof v === 'number' && Number.isFinite(v) ? Math.min(MAX_AUTO_LOCK, Math.max(0, Math.round(v))) : 0;
}

function hashLock(password: string): string {
  const salt = randomBytes(16);
  return `${salt.toString('base64')}$${scryptSync(password, salt, 32).toString('base64')}`;
}

function checkLock(password: string): boolean {
  const [salt, hash] = (settings.lockHash ?? '').split('$');
  if (!salt || !hash) return false;
  const want = Buffer.from(hash, 'base64');
  const got = scryptSync(password, Buffer.from(salt, 'base64'), want.length);
  return timingSafeEqual(want, got);
}

/** Tentativas erradas seguidas; a partir de 5, cada nova obriga a esperar. */
let lockFails = 0;
let lockWaitUntil = 0;
/** Janelas escondidas pelo bloqueio (browser, artefactos), para voltarem ao desbloquear. */
const hiddenByLock = new Set<BrowserWindow>();

function hideForLock(w: BrowserWindow): void {
  if (w === win || w.isDestroyed() || !w.isVisible()) return;
  hiddenByLock.add(w);
  w.hide();
}

function setLocked(on: boolean): void {
  if (on && !settings.lockHash) throw new Error('Define primeiro a password de bloqueio nas Definições.');
  if (settings.locked !== on) {
    settings.locked = on;
    saveSettings();
  }
  if (on) {
    win?.webContents.closeDevTools();
    for (const w of BrowserWindow.getAllWindows()) hideForLock(w);
  } else {
    for (const w of hiddenByLock) if (!w.isDestroyed()) w.show();
    hiddenByLock.clear();
  }
  win?.webContents.send('lock:changed', publicSettings());
  if (tray) updateTray(); // «Bloquear» só com a app desbloqueada
}

/** Bloqueia sozinho: o Windows foi bloqueado, ou ninguém mexe no computador há tempo suficiente. */
function autoLock(): void {
  if (!settings.locked && settings.lockHash && settings.autoLockMinutes > 0) setLocked(true);
}

// ---------------------------------------------------------------- aparência
//
// O título das janelas, o ícone (da janela e da bandeja) e o fundo do ecrã de
// bloqueio. Os ícones que vêm com a app estão em assets/icons (feitos por
// icons.mjs). As imagens que o utilizador carrega ficam em
// %APPDATA%\COMPILOT\appearance, primeiro num ficheiro «.new» que só passa a
// valer quando as Definições são guardadas: Cancelar deixa tudo como estava.

const MAX_TITLE = 60;
const MAX_ICON_BYTES = 5 * 1024 * 1024;
const MAX_LOCK_BYTES = 10 * 1024 * 1024;
const ICON_SIDE = 256;
const appearanceDir = () => join(app.getPath('userData'), 'appearance');
const iconFile = () => join(appearanceDir(), 'icon.png');
const lockFile = () => join(appearanceDir(), 'lock-background');
const staged = (file: string) => file + '.new';
const presetFile = (id: string) => join(app.getAppPath(), 'assets', 'icons', `${id}.png`);

const appTitle = () => settings.windowTitle || 'COMPILOT';

function validNotifySound(v: unknown): v is string {
  return v === '' || NOTIFY_SOUNDS.some((n) => n.id === v);
}

function clampVolume(v: unknown): number {
  return typeof v === 'number' && Number.isFinite(v) ? Math.min(100, Math.max(1, Math.round(v))) : defaults.notifyVolume;
}

function validLockBackground(v: unknown): v is string {
  return v === '' || v === 'custom' || LOCK_BACKGROUNDS.some((b) => b.id === v);
}

let iconCache: NativeImage | null = null;

/** O ícone escolhido. Sem a imagem carregada (apagada à mão), vale o da app. */
function appIconImage(): NativeImage {
  if (iconCache) return iconCache;
  let img: NativeImage | null = null;
  // readFileSync, e não nativeImage.createFromPath: só o fs lê de dentro do app.asar.
  const load = (file: string) => {
    try {
      const i = nativeImage.createFromBuffer(readFileSync(file));
      return i.isEmpty() ? null : i;
    } catch {
      return null;
    }
  };
  if (settings.appIcon === 'custom') img = load(iconFile());
  if (!img && settings.appIcon !== 'custom') img = load(presetFile(settings.appIcon));
  img ??= load(presetFile(defaults.appIcon)) ?? nativeImage.createEmpty();
  iconCache = img;
  return img;
}

/** A bandeja usa 16 px (24 e 32 com o ecrã ampliado): reduzido aqui, fica mais nítido. */
function trayImage(src: NativeImage): NativeImage {
  if (src.isEmpty()) return src;
  const out = nativeImage.createEmpty();
  for (const [scaleFactor, px] of [[1, 16], [1.5, 24], [2, 32]] as const) {
    out.addRepresentation({ scaleFactor, buffer: src.resize({ width: px, height: px, quality: 'best' }).toPNG() });
  }
  return out;
}

// ---------------------------------------------------------------- bandeja
//
// Fechar a janela no X só a esconde: o agent, a ligação ao hub e os pedidos em
// curso continuam, por isso as conversas (também as da app móvel) não perdem as
// ferramentas desta máquina. Sai-se por «Sair», no ícone. A app arranca com a
// sessão do Windows da mesma maneira, sem abrir a janela.

let tray: Tray | null = null;

/** A app está a sair: fechar a janela já não a esconde. */
let quitting = false;

/** O argumento com que o Windows arranca a app ao iniciar a sessão. */
const HIDDEN_FLAG = '--hidden';
/** O nome no registo do Windows: fixo, porque o AppUserModelID muda com o ícone. */
const LOGIN_NAME = 'COMPILOT';

/**
 * Acerta o arranque com o Windows com as definições. Sem force não se mexe no
 * que já lá está: quem o desligou no Gestor de Tarefas não o vê ligar-se outra vez.
 */
function applyLogin(force = false): void {
  // Só na app instalada: em desenvolvimento o exe é o electron.exe.
  if (process.platform !== 'win32' || !app.isPackaged) return;
  // Entre aspas: o Electron escreve o caminho tal como vem, e a pasta pode ter espaços.
  const item = { path: `"${process.execPath}"`, args: [HIDDEN_FLAG] };
  try {
    // launchItems e não openAtLogin: esse vem falso com argumentos ou desligado no Gestor de Tarefas.
    const there = app.getLoginItemSettings(item).launchItems.filter((i) => i.name === LOGIN_NAME);
    const same = there.some((i) => i.path.toLowerCase() === process.execPath.toLowerCase());
    if (settings.openAtLogin ? same && !force : !there.length) return;
    app.setLoginItemSettings({ ...item, name: LOGIN_NAME, openAtLogin: settings.openAtLogin });
  } catch (err) {
    fileLog(`${stamp()} COMPILOT: arranque com o Windows: ${err instanceof Error ? err.message : String(err)}`);
  }
}

/** O X da janela: esconde-a, se for essa a opção e houver por onde voltar. */
function hideToTray(e: { preventDefault(): void }): void {
  if (quitting || !settings.closeToTray || !tray || !win) return;
  e.preventDefault();
  // Com password, abrir a app pede-a sempre: voltar da bandeja também.
  if (settings.lockHash && !settings.locked) setLocked(true);
  win.hide();
  if (settings.trayHint || process.platform !== 'win32') return;
  settings.trayHint = true;
  saveSettings();
  tray.displayBalloon({
    iconType: 'custom',
    icon: appIconImage(),
    noSound: true,
    title: `${appTitle()} continua a trabalhar`,
    content: 'Está aqui, junto ao relógio. Para o fechar mesmo, usa «Sair» neste ícone.',
  });
}

function showMain(): void {
  if (!win) return;
  if (win.isMinimized()) win.restore();
  if (!win.isVisible()) win.show();
  win.focus();
}

/** Cria a bandeja, ou acerta-a com as definições (ícone, título, «Bloquear»). */
function updateTray(): void {
  const img = trayImage(appIconImage());
  if (!tray) {
    tray = new Tray(img);
    tray.on('click', showMain);
  } else {
    tray.setImage(img);
  }
  tray.setToolTip(appTitle());
  tray.setContextMenu(
    Menu.buildFromTemplate([
      { label: 'Abrir', click: showMain },
      {
        label: 'Bloquear',
        enabled: !!settings.lockHash && !settings.locked,
        click: () => {
          if (settings.lockHash && !settings.locked) setLocked(true);
        },
      },
      { type: 'separator' },
      { label: 'Sair', click: () => app.quit() },
    ]),
  );
}

/** Só na app instalada: em desenvolvimento o exe é o electron.exe. */
const taskbarDetails = process.platform === 'win32' && app.isPackaged;

/**
 * A identidade da janela na barra de tarefas (uma por ícone, ver pinned.ts) e o
 * que pôr no atalho quando se afixa: o exe e o ícone escolhido. Sem isto, o
 * botão e o pin ficam com o ícone do COMPILOT.exe ou com um antigo.
 */
function setTaskbarDetails(w: BrowserWindow): void {
  if (!taskbarDetails || w.isDestroyed()) return;
  const icon = taskbarIcon(appearanceDir(), appIconImage());
  if (!icon) return;
  app.setAppUserModelId(icon.appId);
  nameIdentity(icon, appTitle(), appIconImage(), (line) => fileLog(`${stamp()} COMPILOT: ${line}`));
  w.setAppDetails({
    appId: icon.appId,
    appIconPath: icon.file,
    appIconIndex: 0,
    relaunchCommand: `"${process.execPath}"`,
    relaunchDisplayName: appTitle(),
  });
}

/** win.setIcon só existe no Windows e no Linux; no macOS o ícone é o da app. */
function setWindowIcon(w: BrowserWindow, icon: NativeImage): void {
  if (process.platform !== 'darwin' && !w.isDestroyed()) w.setIcon(icon);
}

/** Aplica o título e o ícone a todas as janelas abertas e à bandeja. */
function applyAppearance(): void {
  iconCache = null;
  const icon = appIconImage();
  for (const w of BrowserWindow.getAllWindows()) {
    setWindowIcon(w, icon);
    setTaskbarDetails(w);
  }
  win?.setTitle(appTitle());
  for (const v of viewers.values()) if (!v.win.isDestroyed()) v.win.setTitle(viewerTitle(v.payload));
  browserTitleChanged();
  updateTray();
  syncPinned();
}

/** Tipo da imagem, pelos primeiros bytes (a extensão do ficheiro pode mentir). Sem SVG: pode levar código. */
function imageMime(b: Buffer): string | null {
  if (b.length >= 8 && b.subarray(0, 8).equals(Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]))) return 'image/png';
  if (b.length >= 3 && b[0] === 0xff && b[1] === 0xd8 && b[2] === 0xff) return 'image/jpeg';
  if (b.length >= 12 && b.toString('latin1', 0, 4) === 'RIFF' && b.toString('latin1', 8, 12) === 'WEBP') return 'image/webp';
  if (b.length >= 6 && /^GIF8[79]a$/.test(b.toString('latin1', 0, 6))) return 'image/gif';
  return null;
}

/** Reduz a imagem a ICON_SIDE no lado maior e põe-na num quadrado transparente: o Windows estica os ícones que não são quadrados. */
function iconFromImage(src: NativeImage): NativeImage {
  let img = src;
  const { width, height } = img.getSize();
  const k = ICON_SIDE / Math.max(width, height);
  if (k < 1) img = img.resize({ width: Math.max(1, Math.round(width * k)), height: Math.max(1, Math.round(height * k)), quality: 'best' });
  const { width: w, height: h } = img.getSize();
  if (w === h) return img;
  const bitmap = img.toBitmap(); // BGRA, linha a linha
  if (bitmap.length !== w * h * 4) return img; // formato inesperado: fica como está
  const side = Math.max(w, h);
  const out = Buffer.alloc(side * side * 4); // transparente
  const ox = Math.floor((side - w) / 2);
  const oy = Math.floor((side - h) / 2);
  for (let y = 0; y < h; y++) bitmap.copy(out, ((y + oy) * side + ox) * 4, y * w * 4, (y + 1) * w * 4);
  return nativeImage.createFromBitmap(out, { width: side, height: side });
}

async function pickImage(title: string, extensions: string[]): Promise<string | null> {
  if (!win) return null;
  const r = await dialog.showOpenDialog(win, { title, properties: ['openFile'], filters: [{ name: 'Imagens', extensions }] });
  return r.canceled || !r.filePaths.length ? null : r.filePaths[0];
}

function readLockImage(file: string): LockImage | null {
  try {
    const data = readFileSync(file);
    const mime = imageMime(data);
    return mime ? { mime, data: data.toString('base64') } : null;
  } catch {
    return null;
  }
}

function applyPatch(p: SettingsPatch): void {
  // A aparência é conferida antes de mudar o resto: se falhar, nada muda.
  const commitAppearance = checkAppearancePatch(p);
  const str = (v: unknown, cur: string) => (typeof v === 'string' ? v.trim() : cur);
  const hubMode = p.hubMode ?? settings.hubMode;
  if (hubMode !== 'relay' && hubMode !== 'direct') throw new Error('Modo de ligação ao hub inválido.');
  const hubAddr = str(p.hubAddr, settings.hubAddr);
  if (hubMode === 'direct') {
    const error = hubAddressError(hubAddr);
    if (error) throw new Error(error);
  }
  settings.relayUrl = str(p.relayUrl, settings.relayUrl);
  settings.relayRoom = str(p.relayRoom, settings.relayRoom) || defaults.relayRoom;
  settings.adminRoom = str(p.adminRoom, settings.adminRoom) || defaults.adminRoom;
  settings.adminTarget = str(p.adminTarget, settings.adminTarget) || defaults.adminTarget;
  if (typeof p.adminMinutes === 'number' && Number.isFinite(p.adminMinutes)) {
    settings.adminMinutes = Math.min(240, Math.max(1, Math.round(p.adminMinutes)));
  }
  if (typeof p.serverRelay === 'boolean') settings.serverRelay = p.serverRelay;
  settings.serverRoom = str(p.serverRoom, settings.serverRoom);
  if (Array.isArray(p.roots)) {
    settings.roots = [...new Set(p.roots.filter((r) => typeof r === 'string' && r.trim() !== '').map((r) => r.trim()))];
  }
  if (p.executor === 'claude' || p.executor === 'copilot') settings.executor = p.executor;
  if (typeof p.sessionPrefix === 'string') {
    const prefix = p.sessionPrefix.replace(/\s+/g, ' ').trim();
    if ([...prefix].length > MAX_PREFIX) throw new Error(`O prefixo das conversas tem no máximo ${MAX_PREFIX} caracteres.`);
    settings.sessionPrefix = prefix;
  }
  if (typeof p.machineName === 'string') {
    const name = p.machineName.replace(/\s+/g, ' ').trim();
    if ([...name].length > MAX_MACHINE_NAME) throw new Error(`O nome da máquina tem no máximo ${MAX_MACHINE_NAME} caracteres.`);
    settings.machineName = name;
  }
  if (p.machineShare === '' || p.machineShare === 'read' || p.machineShare === 'write') settings.machineShare = p.machineShare;
  if (typeof p.machineVisible === 'boolean') settings.machineVisible = p.machineVisible;
  if (typeof p.machineScreen === 'boolean') settings.machineScreen = p.machineScreen;
  if (typeof p.closeToTray === 'boolean') settings.closeToTray = p.closeToTray;
  if (typeof p.openAtLogin === 'boolean' && p.openAtLogin !== settings.openAtLogin) {
    settings.openAtLogin = p.openAtLogin;
    applyLogin(true);
  }
  if (typeof p.defaultModel === 'string') {
    const m = p.defaultModel.trim();
    if (m !== '' && !modelRe.test(m)) throw new Error('Nome de modelo inválido (ex.: opus, sonnet ou claude-opus-5-5).');
    settings.defaultModel = m;
  }
  if (typeof p.defaultEffort === 'string') {
    const e = p.defaultEffort.trim().toLowerCase();
    if (e !== '' && !EFFORTS.includes(e)) throw new Error('Esforço inválido: use low, medium, high, xhigh ou max.');
    settings.defaultEffort = e;
  }
  if (p.autoLockMinutes !== undefined) settings.autoLockMinutes = clampAutoLock(p.autoLockMinutes);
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
  commitAppearance();
  settings.hubMode = hubMode;
  settings.hubAddr = hubAddr;
}

/**
 * Confere a parte da aparência sem mexer em nada, e devolve o que a aplica
 * (troca os ficheiros carregados e muda as definições).
 */
function checkAppearancePatch(p: SettingsPatch): () => void {
  const title = typeof p.windowTitle === 'string' ? p.windowTitle.replace(/\s+/g, ' ').trim() : settings.windowTitle;
  if ([...title].length > MAX_TITLE) throw new Error(`O título da janela tem no máximo ${MAX_TITLE} caracteres.`);
  const icon = typeof p.appIcon === 'string' ? p.appIcon : settings.appIcon;
  if (icon !== 'custom' && !ICON_PRESETS.some((i) => i.id === icon)) throw new Error('Esse ícone não existe.');
  const lockBg = typeof p.lockBackground === 'string' ? p.lockBackground : settings.lockBackground;
  if (!validLockBackground(lockBg)) throw new Error('Esse fundo do bloqueio não existe.');
  const sound = typeof p.notifySound === 'string' ? p.notifySound : settings.notifySound;
  if (!validNotifySound(sound)) throw new Error('Esse som não existe.');
  // Uma imagem carregada agora vale só se for a escolhida. Sem o «.new», já foi
  // trocada por um Guardar anterior que falhou depois (no relay do servidor):
  // vale a que lá está. Já escolhida antes e apagada à mão, não impede de
  // guardar o resto: fica o ícone (ou o fundo) da app.
  const iconUp = icon === 'custom' && p.appIconUploaded === true;
  const lockUp = lockBg === 'custom' && p.lockBackgroundUploaded === true;
  const iconNew = iconUp && existsSync(staged(iconFile()));
  const lockNew = lockUp && existsSync(staged(lockFile()));
  if (icon === 'custom' && (iconUp || settings.appIcon !== 'custom') && !iconNew && !existsSync(iconFile())) {
    throw new Error('Carrega primeiro uma imagem para o ícone.');
  }
  if (lockBg === 'custom' && (lockUp || settings.lockBackground !== 'custom') && !lockNew && !existsSync(lockFile())) {
    throw new Error('Carrega primeiro uma imagem para o fundo do bloqueio.');
  }
  return () => {
    if (iconNew) renameSync(staged(iconFile()), iconFile());
    if (lockNew) renameSync(staged(lockFile()), lockFile());
    settings.windowTitle = title;
    settings.appIcon = icon;
    settings.lockBackground = lockBg;
    if (typeof p.lockHideForm === 'boolean') settings.lockHideForm = p.lockHideForm;
    settings.notifySound = sound;
    if (typeof p.notifyOnlyAway === 'boolean') settings.notifyOnlyAway = p.notifyOnlyAway;
    if (p.notifyVolume !== undefined) settings.notifyVolume = clampVolume(p.notifyVolume);
  };
}

function agentPath(): string {
  const exe = process.platform === 'win32' ? 'controller-agent.exe' : 'controller-agent';
  if (app.isPackaged) return join(process.resourcesPath, exe);
  const os = process.platform === 'win32' ? 'windows' : process.platform;
  return join(app.getAppPath(), '..', 'bin', os, exe);
}

/**
 * O log do agent também fica em disco (%APPDATA%\COMPILOT\agent.log), para se
 * saber depois porque é que a ligação caiu. Passados 2 MB, o atual passa a
 * agent.log.1 (substitui o anterior) e começa-se outro.
 */
const LOG_MAX = 2 * 1024 * 1024;
const logPath = () => join(app.getPath('userData'), 'agent.log');

/** Data e hora como o Go as escreve nas linhas do agent: 2026/12/13 19:27:37. */
function stamp(d = new Date()): string {
  const p = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}/${p(d.getMonth() + 1)}/${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

function fileLog(line: string): void {
  try {
    const p = logPath();
    if (existsSync(p) && statSync(p).size > LOG_MAX) renameSync(p, p + '.1');
    appendFileSync(p, line + '\n', { mode: 0o600 });
  } catch {
    // sem disco para o log: fica só o da memória
  }
}

function pushLog(line: string): void {
  fileLog(line);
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

/** O hub direto tem prioridade. Só o --serve pode ainda usar o relay para administração. */
function linkArgs(mode: 'serve' | 'proxy'): { args: string[]; env: NodeJS.ProcessEnv } | { error: string } {
  const direct = settings.hubMode === 'direct';
  if (direct) {
    const error = hubAddressError(settings.hubAddr);
    if (error) return { error };
  }
  const token = direct && mode === 'proxy' ? '' : decrypt(settings.tokenEnc);
  const password = decrypt(settings.passwordEnc);
  const missing: string[] = [];
  if (!direct && !settings.relayUrl) missing.push('endereço do relay');
  if (!direct && !token) missing.push('token do relay');
  if (!password) missing.push('password do link');
  if (missing.length) return { error: `Falta configurar: ${missing.join(', ')}.` };
  // Só valem as Definições, mesmo no Windows (nomes sem distinção de maiúsculas).
  const env = { ...process.env };
  for (const key of Object.keys(env)) {
    if (/^CONTROLLER_(HUB|PASSWORD(_FD)?|RELAY(_TOKEN|_PIN|_ROOM)?)$/i.test(key)) delete env[key];
  }
  env.CONTROLLER_PASSWORD = password;
  if (direct) env.CONTROLLER_HUB = settings.hubAddr;
  const args: string[] = [];
  if (settings.relayUrl && token) {
    env.CONTROLLER_RELAY = settings.relayUrl;
    env.CONTROLLER_RELAY_TOKEN = token;
    args.push('--relay-room', settings.relayRoom);
  }
  return { args, env };
}

/** Lança o agent com as definições atuais. Resolve quando ele diz onde escuta, ou falha. */
function startAgent(): Promise<AgentState> {
  stopAgent();
  const gen = generation;
  const done = (s: AgentState) => {
    if (gen === generation) setAgentState(s);
    return s;
  };

  const link = linkArgs('serve');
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
          fileLog(`${stamp()} COMPILOT: agent ${info.version ?? ''} a correr (pid ${proc.pid})`);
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
      fileLog(`${stamp()} COMPILOT: agent (pid ${proc.pid}) terminou, código ${code}${gen === generation ? '' : ' (substituído)'}`);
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
// Os artefactos do claude.ai chegam do hub e são mostrados numa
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

/** Título da janela da cópia: diz que é uma cópia e como a atualizar. */
function viewerTitle(a: ArtifactPayload): string {
  const where = a.source === 'fetch' ? 'cópia buscada ao claude.ai' : 'cópia guardada no hub';
  return `${a.title || 'Artefacto'} — ${where} (F5 atualiza) — ${appTitle()}`;
}

function showArtifact(a: ArtifactPayload): void {
  const files = new Map<string, { type: string; data: Buffer }>();
  for (const f of a.files) files.set(f.path, { type: f.mediaType || 'application/octet-stream', data: Buffer.from(f.data, 'base64') });
  let v = viewers.get(a.id);
  if (v && !v.win.isDestroyed()) {
    v.payload = a;
    v.files = files;
    v.win.setTitle(viewerTitle(a));
    v.win.webContents.reloadIgnoringCache();
    if (v.win.isMinimized()) v.win.restore();
    v.win.focus();
    return;
  }
  const host = `a${++viewerSeq}`;
  const win = new BrowserWindow({
    width: 1100,
    height: 820,
    title: viewerTitle(a),
    autoHideMenuBar: true,
    backgroundColor: '#ffffff',
    webPreferences: {
      session: viewerSession(),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
    },
  });
  win.removeMenu();
  const viewer: Viewer = { host, win, payload: a, files };
  viewers.set(a.id, viewer);
  win.webContents.setWindowOpenHandler(() => ({ action: 'deny' }));
  win.webContents.on('will-navigate', (e, url) => {
    if (!url.startsWith(`${ART_SCHEME}://${host}/`)) e.preventDefault();
  });
  win.webContents.on('before-input-event', (e, input) => {
    if (input.type !== 'keyDown') return;
    if (input.key === 'F12') win.webContents.toggleDevTools();
    // F5 / Ctrl+R: pede ao COMPILOT a versão atual (do hub, ou de novo ao claude.ai).
    else if (input.key === 'F5' || ((input.control || input.meta) && input.key.toLowerCase() === 'r')) {
      e.preventDefault();
      mainWin()?.webContents.send('artifact:refresh', viewer.payload.url);
    }
  });
  win.on('closed', () => {
    if (viewers.get(a.id)?.win === win) viewers.delete(a.id);
  });
  win.on('page-title-updated', (e) => e.preventDefault());
  void win.loadURL(`${ART_SCHEME}://${host}/index.html`);
}

function createWindow(hidden: boolean): void {
  win = new BrowserWindow({
    width: 1240,
    height: 820,
    minWidth: 820,
    minHeight: 520,
    backgroundColor: '#15171c',
    title: appTitle(),
    icon: appIconImage(),
    autoHideMenuBar: true,
    // Só aparece depois de «win» estar atribuída: ao abrir bloqueado, o bloqueio
    // esconde todas as janelas que não sejam esta.
    show: false,
    webPreferences: {
      preload: join(__dirname, 'preload.js'),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
    },
  });
  win.removeMenu();
  // O título é o das Definições, não o <title> da página.
  win.on('page-title-updated', (e) => e.preventDefault());
  confirmFileClose(win, () => {
    quitting = false;
  });
  win.on('close', hideToTray);
  if (!hidden) win.show();
  win.loadFile(join(__dirname, 'index.html'));
  // Ligações nas respostas do Claude (artefactos incluídos) abrem no browser
  // do COMPILOT, que navega pelo hub: nunca na rede local.
  win.webContents.setWindowOpenHandler(({ url }) => {
    if (/^https?:\/\//i.test(url) && !settings.locked) openBrowser(url);
    return { action: 'deny' };
  });
  win.webContents.on('will-navigate', (e) => e.preventDefault());
  win.webContents.on('before-input-event', (_e, input) => {
    // Bloqueado, as ferramentas de programador não abrem: tiravam o ecrã de bloqueio.
    if (input.type === 'keyDown' && input.key === 'F12' && !settings.locked) win?.webContents.toggleDevTools();
  });
  win.on('closed', () => {
    win = null;
  });
}

if (!app.requestSingleInstanceLock()) {
  app.quit();
} else {
  // O arranque com o Windows não abre a janela de uma app que já esteja a correr.
  app.on('second-instance', (_e, argv) => {
    if (!argv.includes(HIDDEN_FLAG)) showMain();
  });

  app.whenReady().then(() => {
    loadSettings();

    ipcMain.handle('lock:password', (_e, current: unknown, next: unknown) => {
      if (settings.locked) throw new Error('O COMPILOT está bloqueado.');
      if (settings.lockHash && !(typeof current === 'string' && checkLock(current))) throw new Error('A password de bloqueio atual não está certa.');
      const pw = typeof next === 'string' ? next : '';
      if (pw === '') {
        delete settings.lockHash;
      } else {
        if (pw.length < 4 || pw.length > 256) throw new Error('A password de bloqueio tem de ter entre 4 e 256 caracteres.');
        settings.lockHash = hashLock(pw);
      }
      saveSettings();
      if (tray) updateTray();
      return publicSettings();
    });
    ipcMain.handle('lock:lock', () => {
      setLocked(true);
      return publicSettings();
    });
    ipcMain.handle('lock:unlock', (_e, password: unknown): UnlockResult => {
      if (!settings.locked) return { ok: true, settings: publicSettings() };
      const wait = lockWaitUntil - Date.now();
      if (wait > 0) return { ok: false, waitMs: wait, settings: publicSettings() };
      if (typeof password === 'string' && checkLock(password)) {
        lockFails = 0;
        setLocked(false);
        return { ok: true, settings: publicSettings() };
      }
      lockFails++;
      // 5 erradas seguidas: 30 s de espera, e o dobro a cada nova (até 10 minutos).
      if (lockFails >= 5) lockWaitUntil = Date.now() + Math.min(600_000, 30_000 * 2 ** (lockFails - 5));
      return { ok: false, waitMs: Math.max(0, lockWaitUntil - Date.now()), settings: publicSettings() };
    });
    // Uma janela que apareça com o COMPILOT bloqueado fica escondida até ao desbloqueio.
    app.on('browser-window-created', (_e, w) => {
      setWindowIcon(w, appIconImage());
      setTaskbarDetails(w);
      w.on('show', () => {
        if (settings.locked) hideForLock(w);
      });
      w.on('closed', () => hiddenByLock.delete(w));
    });
    powerMonitor.on('lock-screen', autoLock);
    setInterval(() => {
      if (settings.autoLockMinutes > 0 && powerMonitor.getSystemIdleTime() >= settings.autoLockMinutes * 60) autoLock();
    }, 15_000);

    ipcMain.handle('settings:get', () => publicSettings());
    // Variáveis de ambiente desta máquina (módulo das Definições).
    const unlocked = () => {
      if (settings.locked) throw new Error('O COMPILOT está bloqueado.');
    };
    registerFiles(unlocked, () => agentState, () => settings.instanceId);
    ipcMain.handle('env:list', () => (unlocked(), listEnv()));
    ipcMain.handle('env:reveal', (_e, scope: string, name: string) => (unlocked(), revealEnv(scope, name)));
    ipcMain.handle('env:set', (_e, name: string, value: string) => (unlocked(), setEnv(name, value)));
    ipcMain.handle('env:delete', (_e, name: string) => (unlocked(), deleteEnv(name)));
    ipcMain.handle('settings:set', async (_e, patch: SettingsPatch) => {
      if (settings.locked) throw new Error('O COMPILOT está bloqueado.');
      // Só o que o agent usa pede um agent novo. As pastas (pontos de partida
      // que a interface mostra), o prefixo e a máquina (a interface manda-os ao agent) e o
      // modelo e esforço por omissão (vão em cada pedido) mudam sem desligar do hub.
      const agentView = () => {
        const { roots, sessionPrefix, machineName, machineShare, machineVisible, machineScreen, closeToTray, openAtLogin, trayHint, defaultModel, defaultEffort, lockHash, locked, autoLockMinutes, serverRelay, serverRoom, windowTitle, appIcon, lockBackground, lockHideForm, notifySound, notifyOnlyAway, notifyVolume, ...rest } = settings;
        return JSON.stringify(rest);
      };
      const before = agentView();
      const serverBefore = { on: settings.serverRelay, room: settings.serverRoom };
      applyPatch(patch ?? {});
      // Com o relay do servidor ligado (ou acabado de desligar), o ficheiro fica
      // igual às definições. Desligado antes e depois, não é tocado: pode ter
      // sido o instalador a pô-lo lá.
      let serverErr: Error | null = null;
      if (settings.serverRelay || serverBefore.on) {
        try {
          // Selado, não há como ler o que lá está: entrega-se sempre.
          if (serverSealedPub() || readServerRelay() !== serverRelayJson()) writeServerRelay();
        } catch (err) {
          serverErr = err as Error;
          // O ficheiro ficou como estava: as definições do servidor também.
          settings.serverRelay = serverBefore.on;
          settings.serverRoom = serverBefore.room;
        }
      }
      saveSettings();
      applyAppearance();
      if (!agentState.running || agentView() !== before) {
        await startAgent(); // as definições só valem num agent novo; a ligação ao hub cai
        browserSettingsChanged();
      }
      if (serverErr) throw serverErr;
      return publicSettings();
    });
    ipcMain.handle('agent:get', () => agentState);
    ipcMain.handle('agent:restart', () => startAgent());
    ipcMain.handle('copilot:get', () => detectCopilot());
    ipcMain.handle('log:get', () => logLines);
    ipcMain.handle('dialog:pickFolder', async () => {
      if (!win || settings.locked) return null;
      const r = await dialog.showOpenDialog(win, { properties: ['openDirectory'], title: 'Pasta do projeto que o COMPILOT pode usar' });
      return r.canceled || !r.filePaths.length ? null : r.filePaths[0];
    });

    // Lê um segredo de um ficheiro escolhido pelo utilizador, para preencher o campo.
    ipcMain.handle('dialog:readSecretFile', async () => {
      if (!win || settings.locked) return null;
      const r = await dialog.showOpenDialog(win, { properties: ['openFile'], title: 'Ficheiro com o segredo' });
      if (r.canceled || !r.filePaths.length) return null;
      const text = readFileSync(r.filePaths[0], 'utf8').replace(/^﻿/, '').trim();
      if (!text || text.length > 4096 || /[\r\n]/.test(text)) {
        throw new Error('O ficheiro tem de ter o segredo numa única linha.');
      }
      return text;
    });

    const toMain = (channel: string, data: unknown) => {
      if (!win || settings.locked) return;
      win.webContents.send(channel, data);
      if (win.isMinimized()) win.restore();
      win.focus();
    };
    initBrowser({
      agentPath,
      linkArgs: () => linkArgs('proxy'),
      log: pushLog,
      openCopy: (url) => toMain('artifact:open', url),
      title: appTitle,
    });
    // Bloqueado, nada abre: nem o browser nem a janela de um artefacto que acabe de ser publicado.
    ipcMain.handle('browser:open', (_e, url?: string) => {
      if (!settings.locked) openBrowser(typeof url === 'string' ? url : undefined);
    });
    ipcMain.handle('artifact:show', (_e, a: ArtifactPayload) => {
      if (!settings.locked) showArtifact(a);
    });

    ipcMain.handle('appearance:get', (): AppearanceInfo => {
      if (settings.locked) throw new Error('O COMPILOT está bloqueado.');
      const dataUrl = (file: string) => `data:image/png;base64,${readFileSync(file).toString('base64')}`;
      const icons = ICON_PRESETS.flatMap((p) => {
        try {
          return [{ ...p, dataUrl: dataUrl(presetFile(p.id)) }];
        } catch {
          return [];
        }
      });
      let customIcon = '';
      try {
        customIcon = dataUrl(iconFile());
      } catch {
        // nenhum carregado
      }
      return { icons, customIcon };
    });
    // Também bloqueado: é o ecrã de bloqueio que a mostra.
    ipcMain.handle('appearance:lockBackground', () => readLockImage(lockFile()));
    ipcMain.handle('appearance:uploadIcon', async () => {
      if (settings.locked) throw new Error('O COMPILOT está bloqueado.');
      const file = await pickImage('Imagem para o ícone', ['png', 'jpg', 'jpeg', 'ico']);
      if (!file) return null;
      if (statSync(file).size > MAX_ICON_BYTES) throw new Error('A imagem do ícone tem no máximo 5 MB.');
      const img = nativeImage.createFromPath(file);
      if (img.isEmpty()) throw new Error('Não consigo ler essa imagem: use PNG, JPEG ou ICO.');
      const { width, height } = img.getSize();
      if (Math.min(width, height) < 16) throw new Error('A imagem do ícone tem de ter pelo menos 16×16 píxeis.');
      const png = iconFromImage(img).toPNG();
      mkdirSync(appearanceDir(), { recursive: true });
      writeFileSync(staged(iconFile()), png);
      return `data:image/png;base64,${png.toString('base64')}`;
    });
    ipcMain.handle('appearance:uploadLockBackground', async () => {
      if (settings.locked) throw new Error('O COMPILOT está bloqueado.');
      const file = await pickImage('Imagem de fundo do ecrã de bloqueio', ['png', 'jpg', 'jpeg', 'webp', 'gif']);
      if (!file) return null;
      if (statSync(file).size > MAX_LOCK_BYTES) throw new Error('A imagem de fundo tem no máximo 10 MB.');
      const data = readFileSync(file);
      const mime = imageMime(data);
      if (!mime) throw new Error('Essa imagem não é PNG, JPEG, WebP nem GIF.');
      mkdirSync(appearanceDir(), { recursive: true });
      writeFileSync(staged(lockFile()), data);
      return { mime, data: data.toString('base64') };
    });

    createWindow(process.argv.includes(HIDDEN_FLAG));
    updateTray();
    applyLogin();
    // Só na app instalada: em desenvolvimento o exe é o electron.exe.
    if (app.isPackaged) {
      initPinned({
        pinsDir: join(app.getPath('appData'), 'Microsoft', 'Internet Explorer', 'Quick Launch', 'User Pinned', 'TaskBar'),
        iconDir: appearanceDir(),
        exe: process.execPath,
        icon: appIconImage,
        log: (line) => fileLog(`${stamp()} COMPILOT: ${line}`),
      });
    }
    void startAgent();
  });

  app.on('window-all-closed', () => app.quit());
  app.on('before-quit', () => {
    quitting = true;
  });
  // O editor ainda pode cancelar a saída depois de before-quit.
  app.on('will-quit', () => {
    tray?.destroy();
    tray = null;
    stopPinned();
    stopAgent();
    stopBrowser();
  });
}
