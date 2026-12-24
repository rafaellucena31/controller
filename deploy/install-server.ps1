# Instala o controller-server numa maquina Windows nova.
# Fica em C:\Program Files\controller, a correr como SYSTEM no arranque
# (elevado, sem tray), com password gerada aqui, regra de firewall e a
# tarefa de atualizacao remota. Pede elevacao sozinho (UAC).
#
# Uso (com o controller-server.exe ao lado deste script):
#   powershell -ExecutionPolicy Bypass -File install-server.ps1
#   powershell -ExecutionPolicy Bypass -File install-server.ps1 -Port 3000
#
# Relay (para chegar a esta maquina de fora da rede local): o servidor le-o de
# C:\ProgramData\controller\relay.json (url, room, token) e vigia esse ficheiro.
# Sem endereco la, fica so na rede local, a espera; quando o ficheiro muda,
# passa para o relay novo sem reiniciar. Quem o escreve:
#   - o COMPILOT desta maquina, nas Definicoes ("Servidor desta maquina"); ou
#   - este script, com -Relay:
#       ... -File install-server.ps1 -Relay wss://relay.exemplo
#       ... -File install-server.ps1 -Relay wss://203.0.113.10 -RelayPin <sha256> -RelayRoom minha-sala
#     O token vem de 'relay-token.txt' ao lado deste script, ou de
#     -RelayTokenFile. A sala, por omissao, e o nome desta maquina em
#     minusculas: cada servidor precisa da sua sala no mesmo relay.
# So SYSTEM, os Administradores e -RelayUser podem ler e escrever o ficheiro
# (tem o token). -RelayUser e, por omissao, quem corre este script: tem de ser
# a conta que usa o COMPILOT.
#
# Ecra (ver e controlar esta maquina na app movel, mesmo com o COMPILOT fechado):
#   ... -File install-server.ps1 -Screen -ScreenInstance <codigo da instancia>
#     Precisa da password do link do hub em 'link-password.txt' ao lado deste
#     script (ou -LinkPasswordFile) e do relay configurado. -ScreenRoom e a sala
#     do hub (por omissao, compilot). Sem -Screen, uma reinstalacao mantem o que
#     estava; -NoScreen desliga.
#   -ScreenLogin junta o ecra bloqueado e o de inicio de sessao: permite entrar
#     no Windows a distancia, por exemplo depois de um reinicio. Desligado por
#     omissao; pode ir sozinho numa maquina que ja tenha o ecra ligado.
#
# Password: se houver um 'controller.txt' ao lado deste script, e essa (e o
# ficheiro e apagado daqui no fim); senao mantem a instalada ou gera uma nova.
# Correr outra vez atualiza o executavel.
# Sem -Relay, uma reinstalacao mantem o relay que estava configurado.
param(
    [int]$Port = 3000,
    [string]$Allow = '127.0.0.1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16',
    [string]$Relay = '',
    [string]$RelayRoom = '',
    [string]$RelayTokenFile = '',
    [string]$RelayPin = '',
    [string]$RelayUser = '',
    [switch]$Screen,
    [switch]$NoScreen,
    [switch]$ScreenLogin,
    [string]$ScreenInstance = '',
    [string]$ScreenRoom = 'compilot',
    [string]$LinkPasswordFile = ''
)
$ErrorActionPreference = 'Stop'
if ($Relay -and -not $RelayRoom) { $RelayRoom = $env:COMPUTERNAME.ToLower() }
if ($Screen -and -not $LinkPasswordFile) { $LinkPasswordFile = Join-Path $PSScriptRoot 'link-password.txt' }
if ($Relay -and -not $RelayTokenFile) { $RelayTokenFile = Join-Path $PSScriptRoot 'relay-token.txt' }

# --- Auto-elevacao ---
$idn = [Security.Principal.WindowsIdentity]::GetCurrent()
$prc = New-Object Security.Principal.WindowsPrincipal($idn)
if (-not $prc.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host "A pedir elevacao (vai aparecer o aviso do UAC)..."
    # Quem pede a elevacao e quem usa a maquina; elevado, pode ser outra conta.
    if (-not $RelayUser) { $RelayUser = $idn.Name }
    $fwd = "-NoProfile -ExecutionPolicy Bypass -File `"$PSCommandPath`" -Port $Port -Allow `"$Allow`" -RelayUser `"$RelayUser`""
    if ($Relay) {
        $fwd += " -Relay `"$Relay`" -RelayRoom `"$RelayRoom`" -RelayTokenFile `"$RelayTokenFile`""
        if ($RelayPin) { $fwd += " -RelayPin `"$RelayPin`"" }
    }
    if ($Screen) { $fwd += " -Screen -ScreenInstance `"$ScreenInstance`" -ScreenRoom `"$ScreenRoom`" -LinkPasswordFile `"$LinkPasswordFile`"" }
    if ($NoScreen) { $fwd += ' -NoScreen' }
    if ($ScreenLogin) { $fwd += ' -ScreenLogin' }
    Start-Process powershell -Verb RunAs -ArgumentList $fwd
    exit
}

$dir     = 'C:\Program Files\controller'
$exe     = Join-Path $dir 'controller-server.exe'
$staging = Join-Path $dir 'controller-server.new.exe'
$pwF     = Join-Path $dir 'controller.txt'
$linkF   = Join-Path $dir 'link-password.txt'
$tokF    = Join-Path $dir 'relay-token.txt'
$logDir  = 'C:\ProgramData\controller'
$log     = Join-Path $logDir 'controller.log'
$cfgF    = Join-Path $logDir 'relay.json'
$task    = 'controller-server'
$upTask  = 'controller-update'
$fwRule  = 'controller'
$srcExe  = Join-Path $PSScriptRoot 'controller-server.exe'
$failed  = $false   # codigo de saida, para o install-hub.ps1 -WithServer

try {
    if (-not (Test-Path $srcExe)) { throw "Falta o controller-server.exe ao lado deste script ($PSScriptRoot)." }
    if ($Relay) {
        if ($Relay -notmatch '^wss?://') { throw "-Relay tem de comecar por wss:// (ou ws://): $Relay" }
        if ($RelayRoom -notmatch '^[A-Za-z0-9._-]{1,64}$') { throw "-RelayRoom invalida (letras, digitos, '.', '_' e '-', ate 64): $RelayRoom" }
        if (-not (Test-Path $RelayTokenFile) -and -not (Test-Path $tokF)) {
            throw "Falta o token do relay: ponha 'relay-token.txt' ao lado deste script ou use -RelayTokenFile."
        }
    }

    if ($Screen) {
        if ($NoScreen) { throw 'Use -Screen ou -NoScreen, nao os dois.' }
        if ($ScreenInstance -notmatch '^[A-Za-z0-9-]{8,64}$') { throw 'Com -Screen falta o codigo da instancia: -ScreenInstance <codigo> (o do COMPILOT desta maquina).' }
        if ($ScreenRoom -notmatch '^[A-Za-z0-9._-]{1,64}$') { throw "-ScreenRoom invalida: $ScreenRoom" }
        if (-not (Test-Path $LinkPasswordFile) -and -not (Test-Path $linkF)) {
            throw "Falta a password do link do hub: ponha 'link-password.txt' ao lado deste script ou use -LinkPasswordFile."
        }
    }

    # bash so se o Git for Windows existir; senao o servidor recusava arrancar.
    $gitBash = @("$env:ProgramFiles\Git\bin\bash.exe", "${env:ProgramFiles(x86)}\Git\bin\bash.exe") |
        Where-Object { Test-Path $_ } | Select-Object -First 1
    $shell = if ($gitBash) { 'bash' } else { 'powershell' }
    $arg = "--port $Port --password-file `"$pwF`" --allow $Allow --shell $shell --no-tray --log `"$log`" --relay-config `"$cfgF`""

    if ($Screen) {
        $arg += " --screen --screen-instance $ScreenInstance --screen-room $ScreenRoom --screen-password-file `"$linkF`""
    } elseif (-not $NoScreen) {
        # Uma reinstalacao mantem o ecra como estava.
        $was = "$((Get-ScheduledTask -TaskName $task -EA SilentlyContinue).Actions | ForEach-Object { $_.Arguments })"
        if ($was -match ' --screen .*$') { $arg += $Matches[0]; Write-Host 'O ecra pela app movel fica ligado, como estava (-NoScreen desliga).' }
    }
    if ($ScreenLogin -and $arg -notmatch ' --screen-login\b') {
        if ($arg -notmatch ' --screen ') { throw '-ScreenLogin precisa do ecra ligado: use tambem -Screen -ScreenInstance <codigo>.' }
        $arg += ' --screen-login'
    }

    # Ja elevado de origem (por exemplo, pelo proprio controller): o utilizador
    # da maquina e o dono do explorer.exe.
    if (-not $RelayUser) {
        $shellProc = Get-CimInstance Win32_Process -Filter "Name='explorer.exe'" | Select-Object -First 1
        if ($shellProc) {
            $o = Invoke-CimMethod -InputObject $shellProc -MethodName GetOwner
            if ($o.User) { $RelayUser = "$($o.Domain)\$($o.User)" }
        }
    }

    # Uma instalacao antiga tinha o relay nos argumentos da tarefa: passa para o ficheiro.
    $old = $null
    if (-not $Relay -and -not (Test-Path $cfgF) -and (Test-Path $tokF)) {
        $oldArgs = (Get-ScheduledTask -TaskName $task -EA SilentlyContinue).Actions | ForEach-Object { $_.Arguments }
        if ("$oldArgs" -match '--relay (\S+)') {
            $old = @{ url = $Matches[1]; room = $env:COMPUTERNAME.ToLower(); pin = '' }
            if ("$oldArgs" -match '--relay-room (\S+)') { $old.room = $Matches[1] }
            if ("$oldArgs" -match '--relay-pin (\S+)') { $old.pin = $Matches[1] }
        }
    }

    Write-Host "1) A criar $dir e $logDir ..."
    New-Item -ItemType Directory -Force -Path $dir, $logDir | Out-Null

    Write-Host "2) A parar uma instalacao anterior, se existir..."
    if (Get-ScheduledTask -TaskName $task -EA SilentlyContinue) { Stop-ScheduledTask -TaskName $task -EA SilentlyContinue }
    Get-CimInstance Win32_Process -Filter "Name='controller-server.exe'" | ForEach-Object {
        Stop-Process -Id $_.ProcessId -Force -EA SilentlyContinue
    }
    Start-Sleep -Seconds 2

    Write-Host "3) A instalar o executavel..."
    Copy-Item $srcExe $exe -Force
    Unblock-File $exe -EA SilentlyContinue

    Write-Host "4) A preparar a password..."
    $srcPw = Join-Path $PSScriptRoot 'controller.txt'
    if (Test-Path $srcPw) {
        # Password preparada de antemao (a mesma que o cliente ja tem guardada).
        $pw = (Get-Content $srcPw -Raw).Trim()
        if ($pw.Length -lt 12) { throw "A password em $srcPw tem menos de 12 caracteres." }
        [IO.File]::WriteAllText($pwF, $pw, [Text.Encoding]::ASCII)
        Write-Host "   Usada a de $srcPw."
    } elseif (Test-Path $pwF) {
        Write-Host "   Ja existia; fica a mesma."
    } else {
        $chars = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789'
        $bytes = New-Object byte[] 32
        $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
        $rng.GetBytes($bytes)
        $rng.Dispose()
        $pw = -join ($bytes | ForEach-Object { $chars[$_ % $chars.Length] })
        [IO.File]::WriteAllText($pwF, $pw, [Text.Encoding]::ASCII)
    }

    if ($Screen -and (Test-Path $LinkPasswordFile)) {
        [IO.File]::WriteAllText($linkF, (Get-Content $LinkPasswordFile -Raw).Trim(), (New-Object Text.UTF8Encoding($false)))
    }
    if ($NoScreen) { Remove-Item $linkF -Force -EA SilentlyContinue }

    Write-Host "5) A restringir permissoes (so SYSTEM e Administradores)..."
    # SIDs em vez de nomes, para funcionar em Windows noutra lingua.
    icacls $dir /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' | Out-Null

    Write-Host "   A preparar a configuracao do relay em $cfgF ..."
    $cfg = $null
    if ($Relay) {
        $tokSrc = if (Test-Path $RelayTokenFile) { $RelayTokenFile } else { $tokF }
        $cfg = [ordered]@{ url = $Relay; room = $RelayRoom; token = (Get-Content $tokSrc -Raw).Trim() }
        if ($RelayPin) { $cfg.pin = $RelayPin }
    } elseif ($old) {
        $cfg = [ordered]@{ url = $old.url; room = $old.room; token = (Get-Content $tokF -Raw).Trim() }
        if ($old.pin) { $cfg.pin = $old.pin }
        Write-Host "   Relay da instalacao anterior: $($old.url), sala $($old.room)."
    } elseif (-not (Test-Path $cfgF)) {
        $cfg = [ordered]@{}   # sem relay: o servidor fica a espera
    } else {
        Write-Host "   Ja existia; fica a mesma."
    }
    if ($null -ne $cfg) {
        # Sem BOM. Escreve por cima, para manter as permissoes de um ficheiro que ja exista.
        [IO.File]::WriteAllText($cfgF, ($cfg | ConvertTo-Json -Compress), (New-Object Text.UTF8Encoding($false)))
    }
    # O ficheiro tem o token: so SYSTEM, Administradores e quem usa o COMPILOT.
    $grant = @('*S-1-5-18:F', '*S-1-5-32-544:F')
    if ($RelayUser) { $grant += "${RelayUser}:M" }
    icacls $cfgF /inheritance:r /grant:r $grant | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Nao consegui definir as permissoes de $cfgF (o utilizador '$RelayUser' existe?)." }
    if ($RelayUser) { Write-Host "   $RelayUser pode alterar o relay (pelo COMPILOT)." }
    else { Write-Host "   Sem -RelayUser: so um administrador pode alterar o relay." -ForegroundColor Yellow }

    Write-Host "6) A registar a tarefa do servidor (SYSTEM, arranque, shell $shell)..."
    $principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
    $settings  = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
        -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
        -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
    $action = New-ScheduledTaskAction -Execute $exe -Argument $arg
    Register-ScheduledTask -TaskName $task -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) `
        -Principal $principal -Settings $settings -Force `
        -Description 'controller-server como SYSTEM no arranque, elevado, sem tray' | Out-Null

    Write-Host "7) A registar a tarefa de atualizacao remota..."
    $upArg = "--apply-update --apply-target `"$exe`" --apply-server-task $task"
    $upAction = New-ScheduledTaskAction -Execute $staging -Argument $upArg
    Register-ScheduledTask -TaskName $upTask -Action $upAction -Principal $principal -Settings $settings -Force `
        -Description 'Aplica uma atualizacao preparada do controller-server' | Out-Null

    Write-Host "8) A abrir a porta $Port na firewall (so redes privadas)..."
    Get-NetFirewallRule -DisplayName $fwRule -EA SilentlyContinue | Remove-NetFirewallRule
    $remote = $Allow.Split(',') | Where-Object { $_ -and $_ -ne '127.0.0.1' }
    New-NetFirewallRule -DisplayName $fwRule -Direction Inbound -Protocol TCP -LocalPort $Port `
        -RemoteAddress $remote -Action Allow -Program $exe | Out-Null

    Write-Host "9) A arrancar o servidor..."
    Start-ScheduledTask -TaskName $task
    Start-Sleep -Seconds 3

    Write-Host "`n--- Verificacao ---" -ForegroundColor Green
    Get-CimInstance Win32_Process -Filter "Name='controller-server.exe'" | ForEach-Object {
        $o = Invoke-CimMethod -InputObject $_ -MethodName GetOwner
        "servidor pid=$($_.ProcessId) dono=$($o.Domain)\$($o.User) caminho=$($_.ExecutablePath)"
    }
    $listening = [bool](Get-NetTCPConnection -LocalPort $Port -State Listen -EA SilentlyContinue)
    "a escutar na porta ${Port}: $listening"
    if (-not $listening) { $failed = $true; Write-Host "O servidor nao subiu. Ver o log: $log" -ForegroundColor Red }

    $ips = (Get-NetIPAddress -AddressFamily IPv4 -EA SilentlyContinue |
        Where-Object { $_.IPAddress -notlike '127.*' -and $_.IPAddress -notlike '169.254.*' }).IPAddress -join ', '
    Write-Host "`n--- Dados para o cliente ---" -ForegroundColor Green
    "CONTROLLER_HOST     = $ips"
    "CONTROLLER_PORT     = $Port"
    "CONTROLLER_PASSWORD = $(Get-Content $pwF -Raw)"
    Write-Host "(a password fica em $pwF, so legivel por administradores)"
    if ((Test-Path $srcPw) -and $listening) {
        Remove-Item $srcPw -Force -EA SilentlyContinue
        if (Test-Path $srcPw) { Write-Host "Apague o 'controller.txt' de ${PSScriptRoot}: ja esta copiado para $dir." -ForegroundColor Yellow }
        else { Write-Host "O 'controller.txt' foi apagado de $PSScriptRoot (era uma pasta partilhada)." }
    }
    Write-Host "`n--- Pelo relay ---" -ForegroundColor Green
    $now = Get-Content $cfgF -Raw | ConvertFrom-Json
    if ($now.url) {
        "CONTROLLER_RELAY      = $($now.url)"
        "CONTROLLER_RELAY_ROOM = $(if ($now.room) { $now.room } else { $env:COMPUTERNAME.ToLower() })"
        if ($now.pin) { "CONTROLLER_RELAY_PIN  = $($now.pin)" }
        "token: o de $cfgF (no cliente: --relay-token-file ou CONTROLLER_RELAY_TOKEN)"
    } else {
        "sem relay: o servidor esta so na rede local, a espera de $cfgF"
        "(no COMPILOT desta maquina: Definicoes > Servidor desta maquina)"
    }
    $relayLog = Select-String -Path $log -Pattern 'relay' -EA SilentlyContinue | Select-Object -Last 3
    if ($relayLog) { "ultimas linhas do log sobre o relay:"; $relayLog | ForEach-Object { "  " + $_.Line } }
    if ($Relay -and (Test-Path (Join-Path $PSScriptRoot 'relay-token.txt'))) {
        Write-Host "Apague o 'relay-token.txt' de ${PSScriptRoot}: ja esta copiado para $cfgF." -ForegroundColor Yellow
    }
} catch {
    $failed = $true
    Write-Host "`nERRO: $($_.Exception.Message)" -ForegroundColor Red
}
Read-Host "`nTerminado. Prima Enter para fechar"
if ($failed) { exit 1 }
