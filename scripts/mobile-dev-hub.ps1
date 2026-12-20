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
#
# Na app: Ligação direta, hub 10.0.2.2:5611 (emulador) ou 127.0.0.1:5611 (PC),
# password compilot-dev, instância dev-instancia-0001.
param(
    [switch]$Reset,
    [switch]$Lan,
    [int]$Port = 5611,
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
}
finally { Pop-Location }

$pw = Join-Path $Dir 'password.txt'
Set-Content -Path $pw -Value 'compilot-dev' -NoNewline -Encoding ascii

$addr = if ($Lan) { "0.0.0.0:$Port" } else { "127.0.0.1:$Port" }
# A pasta pessoal do hub passa a ser a temporária: é lá que o devclaude grava
# as conversas e o hub as lê.
$env:USERPROFILE = $home2
$env:HOME = $home2
Write-Host "hub de desenvolvimento em $addr (estado em $Dir); Ctrl+C para parar"
& (Join-Path $bin 'controller-hub.exe') --listen $addr --state-dir $state --password-file $pw `
    --claude-bin (Join-Path $bin 'devclaude.exe') --memory --memory-extract
