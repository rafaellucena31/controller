// Tipos partilhados entre o processo principal e a interface.

export type Executor = 'claude' | 'copilot';

/** Definições sem segredos: é isto que a interface vê. */
export interface PublicSettings {
  relayUrl: string;
  relayRoom: string;
  adminRoom: string;
  adminTarget: string;
  adminMinutes: number;
  roots: string[];
  executor: Executor;
  /** Código da instância: máquinas com o mesmo código partilham projetos e conversas. */
  instanceId: string;
  hasToken: boolean;
  hasPassword: boolean;
  /** Os segredos ficam cifrados pelo Windows (DPAPI); false se não for possível. */
  canEncrypt: boolean;
}

/** Alterações pedidas pela interface. Segredos vazios ou ausentes ficam como estão. */
export interface SettingsPatch {
  relayUrl?: string;
  relayRoom?: string;
  adminRoom?: string;
  adminTarget?: string;
  adminMinutes?: number;
  roots?: string[];
  executor?: Executor;
  instanceId?: string;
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

/** Uma anotação feita na janela do artefacto. */
export interface ArtifactNote {
  quote: string;
  note: string;
}

export interface ArtifactNotes {
  url: string;
  title: string;
  notes: ArtifactNote[];
  /** "artifact" (omissão): pede ao Claude para corrigir e republicar; "page": uma página qualquer. */
  kind?: 'artifact' | 'page';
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
  /** A janela de um artefacto enviou anotações para a conversa. */
  onArtifactNotes(cb: (n: ArtifactNotes) => void): () => void;
  /** A janela de um artefacto pediu para ser atualizada. */
  onArtifactRefresh(cb: (url: string) => void): () => void;
  /** Abre o browser que navega pelo hub (e vai a url, se houver). */
  openBrowser(url?: string): Promise<void>;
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
  /** Camada de notas ligada. */
  annotate: boolean;
  /** Notas guardadas para a página atual. */
  notes: number;
  /** A página é um artefacto do claude.ai (há cópia offline possível). */
  artifact: boolean;
}

export interface BrowserBarApi {
  state(): Promise<BrowserState | null>;
  go(text: string): void;
  cmd(c: 'back' | 'forward' | 'reload' | 'stop' | 'retry' | 'focus-page' | 'notes' | 'copy'): void;
  onState(cb: (s: BrowserState) => void): () => void;
  onFocusAddress(cb: () => void): () => void;
}
