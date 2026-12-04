// Preload da barra do browser: só navegação e estado, nada da senha do proxy.
import { contextBridge, ipcRenderer, type IpcRendererEvent } from 'electron';
import type { BrowserBarApi, BrowserState } from '../shared';

const api: BrowserBarApi = {
  state: () => ipcRenderer.invoke('browser:state'),
  go: (text) => ipcRenderer.send('browser:go', text),
  cmd: (c) => ipcRenderer.send('browser:cmd', c),
  onState: (cb) => {
    const fn = (_: IpcRendererEvent, s: BrowserState) => cb(s);
    ipcRenderer.on('browser:state', fn);
    return () => ipcRenderer.removeListener('browser:state', fn);
  },
  onFocusAddress: (cb) => {
    const fn = () => cb();
    ipcRenderer.on('browser:focus-address', fn);
    return () => ipcRenderer.removeListener('browser:focus-address', fn);
  },
};

contextBridge.exposeInMainWorld('browserBar', api);
