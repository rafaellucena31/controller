# Compila um controller-server "selado" para uma maquina: os parametros, a
# password e o token do relay vao cifrados dentro do executavel, que depois
# corre sem argumentos e sem ficheiros de password.
#
# Cada build gera uma chave aleatoria, que cifra e decifra a configuracao e vai
# no mesmo executavel. O executavel passa a ser o segredo: guarde-o como
# guardaria o ficheiro da password.
#
# Uso (sem os parametros obrigatorios nao compila):
#   powershell -ExecutionPolicy Bypass -File scripts\build-sealed.ps1 `
#       -Name maquina-um -Port 3000 -Shell bash `
#       -Allow '127.0.0.1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16' `
#       -PasswordFile C:\caminho\controller.txt
#
#   So nesta maquina: -Machine <nome da maquina de destino> (recomendado). O
#   executavel recusa arrancar noutra, e um servidor selado recusa-o como
#   atualizacao: o de uma maquina nao vai parar a outra por engano.
#   Relay:  -Relay wss://relay.exemplo:8443 -RelayRoom maquina-um -RelayTokenFile C:\caminho\relay-token.txt [-RelayPin <sha256>]
#   Ecra:   -Screen -ScreenInstance <codigo> -LinkPasswordFile C:\caminho\link-password.txt [-ScreenRoom compilot] [-ScreenLogin] [-ScreenHub host:porta, o hub na rede local; o relay fica de reserva]
#
# Depois de instalado so o relay pode mudar sem outro build: o COMPILOT da
# maquina entrega o novo cifrado para este executavel (cada build tem tambem
# um par de chaves para isso), e so fica em ficheiro se for diferente do daqui.
#
# As passwords e o token entram por ficheiro, para nao ficarem no historico da
# consola; este script nao os mostra nem os copia. Sai uma pasta pronta a levar
# para a maquina: bin\sealed\<Name>\ com o controller-server.exe e o
# install-server.ps1.
param(
    [string]$Name = '',
    [string]$Machine = '',
    [int]$Port = 0,
    [string]$Allow = '',
    [string]$Shell = '',
    [string]$PasswordFile = '',
    [string]$Log = 'C:\ProgramData\controller\controller.log',
    [string]$Relay = '',
    [string]$RelayRoom = '',
    [string]$RelayTokenFile = '',
    [string]$RelayPin = '',
    [switch]$Screen,
    [string]$ScreenInstance = '',
    [string]$ScreenRoom = 'compilot',
    [string]$ScreenHub = '',
    [switch]$ScreenLogin,
    [string]$LinkPasswordFile = '',
    [switch]$Tray,
    [string]$OutDir = ''
)
$ErrorActionPreference = 'Stop'
$root = (Resolve-Path (Join-Path $PSScriptRoot '..')).ProviderPath

$missing = @()
if ($Name -notmatch '^[A-Za-z0-9._-]{1,64}$') { $missing += '-Name (nome da maquina, para a pasta de saida)' }
if ($Machine -and $Machine -notmatch '^[A-Za-z0-9._-]{1,64}$') { $missing += '-Machine (nome da maquina de destino)' }
if ($Port -lt 1 -or $Port -gt 65535) { $missing += '-Port (1-65535)' }
if (-not $Allow) { $missing += '-Allow (IPs/redes autorizados)' }
if ($Shell -notin 'bash', 'powershell', 'pwsh', 'cmd') { $missing += '-Shell (bash, powershell, pwsh ou cmd)' }
if (-not $PasswordFile) { $missing += '-PasswordFile (ficheiro com a password do servidor)' }
if ($Relay) {
    if ($Relay -notmatch '^wss?://') { $missing += '-Relay tem de comecar por wss:// (ou ws://)' }
    if ($RelayRoom -notmatch '^[A-Za-z0-9._-]{1,64}$') { $missing += '-RelayRoom (sala desta maquina no relay)' }
    if (-not $RelayTokenFile) { $missing += '-RelayTokenFile (ficheiro com o token do relay)' }
} elseif ($RelayRoom -or $RelayTokenFile -or $RelayPin) { $missing += '-Relay (ha opcoes do relay sem o endereco)' }
if ($Screen) {
    if ($ScreenInstance -notmatch '^[A-Za-z0-9-]{8,64}$') { $missing += '-ScreenInstance (codigo da instancia)' }
    if (-not $LinkPasswordFile) { $missing += '-LinkPasswordFile (ficheiro com a password do link do hub)' }
    if (-not $Relay -and -not $ScreenHub) { $missing += '-Relay ou -ScreenHub (por onde o ecra chega ao hub)' }
} elseif ($ScreenLogin -or $ScreenInstance -or $ScreenHub -or $LinkPasswordFile) { $missing += '-Screen (ha opcoes do ecra sem o ecra ligado)' }
foreach ($f in $PasswordFile, $RelayTokenFile, $LinkPasswordFile) {
    if ($f -and -not (Test-Path -LiteralPath $f -PathType Leaf)) { $missing += "nao existe o ficheiro: $f" }
}
if ($missing) {
    Write-Host 'Nao compilei: faltam parametros.' -ForegroundColor Red
    $missing | ForEach-Object { Write-Host "  $_" -ForegroundColor Red }
    exit 2
}

# So os nomes que o servidor conhece (internal/sealed.Allowed), sem os tracos.
$flags = [ordered]@{ port = "$Port"; allow = $Allow; shell = $Shell; log = $Log }
if (-not $Tray) { $flags['no-tray'] = 'true' }
if ($Relay) {
    $flags['relay'] = $Relay
    $flags['relay-room'] = $RelayRoom
    if ($RelayPin) { $flags['relay-pin'] = $RelayPin }
}
if ($Screen) {
    $flags['screen'] = 'true'
    $flags['screen-instance'] = $ScreenInstance
    $flags['screen-room'] = $ScreenRoom
    if ($ScreenHub) { $flags['screen-hub'] = $ScreenHub }
    if ($ScreenLogin) { $flags['screen-login'] = 'true' }
}
$full = { param($p) if ($p) { (Resolve-Path -LiteralPath $p).ProviderPath } else { '' } }
$spec = [ordered]@{
    flags                = $flags
    password_file        = & $full $PasswordFile
    relay_token_file     = & $full $RelayTokenFile
    screen_password_file = & $full $LinkPasswordFile
    host                 = $Machine
} | ConvertTo-Json -Compress -Depth 4

if (-not $OutDir) { $OutDir = Join-Path $root "bin\sealed\$Name" }
New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$OutDir = (Resolve-Path -LiteralPath $OutDir).ProviderPath
$exe = Join-Path $OutDir 'controller-server.exe'

$oldEnc = $OutputEncoding
$here = Get-Location
try {
    Set-Location $root
    $OutputEncoding = New-Object Text.UTF8Encoding($false)   # o pedido vai pelo stdin
    $env:CGO_ENABLED = '0'
    Remove-Item Env:GOOS, Env:GOARCH -ErrorAction SilentlyContinue   # a ferramenta corre nesta maquina
    # Cifra aqui: ao linker so chegam a chave e a configuracao ja cifrada.
    $x = @($spec | & go run ./cmd/controller-seal)
    if ($LASTEXITCODE -ne 0 -or $x.Count -ne 2) { throw 'nao foi possivel selar a configuracao (ver o erro acima)' }

    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    & go build -trimpath -ldflags "-s -w -H=windowsgui $($x -join ' ')" -o $exe ./cmd/controller-server
    if ($LASTEXITCODE -ne 0) { throw "falhou: $exe" }
} finally {
    $x = $null; $spec = $null
    $OutputEncoding = $oldEnc
    Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
    Set-Location $here
}

# O executavel abre a propria configuracao? (so o codigo de saida conta)
$p = Start-Process -FilePath $exe -ArgumentList '--sealed-check' -Wait -PassThru -WindowStyle Hidden
# Com -Machine para outra maquina, aqui recusa-se a abrir: e o que se quer.
$other = $Machine -and $Machine -ne $env:COMPUTERNAME -and $Machine -ne [Net.Dns]::GetHostName()
switch ($p.ExitCode) {
    0 { }
    6 { if (-not $other) { Remove-Item -LiteralPath $exe -Force -ErrorAction SilentlyContinue; throw "o executavel diz que e de outra maquina, e -Machine e esta (saida 6); foi apagado" } }
    4 { Write-Warning "a shell '$Shell' nao existe nesta maquina de build; na maquina de destino tem de existir" }
    default {
        Remove-Item -LiteralPath $exe -Force -ErrorAction SilentlyContinue
        throw "o executavel selado nao abre a propria configuracao (saida $($p.ExitCode)); foi apagado"
    }
}
Copy-Item (Join-Path $root 'deploy\install-server.ps1') $OutDir -Force

$sha = (Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash.ToLower()
Write-Host "ok  $exe"
Write-Host "    sha256 $($sha.Substring(0,12))  ($([math]::Round((Get-Item -LiteralPath $exe).Length / 1MB, 1)) MB)"
Write-Host "    Leve a pasta $OutDir para a maquina e corra la o install-server.ps1."
Write-Host '    Este executavel tem a password e o token dentro: nao o deixe em pastas partilhadas.' -ForegroundColor Yellow
