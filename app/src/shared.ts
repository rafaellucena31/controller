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
}
