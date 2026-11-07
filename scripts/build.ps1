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
} finally {
    Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
}
