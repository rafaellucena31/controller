// Barra do browser: endereço, retroceder/avançar/recarregar e o estado do túnel.
import type { BrowserBarApi, BrowserState } from '../shared';

const bar = (window as unknown as { browserBar: BrowserBarApi }).browserBar;
const $ = <T extends HTMLElement>(id: string) => document.getElementById(id) as T;
const addr = $<HTMLInputElement>('addr');
const back = $<HTMLButtonElement>('back');
const fwd = $<HTMLButtonElement>('fwd');
const reload = $<HTMLButtonElement>('reload');
const badge = $<HTMLSpanElement>('badge');
const btext = $<HTMLSpanElement>('btext');
const retry = $<HTMLButtonElement>('retry');
const note = $<HTMLSpanElement>('note');
const notesBtn = $<HTMLButtonElement>('notes');
const copy = $<HTMLButtonElement>('copy');
let loading = false;

function render(s: BrowserState | null): void {
  if (!s) return;
  if (document.activeElement !== addr) addr.value = s.url;
  back.disabled = !s.canBack;
  fwd.disabled = !s.canForward;
  loading = s.loading;
  reload.textContent = s.loading ? '✕' : '⟳';
  reload.title = s.loading ? 'Parar (Esc)' : 'Recarregar (F5)';
  badge.className = 'badge ' + s.tunnel;
  btext.textContent = s.tunnel === 'up' ? 'via hub' : s.tunnel === 'starting' ? 'a ligar ao hub…' : 'sem túnel';
  badge.title =
    s.tunnel === 'up'
      ? 'Tudo o que esta janela abre passa pelo canal cifrado até ao hub. A rede local só vê a ligação ao relay.'
      : s.tunnel === 'starting'
        ? 'A abrir o túnel até ao hub.'
        : `Nada sai desta janela enquanto o túnel não estiver de pé.${s.error ? '\n' + s.error : ''}`;
  retry.hidden = s.tunnel !== 'down';
  notesBtn.className = 'tool' + (s.annotate ? ' on' : '');
  notesBtn.textContent = s.notes ? `✎ Notas (${s.notes})` : '✎ Notas';
  copy.hidden = !s.artifact;
  const msg = s.tunnel === 'down' && s.error ? s.error : s.note;
  note.textContent = msg;
  note.title = msg;
}

$<HTMLFormElement>('f').addEventListener('submit', (e) => {
  e.preventDefault();
  bar.go(addr.value);
  addr.blur();
  bar.cmd('focus-page');
});
addr.addEventListener('focus', () => addr.select());
addr.addEventListener('keydown', (e) => {
  if (e.key === 'Escape') {
    void bar.state().then((s) => s && (addr.value = s.url));
    addr.blur();
  }
});
back.onclick = () => bar.cmd('back');
fwd.onclick = () => bar.cmd('forward');
reload.onclick = () => bar.cmd(loading ? 'stop' : 'reload');
retry.onclick = () => bar.cmd('retry');
notesBtn.onclick = () => bar.cmd('notes');
copy.onclick = () => bar.cmd('copy');
bar.onState(render);
bar.onFocusAddress(() => {
  addr.focus();
  addr.select();
});
void bar.state().then((s) => {
  render(s);
  if (s && !s.url) addr.focus();
});
