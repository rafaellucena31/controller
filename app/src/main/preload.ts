import { contextBridge, ipcRenderer, type IpcRendererEvent } from 'electron';
import type { AgentState, CompilotApi, PublicSettings } from '../shared';

function subscribe<T>(channel: string, cb: (v: T) => void): () => void {
  const fn = (_: IpcRendererEvent, v: T) => cb(v);
  ipcRenderer.on(channel, fn);
  return () => ipcRenderer.removeListener(channel, fn);
}

const api: CompilotApi = {
  sessionFiles: (session, details) => ipcRenderer.invoke('files:list', session, details),
  fileInfo: (session, path) => ipcRenderer.invoke('files:info', session, path),
  fileOpen: (session, path) => ipcRenderer.invoke('files:open', session, path),
  fileSave: (session, path, data) => ipcRenderer.invoke('files:save', session, path, data),
  fileShow: (session, path) => ipcRenderer.invoke('files:show', session, path),
  getSettings: () => ipcRenderer.invoke('settings:get'),
  envList: () => ipcRenderer.invoke('env:list'),
  envReveal: (scope, name) => ipcRenderer.invoke('env:reveal', scope, name),
  envSet: (name, value) => ipcRenderer.invoke('env:set', name, value),
  envDelete: (name) => ipcRenderer.invoke('env:delete', name),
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
  onArtifactRefresh: (cb) => subscribe<string>('artifact:refresh', cb),
  openBrowser: (url) => ipcRenderer.invoke('browser:open', url),
  screenBanner: (viewer) => ipcRenderer.invoke('screen:banner', viewer),
  onScreenStop: (cb) => subscribe<void>('screen:stop', cb),
  setLockPassword: (current, next) => ipcRenderer.invoke('lock:password', current, next),
  lock: () => ipcRenderer.invoke('lock:lock'),
  unlock: (password) => ipcRenderer.invoke('lock:unlock', password),
  onLock: (cb) => subscribe<PublicSettings>('lock:changed', cb),
  getAppearance: () => ipcRenderer.invoke('appearance:get'),
  getLockBackground: () => ipcRenderer.invoke('appearance:lockBackground'),
  uploadIcon: () => ipcRenderer.invoke('appearance:uploadIcon'),
  uploadLockBackground: () => ipcRenderer.invoke('appearance:uploadLockBackground'),
};

contextBridge.exposeInMainWorld('compilot', api);
