// O ícone dos atalhos afixados na barra de tarefas do Windows.
//
// Ao afixar o COMPILOT, o Windows cria um atalho em «User Pinned\TaskBar» com o
// ícone do COMPILOT.exe, e o botão afixado mostra esse ícone, não o da janela.
// Aqui grava-se o ícone escolhido num .ico e aponta-se para ele cada atalho
// afixado que abre este exe: ao arrancar, ao mudar o ícone, e quando aparece
// um atalho novo na pasta (afixar com a app aberta).

import { execFile } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync, mkdirSync, readdirSync, rmSync, watch, writeFileSync, type FSWatcher } from 'node:fs';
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
  let ico: string;
  let name: string;
  try {
    const img = d.icon();
    if (img.isEmpty()) return;
    const data = icoFromImage(img);
    // O nome muda com o ícone: o Explorer guarda as imagens por caminho.
    name = `taskbar-${createHash('sha256').update(data).digest('hex').slice(0, 12)}.ico`;
    ico = join(d.iconDir, name);
    mkdirSync(d.iconDir, { recursive: true });
    if (!existsSync(ico)) writeFileSync(ico, data);
  } catch (err) {
    d.log(`ícone dos atalhos afixados: ${(err as Error).message}`);
    return;
  }
  running = true;
  execFile(
    'powershell.exe',
    ['-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', SCRIPT],
    { env: { ...process.env, COMPILOT_PINS: d.pinsDir, COMPILOT_EXE: d.exe, COMPILOT_ICO: ico }, windowsHide: true, timeout: 60_000 },
    (err, stdout, stderr) => {
      running = false;
      if (err) d.log(`ícone dos atalhos afixados: ${(stderr || err.message).trim().split('\n')[0]}`);
      else {
        const n = Number(stdout.trim()) || 0;
        if (n) d.log(`ícone dos atalhos afixados: ${n} atalho(s) passaram a ${name}`);
        // Os .ico antigos já não são usados por nenhum atalho deste exe.
        for (const f of readdirSync(d.iconDir)) {
          if (/^taskbar-[0-9a-f]{12}\.ico$/.test(f) && f !== name) rmSync(join(d.iconDir, f), { force: true });
        }
      }
      if (again) {
        again = false;
        syncPinned();
      }
    },
  );
}
