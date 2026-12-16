# Compila os binários para Windows e Linux (WSL) em bin/.
# Uso: powershell -ExecutionPolicy Bypass -File scripts\build.ps1
$ErrorActionPreference = 'Stop'
Set-Location (Join-Path $PSScriptRoot '..')

$env:CGO_ENABLED = '0'
$common = @('-trimpath')

function Build($goos, $out, $pkg, $ldflags) {
    $env:GOOS = $goos
    $env:GOARCH = 'amd64'
    & go build @common -ldflags $ldflags -o $out $pkg
    if ($LASTEXITCODE -ne 0) { throw "falhou: $out" }
    Write-Host "ok  $out"
}

try {
    # -H=windowsgui: o servidor não abre janela de consola, vive no tray.
    Build 'windows' 'bin/windows/controller-server.exe' './cmd/controller-server' '-s -w -H=windowsgui'
    Build 'windows' 'bin/windows/controller-client.exe' './cmd/controller-client' '-s -w'
    Build 'linux'   'bin/linux/controller-server'       './cmd/controller-server' '-s -w'
    Build 'linux'   'bin/linux/controller-client'       './cmd/controller-client' '-s -w'
    # A página dos links de coworking vai dentro do relay; sem o Node fica a que houver.
    if ((Get-Command npm -ErrorAction SilentlyContinue) -and (Test-Path 'app/node_modules')) {
        & npm --prefix app run -s cowork
        if ($LASTEXITCODE -ne 0) { throw 'falhou: app/cowork.mjs' }
        Write-Host 'ok  internal/relay/web'
    } else {
        Write-Warning 'sem npm ou sem app/node_modules: os links de coworking ficam com a pagina que houver em internal/relay/web'
    }
    # O relay corre numa máquina Linux com endereço público; o .exe serve para testes locais.
    Build 'linux'   'bin/linux/controller-relay'        './cmd/controller-relay'  '-s -w'
    Build 'windows' 'bin/windows/controller-relay.exe'  './cmd/controller-relay'  '-s -w'
    # COMPILOT: o hub corre na máquina onde está o Claude Code; o agent corre ao lado da interface.
    Build 'windows' 'bin/windows/controller-hub.exe'    './cmd/controller-hub'    '-s -w'
    Build 'windows' 'bin/windows/controller-agent.exe'  './cmd/controller-agent'  '-s -w'
    Build 'linux'   'bin/linux/controller-hub'          './cmd/controller-hub'    '-s -w'
    Build 'linux'   'bin/linux/controller-agent'        './cmd/controller-agent'  '-s -w'
} finally {
    Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
}
