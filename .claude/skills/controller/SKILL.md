---
name: controller
description: Use para operar a máquina Windows remota EUPTFWW069 (192.168.68.119) através do serviço controller: correr comandos de shell, ler e escrever ficheiros, e atualizar o próprio servidor. Aciona quando o utilizador quer executar algo "na outra máquina", "na .119", "no servidor remoto", "na EUPTFWW069", ou copiar ficheiros de/para essa máquina. Tudo passa por um canal TCP cifrado e autenticado por password.
---

# Controller: operar a máquina remota

O `controller-client` liga-se ao `controller-server` que corre na máquina remota e executa lá comandos, devolvendo stdout, stderr e código de saída. Cada pedido é síncrono e o tráfego é cifrado (Noise + Argon2id). Trata a máquina remota como se fosse local.

## Ligação (esta máquina)

- **Cliente:** `C:\git\controller\bin\windows\controller-client.exe`
- **Servidor:** 192.168.68.119, porta 3000
- **Password:** ficheiro `C:\git\controller\controller.txt` (nunca abrir nem imprimir o conteúdo)

Para encurtar, define uma vez por sessão no PowerShell:

```powershell
$cli = 'C:\git\controller\bin\windows\controller-client.exe'
$cc  = @('--host','192.168.68.119','--port','3000','--password-file','C:\git\controller\controller.txt')
```

Depois, todos os exemplos abaixo são `& $cli @cc ...`.

### Fora da rede local (relay)

Se a .119 não estiver na mesma rede (viagem), a ligação direta falha com 255. Nesse caso usa o relay: troca `--host` e `--port` por `--relay`. Tudo o resto (comandos, ficheiros, códigos de saída) é igual.

```powershell
$cc = @('--relay','<endereço wss:// do relay>','--relay-token-file','<ficheiro do token>','--relay-pin','<sha256>','--password-file','C:\git\controller\controller.txt')
```

O endereço, o token e o pin dependem de onde o relay foi instalado; pergunta ao utilizador se não os souberes. Nunca imprimas o ficheiro do token. `relay: ninguém à escuta nessa sala` quer dizer que o servidor da .119 não está ligado ao relay (desligada, sem rede, ou arrancada sem `--relay`).

## Primeiro passo: confirmar o servidor

```powershell
& $cli @cc --info
```

Mostra SO, versão e as shells disponíveis. A shell padrão é **bash** (Git Bash no Windows), por isso os caminhos são estilo `/c/Users/...`. O servidor corre como SYSTEM, logo os comandos correm com privilégios de administrador.

## Correr comandos

```powershell
& $cli @cc 'ls -la /c/Users | head'                 # bash (padrão)
& $cli @cc --shell powershell 'Get-Process | Select -First 5'
& $cli @cc --shell cmd 'dir /b C:\'
& $cli @cc --shell direct git --version              # sem shell, programa + argumentos
& $cli @cc --cwd 'C:\git' --timeout 5m 'git status'
```

Para scripts com várias linhas ou muitas aspas, usa `--stdin` (evita problemas de citação):

```powershell
@'
$x = Get-Date
Write-Output "agora: $x"
'@ | & $cli @cc --shell powershell --stdin
```

## Ler e escrever ficheiros

Para texto, basta `cat`/`Get-Content` e `--stdin`. Para **binários ou ficheiros grandes**, usa os comandos próprios, que confirmam o SHA-256 e não sofrem o limite de saída (máximo 40 MiB):

```powershell
& $cli @cc --get 'C:\dados\relatorio.pdf' --local '.\relatorio.pdf'   # ler do servidor
& $cli @cc --put '.\build\app.exe' --remote 'C:\deploy\app.exe'       # escrever no servidor
```

O servidor cria as pastas em falta ao gravar.

## Atualizar o servidor remoto

Compila e envia o executável novo. O servidor valida o SHA-256, troca-se e reinicia; se o novo não subir, repõe a versão anterior sozinho.

```powershell
cd C:\git\controller; powershell -ExecutionPolicy Bypass -File scripts\build.ps1
& $cli @cc --push-update 'C:\git\controller\bin\windows\controller-server.exe'
```

**Importante:** envia o `--push-update` sozinho, no seu próprio comando, nunca encadeado com outros. É uma ação sensível e o guarda de segurança bloqueia-a se vier junta. Após enviar, a ligação cai uns segundos; religa e confirma com `--info` que a versão subiu.

## Códigos de saída do cliente

| Código | Significado |
|---|---|
| 0 e outros | o código de saída do comando remoto |
| 124 | o comando excedeu o timeout |
| 125 | o servidor não executou (ex.: `--cwd` inválido, ficheiro inexistente) |
| 255 | falha de ligação ou de autenticação |
| 2 | erro de utilização do cliente |

## Resolução de problemas

- **255, ligação recusada:** o servidor pode estar em baixo ou a porta errada. Testa `Test-NetConnection 192.168.68.119 -Port 3000`.
- **255, handshake fechado:** password errada, IP fora de `--allow`, ou IP bloqueado após 5 falhas (10 min).
- **Não consigo apagar uma pasta partilhada ("em uso"):** costuma ser uma sessão SMB desta máquina. Vê `net use` e fecha com `net use \\192.168.68.119\client /delete /y`.
- **Estado do servidor na máquina remota:** corre via `--shell powershell` um `Get-ScheduledTask controller-server`, ou vê o log em `C:\ProgramData\controller\controller.log` e o de updates em `update.log`.

## Notas de segurança

- Quem tem a password obtém uma shell de SYSTEM na máquina remota. Não exponhas a porta à internet e mantém a password só no ficheiro protegido.
- Nunca imprimas nem envies o conteúdo de `controller.txt`.
- O servidor e a password vivem em `C:\Program Files\controller` na máquina remota, acessível só a administradores.

O código-fonte do serviço está em `C:\git\controller`.
