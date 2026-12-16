// Tipos partilhados entre o processo principal e a interface.

export type Executor = 'claude' | 'copilot';

/** Definições sem segredos: é isto que a interface vê. */
export interface PublicSettings {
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
  defaultModel?: string;
  defaultEffort?: string;
  autoLockMinutes?: number;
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

export interface CompilotApi {
  getSettings(): Promise<PublicSettings>;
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
  /** Define, muda ou (com next vazio) tira a password de bloqueio. current é a atual, se houver. */
  setLockPassword(current: string, next: string): Promise<PublicSettings>;
  /** Bloqueia a janela. */
  lock(): Promise<PublicSettings>;
  /** Tenta desbloquear com a password. */
  unlock(password: string): Promise<UnlockResult>;
  /** O bloqueio mudou sem ser por esta janela (bloqueio automático). */
  onLock(cb: (s: PublicSettings) => void): () => void;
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
  /** Porque é que o túnel não está de pé. */
  error: string;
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
