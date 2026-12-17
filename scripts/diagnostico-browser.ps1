<#
.SYNOPSIS
  Diagnóstico do browser do COMPILOT numa máquina Windows: junta o registo do
  browser, as definições de ligação (sem segredos), o proxy do sistema e testa
  o caminho até ao relay (DNS, porta 443, certificado TLS e /healthz).

.DESCRIPTION
  Corre como SYSTEM (pelo controller-server) ou como o utilizador. Lê todos os
  perfis em C:\Users\*\AppData\Roaming\COMPILOT. Nunca mostra o token do relay,
  a password do link nem credenciais de proxy.

  Exemplo, a partir de outra máquina:
    controller-client --put diagnostico-browser.ps1 --remote C:\ProgramData\controller\diagnostico-browser.ps1
    controller-client --shell powershell --timeout 3m "powershell -NoProfile -ExecutionPolicy Bypass -File C:\ProgramData\controller\diagnostico-browser.ps1"

.PARAMETER Lines
  Quantas linhas do fim do browser.log mostrar (omissão 80).
#>
param([int]$Lines = 80)

$ErrorActionPreference = 'Continue'
try { [Console]::OutputEncoding = [Text.Encoding]::UTF8 } catch {}

function Section($t) { "`n==== $t ====" }

Section 'Máquina'
"nome: $env:COMPUTERNAME   hora: $(Get-Date -Format 'yyyy-MM-dd HH:mm:ss zzz')   utilizador: $(whoami)"
$os = Get-CimInstance Win32_OperatingSystem -ErrorAction SilentlyContinue
if ($os) { "Windows: $($os.Caption) $($os.Version)" }
$running = Get-CimInstance Win32_Process -Filter "Name='COMPILOT.exe'" -ErrorAction SilentlyContinue | Select-Object -First 1
if ($running) { "COMPILOT a correr: $($running.ExecutablePath)" } else { 'COMPILOT a correr: não' }
$agents = @(Get-CimInstance Win32_Process -Filter "Name='controller-agent.exe'" -ErrorAction SilentlyContinue)
"controller-agent a correr: $($agents.Count) ($(@($agents | Where-Object { $_.CommandLine -match '--proxy' }).Count) do browser)"

$relays = @{}
$dirs = Get-ChildItem 'C:\Users\*\AppData\Roaming\COMPILOT' -Directory -ErrorAction SilentlyContinue
if (-not $dirs) { "`nNão há pastas do COMPILOT em C:\Users\*\AppData\Roaming\COMPILOT." }
foreach ($d in $dirs) {
  Section "COMPILOT em $($d.FullName)"
  $sp = Join-Path $d.FullName 'settings.json'
  if (Test-Path $sp) {
    try {
      $s = Get-Content $sp -Raw -Encoding UTF8 | ConvertFrom-Json
      "relay: $($s.relayUrl)   sala: $($s.relayRoom)   instância: $($s.instanceId)"
      "token do relay guardado: $([bool]$s.tokenEnc)   password do link guardada: $([bool]$s.passwordEnc)"
      if ($s.relayUrl) { $relays[$s.relayUrl] = $true }
    } catch { "settings.json ilegível: $($_.Exception.Message)" }
  } else { 'sem settings.json' }
  if ($running -and $running.ExecutablePath) {
    $asar = Join-Path (Split-Path $running.ExecutablePath) 'resources\app.asar'
    if (Test-Path $asar) { "app.asar: $((Get-Item $asar).LastWriteTime.ToString('yyyy-MM-dd HH:mm'))" }
  }

  $bl = Join-Path $d.FullName 'browser.log'
  if (Test-Path $bl) {
    "`n-- browser.log (últimas $Lines linhas) --"
    Get-Content $bl -Tail $Lines -Encoding UTF8
    $last = Select-String -Path $bl -Pattern 'diagnóstico: \[([a-z-]+)\]' -Encoding UTF8 | Select-Object -Last 1
    if ($last) { "`nÚltimo diagnóstico do COMPILOT: $($last.Line)" }
    $ok = Select-String -Path $bl -Pattern 'túnel de pé' -Encoding UTF8 | Select-Object -Last 1
    if ($ok) { "Última vez que o túnel ficou de pé: $($ok.Line.Substring(0, 19))" } else { 'O túnel nunca ficou de pé neste registo.' }
  } else {
    "`nSem browser.log: o COMPILOT desta máquina é anterior ao registo do browser (atualize-o) ou o browser nunca foi aberto."
  }
  $al = Join-Path $d.FullName 'agent.log'
  if (Test-Path $al) {
    "`n-- agent.log (linhas do browser e erros, as últimas 30) --"
    Select-String -Path $al -Pattern '\[browser\]|erro:|relay|ligado ao hub|desligad|caiu' -Encoding UTF8 |
      Where-Object { $_.Line -notmatch ' ferramenta ' } | Select-Object -Last 30 | ForEach-Object { $_.Line }
  }
}

Section 'Proxy do sistema'
(netsh winhttp show proxy) -join "`n"
Get-ChildItem 'Registry::HKEY_USERS' -ErrorAction SilentlyContinue | Where-Object { $_.PSChildName -match '^S-1-5-21-[\d-]+$' } | ForEach-Object {
  $k = "Registry::HKEY_USERS\$($_.PSChildName)\Software\Microsoft\Windows\CurrentVersion\Internet Settings"
  $i = Get-ItemProperty $k -ErrorAction SilentlyContinue
  if ($i) {
    $srv = if ($i.ProxyServer) { $i.ProxyServer -replace '//[^@/]*@', '//***@' } else { '-' }
    "utilizador $($_.PSChildName): proxy ligado=$([bool]$i.ProxyEnable) servidor=$srv pac=$(if ($i.AutoConfigURL) { $i.AutoConfigURL } else { '-' })"
  }
}
foreach ($v in 'HTTPS_PROXY', 'HTTP_PROXY', 'NO_PROXY') {
  $x = [Environment]::GetEnvironmentVariable($v, 'Machine')
  if ($x) { "variável de máquina $v=$($x -replace '//[^@/]*@', '//***@')" }
}
$z = Get-Service -Name 'ZSAService', 'ZscalerService' -ErrorAction SilentlyContinue | Where-Object Status -eq 'Running'
if ($z) { "Zscaler a correr: $($z.Name -join ', ') (inspeciona HTTPS e pode bloquear domínios)" }

foreach ($r in $relays.Keys) {
  Section "Caminho até ao relay $r"
  $u = [Uri]($r -replace '^wss://', 'https://' -replace '^ws://', 'http://')
  $h = $u.Host; $port = if ($u.Port -gt 0) { $u.Port } else { 443 }
  try {
    $ips = (Resolve-DnsName $h -ErrorAction Stop | Where-Object { $_.IPAddress }).IPAddress
    "DNS: $h -> $($ips -join ', ')"
  } catch { "DNS: FALHOU para ${h}: $($_.Exception.Message)" }
  $tcp = New-Object Net.Sockets.TcpClient
  try {
    $iar = $tcp.BeginConnect($h, $port, $null, $null)
    if ($iar.AsyncWaitHandle.WaitOne(8000) -and $tcp.Connected) {
      $tcp.EndConnect($iar)
      "TCP ${port}: aberto"
      $script:issuer = ''
      $ssl = New-Object Net.Security.SslStream($tcp.GetStream(), $false, { param($a, $c, $ch, $e) $script:issuer = $c.Issuer; $script:sslErr = $e; $true })
      try {
        $ssl.AuthenticateAsClient($h)
        "TLS: certificado emitido por: $script:issuer"
        if ($script:sslErr -ne 'None') { "TLS: o Windows não confia neste certificado ($script:sslErr)" }
        if ($script:issuer -match 'Zscaler|Fortinet|Palo Alto|Netskope|Forcepoint|Blue ?Coat|Sophos') {
          if ($script:sslErr -eq 'None') {
            'TLS: intercetado por um proxy de inspeção, mas o Windows confia na CA dele: o agent (que usa os certificados do Windows) aceita. Se falhar, é o proxy a bloquear o WebSocket ou o domínio.'
          } else {
            'TLS: INTERCETADO e o Windows não confia na CA do proxy: o agent recusa a ligação. Instalar a CA do proxy no Windows ou excluir o domínio da inspeção.'
          }
        }
      } catch { "TLS: FALHOU: $($_.Exception.InnerException.Message) $($_.Exception.Message)" }
      finally { $ssl.Dispose() }
    } else { "TCP ${port}: sem resposta em 8 s (firewall ou rede)" }
  } catch { "TCP ${port}: FALHOU: $($_.Exception.Message)" }
  finally { $tcp.Close() }
  try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    $resp = Invoke-WebRequest -Uri "https://$h$(if ($port -ne 443) { ":$port" })/healthz" -UseBasicParsing -TimeoutSec 10
    "GET /healthz: $($resp.StatusCode) $($resp.Content.Trim())"
  } catch { "GET /healthz: FALHOU: $($_.Exception.Message)" }
}
"`n(fim do diagnóstico)"
