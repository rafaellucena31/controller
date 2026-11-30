# Instala o controller-server numa maquina Windows nova.
# Fica em C:\Program Files\controller, a correr como SYSTEM no arranque
# (elevado, sem tray), com password gerada aqui, regra de firewall e a
# tarefa de atualizacao remota. Pede elevacao sozinho (UAC).
#
# Uso (com o controller-server.exe ao lado deste script):
#   powershell -ExecutionPolicy Bypass -File install-server.ps1
#   powershell -ExecutionPolicy Bypass -File install-server.ps1 -Port 3000
#
# Relay (opcional, para chegar a esta maquina de fora da rede local):
#   ... -File install-server.ps1 -Relay wss://relay.exemplo
#   ... -File install-server.ps1 -Relay wss://203.0.113.10 -RelayPin <sha256> -RelayRoom minha-sala
# O token do relay vem de 'relay-token.txt' ao lado deste script, ou de
# -RelayTokenFile. A sala, por omissao, e o nome desta maquina em minusculas:
# cada servidor precisa da sua sala no mesmo relay.
#
# Password: se houver um 'controller.txt' ao lado deste script, e essa (e o
# ficheiro e apagado daqui no fim); senao mantem a instalada ou gera uma nova.
# Correr outra vez atualiza o executavel.
# Sem -Relay, uma reinstalacao deixa o servidor so na rede local.
param(
    [int]$Port = 3000,
    [string]$Allow = '127.0.0.1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16',
    [string]$Relay = '',
    [string]$RelayRoom = '',
    [string]$RelayTokenFile = '',
    [string]$RelayPin = ''
)
$ErrorActionPreference = 'Stop'
if ($Relay -and -not $RelayRoom) { $RelayRoom = $env:COMPUTERNAME.ToLower() }
if ($Relay -and -not $RelayTokenFile) { $RelayTokenFile = Join-Path $PSScriptRoot 'relay-token.txt' }

# --- Auto-elevacao ---
$idn = [Security.Principal.WindowsIdentity]::GetCurrent()
$prc = New-Object Security.Principal.WindowsPrincipal($idn)
if (-not $prc.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host "A pedir elevacao (vai aparecer o aviso do UAC)..."
    $fwd = "-NoProfile -ExecutionPolicy Bypass -File `"$PSCommandPath`" -Port $Port -Allow `"$Allow`""
    if ($Relay) {
        $fwd += " -Relay `"$Relay`" -RelayRoom `"$RelayRoom`" -RelayTokenFile `"$RelayTokenFile`""
        if ($RelayPin) { $fwd += " -RelayPin `"$RelayPin`"" }
    }
    Start-Process powershell -Verb RunAs -ArgumentList $fwd
    exit
}

$dir     = 'C:\Program Files\controller'
$exe     = Join-Path $dir 'controller-server.exe'
$staging = Join-Path $dir 'controller-server.new.exe'
$pwF     = Join-Path $dir 'controller.txt'
$tokF    = Join-Path $dir 'relay-token.txt'
$logDir  = 'C:\ProgramData\controller'
$log     = Join-Path $logDir 'controller.log'
$task    = 'controller-server'
$upTask  = 'controller-update'
$fwRule  = 'controller'
$srcExe  = Join-Path $PSScriptRoot 'controller-server.exe'

try {
    if (-not (Test-Path $srcExe)) { throw "Falta o controller-server.exe ao lado deste script ($PSScriptRoot)." }
    if ($Relay) {
        if ($Relay -notmatch '^wss?://') { throw "-Relay tem de comecar por wss:// (ou ws://): $Relay" }
        if ($RelayRoom -notmatch '^[A-Za-z0-9._-]{1,64}$') { throw "-RelayRoom invalida (letras, digitos, '.', '_' e '-', ate 64): $RelayRoom" }
        if (-not (Test-Path $RelayTokenFile) -and -not (Test-Path $tokF)) {
            throw "Falta o token do relay: ponha 'relay-token.txt' ao lado deste script ou use -RelayTokenFile."
        }
    }

    # bash so se o Git for Windows existir; senao o servidor recusava arrancar.
    $gitBash = @("$env:ProgramFiles\Git\bin\bash.exe", "${env:ProgramFiles(x86)}\Git\bin\bash.exe") |
        Where-Object { Test-Path $_ } | Select-Object -First 1
    $shell = if ($gitBash) { 'bash' } else { 'powershell' }
    $arg = "--port $Port --password-file `"$pwF`" --allow $Allow --shell $shell --no-tray --log `"$log`""
    if ($Relay) {
        $arg += " --relay $Relay --relay-room $RelayRoom --relay-token-file `"$tokF`""
        if ($RelayPin) { $arg += " --relay-pin $RelayPin" }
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
    if ($Relay -and (Test-Path $RelayTokenFile)) {
        Write-Host "   A copiar o token do relay..."
        Copy-Item $RelayTokenFile $tokF -Force
    }

    Write-Host "5) A restringir permissoes (so SYSTEM e Administradores)..."
    # SIDs em vez de nomes, para funcionar em Windows noutra lingua.
    icacls $dir /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' | Out-Null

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
    if (-not $listening) { Write-Host "O servidor nao subiu. Ver o log: $log" -ForegroundColor Red }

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
    if ($Relay) {
        Write-Host "`n--- Pelo relay ---" -ForegroundColor Green
        "CONTROLLER_RELAY      = $Relay"
        "CONTROLLER_RELAY_ROOM = $RelayRoom"
        if ($RelayPin) { "CONTROLLER_RELAY_PIN  = $RelayPin" }
        "token: o mesmo de $tokF (no cliente: --relay-token-file ou CONTROLLER_RELAY_TOKEN)"
        $relayLog = Select-String -Path $log -Pattern 'relay' -EA SilentlyContinue | Select-Object -Last 3
        if ($relayLog) { "ultimas linhas do log sobre o relay:"; $relayLog | ForEach-Object { "  " + $_.Line } }
        if (Test-Path (Join-Path $PSScriptRoot 'relay-token.txt')) {
            Write-Host "Apague o 'relay-token.txt' de ${PSScriptRoot}: ja esta copiado para $dir." -ForegroundColor Yellow
        }
    }
} catch {
    Write-Host "`nERRO: $($_.Exception.Message)" -ForegroundColor Red
}
Read-Host "`nTerminado. Prima Enter para fechar"
