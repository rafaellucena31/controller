# Arranca um hub de desenvolvimento, isolado, para testar a app móvel ponta a
# ponta sem tocar no hub verdadeiro nem gastar a conta do Claude:
#
#   - estado e "pasta pessoal" numa pasta temporária (nada em ~/.claude);
#   - o Claude é o devclaude (internal/mobilecore/devclaude): respostas fixas;
#   - escuta só em 127.0.0.1:5611 (o emulador Android chega-lhe por 10.0.2.2);
#   - password do link fixa e pública: "compilot-dev". Só para testes.
#
#   scripts\mobile-dev-hub.ps1            arranca e fica em primeiro plano
#   scripts\mobile-dev-hub.ps1 -Reset     apaga primeiro o estado anterior
#   scripts\mobile-dev-hub.ps1 -Lan       escuta em todas as interfaces (telemóvel na mesma rede)
#   scripts\mobile-dev-hub.ps1 -Relay     arranca também um relay de teste e liga-lhe o hub
#
# Na app: modo «Local», hub 10.0.2.2:5611 (emulador) ou 127.0.0.1:5611 (PC),
# password compilot-dev. A instância é opcional: escolhe-se a máquina na app.
#
# Com -Relay há um relay em 127.0.0.1:5612 (certificado autoassinado; o token,
# fixo e público, e o pin aparecem no arranque). Serve para testar o modo
# «Auto» da app: com um endereço de hub que não responde, a app vai pelo relay
# (no emulador, wss://10.0.2.2:5612).
#
# Máquinas de faz-de-conta, para a app ter de que escolher (noutro terminal):
#   $d = "$env:TEMP\compilot-devhub"
#   & "$d\bin\controller-agent.exe" --serve --connect --hub 127.0.0.1:5611 --password-file "$d\password.txt" `
#       --instance dev-instancia-0001 --machine-id maq-dev-0001 --machine-name "PC de teste" `
#       --machine-share write --root C:\uma\pasta --unrestricted
# No devclaude, um pedido com «ficheiros» lista a pasta da máquina e com
# «escreve» grava lá um ficheiro, pelas ferramentas dela.
# «print» tira uma captura do ecrã da máquina e «imagem logo.png» mostra esse
# ficheiro da pasta dela; as duas aparecem dentro da conversa.
param(
    [switch]$Reset,
    [switch]$Lan,
    [switch]$Relay,
    [int]$Port = 5611,
    [int]$RelayPort = 5612,
    [string]$Dir = (Join-Path $env:TEMP 'compilot-devhub')
)

$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot

if ($Reset -and (Test-Path $Dir)) { Remove-Item -Recurse -Force $Dir }
$bin = Join-Path $Dir 'bin'
$home2 = Join-Path $Dir 'home'
$state = Join-Path $Dir 'state'
New-Item -ItemType Directory -Force $bin, $home2, $state | Out-Null

Push-Location $repo
try {
    & go build -o (Join-Path $bin 'controller-hub.exe') ./cmd/controller-hub
    if ($LASTEXITCODE -ne 0) { throw 'go build do hub falhou' }
    & go build -o (Join-Path $bin 'devclaude.exe') ./internal/mobilecore/devclaude
    if ($LASTEXITCODE -ne 0) { throw 'go build do devclaude falhou' }
    & go build -o (Join-Path $bin 'controller-agent.exe') ./cmd/controller-agent
    if ($LASTEXITCODE -ne 0) { throw 'go build do agente falhou' }
    if ($Relay) {
        & go build -o (Join-Path $bin 'controller-relay.exe') ./cmd/controller-relay
        if ($LASTEXITCODE -ne 0) { throw 'go build do relay falhou' }
    }
}
finally { Pop-Location }

$pw = Join-Path $Dir 'password.txt'
Set-Content -Path $pw -Value 'compilot-dev' -NoNewline -Encoding ascii

$addr = if ($Lan) { "0.0.0.0:$Port" } else { "127.0.0.1:$Port" }
$hubArgs = @('--listen', $addr, '--state-dir', $state, '--password-file', $pw,
    '--claude-bin', (Join-Path $bin 'devclaude.exe'), '--memory', '--memory-extract')

# O relay de teste: token fixo e público, certificado autoassinado. O pin sai
# do registo do relay.
$relayProc = $null
if ($Relay) {
    $relayToken = Join-Path $Dir 'dev-relay-token.txt'
    Set-Content -Path $relayToken -Value 'compilot-dev-relay-0123456789abcdefghijklmnop' -NoNewline -Encoding ascii
    $relayLog = Join-Path $Dir 'relay.log'
    Remove-Item -Force $relayLog -ErrorAction SilentlyContinue
    $relayAddr = if ($Lan) { "0.0.0.0:$RelayPort" } else { "127.0.0.1:$RelayPort" }
    $relayProc = Start-Process -FilePath (Join-Path $bin 'controller-relay.exe') -WindowStyle Hidden -PassThru `
        -RedirectStandardError $relayLog -RedirectStandardOutput (Join-Path $Dir 'relay.out.log') `
        -ArgumentList @('--listen', $relayAddr, '--tls', 'selfsigned', '--names', '127.0.0.1,10.0.2.2,localhost',
            '--state-dir', (Join-Path $Dir 'relay'), '--token-file', $relayToken)
    $pin = ''
    foreach ($i in 1..50) {
        Start-Sleep -Milliseconds 200
        if ((Test-Path $relayLog) -and ((Get-Content $relayLog -Raw) -match '--relay-pin ([0-9a-f]{64})')) { $pin = $Matches[1]; break }
        if ($relayProc.HasExited) { break }
    }
    if (-not $pin) {
        if (-not $relayProc.HasExited) { Stop-Process -Id $relayProc.Id -Force }
        throw "o relay de teste não arrancou (ver $relayLog)"
    }
    $hubArgs += @('--relay', "wss://127.0.0.1:$RelayPort", '--relay-pin', $pin, '--relay-token-file', $relayToken)
    Write-Host "relay de teste em $relayAddr (no emulador: wss://10.0.2.2:$RelayPort)"
    Write-Host "  token: $(Get-Content $relayToken -Raw)"
    Write-Host "  pin:   $pin"
}
# A pasta pessoal do hub passa a ser a temporária: é lá que o devclaude grava
# as conversas e o hub as lê.
$env:USERPROFILE = $home2
$env:HOME = $home2
Write-Host "hub de desenvolvimento em $addr (estado em $Dir); Ctrl+C para parar"
try {
    & (Join-Path $bin 'controller-hub.exe') @hubArgs
}
finally {
    if ($relayProc -and -not $relayProc.HasExited) { Stop-Process -Id $relayProc.Id -Force }
}
