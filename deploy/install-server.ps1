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
#   -ScreenHub host:porta e o hub na rede local (por exemplo o nome que ele
#     anuncia, localhost.local:5600): o ecra vai por ai, sem passar pelo relay,
#     que fica de reserva para quando o hub nao esta ao alcance. Tambem pode ir
#     sozinho numa maquina que ja tenha o ecra ligado.
#
# Executavel selado (compilado com scripts\build-sealed.ps1): os parametros, a
# password e o token do relay vao dentro dele. Este script da por isso e so
# instala: a tarefa corre sem argumentos, -Relay, -Screen e -Port nao contam
# (valem os do build; -Allow so serve para a regra da firewall), e os ficheiros
# de password e de token de uma instalacao anterior sao apagados. Para mudar
# qualquer coisa, compila-se outro executavel. So o relay pode mudar sem outro
# build: o COMPILOT desta maquina (-RelayUser) entrega o novo, cifrado para o
# executavel, em C:\ProgramData\controller\relay\relay.sealed, e o ficheiro so
# fica a existir enquanto o relay for diferente do do build.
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
    [string]$ScreenHub = '',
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
    if ($ScreenHub) { $fwd += " -ScreenHub `"$ScreenHub`"" }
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
$pubF    = Join-Path $logDir 'relay.pub'    # servidor selado: a chave publica dele
$boxDir  = Join-Path $logDir 'relay'        # servidor selado: onde o COMPILOT entrega o relay
$task    = 'controller-server'
$upTask  = 'controller-update'
$fwRule  = 'controller'
$srcExe  = Join-Path $PSScriptRoot 'controller-server.exe'
$failed  = $false   # codigo de saida, para o install-hub.ps1 -WithServer

try {
    if (-not (Test-Path $srcExe)) { throw "Falta o controller-server.exe ao lado deste script ($PSScriptRoot)." }

    # Selado? O proprio executavel diz, pelo codigo de saida (0 serve aqui;
    # 3, ou 2 num executavel antigo, nao e selado).
    $chk = Start-Process -FilePath $srcExe -ArgumentList '--sealed-check' -Wait -PassThru -WindowStyle Hidden
    $sealed = $chk.ExitCode -eq 0
    switch ($chk.ExitCode) {
        4 { throw 'O executavel e selado e pede uma shell que esta maquina nao tem (para bash, instale o Git for Windows).' }
        5 { throw 'O executavel e selado, mas a configuracao dele nao abre: compile-o outra vez.' }
        6 { throw 'O executavel foi selado para outra maquina: nao o instalo nesta.' }
    }
    if ($sealed) {
        Write-Host 'Executavel selado: os parametros, a password e o token sao os do build.' -ForegroundColor Cyan
        if ($Relay -or $Screen -or $NoScreen -or $ScreenLogin -or $ScreenHub) {
            Write-Host '   -Relay, -Screen, -NoScreen, -ScreenLogin e -ScreenHub nao contam aqui.' -ForegroundColor Yellow
        }
        $Relay = ''; $Screen = $false; $NoScreen = $false; $ScreenLogin = $false; $ScreenHub = ''
    }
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
    } elseif (-not $NoScreen -and -not $sealed) {
        # Uma reinstalacao mantem o ecra como estava.
        $was = "$((Get-ScheduledTask -TaskName $task -EA SilentlyContinue).Actions | ForEach-Object { $_.Arguments })"
        if ($was -match ' --screen .*$') { $arg += $Matches[0]; Write-Host 'O ecra pela app movel fica ligado, como estava (-NoScreen desliga).' }
    }
    if ($ScreenLogin -and $arg -notmatch ' --screen-login\b') {
        if ($arg -notmatch ' --screen ') { throw '-ScreenLogin precisa do ecra ligado: use tambem -Screen -ScreenInstance <codigo>.' }
        $arg += ' --screen-login'
    }
    if ($ScreenHub) {
        if ($ScreenHub -notmatch '^[A-Za-z0-9._:\[\]-]{1,253}:\d{1,5}$') { throw "-ScreenHub invalido: $ScreenHub (quer-se host:porta)" }
        if ($arg -notmatch ' --screen ') { throw '-ScreenHub precisa do ecra ligado: use tambem -Screen -ScreenInstance <codigo>.' }
        $arg = ($arg -replace ' --screen-hub \S+', '') + " --screen-hub $ScreenHub"
    }
    if ($sealed) { $arg = '' }   # recusava arrancar com argumentos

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
    if (-not $sealed -and -not $Relay -and -not (Test-Path $cfgF) -and (Test-Path $tokF)) {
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
    if ($sealed) {
        # Vai no executavel: em ficheiro so ficava uma copia a mais, ou a antiga.
        $gone = @($pwF, $linkF, $tokF, $cfgF | Where-Object { Test-Path $_ })
        $gone | ForEach-Object { Remove-Item -LiteralPath $_ -Force }
        if ($gone) { Write-Host "   Esta no executavel. Apagados os ficheiros da instalacao anterior: $(($gone | Split-Path -Leaf) -join ', ')." }
        else { Write-Host '   Esta no executavel: nao ha ficheiro de password.' }
    } elseif (Test-Path $srcPw) {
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
    # SIDs em vez de nomes, para funcionar em Windows noutra lingua. A lista e
    # posta de novo, inteira: um /grant deixava ficar o que ja la estivesse (a
    # conta que criou a pasta, por exemplo, que assim lia a password sem elevar).
    $acl = New-Object Security.AccessControl.DirectorySecurity
    $acl.SetAccessRuleProtection($true, $false)
    foreach ($sid in 'S-1-5-18', 'S-1-5-32-544') {
        $who = New-Object Security.Principal.SecurityIdentifier($sid)
        $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule($who, 'FullControl', 'ContainerInherit,ObjectInherit', 'None', 'Allow')))
    }
    Set-Acl -LiteralPath $dir -AclObject $acl
    $left = @((Get-Acl -LiteralPath $dir).Access | Where-Object {
        $_.IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value -notin 'S-1-5-18', 'S-1-5-32-544' })
    if ($left.Count) { throw "Nao consegui fechar as permissoes de ${dir}: ainda la esta $($left[0].IdentityReference)." }

    if ($sealed) {
    # O executavel e o segredo: fica so com as permissoes da pasta. Uma versao
    # anterior, nao selada, dava leitura dele aos utilizadores (para o ecra).
    icacls $exe /reset | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Nao consegui repor as permissoes de $exe." }
    # O COMPILOT desta maquina pode trocar o relay do build: entrega o novo
    # nesta pasta, cifrado para a chave publica que o servidor deixa em $pubF.
    Write-Host "   A preparar a pasta onde o COMPILOT entrega um relay novo ($boxDir) ..."
    New-Item -ItemType Directory -Force -Path $boxDir | Out-Null
    $grant = @('*S-1-5-18:(OI)(CI)F', '*S-1-5-32-544:(OI)(CI)F')
    if ($RelayUser) { $grant += "${RelayUser}:(OI)(CI)M" }
    icacls $boxDir /inheritance:r /grant:r $grant | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Nao consegui definir as permissoes de $boxDir (o utilizador '$RelayUser' existe?)." }
    # Vazia: o servidor escreve a deste executavel ao arrancar. Todos a podem
    # ler (com ela so se cifra), so SYSTEM e os Administradores a mudam.
    [IO.File]::WriteAllText($pubF, '')
    icacls $pubF /inheritance:r /grant:r '*S-1-5-18:F' '*S-1-5-32-544:F' '*S-1-5-32-545:R' | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Nao consegui definir as permissoes de $pubF." }
    if ($RelayUser) { Write-Host "   $RelayUser pode trocar o relay do build (pelo COMPILOT)." }
    else { Write-Host "   Sem -RelayUser: so um administrador pode trocar o relay do build." -ForegroundColor Yellow }
    } else {
    # Restos de um servidor selado: o COMPILOT tomava este por selado.
    Remove-Item -LiteralPath $pubF -Force -EA SilentlyContinue
    Remove-Item -LiteralPath $boxDir -Recurse -Force -EA SilentlyContinue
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
    }

    Write-Host "6) A registar a tarefa do servidor (SYSTEM, arranque$(if (-not $sealed) { ", shell $shell" }))..."
    $principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
    $settings  = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
        -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
        -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
    $action = if ($arg) { New-ScheduledTaskAction -Execute $exe -Argument $arg } else { New-ScheduledTaskAction -Execute $exe }
    Register-ScheduledTask -TaskName $task -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) `
        -Principal $principal -Settings $settings -Force `
        -Description 'controller-server como SYSTEM no arranque, elevado, sem tray' | Out-Null

    Write-Host "7) A registar a tarefa de atualizacao remota..."
    $upArg = "--apply-update --apply-target `"$exe`" --apply-server-task $task"
    $upAction = New-ScheduledTaskAction -Execute $staging -Argument $upArg
    Register-ScheduledTask -TaskName $upTask -Action $upAction -Principal $principal -Settings $settings -Force `
        -Description 'Aplica uma atualizacao preparada do controller-server' | Out-Null

    Get-NetFirewallRule -DisplayName $fwRule -EA SilentlyContinue | Remove-NetFirewallRule
    $remote = $Allow.Split(',') | Where-Object { $_ -and $_ -ne '127.0.0.1' }
    if ($sealed) {
        # A porta esta no executavel: a regra e para o programa, na porta que ele abrir.
        Write-Host "8) A abrir a firewall para o servidor (so as redes de -Allow)..."
        New-NetFirewallRule -DisplayName $fwRule -Direction Inbound -Protocol TCP `
            -RemoteAddress $remote -Action Allow -Program $exe | Out-Null
    } else {
        Write-Host "8) A abrir a porta $Port na firewall (so redes privadas)..."
        New-NetFirewallRule -DisplayName $fwRule -Direction Inbound -Protocol TCP -LocalPort $Port `
            -RemoteAddress $remote -Action Allow -Program $exe | Out-Null
    }

    Write-Host "9) A arrancar o servidor..."
    Start-ScheduledTask -TaskName $task
    Start-Sleep -Seconds 3

    Write-Host "`n--- Verificacao ---" -ForegroundColor Green
    $procs = @(Get-CimInstance Win32_Process -Filter "Name='controller-server.exe'")
    $procs | ForEach-Object {
        $o = Invoke-CimMethod -InputObject $_ -MethodName GetOwner
        "servidor pid=$($_.ProcessId) dono=$($o.Domain)\$($o.User) caminho=$($_.ExecutablePath)"
    }
    if ($sealed) {
        # Sem dizer a porta: basta o processo do servidor ter uma aberta.
        $listening = [bool]($procs | Where-Object { Get-NetTCPConnection -State Listen -OwningProcess $_.ProcessId -EA SilentlyContinue })
        "a escutar: $listening"
    } else {
        $listening = [bool](Get-NetTCPConnection -LocalPort $Port -State Listen -EA SilentlyContinue)
        "a escutar na porta ${Port}: $listening"
    }
    if (-not $listening) { $failed = $true; Write-Host "O servidor nao subiu. Ver o log: $log" -ForegroundColor Red }
    if ($sealed) {
        Write-Host "`n--- Dados para o cliente ---" -ForegroundColor Green
        'Porta, password e relay: os que foram dados ao build (nao ficam em ficheiros nesta maquina).'
        'Para os mudar, compile outro executavel e instale-o outra vez, ou envie-o com --push-update.'
        'So o relay se troca sem outro build: no COMPILOT desta maquina, Definicoes > Servidor desta maquina.'
    } else {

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
    }
} catch {
    $failed = $true
    Write-Host "`nERRO: $($_.Exception.Message)" -ForegroundColor Red
}
# Sem ninguem a frente (tarefa agendada, controller) nao ha a quem pedir o Enter.
if ([Environment]::UserInteractive -and -not ([Environment]::GetCommandLineArgs() -contains '-NonInteractive')) {
    Read-Host "`nTerminado. Prima Enter para fechar"
}
if ($failed) { exit 1 }
