import { contextBridge, ipcRenderer, type IpcRendererEvent } from 'electron';
import type { AgentState, ArtifactNotes, CompilotApi } from '../shared';

function subscribe<T>(channel: string, cb: (v: T) => void): () => void {
  const fn = (_: IpcRendererEvent, v: T) => cb(v);
  ipcRenderer.on(channel, fn);
  return () => ipcRenderer.removeListener(channel, fn);
}

const api: CompilotApi = {
  getSettings: () => ipcRenderer.invoke('settings:get'),
  setSettings: (patch) => ipcRenderer.invoke('settings:set', patch),
  getAgent: () => ipcRenderer.invoke('agent:get'),
  restartAgent: () => ipcRenderer.invoke('agent:restart'),
  getCopilot: () => ipcRenderer.invoke('copilot:get'),
  pickFolder: () => ipcRenderer.invoke('dialog:pickFolder'),
  readSecretFile: () => ipcRenderer.invoke('dialog:readSecretFile'),
  getLog: () => ipcRenderer.invoke('log:get'),
  onAgent: (cb) => subscribe<AgentState>('agent:state', cb),
  onLog: (cb) => subscribe<string>('agent:log', cb),
  showArtifact: (a) => ipcRenderer.invoke('artifact:show', a),
  onArtifactOpen: (cb) => subscribe<string>('artifact:open', cb),
  onArtifactNotes: (cb) => subscribe<ArtifactNotes>('artifact:notes', cb),
  onArtifactRefresh: (cb) => subscribe<string>('artifact:refresh', cb),
  openBrowser: (url) => ipcRenderer.invoke('browser:open', url),
};

contextBridge.exposeInMainWorld('compilot', api);
