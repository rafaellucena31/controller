// O aviso que fica por cima de tudo enquanto outro dispositivo vê e controla o
// ecrã desta máquina: «Ecrã partilhado com … · Parar». Uma janela à parte, sem
// moldura e sem foco (não rouba o teclado a quem está a trabalhar), para se
// ver mesmo com o COMPILOT minimizado ou bloqueado.
import { BrowserWindow, screen } from 'electron';

const STOP_URL = 'compilot-banner://stop/';
const WIDTH = 460;
const HEIGHT = 44;

let banner: BrowserWindow | null = null;
let shown = '';

export function escapeHtml(s: string): string {
  return s.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c] as string);
}

/** O nome de quem vê, numa linha e sem ocupar o aviso todo. */
export function bannerViewer(viewer: string): string {
  const clean = viewer.replace(/\s+/g, ' ').trim() || 'outro dispositivo';
  const chars = [...clean];
  return chars.length > 40 ? chars.slice(0, 39).join('') + '…' : clean;
}

export function bannerHtml(viewer: string): string {
  return `<!doctype html><html lang="pt"><head><meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">
<style>
html,body{margin:0;height:100%;overflow:hidden;background:#b3261e;color:#fff;font:600 13px 'Segoe UI',system-ui,sans-serif;user-select:none}
body{display:flex;align-items:center;gap:10px;padding:0 8px 0 14px;box-sizing:border-box}
i{width:9px;height:9px;border-radius:50%;background:#fff;flex:none;animation:p 1.6s ease-in-out infinite}
@keyframes p{50%{opacity:.25}}
span{flex:1;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
a{flex:none;background:#fff;color:#8c1d18;text-decoration:none;padding:5px 14px;border-radius:6px;cursor:pointer}
a:hover{background:#ffe9e7}
</style></head><body><i></i><span>Ecrã partilhado com «${escapeHtml(bannerViewer(viewer))}»</span><a href="${STOP_URL}">Parar</a></body></html>`;
}

/** No cimo do ecrã principal, ao centro. */
export function bannerBounds(area: { x: number; y: number; width: number; height: number }): { x: number; y: number; width: number; height: number } {
  const width = Math.min(WIDTH, area.width);
  return { x: Math.round(area.x + (area.width - width) / 2), y: area.y, width, height: HEIGHT };
}

export function isScreenBanner(w: BrowserWindow): boolean {
  return w === banner;
}

export function hideScreenBanner(): void {
  shown = '';
  const w = banner;
  banner = null;
  if (w && !w.isDestroyed()) w.destroy();
}

/** Mostra o aviso (ou muda o nome de quem vê). onStop é o «Parar». */
export function showScreenBanner(viewer: string, onStop: () => void): void {
  const name = bannerViewer(viewer);
  if (banner && !banner.isDestroyed() && shown === name) return;
  hideScreenBanner();
  const w = new BrowserWindow({
    ...bannerBounds(screen.getPrimaryDisplay().workArea),
    frame: false,
    resizable: false,
    movable: true,
    minimizable: false,
    maximizable: false,
    fullscreenable: false,
    skipTaskbar: true,
    focusable: false,
    alwaysOnTop: true,
    show: false,
    title: 'Ecrã partilhado',
    backgroundColor: '#b3261e',
    webPreferences: { contextIsolation: true, nodeIntegration: false, sandbox: true, javascript: false },
  });
  banner = w;
  shown = name;
  w.setAlwaysOnTop(true, 'screen-saver');
  w.removeMenu();
  w.webContents.setWindowOpenHandler(() => ({ action: 'deny' }));
  // A página não tem código: o «Parar» é uma ligação que nunca chega a abrir.
  w.webContents.on('will-navigate', (e, url) => {
    e.preventDefault();
    if (url === STOP_URL) onStop();
  });
  w.on('closed', () => {
    if (banner === w) {
      banner = null;
      shown = '';
    }
  });
  void w.loadURL('data:text/html;charset=utf-8,' + encodeURIComponent(bannerHtml(viewer)));
  w.once('ready-to-show', () => {
    if (banner === w) w.showInactive();
  });
}
