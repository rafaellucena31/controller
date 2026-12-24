// O ícone dos atalhos afixados na barra de tarefas do Windows.
//
// O botão na barra de tarefas não mostra o ícone da janela: mostra o que o
// Windows guarda para a identidade da app (AppUserModelID), tirado do atalho
// ou das propriedades da janela, e não o volta a ler. Por isso cada ícone tem
// a sua identidade, COMPILOT.Desktop.<código>, e o seu .ico, que nunca se
// apaga (um pin guarda o caminho). Ao mudar o ícone, as janelas mudam de
// identidade (main.ts, setAppDetails) e o botão passa logo ao ícone novo; um
// pin feito antes fica com o ícone antigo, e é preciso afixar outra vez.
// Os atalhos afixados que abrem o exe sem identidade (de versões anteriores)
// passam a apontar para o .ico: ao arrancar, ao mudar o ícone, e quando
// aparece um atalho novo na pasta.

import { execFile } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync, mkdirSync, watch, writeFileSync, type FSWatcher } from 'node:fs';
import { join } from 'node:path';
import type { NativeImage } from 'electron';

const SIZES = [16, 20, 24, 32, 40, 48, 64, 256];

/** Um .ico com uma imagem PNG por tamanho (o Windows aceita-o desde o Vista). */
export function icoFromImage(img: NativeImage): Buffer {
  const pngs = SIZES.map((s) => img.resize({ width: s, height: s, quality: 'best' }).toPNG());
  const head = Buffer.alloc(6);
  head.writeUInt16LE(0, 0);
  head.writeUInt16LE(1, 2); // ícone
  head.writeUInt16LE(pngs.length, 4);
  const dir = Buffer.alloc(16 * pngs.length);
  let offset = head.length + dir.length;
  pngs.forEach((png, i) => {
    const side = SIZES[i] >= 256 ? 0 : SIZES[i]; // 0 quer dizer 256
    const o = i * 16;
    dir.writeUInt8(side, o);
    dir.writeUInt8(side, o + 1);
    dir.writeUInt16LE(1, o + 4); // planos
    dir.writeUInt16LE(32, o + 6); // bits por píxel
    dir.writeUInt32LE(png.length, o + 8);
    dir.writeUInt32LE(offset, o + 12);
    offset += png.length;
  });
  return Buffer.concat([head, dir, ...pngs]);
}

// Muda o ícone dos atalhos que abrem o exe e avisa o Explorer. Escreve quantos mudou.
const SCRIPT = `
$ErrorActionPreference = 'Stop'
$sh = New-Object -ComObject WScript.Shell
$want = $env:COMPILOT_ICO + ',0'
$changed = @()
foreach ($f in Get-ChildItem -LiteralPath $env:COMPILOT_PINS -Filter *.lnk) {
  $l = $sh.CreateShortcut($f.FullName)
  if ($l.TargetPath -ne $env:COMPILOT_EXE -or $l.IconLocation -eq $want) { continue }
  $l.IconLocation = $want
  $l.Save()
  $changed += $f.FullName
}
if ($changed) {
  # Sem isto, a barra de tarefas continua a mostrar a imagem que guardou do atalho.
  Add-Type -Namespace Compilot -Name Shell -MemberDefinition '[DllImport("shell32.dll", CharSet = CharSet.Unicode)] public static extern void SHChangeNotify(int e, uint f, string a, IntPtr b);'
  foreach ($p in $changed) { [Compilot.Shell]::SHChangeNotify(0x2000, 0x0005, $p, [IntPtr]::Zero) } # SHCNE_UPDATEITEM, SHCNF_PATHW
}
$changed.Count
`;

export interface PinnedDeps {
  /** A pasta dos atalhos afixados. */
  pinsDir: string;
  /** Onde fica o .ico. */
  iconDir: string;
  /** O exe que os atalhos têm de abrir para serem deste COMPILOT. */
  exe: string;
  /** O ícone escolhido agora. */
  icon: () => NativeImage;
  log: (line: string) => void;
}

/** O .ico de um ícone e a identidade da app na barra de tarefas com esse ícone. */
export interface TaskbarIcon {
  file: string;
  appId: string;
}

let last: { img: NativeImage; icon: TaskbarIcon } | null = null;

/** Grava (se ainda não existir) o .ico da imagem; null se não der. */
export function taskbarIcon(iconDir: string, img: NativeImage): TaskbarIcon | null {
  if (img.isEmpty()) return null;
  if (last?.img === img && existsSync(last.icon.file)) return last.icon;
  try {
    const data = icoFromImage(img);
    const code = createHash('sha256').update(data).digest('hex').slice(0, 12);
    const file = join(iconDir, `taskbar-${code}.ico`);
    if (!existsSync(file)) {
      mkdirSync(iconDir, { recursive: true });
      writeFileSync(file, data);
    }
    const icon = { file, appId: `COMPILOT.Desktop.${code}` };
    last = { img, icon };
    return icon;
  } catch {
    return null;
  }
}

/** Os comandos do reg.exe que dão nome e imagem a uma identidade. */
export function identityArgs(appId: string, name: string, png: string): string[][] {
  const key = `HKCU\\Software\\Classes\\AppUserModelId\\${appId}`;
  return [
    ['add', key, '/v', 'DisplayName', '/t', 'REG_SZ', '/d', name, '/f'],
    ['add', key, '/v', 'IconUri', '/t', 'REG_SZ', '/d', png, '/f'],
  ];
}

let named = '';

/**
 * Diz ao Windows que nome e imagem mostrar nas notificações desta identidade:
 * sem isto aparecia o próprio código («COMPILOT.Desktop.22355…»).
 */
export function nameIdentity(icon: TaskbarIcon, name: string, img: NativeImage, log: (line: string) => void): void {
  if (process.platform !== 'win32' || named === `${icon.appId}\n${name}`) return;
  named = `${icon.appId}\n${name}`;
  const png = icon.file.replace(/\.ico$/, '.png');
  try {
    if (!existsSync(png)) writeFileSync(png, img.resize({ width: 256, height: 256, quality: 'best' }).toPNG());
  } catch (err) {
    log(`imagem das notificações: ${err instanceof Error ? err.message : String(err)}`);
  }
  const reg = join(process.env.SystemRoot ?? 'C:\\Windows', 'System32', 'reg.exe');
  for (const args of identityArgs(icon.appId, name, png)) {
    execFile(reg, args, { windowsHide: true, timeout: 15_000 }, (err) => {
      if (err) log(`nome nas notificações do Windows: ${err.message.trim().split('\n')[0]}`);
    });
  }
}

let deps: PinnedDeps | null = null;
let running = false;
let again = false;
let watcher: FSWatcher | null = null;
let timer: NodeJS.Timeout | null = null;

/** Começa a acertar os atalhos afixados (só no Windows). */
export function initPinned(d: PinnedDeps): void {
  if (process.platform !== 'win32') return;
  deps = d;
  syncPinned();
  try {
    if (existsSync(d.pinsDir)) {
      watcher = watch(d.pinsDir, () => {
        if (timer) clearTimeout(timer);
        timer = setTimeout(syncPinned, 1500); // o Windows ainda está a escrever o atalho
      });
      watcher.on('error', () => {});
    }
  } catch {
    // sem vigia: acerta ao arrancar e ao mudar o ícone
  }
}

export function stopPinned(): void {
  watcher?.close();
  watcher = null;
  if (timer) clearTimeout(timer);
}

/** Aponta os atalhos afixados para o ícone escolhido agora. */
export function syncPinned(): void {
  if (!deps) return;
  if (running) {
    again = true;
    return;
  }
  const d = deps;
  if (!existsSync(d.pinsDir)) return;
  const ico = taskbarIcon(d.iconDir, d.icon())?.file;
  if (!ico) return;
  running = true;
  execFile(
    'powershell.exe',
    ['-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', SCRIPT],
    { env: { ...process.env, COMPILOT_PINS: d.pinsDir, COMPILOT_EXE: d.exe, COMPILOT_ICO: ico }, windowsHide: true, timeout: 60_000 },
    (err, stdout, stderr) => {
      running = false;
      if (err) {
        d.log(`ícone dos atalhos afixados: ${(stderr || err.message).trim().split('\n')[0]}`);
      } else {
        const n = Number(stdout.trim()) || 0;
        if (n) d.log(`ícone dos atalhos afixados: ${n} atalho(s) passaram a ${ico.split(/[\\/]/).pop()}`);
      }
      if (again) {
        again = false;
        syncPinned();
      }
    },
  );
}
