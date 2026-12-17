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
const copy = $<HTMLButtonElement>('copy');
const panel = $<HTMLDivElement>('panel');
const ptitle = $<HTMLHeadingElement>('ptitle');
const phint = $<HTMLParagraphElement>('phint');
const praw = $<HTMLPreElement>('praw');
const plog = $<HTMLParagraphElement>('plog');
const pretry = $<HTMLButtonElement>('pretry');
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
  copy.hidden = !s.artifact;
  // Sem túnel, a área da página mostra porquê e o que fazer (a página do site
  // fica escondida pelo processo principal).
  panel.hidden = s.tunnel === 'up';
  const bad = s.tunnel === 'down' && !!s.problem;
  panel.className = 'panel' + (bad ? ' bad' : '');
  if (s.tunnel === 'starting') {
    ptitle.textContent = 'A ligar o browser ao hub…';
    phint.textContent = 'Tudo o que esta janela abrir vai passar pelo hub. Pode demorar alguns segundos.';
  } else if (bad) {
    ptitle.textContent = s.problem!.title;
    phint.textContent = s.problem!.hint;
  } else {
    ptitle.textContent = 'O browser não está ligado ao hub.';
    phint.textContent = 'Nada sai desta janela enquanto o túnel não estiver de pé.';
  }
  praw.hidden = !bad;
  praw.textContent = bad ? s.error : '';
  plog.hidden = !bad;
  plog.textContent = bad ? `Os pormenores ficam no registo do browser: ${s.logPath}` : '';
  pretry.hidden = s.tunnel !== 'down';
  const msg = s.tunnel === 'down' ? '' : s.note;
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
pretry.onclick = () => bar.cmd('retry');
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
