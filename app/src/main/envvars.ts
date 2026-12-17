// Variáveis de ambiente desta máquina (a do COMPILOT), para o módulo das
// Definições: ler as do utilizador e as do sistema, e criar, editar e apagar
// as do utilizador (as do sistema exigem administrador).
//
// Os valores ficam neste processo: a página recebe o nome, o tipo e o tamanho,
// e só pede um valor quando se carrega em «mostrar» ou se edita. Ao hub só vão
// os nomes (memory.envrefs), nunca os valores.
//
// Escreve-se no registo (HKCU\Environment) mantendo o tipo: REG_EXPAND_SZ
// continua REG_EXPAND_SZ, para o PATH não perder os %…%. Depois avisa-se o
// Windows (WM_SETTINGCHANGE "Environment"), para os programas abertos a seguir
// verem a mudança.
import { execFile } from 'node:child_process';
import type { EnvVar } from '../shared';

const READ = `
[Console]::OutputEncoding = [Text.Encoding]::UTF8
$out = @()
foreach ($s in @(@('user','HKCU:\\Environment'), @('system','HKLM:\\SYSTEM\\CurrentControlSet\\Control\\Session Manager\\Environment'))) {
  $k = Get-Item -LiteralPath $s[1] -ErrorAction SilentlyContinue
  if (-not $k) { continue }
  foreach ($n in $k.GetValueNames()) {
    if ($n -eq '') { continue }
    $v = $k.GetValue($n, $null, 'DoNotExpandEnvironmentNames')
    $out += [pscustomobject]@{ scope = $s[0]; name = $n; kind = "$($k.GetValueKind($n))"; value = "$v" }
  }
}
ConvertTo-Json -InputObject @($out) -Compress
`;

const BROADCAST = `
Add-Type -Namespace CompilotEnv -Name W -MemberDefinition '[System.Runtime.InteropServices.DllImport("user32.dll", CharSet = System.Runtime.InteropServices.CharSet.Unicode)] public static extern System.IntPtr SendMessageTimeout(System.IntPtr h, uint m, System.UIntPtr w, string l, uint f, uint t, out System.UIntPtr r);'
$r = [UIntPtr]::Zero
[void][CompilotEnv.W]::SendMessageTimeout([IntPtr]0xffff, 0x1A, [UIntPtr]::Zero, 'Environment', 2, 3000, [ref]$r)
`;

// O nome e o valor vão por variáveis de ambiente do processo filho: nunca
// passam pela linha de comandos nem por dentro do script.
const WRITE = `
$ErrorActionPreference = 'Stop'
$k = 'HKCU:\\Environment'
$n = $env:COMPILOT_ENV_NAME
if ($env:COMPILOT_ENV_DELETE -eq '1') {
  Remove-ItemProperty -LiteralPath $k -Name $n
} else {
  $v = $env:COMPILOT_ENV_VALUE
  $kind = 'String'
  try { if ((Get-Item -LiteralPath $k).GetValueKind($n) -eq 'ExpandString') { $kind = 'ExpandString' } } catch {}
  if ($v -match '%[^%\\s]+%') { $kind = 'ExpandString' }
  New-ItemProperty -LiteralPath $k -Name $n -Value $v -PropertyType $kind -Force | Out-Null
}
${BROADCAST}
'ok'
`;

function ps(script: string, env: NodeJS.ProcessEnv = {}): Promise<string> {
  return new Promise((resolve, reject) => {
    execFile(
      'powershell.exe',
      ['-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', script],
      { windowsHide: true, maxBuffer: 16 << 20, timeout: 30_000, env: { ...process.env, ...env } },
      (err, stdout, stderr) => {
        if (err) reject(new Error((stderr || err.message).trim().split('\n').slice(-3).join(' ')));
        else resolve(stdout);
      },
    );
  });
}

interface Raw {
  scope: 'user' | 'system';
  name: string;
  kind: string;
  value: string;
}

let cache: Raw[] = [];

/** Nomes aceites ao criar (os do Windows são mais soltos; estes servem as notas e os scripts). */
export const ENV_NAME_RE = /^[A-Za-z_][A-Za-z0-9_.-]{0,127}$/;
const MAX_VALUE = 32_000;

export async function listEnv(): Promise<EnvVar[]> {
  if (process.platform !== 'win32') throw new Error('As variáveis de ambiente só se gerem no Windows.');
  const out = (await ps(READ)).trim();
  const parsed: Raw[] = out ? JSON.parse(out) : [];
  cache = parsed;
  return parsed
    .map((r) => ({ scope: r.scope, name: r.name, kind: r.kind === 'ExpandString' ? 'expand' : 'string', length: r.value.length }) as EnvVar)
    .sort((a, b) => a.scope.localeCompare(b.scope) || a.name.localeCompare(b.name, undefined, { sensitivity: 'base' }));
}

/** O valor de uma variável, lido de novo do registo (só quando a página o pede). */
export async function revealEnv(scope: string, name: string): Promise<string> {
  await listEnv();
  const r = cache.find((x) => x.scope === scope && x.name.toLowerCase() === String(name).toLowerCase());
  if (!r) throw new Error(`A variável ${name} já não existe.`);
  return r.value;
}

/** Cria ou altera uma variável do utilizador. */
export async function setEnv(name: string, value: string): Promise<void> {
  name = String(name ?? '').trim();
  value = String(value ?? '');
  const exists = cache.some((x) => x.scope === 'user' && x.name.toLowerCase() === name.toLowerCase());
  if (!exists && !ENV_NAME_RE.test(name)) throw new Error('Nome inválido: letras, dígitos e _ (a começar por letra ou _), até 128.');
  if (value.length > MAX_VALUE) throw new Error('Valor demasiado grande.');
  await ps(WRITE, { COMPILOT_ENV_NAME: name, COMPILOT_ENV_VALUE: value, COMPILOT_ENV_DELETE: '' });
  process.env[name] = value; // o que este processo lançar a seguir (o agent, ao reiniciar) já a vê
}

/** Apaga uma variável do utilizador. */
export async function deleteEnv(name: string): Promise<void> {
  name = String(name ?? '');
  await listEnv();
  if (!cache.some((x) => x.scope === 'user' && x.name === name)) throw new Error(`Não há a variável do utilizador ${name}.`);
  await ps(WRITE, { COMPILOT_ENV_NAME: name, COMPILOT_ENV_VALUE: '', COMPILOT_ENV_DELETE: '1' });
  delete process.env[name];
}
