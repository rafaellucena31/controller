# Reconfigura o controller-server para arrancar como SYSTEM no arranque da
# maquina (elevado, administrador), antes do login e sem icone no tray.
# Pode correr com duplo clique ou num PowerShell normal: pede a elevacao sozinho.
$ErrorActionPreference = 'Stop'

# --- Auto-elevacao: se nao for administrador, relanca com UAC e sai.
$id = [Security.Principal.WindowsIdentity]::GetCurrent()
$pr = New-Object Security.Principal.WindowsPrincipal($id)
if (-not $pr.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host "A pedir elevacao (vai aparecer o aviso do UAC)..."
    Start-Process powershell -Verb RunAs -ArgumentList "-NoProfile -ExecutionPolicy Bypass -File `"$PSCommandPath`""
    exit
}

$dir    = 'C:\Users\rafael.lucena\gelclient\client'
$exe    = Join-Path $dir 'controller-server.exe'
$new    = Join-Path $dir 'controller-server.new.exe'
$pwF    = Join-Path $dir 'controller.txt'
$logDir = 'C:\ProgramData\controller'
$log    = Join-Path $logDir 'controller.log'
$task   = 'controller-server'
$arg    = "--port 3000 --password-file `"$pwF`" --allow 192.168.68.0/24 --shell bash --no-tray --log `"$log`""

try {
    if (-not (Test-Path $pwF)) { throw "Nao encontrei o ficheiro de password em $pwF" }

    Write-Host "1) A parar a tarefa e o servidor atuais..."
    schtasks /end /tn $task 2>$null | Out-Null
    Get-CimInstance Win32_Process -Filter "Name='controller-server.exe'" | ForEach-Object {
        Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue
    }
    Start-Sleep -Seconds 2

    Write-Host "2) A substituir o binario pela versao com --no-tray..."
    if (Test-Path $new) {
        Copy-Item $new $exe -Force
        Remove-Item $new -ErrorAction SilentlyContinue
    } else {
        Write-Host "   (binario novo nao encontrado; mantenho o atual)"
    }

    Write-Host "3) A preparar a pasta de log..."
    New-Item -ItemType Directory -Force -Path $logDir | Out-Null

    Write-Host "4) A registar a tarefa para correr como SYSTEM no arranque..."
    $action    = New-ScheduledTaskAction -Execute $exe -Argument $arg
    $trigger   = New-ScheduledTaskTrigger -AtStartup
    $principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
    $settings  = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
        -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
        -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
    Register-ScheduledTask -TaskName $task -Action $action -Trigger $trigger `
        -Principal $principal -Settings $settings -Force `
        -Description 'controller-server como SYSTEM no arranque, elevado, sem tray' | Out-Null

    Write-Host "5) A arrancar a tarefa agora..."
    Start-ScheduledTask -TaskName $task
    Start-Sleep -Seconds 3

    Write-Host "`n--- Verificacao ---" -ForegroundColor Green
    $t = Get-ScheduledTask -TaskName $task
    "tarefa: $($t.TaskName)  conta: $($t.Principal.UserId)  elevacao: $($t.Principal.RunLevel)  gatilho: arranque"
    $proc = Get-CimInstance Win32_Process -Filter "Name='controller-server.exe'"
    foreach ($p in $proc) {
        $o = Invoke-CimMethod -InputObject $p -MethodName GetOwner
        "processo pid=$($p.ProcessId) dono=$($o.Domain)\$($o.User)"
    }
    $port = Get-NetTCPConnection -LocalPort 3000 -State Listen -ErrorAction SilentlyContinue
    "a escutar na porta 3000: " + [bool]$port
    Write-Host "`nSe o dono for NT AUTHORITY\SYSTEM, esta elevado. O tray deixa de aparecer, como esperado." -ForegroundColor Green
}
catch {
    Write-Host "`nERRO: $($_.Exception.Message)" -ForegroundColor Red
}
Read-Host "`nTerminado. Prima Enter para fechar"
