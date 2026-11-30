# Instala o controller-server em C:\Program Files\controller a correr como
# SYSTEM no arranque (elevado, sem tray), move a password para la, restringe
# as permissoes e regista a tarefa de atualizacao remota.
# Correr UMA vez na maquina do servidor. Pede elevacao sozinho (UAC).
#
# Coloque ao lado deste script o executavel novo 'controller-server.new.exe'.
# A partir daqui as atualizacoes fazem-se da outra maquina com:
#   controller-client --push-update <novo controller-server.exe>
$ErrorActionPreference = 'Stop'

# --- Auto-elevacao ---
$idn = [Security.Principal.WindowsIdentity]::GetCurrent()
$prc = New-Object Security.Principal.WindowsPrincipal($idn)
if (-not $prc.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host "A pedir elevacao (vai aparecer o aviso do UAC)..."
    Start-Process powershell -Verb RunAs -ArgumentList "-NoProfile -ExecutionPolicy Bypass -File `"$PSCommandPath`""
    exit
}

$old     = 'C:\Users\rafael.lucena\gelclient\client'   # pasta partilhada atual
$dir     = 'C:\Program Files\controller'               # destino local, so admins
$exe     = Join-Path $dir 'controller-server.exe'
$staging = Join-Path $dir 'controller-server.new.exe'
$pwF     = Join-Path $dir 'controller.txt'
$logDir  = 'C:\ProgramData\controller'
$log     = Join-Path $logDir 'controller.log'
$task    = 'controller-server'
$upTask  = 'controller-update'
$arg     = "--port 3000 --password-file `"$pwF`" --allow 127.0.0.1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16 --shell bash --no-tray --log `"$log`""

# Fonte do executavel a instalar: o .new.exe ao lado deste script, senao o que ja estava.
$srcExe = Join-Path $PSScriptRoot 'controller-server.new.exe'
if (-not (Test-Path $srcExe)) { $srcExe = Join-Path $old 'controller-server.exe' }

try {
    Write-Host "1) A criar $dir e $logDir ..."
    New-Item -ItemType Directory -Force -Path $dir, $logDir | Out-Null

    Write-Host "2) A parar a tarefa e o servidor atuais..."
    schtasks /end /tn $task 2>$null | Out-Null
    Get-CimInstance Win32_Process -Filter "Name='controller-server.exe'" | ForEach-Object {
        Stop-Process -Id $_.ProcessId -Force -EA SilentlyContinue
    }
    Start-Sleep -Seconds 2

    Write-Host "3) A instalar o executavel ($srcExe) e a password em $dir ..."
    Copy-Item $srcExe $exe -Force
    if (-not (Test-Path $pwF)) { Copy-Item (Join-Path $old 'controller.txt') $pwF -Force }

    Write-Host "4) A restringir permissoes (so SYSTEM e Administradores)..."
    icacls $dir /inheritance:r /grant:r 'SYSTEM:(OI)(CI)F' 'Administrators:(OI)(CI)F' | Out-Null

    Write-Host "5) A registar a tarefa do servidor (SYSTEM, arranque)..."
    $principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
    $settings  = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
        -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
        -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
    $action = New-ScheduledTaskAction -Execute $exe -Argument $arg
    Register-ScheduledTask -TaskName $task -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) `
        -Principal $principal -Settings $settings -Force `
        -Description 'controller-server como SYSTEM no arranque, elevado, sem tray' | Out-Null

    Write-Host "6) A registar a tarefa de atualizacao (Go --apply-update, a pedido)..."
    # Corre o executavel novo ja preparado, que troca o controller-server.exe e reinicia o servico.
    $upArg = "--apply-update --apply-target `"$exe`" --apply-server-task $task"
    $upAction = New-ScheduledTaskAction -Execute $staging -Argument $upArg
    Register-ScheduledTask -TaskName $upTask -Action $upAction -Principal $principal -Settings $settings -Force `
        -Description 'Aplica uma atualizacao preparada do controller-server' | Out-Null

    Write-Host "7) A arrancar o servidor..."
    Start-ScheduledTask -TaskName $task
    Start-Sleep -Seconds 3

    Write-Host "8) A remover o executavel e a password da pasta partilhada..."
    Remove-Item (Join-Path $old 'controller-server.exe'), (Join-Path $old 'controller-server.new.exe'), `
                (Join-Path $old 'controller.txt') -Force -EA SilentlyContinue

    Write-Host "`n--- Verificacao ---" -ForegroundColor Green
    Get-CimInstance Win32_Process -Filter "Name='controller-server.exe'" | ForEach-Object {
        $o = Invoke-CimMethod -InputObject $_ -MethodName GetOwner
        "servidor pid=$($_.ProcessId) dono=$($o.Domain)\$($o.User) caminho=$($_.ExecutablePath)"
    }
    "a escutar na porta 3000: " + [bool](Get-NetTCPConnection -LocalPort 3000 -State Listen -EA SilentlyContinue)
    "tarefas: " + ((Get-ScheduledTask | Where-Object TaskName -in $task,$upTask | ForEach-Object TaskName) -join ', ')
    Write-Host "`nFeito. A password e o executavel ja nao estao na pasta partilhada." -ForegroundColor Green
    Write-Host "Pode deixar de partilhar a pasta '$old' se ela so servia para isto."
} catch {
    Write-Host "`nERRO: $($_.Exception.Message)" -ForegroundColor Red
}
Read-Host "`nTerminado. Prima Enter para fechar"
