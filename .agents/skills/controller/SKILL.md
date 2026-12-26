---
name: controller
description: Use para operar as máquinas Windows remotas do utilizador através do serviço controller — ALS (EUPTFWW069, "a .119"), WS (WSPTLWLB4M2W273, Whitestar, "a .103") e OS-G0VDC54 — e para instalar ou atualizar o controller-server e o controller-hub, incluindo o ecrã remoto e o início de sessão à distância (--screen, --screen-login). Serve para correr comandos de shell, ler e escrever ficheiros e atualizar o próprio servidor. Aciona quando o utilizador quer executar algo "na outra máquina", "na ALS", "na WS", "na OS", "na .119", "no servidor remoto", na EUPTFWW069, copiar ficheiros de/para essas máquinas, ou pergunta que opções de instalação usar. Tudo passa por um canal TCP cifrado e autenticado por password.
---

# Controller: operar as máquinas remotas

O `controller-client` liga-se ao `controller-server` que corre na máquina remota e executa lá comandos, devolvendo stdout, stderr e código de saída. Cada pedido é síncrono e o tráfego é cifrado (Noise + Argon2id). Trata a máquina remota como se fosse local.

## Ligação (esta máquina)

- **Cliente:** `C:\git\controller\bin\windows\controller-client.exe`, porta 3000
- **Máquinas:** cada uma com o seu ficheiro de password (nunca abrir nem imprimir o conteúdo)

| Máquina | Nome na rede | Ficheiro de password | Sala no relay | Shell padrão |
|---|---|---|---|---|
| ALS ("a .119") | `EUPTFWW069` | `C:\git\controller\controller.txt` | `euptfww069` | bash |
| WS (Whitestar, "a .103") | `WSPTLWLB4M2W273` | `C:\git\controller\controller-103.txt` | `wsptlwlb4m2w273` | powershell |
| OS-G0VDC54 | `OS-G0VDC54` | `C:\git\controller\controller-os-g0vdc54.txt` | `os-g0vdc54` | bash |

Os IP são de DHCP e mudam: procurá-los sempre pelo nome, em **IPv4** (o nome pode resolver para IPv6, que o servidor recusa com «fechou a ligação no handshake»). Se o utilizador não disser a máquina e não for claro qual é, pergunta. Define uma vez por sessão no PowerShell, aqui para a ALS:

```powershell
$cli = 'C:\git\controller\bin\windows\controller-client.exe'
$ip  = (Resolve-DnsName EUPTFWW069 -Type A).IPAddress | Select-Object -First 1
$cc  = @('--host',$ip,'--port','3000','--password-file','C:\git\controller\controller.txt')
```

Depois, todos os exemplos abaixo são `& $cli @cc ...`. Confirma com `--info` que o `hostname` é o esperado.

### Fora da rede local (relay)

Se a máquina não estiver na mesma rede, a ligação direta falha com 255. Usa o relay, com a sala da tabela; o resto é igual:

```powershell
$cc = @('--relay','wss://feed.visualstudioblog.com:8443','--relay-room','euptfww069','--relay-token-file','C:\Users\raflu\controller-relay-token.txt','--password-file','C:\git\controller\controller.txt')
```

Nunca imprimas o ficheiro do token. `relay: ninguém à escuta nessa sala` quer dizer que o servidor dessa máquina não está ligado ao relay: desligada, sem rede, ou sem endereço em `C:\ProgramData\controller\relay.json`.

## Primeiro passo: confirmar o servidor

```powershell
& $cli @cc --info
```

Mostra SO, versão e as shells disponíveis. A shell padrão muda de máquina para máquina (ver a tabela): indica sempre `--shell`. Em bash (Git Bash) os caminhos são estilo `/c/Users/...`. O servidor corre como SYSTEM, logo os comandos correm com privilégios de administrador.

## Correr comandos

```powershell
& $cli @cc --shell bash 'ls -la /c/Users | head'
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

## Instalar, e as opções de instalação

Os instaladores estão em `C:\git\controller\deploy` e pedem os executáveis ao lado. Correr outra vez atualiza e mantém a password, o relay e o ecrã que lá estavam.

**`install-server.ps1`** (serviço SYSTEM, arranca com a máquina, mesmo sem ninguém iniciar sessão):

| Opção | Para que serve |
|---|---|
| `-Port`, `-Allow` | Porta (3000) e redes que podem ligar |
| `-Relay`, `-RelayRoom`, `-RelayTokenFile`, `-RelayPin`, `-RelayUser` | Relay escrito em `relay.json`; a sala é, por omissão, o nome da máquina em minúsculas |
| `-Screen -ScreenInstance <código>` | Ver e controlar o ecrã na app móvel com o COMPILOT fechado. O código é o da instância do COMPILOT dessa máquina. Precisa da password do **link** do hub em `link-password.txt` ao lado (ou `-LinkPasswordFile`) e do relay configurado |
| `-ScreenRoom <sala>` | Sala do **hub** no relay (omissão `compilot`), não a do servidor |
| `-ScreenLogin` | Junta o ecrã bloqueado e o de início de sessão, para entrar no Windows à distância depois de um reinício. Precisa de `-Screen`, ou de o ecrã já estar ligado |
| `-NoScreen` | Desliga o ecrã e apaga a password do link dessa máquina |

**`install-hub.ps1`** (arranca quando o utilizador inicia sessão): `-Relay` (obrigatório), `-Room`, `-HubOptions`, `-Listen`, `-MdnsName`, `-NoLocal`, `-NoStart`, `-Screen` (ecrã da máquina do hub; **é preciso repeti-lo ao atualizar**) e `-WithServer`, `-ServerRoom`, `-ServerPort`, `-ServerFiles` (instala também o controller-server, noutra sala e com outra password).

Exemplo, para uma máquina onde se possa entrar à distância:

```powershell
powershell -ExecutionPolicy Bypass -File install-server.ps1 -Relay wss://feed.visualstudioblog.com:8443 -Screen -ScreenInstance <código> -ScreenLogin
```

As mesmas opções no executável: `controller-server --screen --screen-instance <código> --screen-room compilot --screen-password-file <ficheiro> --screen-login` e `controller-hub --screen`.

**Ecrã pela rede local:** sem `--screen-hub` as imagens do ecrã vão sempre pelo relay, mesmo com a máquina na rede do hub (esta ligação é do servidor, não segue as Definições do COMPILOT). Com `--screen-hub localhost.local:5600` (instalador: `-ScreenHub`; selado: `-ScreenHub` no `build-sealed.ps1`) o servidor liga-se em direto ao hub e usa o relay só quando não o alcança; de minuto a minuto vê se o hub voltou, e só troca sem ninguém a ver. No registo: «ecrã: ligado ao hub em direto» ou «pelo relay».

- `--push-update` troca só o executável, **não as opções**: essas estão na tarefa agendada `controller-server`. Atualiza primeiro o executável e só depois junta a opção: uma versão antiga não arranca com uma opção que não conhece.
- Não ligues `-Screen` nem `-ScreenLogin` sem o utilizador pedir. Com elas, quem tem a password do link e o código da instância chega ao ecrã dessa máquina; para entrar no Windows continua a precisar da password dele.
- Reiniciar um hub corta os pedidos em curso: pede sempre antes. O mesmo para fechar o COMPILOT.

### Servidor selado (parâmetros dentro do executável)

`scripts\build-sealed.ps1` compila um `controller-server` para uma máquina com tudo cifrado lá dentro: porta, redes, shell, relay, ecrã, password do servidor, token do relay e password do link. Corre sem argumentos e sem ficheiros de password. Cada build tem a sua chave aleatória, que vai no mesmo executável.

```powershell
powershell -ExecutionPolicy Bypass -File C:\git\controller\scripts\build-sealed.ps1 `
    -Name <pasta de saída> -Machine <NOME-DA-MAQUINA> -Port 3000 -Shell bash `
    -Allow '127.0.0.1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16' -PasswordFile <ficheiro da password> `
    -Relay wss://... -RelayRoom <sala> -RelayTokenFile <ficheiro do token> `
    -Screen -ScreenInstance <código> -LinkPasswordFile <ficheiro> -ScreenLogin
```

- Obrigatórios: `-Name`, `-Port`, `-Allow`, `-Shell`, `-PasswordFile`. Usa sempre `-Machine`: sem ele, o executável de uma máquina arranca noutra.
- Sai `bin\sealed\<Name>\` com o executável e o `install-server.ps1`. O instalador dá pelo executável selado: tarefa sem argumentos, e apaga `controller.txt`, `link-password.txt`, `relay-token.txt` e `relay.json` da instalação anterior. `-Relay`, `-Screen` e `-Port` do instalador não contam.
- Para mudar um parâmetro compila-se outro executável. Atualizar é `--push-update` com um selado para a mesma máquina; um servidor selado recusa um executável normal ou de outra máquina. De normal para selado, só pelo instalador.
- O `relay.json` não é lido. Só o relay muda sem outro build: o COMPILOT da máquina («Servidor desta máquina») entrega-o cifrado para o executável em `C:\ProgramData\controller\relay\relay.sealed`. O servidor apaga o ficheiro se o relay for igual ao do build, por isso só existe quando é diferente. Um build novo volta ao relay dele (chaves novas), até o COMPILOT o entregar outra vez. Não escrevas esse ficheiro à mão nem apagues o `relay.pub`.
- Na máquina, o executável selado só pode ser lido por SYSTEM e Administradores (`icacls` não deve mostrar `Users`); o ecrã funciona sem essa leitura. Se a vires lá, é um problema: tira-a e avisa.
- O executável é o segredo (tem a password e a chave que a abre). Nunca o deixes em pastas partilhadas nem o envies para fora, e não o guardes no repositório (`bin/` está ignorado).
- Não instales um selado numa máquina sem o utilizador pedir.

## Ecrã remoto e início de sessão

```
tablet ─► hub ─┬─► controller-server --screen ─► ajudante na sessão do Windows ─► ecrã
               └─► COMPILOT, se o servidor não oferecer o ecrã
```

- Com `--screen-login`, o servidor mostra também o ecrã bloqueado e acompanha as mudanças de sessão do Windows ao entrar, sem cortar a ligação.
- As janelas de administrador (UAC) não se veem nem se controlam.
- A máquina tem de já ter aparecido uma vez no hub (com um COMPILOT ligado a ele).
- O hub só corre com sessão iniciada: se for a máquina **do hub** a reiniciar, não há por onde chegar até alguém lá entrar.
- Um só dispositivo a ver de cada vez: abrir o ecrã tira o lugar a quem estiver a ver. Vê antes no log do hub se há alguém («começou a ver» sem «deixou de ver»).
- Nunca escrevas a password do Windows do utilizador nem tentes entrar por ele, a não ser que ele a dê para isso; não a guardes nem a ponhas num comando que fique em registo.
- Diagnóstico: linhas `ecrã:` em `C:\ProgramData\controller\controller.log`. `ligado ao hub` = oferecido; `a imagem passou para a sessão N` = acompanhou uma mudança; `ninguém está a ver` = o ajudante fechou.

## Códigos de saída do cliente

| Código | Significado |
|---|---|
| 0 e outros | o código de saída do comando remoto |
| 124 | o comando excedeu o timeout |
| 125 | o servidor não executou (ex.: `--cwd` inválido, ficheiro inexistente) |
| 255 | falha de ligação ou de autenticação |
| 2 | erro de utilização do cliente |

## Resolução de problemas

- **255, ligação recusada:** o servidor pode estar em baixo ou a porta errada. Testa `Test-NetConnection $ip -Port 3000`.
- **255, handshake fechado:** password errada, IP fora de `--allow`, ligação por IPv6, ou IP bloqueado após 5 falhas (10 min).
- **Não consigo apagar uma pasta partilhada ("em uso"):** costuma ser uma sessão SMB desta máquina. Vê `net use` e fecha com `net use \\<ip>\client /delete /y`.
- **Estado do servidor na máquina remota:** corre via `--shell powershell` um `Get-ScheduledTask controller-server` (se ficar pendurado, `schtasks /query /tn controller-server` em cmd), ou vê o log em `C:\ProgramData\controller\controller.log` e o de updates em `update.log`.

## Notas de segurança

- Quem tem a password obtém uma shell de SYSTEM na máquina remota. Não exponhas a porta à internet e mantém a password só no ficheiro protegido.
- Nunca imprimas nem envies o conteúdo dos ficheiros de password, do `link-password.txt` nem do token do relay.
- O servidor e a password vivem em `C:\Program Files\controller` na máquina remota, acessível só a administradores.

O código-fonte do serviço está em `C:\git\controller`.
