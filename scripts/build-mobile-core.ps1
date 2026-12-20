# Compila o núcleo Go do COMPILOT (cmd/controller-mobile) como biblioteca nativa
# para a app Flutter em mobile/.
#
#   scripts\build-mobile-core.ps1 windows            DLL para correr a app no PC
#   scripts\build-mobile-core.ps1 android            .so para arm64, arm e x86_64
#   scripts\build-mobile-core.ps1 android -Abi arm64-v8a
#   scripts\build-mobile-core.ps1 all
#
# Precisa de um compilador C:
#   windows: llvm-mingw (omissão C:\src\llvm-mingw, ou $env:COMPILOT_MINGW)
#   android: Android NDK (omissão o mais recente em $env:ANDROID_HOME\ndk ou
#            C:\src\android-sdk\ndk, ou $env:ANDROID_NDK_HOME)
param(
    [Parameter(Position = 0)][ValidateSet('windows', 'android', 'all')][string]$Target = 'all',
    [string[]]$Abi = @('arm64-v8a', 'armeabi-v7a', 'x86_64')
)

$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
$pkg = './cmd/controller-mobile'
$ldflags = '-s -w'

function Invoke-GoBuild([hashtable]$Env, [string[]]$GoArgs) {
    $saved = @{}
    foreach ($k in $Env.Keys) { $saved[$k] = [Environment]::GetEnvironmentVariable($k); Set-Item "env:$k" $Env[$k] }
    try {
        Push-Location $repo
        & go @GoArgs
        if ($LASTEXITCODE -ne 0) { throw "go build falhou ($LASTEXITCODE)" }
    }
    finally {
        Pop-Location
        foreach ($k in $saved.Keys) {
            if ($null -eq $saved[$k]) { Remove-Item "env:$k" -ErrorAction SilentlyContinue } else { Set-Item "env:$k" $saved[$k] }
        }
    }
}

function Build-Windows {
    $mingw = if ($env:COMPILOT_MINGW) { $env:COMPILOT_MINGW } else { 'C:\src\llvm-mingw' }
    $cc = Join-Path $mingw 'bin\x86_64-w64-mingw32-gcc.exe'
    if (-not (Test-Path $cc)) { throw "Não encontro o compilador C em $cc (defina COMPILOT_MINGW)." }
    $out = Join-Path $repo 'mobile\native\windows'
    New-Item -ItemType Directory -Force $out | Out-Null
    Invoke-GoBuild @{ CGO_ENABLED = '1'; GOOS = 'windows'; GOARCH = 'amd64'; CC = $cc } `
        @('build', '-tags', 'corelib', '-buildmode=c-shared', '-ldflags', $ldflags, '-o', (Join-Path $out 'controllermobile.dll'), $pkg)
    Write-Host "windows: $out\controllermobile.dll"
}

function Find-Ndk {
    if ($env:ANDROID_NDK_HOME -and (Test-Path $env:ANDROID_NDK_HOME)) { return $env:ANDROID_NDK_HOME }
    $sdk = if ($env:ANDROID_HOME) { $env:ANDROID_HOME } else { 'C:\src\android-sdk' }
    $ndkRoot = Join-Path $sdk 'ndk'
    if (-not (Test-Path $ndkRoot)) { throw "Não encontro o Android NDK em $ndkRoot (defina ANDROID_NDK_HOME)." }
    $latest = Get-ChildItem $ndkRoot -Directory | Sort-Object { [version]$_.Name } | Select-Object -Last 1
    if (-not $latest) { throw "A pasta $ndkRoot está vazia." }
    return $latest.FullName
}

function Build-Android {
    $ndk = Find-Ndk
    $bin = Join-Path $ndk 'toolchains\llvm\prebuilt\windows-x86_64\bin'
    # minSdk do Flutter = 24.
    $map = @{
        'arm64-v8a'   = @{ GOARCH = 'arm64'; CC = 'aarch64-linux-android24-clang.cmd' }
        'armeabi-v7a' = @{ GOARCH = 'arm'; GOARM = '7'; CC = 'armv7a-linux-androideabi24-clang.cmd' }
        'x86_64'      = @{ GOARCH = 'amd64'; CC = 'x86_64-linux-android24-clang.cmd' }
    }
    foreach ($a in $Abi) {
        $m = $map[$a]
        if (-not $m) { throw "ABI desconhecida: $a" }
        $cc = Join-Path $bin $m.CC
        if (-not (Test-Path $cc)) { throw "Não encontro $cc" }
        $out = Join-Path $repo "mobile\android\app\src\main\jniLibs\$a"
        New-Item -ItemType Directory -Force $out | Out-Null
        $envs = @{ CGO_ENABLED = '1'; GOOS = 'android'; GOARCH = $m.GOARCH; CC = $cc }
        if ($m.GOARM) { $envs.GOARM = $m.GOARM }
        # 16 KB: tamanho de página exigido pelo Android 15+.
        Invoke-GoBuild $envs @('build', '-buildmode=c-shared', '-ldflags', "$ldflags -extldflags=-Wl,-z,max-page-size=16384", '-o', (Join-Path $out 'libcontrollermobile.so'), $pkg)
        Remove-Item (Join-Path $out 'libcontrollermobile.h') -ErrorAction SilentlyContinue
        Write-Host "android/${a}: $out\libcontrollermobile.so"
    }
}

if ($Target -in 'windows', 'all') { Build-Windows }
if ($Target -in 'android', 'all') { Build-Android }
