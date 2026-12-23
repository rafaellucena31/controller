# Instala o controller-hub (o que corre o Claude Code para o COMPILOT) nesta
# maquina Windows, para o utilizador atual. Nao e servico nem SYSTEM: arranca
# escondido ao iniciar sessao, porque precisa da sessao do Claude Code.
#
# Antes de correr:
#   1. Claude Code instalado e com sessao iniciada neste utilizador
#      (e o Codex CLI, para os agentes do Codex).
#   2. Ao lado deste script, com o controller-hub.exe:
#        relay-token.txt     token do relay
#        link-password.txt   password do link (a mesma das Definicoes do COMPILOT)
#
# Uso:
#   powershell -ExecutionPolicy Bypass -File install-hub.ps1 -Relay wss://relay.exemplo:8443
#
# Modo local (por omissao): o hub aceita tambem ligacoes diretas da rede local
# em -Listen (0.0.0.0:5600) e anuncia o nome -MdnsName (localhost.local), para
# os COMPILOT da mesma rede ligarem a localhost.local:5600. Se o PowerShell for
# de administrador, cria as regras da firewall (TCP da porta e UDP 5353, so
# rede local); senao, mostra os comandos. So pelo relay: -NoLocal.
#
# ATENCAO: nao ter dois hubs ligados ao mesmo tempo no mesmo relay e na mesma
# sala: os pedidos iriam ora para um, ora para o outro. Pare o outro ou use
# outra sala com -Room. Na mesma rede local, o nome tambem tem de ser outro.
# Um segundo hub no mesmo relay:
#   ... -File install-hub.ps1 -Relay wss://relay.exemplo:8443 -Room hub-escritorio -MdnsName hub-escritorio.local
#
# Correr outra vez atualiza o hub; sem -Room ou -MdnsName, ficam os que tinha.
#
# Com o controller-server (-WithServer): instala tambem o servico de manutencao
# desta maquina (comandos, ficheiros e atualizacoes pelo controller-client),
# para la chegar mesmo com o hub parado ou sem sessao iniciada. Sao programas
# separados: o servidor corre como SYSTEM, com password propria, no mesmo relay
# mas noutra sala (-ServerRoom; por omissao, o nome desta maquina em
# minusculas). Precisa do install-server.ps1 e do
# controller-server.exe ao lado deste script (ou na pasta 'controller' do kit,
# ou em -ServerFiles) e de uma conta de administrador: aparece o aviso do UAC e
# uma segunda janela, que mostra a password do servidor.
#   ... -File install-hub.ps1 -Relay wss://relay.exemplo:8443 -Room hub-escritorio -WithServer
#
# Ver e controlar o ecra desta maquina na app movel (-Screen): acrescenta
# --screen ao hub. Nao precisa do COMPILOT aberto. Quem tiver a password do link
# passa a poder faze-lo, sem aviso no ecra. Ao atualizar, e preciso repeti-lo.
#
# As opcoes por omissao dao ao Claude acesso total a esta maquina e aos
# conectores da conta. Para limitar, use -HubOptions (ex.: -HubOptions '--artifacts').
param(
    [Parameter(Mandatory)][string]$Relay,
    [string]$Room = 'compilot',
    [string]$HubOptions = '--claude-tools default --codex --artifacts --connectors --tunnel',
    [string]$Dir = (Join-Path $env:LOCALAPPDATA 'controller-hub'),
    [string]$TaskName = 'controller-hub',
    [string]$Listen = '0.0.0.0:5600',
    [string]$MdnsName = 'localhost.local',
    [switch]$NoLocal,
    [switch]$NoStart,
    [switch]$Screen,
    [switch]$WithServer,
    [string]$ServerRoom = $env:COMPUTERNAME.ToLower(),
    [int]$ServerPort = 3000,
    [string]$ServerFiles = ''
)
$ErrorActionPreference = 'Stop'

$exe = Join-Path $Dir 'controller-hub.exe'
$vbs = Join-Path $Dir 'start-hub.vbs'
$tok = Join-Path $Dir 'relay-token.txt'
$pw  = Join-Path $Dir 'link-password.txt'
$log = Join-Path $Dir 'hub.log'
$src = Join-Path $PSScriptRoot 'controller-hub.exe'

# Uma atualizacao nao pode mudar o hub de sala (nem de nome) sem se pedir: iria
# parar a sala de omissao, onde pode estar outro hub.
$first = -not (Test-Path $vbs)
if (-not $first) {
    $was = Get-Content $vbs -Raw
    if (-not $PSBoundParameters.ContainsKey('Room') -and $was -match '\s--relay-room\s+([A-Za-z0-9._-]+)') { $Room = $Matches[1] }
    if (-not $PSBoundParameters.ContainsKey('MdnsName') -and $was -match '\s--mdns-name\s+([a-z0-9-]+\.local)') { $MdnsName = $Matches[1] }
}
if ($Relay -notmatch '^wss?://') { throw "-Relay tem de comecar por wss:// : $Relay" }
if ($Room -notmatch '^[A-Za-z0-9._-]{1,64}$') { throw "-Room invalida: $Room" }
if (-not (Test-Path $src)) { throw "Falta o controller-hub.exe ao lado deste script." }
$local = ''
$port = ''
if (-not $NoLocal) {
    if ($Listen -notmatch '^[^\s:]*:(\d{1,5})$') { throw "-Listen invalido (ex.: 0.0.0.0:5600): $Listen" }
    $port = $Matches[1]
    if ($MdnsName -and $MdnsName -cnotmatch '^[a-z0-9-]{1,63}\.local$') { throw "-MdnsName tem de ser uma palavra seguida de .local: $MdnsName" }
    if ($HubOptions -match '(^|\s)--listen[\s=]+\S*:(\d{1,5})(\s|$)') { $port = $Matches[2] }
    elseif ($HubOptions -match '(^|\s)--listen(\s|=|$)') { throw "--listen em -HubOptions tem de ter host:porta" }
    else { $local += " --listen $Listen" }
    if ($MdnsName -and $HubOptions -notmatch '(^|\s)--mdns-name(\s|=|$)') { $local += " --mdns-name $MdnsName" }
}
if ($Screen -and $HubOptions -notmatch '(^|\s)--screen(\s|=|$)') { $local += ' --screen' }
foreach ($p in @(@('relay-token.txt', $tok), @('link-password.txt', $pw))) {
    if (-not (Test-Path (Join-Path $PSScriptRoot $p[0])) -and -not (Test-Path $p[1])) {
        throw "Falta o ficheiro '$($p[0])' ao lado deste script."
    }
}
# Tudo o que o servidor precisa confirma-se ja, antes de mexer no hub.
$serverScript = ''
if ($WithServer) {
    if ($ServerRoom -notmatch '^[A-Za-z0-9._-]{1,64}$') { throw "-ServerRoom invalida: $ServerRoom" }
    if ($ServerRoom -eq $Room) { throw "O hub e o servidor precisam de salas diferentes no relay: ambos ficariam em '$Room'. Mude -Room ou -ServerRoom." }
    if ($port -and [int]$port -eq $ServerPort) { throw "O hub e o servidor precisam de portas diferentes: ambos ficariam na $port. Mude -Listen ou -ServerPort." }
    $places = if ($ServerFiles) { @($ServerFiles) } else { @($PSScriptRoot, (Join-Path $PSScriptRoot '..\..\controller')) }
    foreach ($d in $places) {
        if ((Test-Path (Join-Path $d 'install-server.ps1')) -and (Test-Path (Join-Path $d 'controller-server.exe'))) {
            $serverScript = (Resolve-Path (Join-Path $d 'install-server.ps1')).ProviderPath
            break
        }
    }
    if (-not $serverScript) { throw "-WithServer precisa do install-server.ps1 e do controller-server.exe em: $($places -join ' ou ')" }
    # Quem tem a password do link nao pode, so por isso, ser SYSTEM nesta maquina.
    $srvPw = Join-Path (Split-Path $serverScript) 'controller.txt'
    if (Test-Path $srvPw) {
        $linkSrc = Join-Path $PSScriptRoot 'link-password.txt'
        if (-not (Test-Path $linkSrc)) { $linkSrc = $pw }
        if ("$(Get-Content $srvPw -Raw)".Trim() -ceq "$(Get-Content $linkSrc -Raw)".Trim()) {
            throw "A password do servidor ($srvPw) e igual a do link. Use outra, ou apague esse ficheiro para o instalador gerar uma."
        }
    }
}
if ($first -and -not $PSBoundParameters.ContainsKey('Room')) {
    Write-Warning "Sala do hub no relay: '$Room' (a de omissao). Se ja houver outro hub nessa sala, prima Ctrl+C nos proximos 5 s e use -Room."
    Start-Sleep -Seconds 5
}
if (-not (Get-Command claude -EA SilentlyContinue)) {
    Write-Warning "Nao encontrei o 'claude' no PATH. O hub precisa do Claude Code instalado e com sessao iniciada."
}

Write-Host "1) A parar o hub desta pasta, se estiver a correr..."
Get-CimInstance Win32_Process -Filter "Name='controller-hub.exe'" |
    Where-Object { $_.ExecutablePath -eq $exe } |
    ForEach-Object { Stop-Process -Id $_.ProcessId -Force }
Start-Sleep -Seconds 1

Write-Host "2) A copiar para $Dir ..."
New-Item -ItemType Directory -Force -Path $Dir | Out-Null
Copy-Item $src $exe -Force
Unblock-File $exe -EA SilentlyContinue
foreach ($p in @(@('relay-token.txt', $tok), @('link-password.txt', $pw))) {
    $f = Join-Path $PSScriptRoot $p[0]
    if (Test-Path $f) { Copy-Item $f $p[1] -Force }
}

Write-Host "3) A criar o start-hub.vbs (arranque sem janela)..."
if (Test-Path $vbs) { Copy-Item $vbs (Join-Path $Dir 'start-hub.prev.vbs') -Force }
$cmd = "`"$exe`" $HubOptions$local --relay $Relay --relay-room $Room --relay-token-file `"$tok`" --password-file `"$pw`" --log `"$log`""
$line = 'CreateObject("WScript.Shell").Run "' + $cmd.Replace('"', '""') + '", 0, False'
# Unicode: o wscript le-o bem mesmo que o caminho tenha acentos.
[IO.File]::WriteAllText($vbs, $line + "`r`n", [Text.Encoding]::Unicode)

Write-Host "4) A registar a tarefa '$TaskName' (ao iniciar sessao)..."
$me = [Security.Principal.WindowsIdentity]::GetCurrent().Name
$action    = New-ScheduledTaskAction -Execute 'wscript.exe' -Argument "`"$vbs`""
$trigger   = New-ScheduledTaskTrigger -AtLogOn -User $me
$principal = New-ScheduledTaskPrincipal -UserId $me -LogonType Interactive
$settings  = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
    -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
    -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
try {
    Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger $trigger -Principal $principal `
        -Settings $settings -Force -Description 'COMPILOT: hub que corre o Claude Code a pedido do controller-agent' | Out-Null
} catch {
    throw "Nao foi possivel registar a tarefa ($($_.Exception.Message)). Tente num PowerShell aberto como administrador, com este mesmo utilizador."
}

if ($port) {
    Write-Host "4b) Firewall para o modo local (porta $port e mDNS, so rede local)..."
    $fw = @(
        "New-NetFirewallRule -DisplayName 'controller-hub (rede local)' -Direction Inbound -Action Allow -Protocol TCP -LocalPort $port -RemoteAddress LocalSubnet -Program `"$exe`"",
        "New-NetFirewallRule -DisplayName 'controller-hub (mDNS)' -Direction Inbound -Action Allow -Protocol UDP -LocalPort 5353 -RemoteAddress LocalSubnet -Program `"$exe`""
    )
    $admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
    if ($admin) {
        foreach ($n in @('controller-hub (rede local)', 'controller-hub (mDNS)')) {
            Get-NetFirewallRule -DisplayName $n -EA SilentlyContinue | Remove-NetFirewallRule
        }
        New-NetFirewallRule -DisplayName 'controller-hub (rede local)' -Direction Inbound -Action Allow -Protocol TCP -LocalPort $port -RemoteAddress LocalSubnet -Program $exe | Out-Null
        if ($MdnsName) { New-NetFirewallRule -DisplayName 'controller-hub (mDNS)' -Direction Inbound -Action Allow -Protocol UDP -LocalPort 5353 -RemoteAddress LocalSubnet -Program $exe | Out-Null }
        Write-Host "   Regras criadas."
    } else {
        Write-Host "   Sem administrador: as outras maquinas da rede nao chegam ao hub ate correr, num PowerShell de administrador:" -ForegroundColor Yellow
        if (-not $MdnsName) { $fw = $fw[0] }
        $fw | ForEach-Object { Write-Host "   $_" }
    }
    if ($MdnsName) { Write-Host "   Nos COMPILOT desta rede: Definicoes -> Ligacao ao hub -> Direta (rede local) -> ${MdnsName}:$port" }
    else { Write-Host "   Nos COMPILOT desta rede: Definicoes -> Ligacao ao hub -> Direta (rede local) -> <IP deste PC>:$port" }
}

if ($NoStart) {
    Write-Host "`nHub instalado, sem arrancar (-NoStart). Para arrancar: Start-ScheduledTask $TaskName"
} else {
    Write-Host "5) A arrancar..."
    Start-ScheduledTask -TaskName $TaskName
    Start-Sleep -Seconds 4
    $run = Get-CimInstance Win32_Process -Filter "Name='controller-hub.exe'" | Where-Object { $_.ExecutablePath -eq $exe }
    if ($run) { Write-Host "Hub a correr (pid $($run.ProcessId)). Log: $log" -ForegroundColor Green }
    else { Write-Host "O hub nao ficou a correr. Ver o log: $log" -ForegroundColor Red }
    if (Test-Path $log) { Get-Content $log -Tail 5 }
}

if ($WithServer) {
    Write-Host "`n6) A instalar o controller-server (aviso do UAC e uma segunda janela)..."
    Write-Host "   Guarde a password que essa janela mostra e prima la Enter para continuar aqui."
    $sa = "-NoProfile -ExecutionPolicy Bypass -File `"$serverScript`" -Port $ServerPort -RelayUser `"$me`" -Relay `"$Relay`" -RelayRoom `"$ServerRoom`" -RelayTokenFile `"$tok`""
    if ($HubOptions -match '(^|\s)--relay-pin[\s=]+(\S+)') { $sa += " -RelayPin `"$($Matches[2])`"" }
    $why = ''
    try {
        $sp = Start-Process powershell -Verb RunAs -ArgumentList $sa -Wait -PassThru
        if ($sp.ExitCode) { $why = "o install-server.ps1 deu erro (ver a mensagem na janela dele)" }
        elseif (-not (Get-NetTCPConnection -LocalPort $ServerPort -State Listen -EA SilentlyContinue)) { $why = "nada escuta na porta $ServerPort" }
    } catch { $why = $_.Exception.Message }
    if ($why) {
        Write-Host "O hub ficou instalado, mas o servidor nao: $why" -ForegroundColor Red
        Write-Host "   Para tentar outra vez so o servidor, num PowerShell:"
        Write-Host "   powershell $sa"
    } else {
        Write-Host "Servidor a correr na porta $ServerPort e na sala '$ServerRoom' do relay." -ForegroundColor Green
        Write-Host "   De outra maquina: controller-client --relay $Relay --relay-room $ServerRoom --relay-token-file <token> --password-file <password do servidor> --info"
    }
}
Write-Host "Apague o relay-token.txt e o link-password.txt de ${PSScriptRoot}: ja estao em $Dir." -ForegroundColor Yellow
