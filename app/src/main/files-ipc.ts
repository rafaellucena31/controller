import { dialog, ipcMain, shell, type BrowserWindow } from 'electron';
import type { AgentState } from '../shared';
import { FileAccess, fetchFiles, fileInfo, openText, saveText } from './files';

export function confirmFileClose(win: BrowserWindow) {
  win.webContents.on('will-prevent-unload', event => {
    const answer = dialog.showMessageBoxSync(win, {
      type: 'warning', message: 'Há alterações por guardar. Queres descartá-las?',
      buttons: ['Voltar ao editor', 'Descartar'], defaultId: 0, cancelId: 0,
    });
    if (answer === 1) event.preventDefault();
  });
}

export function registerFiles(unlocked: () => void, currentAgent: () => AgentState, instance: () => string) {
  let fileAgent = currentAgent();
  let files = new FileAccess();
  const registered = (session: string, path: string) => {
    unlocked();
    if (fileAgent !== currentAgent()) throw new Error('Volta a abrir a lista de ficheiros.');
    return files.path(session, path);
  };
  ipcMain.handle('files:list', async (_e, session: string, details: boolean) => {
    unlocked();
    const agent = currentAgent();
    const list = await fetchFiles(agent, session, details);
    unlocked();
    if (agent !== currentAgent()) throw new Error('A ligação mudou.');
    if (agent !== fileAgent) {
      files = new FileAccess();
      fileAgent = agent;
    }
    return files.register(session, list, instance());
  });
  ipcMain.handle('files:info', (_e, session, path) => fileInfo(registered(session, path)));
  ipcMain.handle('files:open', (_e, session, path) => openText(registered(session, path)));
  ipcMain.handle('files:save', (_e, session, path, data) => saveText(registered(session, path), data));
  ipcMain.handle('files:show', (_e, session, path) => shell.showItemInFolder(registered(session, path)));
}
