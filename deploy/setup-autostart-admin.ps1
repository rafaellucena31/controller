# Cria uma tarefa agendada que arranca o controller-server ao iniciar sessao,
# elevado (administrador), na sua sessao, com icone no tray.
# Correr UMA vez, num PowerShell ABERTO COMO ADMINISTRADOR, na maquina EUPTFWW069.
#Requires -RunAsAdministrator
$ErrorActionPreference = 'Stop'

$exe  = 'C:\Users\rafael.lucena\gelclient\client\controller-server.exe'
$pwF  = 'C:\Users\rafael.lucena\gelclient\client\controller.txt'
$user = 'CORP\rafael.lucena'
$arg  = "--port 3000 --password-file `"$pwF`" --allow 192.168.68.0/24 --shell bash"

if (-not (Test-Path $exe)) { throw "Nao encontrei o servidor em $exe" }
if (-not (Test-Path $pwF)) { throw "Nao encontrei o ficheiro de password em $pwF" }

$action = New-ScheduledTaskAction -Execute $exe -Argument $arg
# -AtLogOn -User: corre quando este utilizador inicia sessao, e repete-se em cada reinicio.
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
# Interactive + Highest: corre na sua sessao (mostra o tray) e elevado (administrador).
# Nao guarda password da conta: usa a sessao ja iniciada.
$principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
    -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew

Register-ScheduledTask -TaskName 'controller-server' -Action $action -Trigger $trigger `
    -Principal $principal -Settings $settings -Force `
    -Description 'controller-server no arranque, elevado, na sessao do utilizador'

Write-Host "`nTarefa criada. Resumo:" -ForegroundColor Green
Get-ScheduledTask -TaskName 'controller-server' |
    Select-Object TaskName, State, @{n='Elevacao';e={$_.Principal.RunLevel}}, @{n='Conta';e={$_.Principal.UserId}} |
    Format-List

Write-Host "Para testar agora, sem reiniciar: Start-ScheduledTask -TaskName controller-server"
Write-Host "Nota: pare primeiro qualquer instancia do servidor que ja esteja a correr na porta 3000."
