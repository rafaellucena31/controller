// Tipos partilhados entre o processo principal e a interface.

// O esbuild escolhe o canal. Por omissão usam-se os nomes da app do dono.
declare const __GUEST_PAGE__: boolean;
const guestPage = typeof __GUEST_PAGE__ !== 'undefined' && __GUEST_PAGE__;
export const PRODUCT_NAME = guestPage ? 'assistente' : 'COMPILOT';
export const EVENT_PREFIX = guestPage ? 'hub_' : 'compilot_';

export type Executor = 'claude' | 'copilot';
export type HubMode = 'relay' | 'direct';

/** Formato host:porta do agent, incluindo [IPv6]:porta. Não resolve nomes na rede. */
export function hubAddressError(address: string): string {
  const value = address.trim();
  if (!value) return 'Falta o endereço do hub (host:porta).';
  const invalid = 'Indica o nome ou IP do hub e uma porta de 1 a 65535 (ex.: hub.local:5600).';
  const match = /^(\[[\da-f:.]+\]|[a-z\d.-]+):(\d{1,5})$/i.exec(value);
  if (!match || Number(match[2]) < 1 || Number(match[2]) > 65535) return invalid;
  const host = match[1];
  if (host.startsWith('[')) return URL.canParse(`http://${host}`) ? '' : invalid;
  if (/^[\d.]+$/.test(host)) {
    const parts = host.split('.');
    return parts.length === 4 && parts.every((p) => /^(0|[1-9]\d{0,2})$/.test(p) && Number(p) <= 255) ? '' : invalid;
  }
  const name = host.replace(/\.$/, '');
  return name.length <= 253 && name.split('.').every((part) => /^[a-z\d](?:[a-z\d-]{0,61}[a-z\d])?$/i.test(part)) ? '' : invalid;
}

/** Configuração do hub, lida por memory.relay.get. Não faz parte das definições locais. */
export interface MemoryRelayInfo {
  unreadable: boolean;
  pending: number;
  url: string;
  pin: string;
  hasToken: boolean;
  own: boolean;
  rooms: boolean;
  connectors: number;
}

/** Definições sem segredos: é isto que a interface vê. */
export interface PublicSettings {
  hubMode: HubMode;
  hubAddr: string;
  relayUrl: string;
  relayRoom: string;
  adminRoom: string;
  adminTarget: string;
  adminMinutes: number;
  /** O controller-server desta máquina fica sempre ligado ao relay das Definições. */
  serverRelay: boolean;
  /** Sala do controller-server no relay (vazio = serverRoomDefault). */
  serverRoom: string;
  /** Nome desta máquina em minúsculas: a sala do servidor por omissão. */
  serverRoomDefault: string;
  /** Ficheiro que o controller-server vigia; é onde o COMPILOT escreve o relay. */
  serverRelayFile: string;
  /** O ficheiro pode ser escrito: no Windows, só depois de o install-server.ps1 o criar. */
  serverRelayReady: boolean;
  roots: string[];
  executor: Executor;
  /** Código da instância: máquinas com o mesmo código partilham projetos e conversas. */
  instanceId: string;
  /** Vai à frente do título de cada conversa nova (vazio = nenhum). */
  sessionPrefix: string;
  /** O id com que esta máquina se apresenta ao hub; gerado na primeira execução. */
  machineId: string;
  /** O nome desta máquina no hub (vazio = o prefixo das conversas e o nome na rede). */
  machineName: string;
  /** O que esta máquina aceita de pedidos feitos noutros dispositivos (a app móvel). */
  machineShare: MachineShare;
  /** A máquina aparece a ligações de outras instâncias, com o código desta. */
  machineVisible: boolean;
  /** Os outros dispositivos desta instância (a app móvel) podem ver e controlar o ecrã desta máquina. */
  machineScreen: boolean;
  /** O nome desta máquina na rede. */
  hostName: string;
  /** Modelo quando o compositor está em «omissão» (vazio = o do Claude Code). */
  defaultModel: string;
  /** Esforço quando o compositor está em «omissão» (vazio = o do Claude Code). */
  defaultEffort: string;
  hasToken: boolean;
  hasPassword: boolean;
  /** Os segredos ficam cifrados pelo Windows (DPAPI); false se não for possível. */
  canEncrypt: boolean;
  /** Há uma password de bloqueio definida. */
  hasLock: boolean;
  /** A janela está bloqueada: só a password a destapa. O trabalho em curso continua. Com password, a app abre assim. */
  locked: boolean;
  /** Bloqueia sozinho ao fim destes minutos sem ninguém ao computador (0 = nunca). */
  autoLockMinutes: number;
  /** Título das janelas (vazio = «COMPILOT»). */
  windowTitle: string;
  /** Ícone da janela e da bandeja: um id de ICON_PRESETS, ou 'custom' (a imagem carregada). */
  appIcon: string;
  /** Fundo do ecrã de bloqueio: '' (o do tema), um id de LOCK_BACKGROUNDS, ou 'custom' (a imagem carregada). */
  lockBackground: string;
  /** Bloqueado, a caixa da password só aparece depois de LOCK_REVEAL_CLICKS cliques no fundo. */
  lockHideForm: boolean;
  /** Som quando um pedido é respondido: '' (nenhum) ou um id de NOTIFY_SOUNDS. */
  notifySound: string;
  /** Com som: só toca quando a janela do COMPILOT não está em primeiro plano. */
  notifyOnlyAway: boolean;
  /** Volume do aviso, 1 a 100. */
  notifyVolume: number;
}

/** Ícones que vêm com a app: app/assets/icons/<id>.png, feitos por app/icons.mjs. */
export const ICON_PRESETS: readonly { id: string; label: string }[] = [
  { id: 'compilot', label: 'COMPILOT' },
  { id: 'code', label: 'Código' },
  { id: 'terminal', label: 'Terminal' },
  { id: 'database', label: 'Base de dados' },
  { id: 'gear', label: 'Engrenagem' },
  { id: 'chart', label: 'Gráfico' },
  { id: 'spark', label: 'Faísca' },
];

/** Fundos do ecrã de bloqueio que vêm com a app: só CSS, sem ficheiros. */
export const LOCK_BACKGROUNDS: readonly { id: string; label: string; css: string }[] = [
  { id: 'night', label: 'Noite', css: 'radial-gradient(ellipse at 30% 20%, #1e293b 0%, #0b1020 60%, #05070d 100%)' },
  { id: 'ocean', label: 'Oceano', css: 'linear-gradient(135deg, #0f2027 0%, #203a43 50%, #2c5364 100%)' },
  { id: 'dusk', label: 'Crepúsculo', css: 'linear-gradient(160deg, #2b1055 0%, #5b4a9e 55%, #7597de 100%)' },
  { id: 'forest', label: 'Floresta', css: 'linear-gradient(135deg, #0b3d2e 0%, #145a32 50%, #1e8449 100%)' },
  { id: 'ember', label: 'Brasa', css: 'linear-gradient(135deg, #3a0d0d 0%, #8e2b0b 55%, #d35400 100%)' },
  { id: 'dots', label: 'Pontos', css: 'radial-gradient(#ffffff1f 1.5px, transparent 1.5px) 0 0 / 22px 22px, #0f172a' },
  { id: 'grid', label: 'Grelha', css: 'linear-gradient(#ffffff12 1px, transparent 1px) 0 0 / 28px 28px, linear-gradient(90deg, #ffffff12 1px, transparent 1px) 0 0 / 28px 28px, #111827' },
];

/** Sons do aviso de pedido respondido: discretos (curtos e baixos), feitos na hora com Web Audio, sem ficheiros. */
export const NOTIFY_SOUNDS: readonly { id: string; label: string }[] = [
  { id: 'soft', label: 'Suave' },
  { id: 'drop', label: 'Gota' },
  { id: 'chime', label: 'Sino baixo' },
];

/** Cliques seguidos no fundo do ecrã de bloqueio que mostram a caixa da password (com lockHideForm). */
export const LOCK_REVEAL_CLICKS = 5;

/** Um ícone que se pode escolher, com a imagem para mostrar nas Definições. */
export interface IconChoice {
  id: string;
  label: string;
  /** PNG em data URL. */
  dataUrl: string;
}

/** O que as Definições mostram na parte da aparência. */
export interface AppearanceInfo {
  icons: IconChoice[];
  /** O ícone carregado pelo utilizador (PNG em data URL), ou '' se não houver. */
  customIcon: string;
}

/** Uma imagem de fundo do ecrã de bloqueio, como vem do processo principal. */
export interface LockImage {
  mime: string;
  /** Conteúdo em base64. */
  data: string;
}

/** Resposta a uma tentativa de desbloquear. */
export interface UnlockResult {
  ok: boolean;
  /** Demasiadas tentativas erradas: só aceita outra daqui a estes milissegundos. */
  waitMs?: number;
  settings: PublicSettings;
}

/** Alterações pedidas pela interface. Segredos vazios ou ausentes ficam como estão. */
export interface SettingsPatch {
  hubMode?: HubMode;
  hubAddr?: string;
  relayUrl?: string;
  relayRoom?: string;
  adminRoom?: string;
  adminTarget?: string;
  adminMinutes?: number;
  serverRelay?: boolean;
  serverRoom?: string;
  roots?: string[];
  executor?: Executor;
  instanceId?: string;
  sessionPrefix?: string;
  machineName?: string;
  machineShare?: MachineShare;
  machineVisible?: boolean;
  machineScreen?: boolean;
  defaultModel?: string;
  defaultEffort?: string;
  autoLockMinutes?: number;
  windowTitle?: string;
  appIcon?: string;
  /** Passa a valer a imagem do ícone carregada com uploadIcon (só com appIcon 'custom'). */
  appIconUploaded?: boolean;
  lockBackground?: string;
  /** Passa a valer a imagem de fundo carregada com uploadLockBackground (só com lockBackground 'custom'). */
  lockBackgroundUploaded?: boolean;
  lockHideForm?: boolean;
  notifySound?: string;
  notifyOnlyAway?: boolean;
  notifyVolume?: number;
  relayToken?: string;
  linkPassword?: string;
}

export interface AgentState {
  running: boolean;
  url?: string;
  token?: string;
  version?: string;
  /** Porque é que o agent não está a correr (definições em falta, erro ao arrancar). */
  error?: string;
}

export interface CopilotInfo {
  installed: boolean;
  version?: string;
}

/** Um ficheiro de um artefacto, como chega do hub (conteúdo em base64). */
export interface ArtifactFilePayload {
  path: string;
  mediaType: string;
  data: string;
}

/** Um artefacto do claude.ai copiado para o hub, para mostrar numa janela. */
export interface ArtifactPayload {
  id: string;
  url: string;
  title: string;
  /** "publish": copiado quando o Claude o publicou; "fetch": buscado ao claude.ai. */
  source: string;
  files: ArtifactFilePayload[];
}

/** Link de um artefacto do claude.ai. */
export const ARTIFACT_URL_RE = /^https:\/\/claude\.ai\/(?:code\/)?artifact\/[A-Za-z0-9-]{8,64}/;

/** Uma variável de ambiente desta máquina, sem o valor (fica no processo principal). */
export interface EnvVar {
  scope: 'user' | 'system';
  name: string;
  /** expand = REG_EXPAND_SZ (com %…% por expandir). */
  kind: 'string' | 'expand';
  length: number;
}

export interface ConversationFile {
  path: string;
  machine: 'hub' | 'compilot';
  host: string;
  instance?: string;
  action: 'created' | 'modified' | 'deleted';
  first: string;
  last: string;
  count: number;
  engine: 'claude' | 'codex' | 'agent';
  local: boolean;
  info?: FileInfo;
}

export interface FileInfo {
  kind: 'text' | 'binary' | 'large' | 'missing' | 'unavailable';
  size?: number;
  /** branch vazio = HEAD destacado; commit vazio = ramo ainda sem commits. */
  repo?: { name: string; branch: string; commit: string };
}

export interface FileText {
  text: string;
  bom: boolean;
  eol: '\n' | '\r\n';
  mixed?: string;
  version: string;
}

/** Quem está a ver o ecrã desta máquina, pelo que o agent diz em screen.status; null = ninguém. */
export function screenViewer(status: unknown): string | null {
  const st = status as { active?: unknown; viewer?: unknown } | null;
  if (!st || st.active !== true) return null;
  return typeof st.viewer === 'string' && st.viewer.trim() ? st.viewer : 'outro dispositivo';
}

export interface CompilotApi {
  sessionFiles(session: string, details?: boolean): Promise<ConversationFile[]>;
  fileInfo(session: string, path: string): Promise<FileInfo>;
  fileOpen(session: string, path: string): Promise<FileText>;
  fileSave(session: string, path: string, data: FileText): Promise<{ version: string; conflict: boolean }>;
  fileShow(session: string, path: string): Promise<void>;
  getSettings(): Promise<PublicSettings>;
  /** Variáveis de ambiente desta máquina (do utilizador e do sistema), sem os valores. */
  envList(): Promise<EnvVar[]>;
  /** O valor de uma variável, só quando a página o pede. */
  envReveal(scope: 'user' | 'system', name: string): Promise<string>;
  /** Cria ou altera uma variável do utilizador. */
  envSet(name: string, value: string): Promise<void>;
  /** Apaga uma variável do utilizador. */
  envDelete(name: string): Promise<void>;
  setSettings(patch: SettingsPatch): Promise<PublicSettings>;
  getAgent(): Promise<AgentState>;
  restartAgent(): Promise<AgentState>;
  getCopilot(): Promise<CopilotInfo>;
  pickFolder(): Promise<string | null>;
  readSecretFile(): Promise<string | null>;
  getLog(): Promise<string[]>;
  onAgent(cb: (s: AgentState) => void): () => void;
  onLog(cb: (line: string) => void): () => void;
  /** Abre (ou atualiza) a janela de um artefacto. */
  showArtifact(a: ArtifactPayload): Promise<void>;
  /** Pediu-se a cópia offline de um artefacto (a janela sem rede). */
  onArtifactOpen(cb: (url: string) => void): () => void;
  /** A janela de um artefacto pediu para ser atualizada (F5). */
  onArtifactRefresh(cb: (url: string) => void): () => void;
  /** Abre o browser que navega pelo hub (e vai a url, se houver). */
  openBrowser(url?: string): Promise<void>;
  /** O aviso «Ecrã partilhado com …» por cima de tudo; null tira-o. */
  screenBanner(viewer: string | null): Promise<void>;
  /** O «Parar» do aviso. */
  onScreenStop(cb: () => void): () => void;
  /** Define, muda ou (com next vazio) tira a password de bloqueio. current é a atual, se houver. */
  setLockPassword(current: string, next: string): Promise<PublicSettings>;
  /** Bloqueia a janela. */
  lock(): Promise<PublicSettings>;
  /** Tenta desbloquear com a password. */
  unlock(password: string): Promise<UnlockResult>;
  /** O bloqueio mudou sem ser por esta janela (bloqueio automático). */
  onLock(cb: (s: PublicSettings) => void): () => void;
  /** Os ícones que se podem escolher e o carregado, para as Definições. */
  getAppearance(): Promise<AppearanceInfo>;
  /** A imagem de fundo carregada para o ecrã de bloqueio, ou null se não houver. */
  getLockBackground(): Promise<LockImage | null>;
  /**
   * Escolhe uma imagem para o ícone e guarda-a à parte: só passa a valer ao
   * guardar as Definições com appIconUploaded. Devolve-a em PNG (data URL), ou
   * null se se cancelar.
   */
  uploadIcon(): Promise<string | null>;
  /** O mesmo para o fundo do ecrã de bloqueio (vale com lockBackgroundUploaded). */
  uploadLockBackground(): Promise<LockImage | null>;
}

/** Estado do túnel do browser até ao hub. */
export type TunnelState = 'down' | 'starting' | 'up';

/** O que a barra do browser mostra. */
export interface BrowserState {
  url: string;
  title: string;
  canBack: boolean;
  canForward: boolean;
  loading: boolean;
  tunnel: TunnelState;
  /** Porque é que o túnel não está de pé (a mensagem original). */
  error: string;
  /** O que essa mensagem quer dizer e o que fazer (null sem erro). */
  problem: { title: string; hint: string; code: string } | null;
  /** Onde fica o registo do browser, para o mostrar na página de erro. */
  logPath: string;
  /** Aviso do momento (página que não abriu, transferência). */
  note: string;
  /** A página é um artefacto do claude.ai (há cópia offline possível). */
  artifact: boolean;
}

export interface BrowserBarApi {
  state(): Promise<BrowserState | null>;
  go(text: string): void;
  cmd(c: 'back' | 'forward' | 'reload' | 'stop' | 'retry' | 'focus-page' | 'copy'): void;
  onState(cb: (s: BrowserState) => void): () => void;
  onFocusAddress(cb: () => void): () => void;
}

/** O que a máquina aceita de outros dispositivos: nada, só leitura, ou leitura e escrita. */
export type MachineShare = '' | 'read' | 'write';

/** Tamanho máximo do nome de uma máquina (o hub recusa mais). */
export const MAX_MACHINE_NAME = 60;

/**
 * O nome com que a máquina aparece no hub: o escolhido nas Definições ou, sem
 * ele, o prefixo das conversas (sem parênteses nem pontuação à volta) e o nome
 * na rede. Ex.: prefixo «[WS]» na máquina WSPTLWLB4M2W273 dá «WS WSPTLWLB4M2W273».
 */
export function machineDisplayName(name: string, prefix: string, host: string): string {
  const chosen = name.replace(/\s+/g, ' ').trim();
  if (chosen) return [...chosen].slice(0, MAX_MACHINE_NAME).join('');
  const tag = prefix.replace(/^[\s\[\](){}<>·:|\-–—]+|[\s\[\](){}<>·:|\-–—]+$/g, '').replace(/\s+/g, ' ');
  const auto = [tag, host.trim()].filter(Boolean).join(' ') || 'COMPILOT';
  return [...auto].slice(0, MAX_MACHINE_NAME).join('');
}
