# controller

Servidor pequeno, em Go, que aceita várias ligações TCP numa porta à escolha, autentica com password e executa comandos na shell nativa da máquina. Cada pedido é síncrono: a ligação fica aberta até chegar a resposta com stdout, stderr e código de saída. Todo o tráfego é cifrado.

- **Windows:** o servidor fica no system tray. Por defeito executa os comandos em PowerShell.
- **WSL/Linux:** o servidor corre em background. Por defeito executa os comandos em bash.
- **Shells:** a shell padrão escolhe-se no arranque, e cada pedido pode usar outra.
- **Cliente:** `controller-client` é a ferramenta que o Claude chama para enviar comandos.

## Compilar

Requer Go 1.26 ou mais recente. A partir do Windows, um único comando gera os binários para as duas plataformas:

```powershell
powershell -ExecutionPolicy Bypass -File scripts\build.ps1
```

Os binários ficam em `bin/windows/` e `bin/linux/`. O binário Linux corre diretamente no WSL a partir de `/mnt/c/...`, por isso não é preciso instalar Go no WSL. Em Linux há o equivalente `scripts/build.sh`.

O `controller-relay` leva dentro a página dos links de coworking, que o script compila primeiro (`npm run cowork`, precisa de `npm install` em `app/`). Sem ela o relay funciona na mesma e avisa no log, mas esses links não abrem.

## Arrancar o servidor

A password tem pelo menos 12 caracteres. Vem da variável `CONTROLLER_PASSWORD` ou de um ficheiro indicado com `--password-file`.

**Windows (tray):**

```powershell
$env:CONTROLLER_PASSWORD = 'uma-password-longa-e-unica'
.\bin\windows\controller-server.exe --port 5599 --allow 192.168.1.0/24
```

O programa devolve logo o terminal e aparece um ícone verde com `>_` na área de notificação. O menu mostra o endereço, as sessões ativas, um atalho para o log e a opção Sair. O log fica em `%LOCALAPPDATA%\controller\controller.log`. Erros de arranque, como porta ocupada, aparecem numa caixa de diálogo.

Na primeira execução com `--bind 0.0.0.0`, a Firewall do Windows pede autorização. Para limitar o acesso à rede local:

```powershell
New-NetFirewallRule -DisplayName controller -Direction Inbound -Protocol TCP -LocalPort 5599 -RemoteAddress 192.168.1.0/24 -Action Allow -Program "C:\git\controller\bin\windows\controller-server.exe"
```

Para arrancar com o Windows, crie um atalho em `shell:startup` com `--password-file` em vez da variável de ambiente.

**WSL/Linux (background):**

```bash
printf '%s' 'uma-password-longa-e-unica' > ~/.config/controller/password
chmod 600 ~/.config/controller/password
./bin/linux/controller-server --port 5599 --password-file ~/.config/controller/password --daemon
```

`--daemon` desliga-se do terminal, imprime o PID e escreve o log em `~/.local/state/controller/controller.log`. Para parar, use `kill <PID>`. Para arrancar automaticamente com o WSL, use o serviço systemd em [deploy/controller.service](deploy/controller.service). O WSL pode desligar a distribuição quando não há sessões abertas, e o serviço systemd é a forma mais fiável de o manter ativo.

### Opções do servidor

| Opção | Padrão | Função |
|---|---|---|
| `--port` | obrigatório | Porta TCP |
| `--bind` | `0.0.0.0` | Endereço de escuta. `127.0.0.1` restringe à própria máquina |
| `--allow` | vazio | IPs ou CIDRs autorizados, separados por vírgula |
| `--shell` | `powershell` no Windows, `bash` no Linux | Shell usada quando o pedido não indica outra |
| `--password-file` | vazio | Ficheiro com a password |
| `--max-conns` | 16 | Ligações simultâneas |
| `--timeout` | 60s | Timeout padrão de cada comando |
| `--max-timeout` | 1h | Timeout máximo que um cliente pode pedir |
| `--max-output` | 10 MiB | Limite de stdout e de stderr por comando |
| `--idle-timeout` | 10m | Fecha sessões sem pedidos |
| `--log` | ver acima | Ficheiro de log. `-` escreve no stderr |
| `--daemon` | não | Só Linux/WSL: corre em background |

## Shells

| Nome | Windows | Linux/WSL | Notas |
|---|---|---|---|
| `powershell` | sim, padrão | não | Windows PowerShell 5.1 |
| `pwsh` | se instalado | se instalado | PowerShell 7 |
| `cmd` | sim | não | Mesma semântica da consola interativa, por exemplo `for %i`. Saída em UTF-8 |
| `bash` | Git Bash | sim, padrão | No Windows usa o bash do Git for Windows |
| `sh` | não | sim | |
| `direct` | sim | sim | Sem shell: o programa e cada argumento vão em separado |

O servidor só aceita shells instaladas. Se a shell de `--shell` não existir, o servidor recusa arrancar. Um pedido com uma shell indisponível recebe um erro e o cliente sai com o código 125. `controller-client --info` mostra a shell padrão e as disponíveis.

**Git Bash:** o servidor encontra-o a partir da instalação do Git e nunca usa `C:\Windows\System32\bash.exe`, que é o lançador do WSL. Se o Git estiver numa pasta invulgar, defina `CONTROLLER_GIT_BASH` com o caminho do `bash.exe` antes de arrancar o servidor. O Git Bash é um programa Windows. No WSL o servidor usa o bash nativo do Linux, com o mesmo nome `bash`, por isso os comandos bash funcionam nos dois lados.

**cmd:** comandos com várias linhas correm como ficheiro `.cmd`. Aí aplica-se a sintaxe de batch, em que os ciclos usam `%%i` em vez de `%i`.

**direct:** cada argumento do cliente segue tal como está, sem interpretação. Não há pipes, redireções nem variáveis, e os comandos internos de uma shell, como `dir` ou `echo` do cmd, não existem.

## Usar o cliente

```bash
export CONTROLLER_HOST=192.168.1.50
export CONTROLLER_PORT=5599
export CONTROLLER_PASSWORD='uma-password-longa-e-unica'

controller-client --info                        # SO, shells e versão do servidor
controller-client 'Get-ChildItem C:\ | Select -First 5'
controller-client --shell cmd 'dir /b C:\'
controller-client --shell bash 'ls -la /c/Users | head'
controller-client --shell direct git -C C:\git\controller status --short
controller-client --timeout 5m --cwd C:\git 'git status'
controller-client --json 'hostname'
controller-client --stdin < script.ps1          # scripts longos ou com muitas aspas
```

O cliente escreve o stdout e o stderr remotos nos seus próprios canais e termina com o código de saída do comando remoto. Os códigos reservados são estes:

| Código | Significado |
|---|---|
| 124 | O comando excedeu o timeout e foi terminado |
| 125 | O servidor não conseguiu executar o comando, por exemplo com `--cwd` inválido |
| 255 | Falha de ligação ou de autenticação |
| 2 | Erro de utilização do cliente |

## Transferir ficheiros

A execução de comandos já permite ler e escrever ficheiros de texto. Para ficheiros binários ou grandes, use `--get` e `--put`, que passam pelo mesmo canal cifrado, confirmam o SHA-256 e não sofrem o limite de `--max-output`.

```bash
controller-client --get C:\dados\relatorio.pdf --local .\relatorio.pdf
controller-client --put .\build\app.exe --remote C:\deploy\app.exe
```

O servidor cria as pastas em falta ao gravar. O limite por transferência é 40 MiB, definido por `--max-file`. Para ficheiros maiores, divida-os ou use um comando de shell.

## Atualizar o servidor

Com o servidor a correr no Windows como serviço, dá para o atualizar a partir do cliente, sem ir à máquina. O cliente envia o executável novo pelo canal, o servidor confirma o SHA-256, valida que arranca e dispara a troca. Se o novo não subir na porta, repõe a versão anterior sozinho.

```bash
controller-client --push-update .\bin\windows\controller-server.exe
```

A troca precisa da tarefa `controller-update`, criada pelo script de instalação em [deploy/relocate-and-harden.ps1](deploy/relocate-and-harden.ps1). Para desligar a atualização remota, arranque o servidor com `--allow-update=false`.

## Servidor selado (parâmetros dentro do executável)

Para uma máquina onde nada deve ficar à vista, compila-se um `controller-server` só para ela: a porta, as redes, a shell, o relay, o ecrã, a password do servidor, o token do relay e a password do link vão cifrados dentro do executável. Depois corre sem argumentos e sem ficheiros de password.

```powershell
powershell -ExecutionPolicy Bypass -File scripts\build-sealed.ps1 `
    -Name maquina-um -Machine MAQUINA-UM -Port 3000 -Shell bash `
    -Allow '127.0.0.1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16' `
    -PasswordFile C:\caminho\controller.txt `
    -Relay wss://relay.exemplo:8443 -RelayRoom maquina-um -RelayTokenFile C:\caminho\relay-token.txt `
    -Screen -ScreenInstance <código> -LinkPasswordFile C:\caminho\link-password.txt -ScreenLogin
```

- **Obrigatórios:** `-Name`, `-Port`, `-Allow`, `-Shell` e `-PasswordFile`. Sem eles o script não compila. O relay e o ecrã são opcionais, mas cada um pede os seus (`-RelayRoom` e `-RelayTokenFile`; `-ScreenInstance` e `-LinkPasswordFile`).
- **Passwords e token:** entram por ficheiro, na máquina onde se compila, para não ficarem no histórico da consola. O script não os mostra nem os copia.
- **Saída:** a pasta `bin\sealed\<Name>\`, com o `controller-server.exe` e o `install-server.ps1`. Leva-se para a máquina e corre-se lá o instalador, que dá pelo executável selado: regista a tarefa sem argumentos, abre a firewall para o programa e apaga os ficheiros de password e de token de uma instalação anterior (`controller.txt`, `link-password.txt`, `relay-token.txt` e `relay.json`).
- **`-Machine <nome>`** (recomendado): o executável só arranca na máquina com esse nome. Sem isto, o de uma máquina enviado para outra por engano punha as duas com a mesma password e na mesma sala do relay.

Como funciona: cada build gera uma chave aleatória, cifra a configuração com ela (XChaCha20-Poly1305) e põe as duas no executável ([internal/sealed](internal/sealed/sealed.go)). Ao arrancar, o servidor abre a configuração com essa chave.

- **Argumentos:** um executável selado recusa-os todos (fora o `--version`). Para mudar um parâmetro compila-se outro.
- **Relay:** é o do build, e é a única coisa que pode mudar sem outro build. O `relay.json` não é lido. Quando o COMPILOT da máquina liga o «Servidor desta máquina», entrega o relay das Definições cifrado para o executável, em `C:\ProgramData\controller\relay\relay.sealed`, e o servidor passa a usá-lo em segundos.
  - **Só existe se for diferente:** se o relay entregue for igual ao do build, o servidor apaga o ficheiro. Também apaga um ficheiro vazio ou de outro build. Sem ficheiro vale o do build; daqui não se desliga o relay.
  - **Quem o abre:** só o executável. Cada build tem um par de chaves X25519; a pública fica em `C:\ProgramData\controller\relay.pub` e o COMPILOT cifra para ela ([sealedrelay.ts](app/src/main/sealedrelay.ts), [relaybox.go](internal/sealed/relaybox.go)), sem conseguir ler de volta o que escreveu.
  - **Quem o escreve:** só a conta do COMPILOT (`-RelayUser` do instalador) e os Administradores podem criar ficheiros na pasta `relay`. A app móvel e o hub não mexem nisto.
  - **Outro build:** traz chaves novas, por isso o relay entregue antes deixa de valer e volta o do build, até o COMPILOT o entregar outra vez (guardando as Definições).
- **Quem lê o executável:** só SYSTEM e os Administradores, como a pasta. Um servidor normal com `--screen` dá leitura do executável aos utilizadores da máquina, para lançar o ajudante do ecrã; o selado não dá, e ao arrancar retira a que uma instalação anterior tenha deixado (o instalador também). O ecrã funciona na mesma: quem abre o executável é o serviço.
- **Log:** não leva a porta, as redes, o endereço do relay, a sala nem a instância; se um erro os repetir, saem como `***`.
- **Atualizar:** `--push-update` com outro executável selado para a mesma máquina. Um servidor selado recusa um executável normal ou um selado para outra máquina, antes de trocar. A primeira passagem de normal para selado faz-se com o instalador, porque a tarefa antiga tem argumentos.
- **Limite:** a chave vai no mesmo executável. Isto tira os valores da linha de comando, dos ficheiros e do texto legível do executável, mas quem tiver o executável e souber onde procurar consegue abri-lo. O executável passa a ser o segredo: guarde-o como guardaria o ficheiro da password, e não o deixe em pastas partilhadas.

## Ligar pelo relay (fora da rede local)

Quando as duas máquinas não estão na mesma rede e nenhuma pode abrir portas, ambas ligam para fora a um `controller-relay` numa máquina com endereço público. O relay emparelha as duas ligações e copia bytes. O canal cifrado do controller vai por dentro, por isso o relay não tem a password nem vê os comandos.

```
controller-client ── wss:443 ──▶ controller-relay ◀── wss:443 ── controller-server
```

**No relay (Linux):** ver [deploy/controller-relay.service](deploy/controller-relay.service). A única porta de entrada necessária é TCP 443; [deploy/prompt-instalar-relay.md](deploy/prompt-instalar-relay.md) tem o pedido pronto, com a instalação do serviço e a abertura da porta, para quem administra essa máquina.

```bash
controller-relay --listen :443 --token-file /etc/controller-relay/token --tls selfsigned --names 203.0.113.10
```

| `--tls` | Quando usar | Nos clientes |
|---|---|---|
| `selfsigned` (padrão) | O relay só tem IP. Cria um certificado próprio e mostra o seu SHA-256 no log | `--relay-pin <sha256>` |
| `acme --acme-host <nomes>` | Há um nome DNS, por exemplo `203-0-113-10.sslip.io`. Vários nomes separam-se por vírgula; `*.exemplo.com` aceita cada subdomínio que tenha DNS, com um certificado por nome. Let's Encrypt; exige a porta 443 (ver abaixo) | nada |
| `files --tls-cert --tls-key` | Certificado obtido por outra ferramenta | nada |
| `off` | Atrás de um proxy que termina o TLS | nada |

**Relay noutra porta com `acme`:** o Let's Encrypt valida sempre pela porta 443. Para servir noutra porta, junte `--acme-listen :443`: o relay escuta em `--listen` (por exemplo `:8443`) e a 443 só completa o desafio do certificado, sem servir mais nada. Os clientes passam a indicar a porta no endereço, por exemplo `wss://203-0-113-10.sslip.io:8443`. A 443 tem de continuar aberta de fora, senão o certificado não se renova.

**Memória externa dos conectores (`--mem-store`):** o relay passa a guardar os pacotes que os hubs publicam quando partilham memória (ver «Memória externa» na secção da aplicação), em `<state-dir>/mem`. Os pacotes vão cifrados de ponta a ponta e o relay nunca vê o texto: só guarda e serve, pelo mesmo túnel cifrado das salas. Limites: `--mem-max-total-mb` (2048), `--mem-max-connectors` (256 vivos; os revogados não contam) e `--mem-max-connector-mb` (64 por conector).

**No servidor e no cliente:** o endereço, a sala e o token são sempre configuráveis, por opção ou por variável de ambiente.

| Opção | Variável | Função |
|---|---|---|
| `--relay` | `CONTROLLER_RELAY` | Endereço do relay, ex.: `wss://203.0.113.10` |
| `--relay-room` | `CONTROLLER_RELAY_ROOM` | Sala, igual nas duas pontas. Padrão `admin` |
| `--relay-token-file` | `CONTROLLER_RELAY_TOKEN` | Token de acesso ao relay |
| `--relay-pin` | `CONTROLLER_RELAY_PIN` | SHA-256 do certificado, com `--tls selfsigned` |

```powershell
# servidor: continua a escutar na porta local e passa também a aceitar pelo relay
controller-server.exe --port 5599 --password-file pw.txt --relay wss://203.0.113.10 --relay-token-file relay-token.txt --relay-pin <sha256>

# cliente: --relay substitui --host e --port; o resto é igual
controller-client --relay wss://203.0.113.10 --relay-token-file relay-token.txt --relay-pin <sha256> --info
```

**Relay configurado por ficheiro (servidor):** com `--relay-config <ficheiro>` em vez de `--relay`, o servidor lê o relay de um ficheiro JSON e relê-o de 5 em 5 segundos. Sem ficheiro, ou sem `url` nele, fica só na rede local, à espera. Quando o ficheiro muda, passa para o relay novo sem reiniciar; as sessões já abertas não são cortadas. Um ficheiro inválido é ignorado e vale a última configuração boa.

```json
{ "url": "wss://relay.exemplo", "room": "minha-maquina", "token": "..." }
```

Sem `room`, a sala é o nome da máquina em minúsculas. `pin` é opcional. O COMPILOT escreve este ficheiro a partir das Definições («Servidor desta máquina»), no caminho que os instaladores usam:

| Sistema | Ficheiro | Quem o cria |
|---|---|---|
| Windows | `C:\ProgramData\controller\relay.json` | [deploy/install-server.ps1](deploy/install-server.ps1), só com acesso para SYSTEM, Administradores e a conta que usa o COMPILOT |
| Linux | `~/.config/controller/relay.json` | o COMPILOT, ou à mão |
| macOS | `~/Library/Application Support/controller/relay.json` | o COMPILOT, ou à mão |

Notas:

- O token do relay não substitui a password: quem tiver o token só consegue chegar ao handshake, onde a password continua a ser exigida. Use valores diferentes.
- Pelo relay não há IP de origem, por isso `--allow` não se aplica e o bloqueio por password errada conta para o caminho do relay como um todo.
- Com `--relay-pin`, uma rede com inspeção TLS (que troca o certificado) faz a ligação falhar com uma mensagem a dizê-lo. Nesse caso use `--tls acme` no relay.
- `GET /healthz` no relay responde `ok` sem token, para testar se a porta está alcançável.
- Para testar a partir de redes mais restritas (por exemplo, atrás de um proxy de empresa que bloqueia domínios por categoria), use `https://191-45-2-163.sslip.io/healthz`: um nome `sslip.io` pode passar onde um domínio próprio é bloqueado. Se responder `ok`, a rede chega ao relay; se um nome próprio do mesmo relay não responder, o bloqueio é ao nome e não à ligação.

## COMPILOT: conversar com o Claude a partir de outra máquina

Dois binários permitem usar o Claude Code de uma máquina (onde ele está instalado e autenticado) a partir de outra, onde está o código:

- **`controller-hub`** corre na máquina do Claude Code. Lança o Claude em modo headless a cada pedido e guarda o índice de projetos e conversas. As conversas ficam no armazenamento normal do Claude Code, por isso também aparecem em `claude --resume` na pasta do projeto.
- **`controller-agent`** corre na máquina do código. Fala com o hub por um canal cifrado (o mesmo Noise do controller, com uma password própria), diretamente ou pelo relay.

```powershell
# máquina do Claude Code
controller-hub --relay wss://relay.exemplo --relay-token-file relay-token.txt --password-file link-password.txt

# máquina do código
$a = '--relay','wss://relay.exemplo','--relay-token-file','relay-token.txt','--password-file','link-password.txt'
controller-agent @a --info
controller-agent @a --new-project "Reporting"
controller-agent @a --root C:\Projects\Reporting --project Reporting --chat "Onde é configurado o Bootstrapper?"
controller-agent @a --project Reporting --session <id> --chat "E os consumers?"   # continua a conversa
controller-agent @a --sessions Reporting
controller-agent @a --history <id>
controller-agent @a --delete-session <id>          # remove a conversa (não tem volta)
controller-agent @a --delete-project "Reporting"   # remove o projeto e as suas conversas
```

Na rede local dispensa-se o relay: `controller-hub --listen 0.0.0.0:5600` e `controller-agent --hub <ip>:5600`. Com `--mdns-name hub.local` o hub anuncia esse nome na rede local (mDNS) e os outros ligam a `hub.local:5600` sem saberem o IP: responde com o endereço da interface que está na rede de quem pergunta, por isso acompanha as mudanças de IP. O nome é uma só palavra seguida de `.local`. No Windows a firewall tem de deixar entrar UDP 5353 para o `controller-hub.exe` (e a porta do `--listen`); na própria máquina do hub o nome não resolve, usa-se `127.0.0.1`.

Para instalar o hub noutra máquina há [deploy/install-hub.ps1](deploy/install-hub.ps1) (Windows: tarefa ao iniciar sessão) e [deploy/install-hub.sh](deploy/install-hub.sh) (Mac: LaunchAgent). Correm-se com o executável (`controller-hub.exe` ou `controller-hub-<arch>`), o `relay-token.txt` e o `link-password.txt` ao lado, e o endereço do relay como argumento. Ligam o modo local por omissão (`--listen 0.0.0.0:5600 --mdns-name localhost.local`) e, no Windows como administrador, criam as regras da firewall. Só pelo relay: `-NoLocal` no Windows ou `LISTEN=` no Mac.

**Outro hub no mesmo relay (Windows), com ou sem o controller-server.** Usa-se o mesmo endereço e o mesmo token, mas cada hub precisa da sua sala (`-Room`) e, na mesma rede local, do seu nome (`-MdnsName`). Com `-WithServer`, o `install-hub.ps1` instala também o `controller-server` (chama o [deploy/install-server.ps1](deploy/install-server.ps1), que pede a elevação), noutra sala e com outra password:

```powershell
powershell -ExecutionPolicy Bypass -File install-hub.ps1 -Relay wss://relay.exemplo:8443 -Room hub-escritorio -MdnsName hub-escritorio.local -WithServer
```

```
relay ─┬─ sala compilot        ◄── o hub que já existe
       ├─ sala hub-escritorio  ◄── controller-hub (utilizador, ao iniciar sessão)
       └─ sala <nome do PC>    ◄── controller-server (SYSTEM, ao arrancar o Windows)
```

- São dois programas separados: com o hub parado, bloqueado ou a ser atualizado, continua a chegar-se à máquina com o `controller-client`.
- Ficheiros: `install-server.ps1` e `controller-server.exe` ao lado do script, na pasta `controller` do kit, ou em `-ServerFiles`. A sala e a porta do servidor mudam-se com `-ServerRoom` e `-ServerPort`.
- O instalador recusa salas, portas ou passwords iguais no hub e no servidor. A password do servidor aparece uma vez, na segunda janela, e fica em `C:\Program Files\controller\controller.txt`.
- Correr outra vez sem `-Room` ou `-MdnsName` mantém a sala e o nome que o hub já tinha.

**Convidado.** `controller-agent --guest "https://<relay>/#<segredo>" --guest-password-file <ficheiro> [--device <nome>] [--mode readonly|plan] [--timeout 10m] --chat "…"` entra num link de coworking como convidado (o mesmo caminho do browser: relay e canal cifrado com a password do link), envia a mensagem, espera pela resposta desse turno e escreve-a no stdout. Serve para testar o coworking de ponta a ponta sem browser; a password pode vir do stdin com `-`.

**Instâncias.** Os projetos e as conversas pertencem a um código de instância (`--instance`, ou `CONTROLLER_INSTANCE`): um agent só vê e só alcança os que foram criados com o mesmo código. Duas máquinas com o mesmo código partilham tudo; com códigos diferentes não veem nada uma da outra, e podem ter projetos com o mesmo nome. A aplicação gera um código (GUID) na primeira execução e mostra-o nas Definições, onde pode ser trocado pelo de outra máquina.

- Sem `--instance`, o agent fica no grupo «sem instância», que é onde estão os projetos criados antes de haver instâncias.
- `controller-hub --assign-legacy <código>` entrega esses projetos antigos a uma instância e sai. Corre-se com o hub parado.
- `controller-hub --add-project nome=caminho --instance <código>` regista uma pasta existente para uma instância.
- `controller-hub --import-session <id ou ficheiro .jsonl> --project <nome> --instance <código>` copia uma conversa local do Claude Code (de `~/.claude/projects`) para um projeto, onde aparece como mais uma conversa e pode ser continuada; a original não muda. Pode correr com o hub ligado. Para uma conversa da nuvem, traga-a primeiro com `claude --teleport <id>` num terminal (é interativo e exige o repositório dessa conversa) e importe depois a sessão local.
- `controller-hub --import-memory <pasta> --instance <código> [--project <id ou nome>]` propõe as notas de uma pasta de memória (por exemplo a do Claude Code, `~/.claude/projects/<pasta>/memory`) para «Por rever» na empresa ou nesse projeto, e sai. Não grava nenhuma nota sem aprovação, pode correr com o hub ligado e pode ser repetido (o que já foi proposto ou já existe não se repete). As notas que parecem ter um segredo vêm marcadas, e as que passam de 32 KB ficam de fora (divida-as primeiro).
- É separação, não é controlo de acesso: a password do link é a mesma para todos, por isso quem a tiver e souber o código de outra instância entra nela.

**Máquinas.** Cada agent diz ao hub quem é (`hub.hello` com `machine`: id, nome, nome na rede, `desktop` ou `mobile`), e o hub sabe quais estão ligados. Serve para continuar, noutro dispositivo (a app móvel), uma conversa com os ficheiros do computador onde ela nasceu:

```
telemóvel ── chat.send {machine: "<id do PC>"} ──► hub ── machine.grant ──► agent do PC (dá um bilhete)
                                                   hub ── ferramentas do pedido ──► agent do PC
```

- `turn.watch` dá os pedidos acabados há pouco (24 h, só o último de cada conversa): conversa, projeto (e o nome), máquina, título, quando, se deu erro, o princípio da resposta (`summary`) e a pergunta com que acaba (`question`); volta a enviar a lista quando muda. Os de outra instância só vão para uma app móvel que também se apresentou nessa instância, e essa app pode responder-lhes com `chat.send` com `instance` (só numa conversa que já existe). É a área «Concluídas» da app. Num pedido em controlo remoto conta o fim que o Claude dá, mesmo que quem o pediu já se tenha desligado. O hub anuncia isto em `hub.info` como `turn.done`.
- `machine.list` e `machine.watch` dão as máquinas da instância: as ligadas e as que já estiveram (`seen`). Com `all`, também as de outras instâncias que aceitaram ser vistas (`visible`). `machine.forget` esquece uma que esteja desligada. Cada máquina traz `busy`: quantos pedidos estão a correr nas conversas dela (as só do hub não contam; uma conversa anterior às máquinas conta para a única máquina da instância). `machine.watch` avisa quando essa conta muda, e é assim que a app móvel sabe que acabou um pedido deixado noutra máquina. O hub anuncia isto em `hub.info` como `features: ["machines"]`.
- `session.file {session, path, machine, host, offset}` dá um bloco (256 KiB, até 4 MiB) do conteúdo de um ficheiro que esteja na lista de ficheiros dessa conversa, para quem não está na máquina dele (a app móvel): `{kind: text|binary|missing, data, eof, encoding, max, from}`. Um ficheiro do hub é lido no hub; um de uma máquina é lido com as ferramentas dela, com um bilhete só de leitura (o mesmo `machine.grant`), por isso a máquina tem de estar ligada e de aceitar outros dispositivos. O hub anuncia-o como `features: ["files.read"]`. Em `session.files`, `"exists": true` faz o hub perguntar se cada ficheiro da lista ainda existe, sem ler o conteúdo (no hub com `Lstat`; numa máquina com um `transfer.read` depois do fim do ficheiro, com o mesmo bilhete de leitura, por isso o COMPILOT não mudou), e marcar com `gone: true` os que faltam; uma máquina desligada ou que não deixa ler fica por saber, e as respostas guardam-se 20 s. A app móvel só o pede com a folha dos ficheiros aberta. Com `"raw": true` (`files.raw`) o bloco vem tal como está no disco, seja texto ou não, com `kind: raw` e até 100 MiB: é como a app móvel descarrega um PDF ou um Excel para o abrir noutra app; o hub regista no log cada ficheiro descarregado assim.
- Uma máquina cujo COMPILOT usa outro hub pode registar-se neste só para se chegar ao ecrã dela pelo controller-server (`screen.offer`): `hub.hello` com `"screen_only": true` na `machine`, uma vez. A app móvel mostra-a apenas em «Remote», não na lista das conversas. Deixa de o ser se o COMPILOT dela se apresentar aqui.
- Cada conversa fica com a máquina onde nasceu (`machine` em `session.list`); `hub` quer dizer «só no hub, sem ficheiros de computador nenhum». As conversas anteriores ganham a máquina no primeiro pedido feito de um computador.
- Um `chat.send` com `machine` corre com as ferramentas dessa máquina, se ela estiver ligada e deixar. O primeiro evento diz como ficou: `machine: {id, name, state: online|offline|denied, write}`. Offline ou recusado, o pedido corre na mesma, sem ferramentas, e o modelo é avisado. Se a máquina voltar a meio, o pedido passa a usá-la.
- Quem manda é a máquina: `--machine-share` (vazio = não aceita, `read` = só leitura, `write` = também alterar ficheiros e correr comandos, quando o pedido o pede com `machine_write`). No COMPILOT escolhe-se em Definições → Conversas → «Esta máquina»; a omissão é só leitura.
- `controller-agent --machines` lista as máquinas (estado, tipo, o que partilham). `--machine-id` e `--machine-name` identificam a máquina num agent de linha de comandos; `--connect` (com `--serve`) liga logo ao hub, sem esperar pela interface.
- É da mesma natureza das instâncias: organização, não controlo de acesso. Quem tem a password do link pode pedir o que a máquina aceitar dar.

**Rede local primeiro, relay depois.** Com `--hub` e `--relay` ao mesmo tempo, o agent tenta o hub diretamente durante 3 s e só depois vai pelo relay; `link.status` diz por onde ficou (`route`: `direct` ou `relay`). Uma password recusada na rede local não é repetida pelo relay.

**O que o Claude pode fazer.** Por omissão, nada além de conversar:

- No hub, as ferramentas embutidas do Claude (Bash, Read, Write…) estão desligadas (`--claude-tools` vazio). O hub aborta o turno se o Claude arrancar com alguma que não foi ligada. Quem tem a password do link não consegue, por isso, agir na máquina do hub.
- Por omissão o hub dá ao Claude uma configuração MCP estrita: os conectores da conta do dono do hub (correio, Teams, …) não são carregados. `controller-hub --connectors` liga-os.
- `controller-hub --claude-tools default --connectors` liga tudo: shell, ficheiros, pesquisa na web e skills na máquina do hub, mais os conectores, sem pedir autorização. Só para um hub de uso pessoal: quem tiver a password do link, ou um texto malicioso lido de um ficheiro remoto, pode agir nessa máquina e nessa conta. O Claude é avisado de que essas ferramentas são do hub e não da máquina do projeto. Nos pedidos do dono em «Bypass», o modelo (Claude ou Codex) é informado de que pode usar as skills instaladas no hub em qualquer conversa, mesmo as que trabalham noutra máquina; num pedido de um convidado de coworking essa indicação não vai, mas as ferramentas do hub são as mesmas.
- `image.get {id, offset}` dá um bloco (256 KiB) dos bytes de uma imagem que o modelo mostrou numa conversa: `{id, offset, size, data, eof}`. Só responde por imagens da instância de quem pede. O hub anuncia-o como `features: ["images"]` (ver «Imagens na conversa»).
- `controller-hub --artifacts` deixa o Claude criar, atualizar e ler artefactos do claude.ai, quando lho pedem. Os artefactos são da conta com sessão iniciada no Claude Code do hub e nascem privados. Liga as ferramentas `Artifact` e `Read` do Claude Code; o `Read` só é autorizado na pasta `artifacts` do projeto no hub (regra de permissão, com o turno em modo `dontAsk`), onde o Claude prepara as páginas com as ferramentas `mcp__hub__*` (`list_dir`, `read_file`, `write_file`, `edit_file`; sem comandos). Para levar um ficheiro entre a máquina do agent e um artefacto, o Claude copia-o (ver «Copiar ficheiros»), só de e para essa pasta. Quem tiver a password do link passa a poder ler e publicar artefactos dessa conta. O Claude Code só oferece a ferramenta `Artifact` quando é lançado pela extensão do VS Code, por isso o hub lança-o com `CLAUDE_CODE_ENTRYPOINT=claude-vscode`: é uma variável interna, não documentada, e pode deixar de funcionar numa atualização. Com `--claude-tools default`, `--artifacts` só acrescenta essa variável.
- `controller-hub --codex` dá ao Claude a ferramenta `mcp__agents__codex`, que lança um agente do Codex CLI (`codex exec`) na máquina do hub, com a conta que lá tem sessão iniciada no Codex. O executável é procurado no PATH, na instalação global do npm e na extensão do VS Code (`--codex-bin` fixa-o; `--codex-model` muda o modelo por omissão). O agente chega ao projeto pelas mesmas ferramentas remotas do pedido, com o mesmo bilhete, por isso pode exatamente o que o pedido pode (em «Só leitura» e «Plan mode» só lê). Na máquina do hub segue o Claude: com `--claude-tools default` e um pedido em «Bypass permissions» corre sem sandbox nem aprovações, na pasta do projeto no hub; em qualquer outro caso corre só de leitura numa pasta vazia. Nunca carrega a configuração do Codex do dono do hub (`--ignore-user-config`) nem deixa sessão no histórico (`--ephemeral`). Quem tiver a password do link passa a poder gastar a quota dessa conta do Codex. A mesma opção liga as conversas com o Codex como motor (`chat.send` com `engine: "codex"`): cada pedido é um `codex exec` na pasta do projeto no hub, e os seguintes retomam a conversa com `codex exec resume`. Essas conversas ficam no histórico do Codex CLI dessa conta (apagar a conversa no COMPILOT também a apaga lá), e o hub guarda as mensagens em `codex/<conversa>.jsonl` na pasta de estado, para as mostrar quando a conversa é reaberta.
- `controller-hub --memory` dá às conversas do COMPILOT uma memória que passa de uma conversa para a outra, guardada só no hub, em `memory/` na pasta de estado. Há duas camadas: a **da empresa**, que é a instância do COMPILOT (o código nas Definições: um na ALS, outro na WS) e que todos os projetos dessa instância leem, e a **de cada projeto**. Um projeto pode ler também a memória de outros projetos da mesma instância («Ler memória de…», ao criar o projeto, no módulo Memória ou em cada conversa, com «repor»). Cada nota é um ficheiro `.md` com `name`, `description` e `type`; as alterações ficam num diário (`journal.jsonl`), que também é o lixo, e cada alteração exige a versão lida (duas conversas não se pisam). O Claude e o Codex recebem o servidor MCP `memory` (`memory_list`, `memory_read`, `memory_write`, `memory_delete`, `search`, `sessions_list`, `session_read`) e, no arranque, a lista das notas (até 12 KB). Num projeto o modelo grava diretamente; na empresa só propõe, e a proposta fica em «Por rever» até a aprovares. Em «Plan mode», «Só leitura», nos pedidos do orquestrador e nos agentes do Codex só lê; nos pedidos de convidados (coworking) lê tudo como o dono (empresa, projeto, ligados e conversas anteriores), mas o que gravar ou apagar vira proposta em «Por rever», com o nome do convidado e a marca «convidado», que fica fora de «Aceitar todas»; em «Só leitura» e «Plan mode» o convidado só lê. Uma mensagem de convidado a meio de um pedido do dono restringe a memória da mesma maneira (só leitura, se ele a escreveu em «Só leitura» ou «Plan mode») até esse trabalho acabar (no controlo remoto, até o processo ler a mensagem e o turno terminar), e a memória automática não grava sozinha nada de uma conversa onde um convidado escreveu, nem dos forks dela (o fork fica marcado ele próprio). Um link com **«pode corrigir a memória»** (ao criar, ou depois na lista dos links, `cowork.setMemory`) dá ao convidado o poder do dono: o que ele pedir grava, altera e apaga notas do projeto diretamente (e propõe para a empresa, como o dono), com o nome dele no histórico, e as mensagens dele contam como do dono para a memória automática. É para alguém de confiança, como um chefe; vem desligada, e tirá-la ou revogar o link vale logo, mesmo a meio de um turno. Com `--memory`, a memória automática do Claude Code (`~/.claude/projects/*/memory`) fica desligada nas conversas do hub (`CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`); `--claude-auto-memory` mantém-na ligada durante a migração. **O isolamento entre instâncias e projetos é organização, não segurança**: o hub é pessoal e, com `--claude-tools default`, o Claude tem shell na máquina do hub e pode ler qualquer pasta, incluindo `memory/`. Nunca guarde segredos na memória, só onde eles estão.
- `controller-hub --memory-extract` (com `--memory`) permite a **memória automática**, que cada instância liga nas Definições do COMPILOT (desligada por omissão). De 5 em 5 minutos, com o hub sem pedidos a correr, o hub escolhe uma conversa parada há pelo menos 20 minutos com mensagens novas e um modelo lê o que é novo, em bocados de 60 KB de texto (só as mensagens do utilizador e do assistente), com o resumo do que veio antes e o índice das notas. Devolve um resumo da conversa e notas candidatas, cada uma com uma citação da conversa e a confiança. **Quem decide é o hub**: grava sem revisão só uma nota nova do projeto, com confiança alta, citação encontrada tal e qual na conversa, sem aspeto de segredo, e no máximo 3 por bocado; tudo o resto (empresa, alterações, citação não encontrada, conversas relidas ou anteriores) vai para «Por rever». O que já existe, ou já está à espera, não se repete. O diário guarda o porquê e a citação, que o `memory_read` também mostra. Cada bocado conta para o limite diário (150 por omissão; até 500). O estado de cada conversa (até onde foi lida, resumo, falhas) fica em `memory/instances/<k>/sessions/`; uma falha não avança a leitura e a tentativa seguinte espera mais (5 minutos, depois o dobro, até 6 horas). Nas Definições escolhe-se quem lê: só o Claude, cada motor as suas conversas, só o Codex, ou o Claude e o Codex quando o Claude passar de N % da conta (com o último uso visto nos pedidos, se tiver menos de 6 horas). Também se escolhem o modelo e o esforço de cada motor, para todos os dias e para as conversas anteriores; a sugestão é Sonnet/medium e gpt-6.2-sol/medium, e low nas conversas anteriores. O Codex lê numa pasta vazia, com o sandbox só de leitura, e a conversa dele sai do histórico do Codex no fim. As leituras correm sem pedir permissão: o Claude em `dontAsk`, só com as ferramentas de leitura da memória, e o Codex com `approval_policy="never"`. «Pedir correção» segue as mesmas definições. Ao ligar, a conversa que já existe fica com uma linha de base no fim: o que está antes só é lido com «Processar conversas anteriores», no módulo, que mostra primeiro a estimativa e depois corre em segundo plano (com progresso e «Parar»), não conta para o limite diário e manda tudo para «Por rever». Os resumos aparecem no `sessions_list`, no `search` e no início do `session_read`. O uso das contas do Claude e do Codex (o último valor visto) fica em `usage-accounts.json` e aparece nas Definições e no «Hoje».
- **Segredos na memória** (com `--memory`): `memory.secrets.scan` procura segredos nas notas da instância, com regras (tokens do GitHub, PAT do Azure DevOps, chaves de API e da AWS, JWT, chaves privadas, passwords em endereços e «password: …») e, se pedido, com uma leitura pelo Claude ou pelo Codex, que vê também os segredos escritos em texto corrido; se o Claude falhar e o hub tiver o Codex, lê o Codex. Os achados ficam no hub e vão para a app tapados. `memory.secrets.take` dá o valor de um achado à app, pelo canal cifrado, para ela o pôr numa variável de ambiente da máquina do COMPILOT; `memory.secrets.apply` troca, na nota, o segredo por «na variável de ambiente `X`» (autor «assessment» no histórico) e tira-o também do diário (histórico e lixo), das propostas e dos resumos das conversas. A nota tem de estar na versão lida na procura. `memory.envrefs` diz que variáveis as notas referem (`$env:X`, `%X%`, `GetEnvironmentVariable('X')`, `` `X` ``); ao hub só vão os nomes. As leituras do modelo não ficam no histórico do Claude Code nem do Codex, e o log do hub não tem valores.
- As ferramentas de cópia, `upload_file` e `download_file`, são a única forma de o pedido tocar em ficheiros do hub através das ferramentas remotas, e o hub só as dá a quem já tem esse acesso: com `--claude-tools` ligado e o pedido em «Bypass permissions», qualquer ficheiro do hub; senão, com `--artifacts`, só a pasta `artifacts` do projeto; nos outros casos tira-as da lista e recusa a chamada. Vale o mesmo para o Codex.
- No agent, o Claude só vê as pastas dadas em `--root` (repetível), através de ferramentas que, por omissão, são só de leitura: `list_dir`, `read_file`, `grep`, `find_files`, `git` (apenas `status`, `diff`, `log`, `show`, `blame` e semelhantes) e `download_file` (copia um ficheiro para o hub). Caminhos fora dessas pastas são recusados, incluindo através de ligações simbólicas. Sem `--root`, o Claude não vê ficheiros.
- `--check nome=comando` (repetível) define comandos de build ou teste que o Claude pode correr pelo nome, com `run_check`. Não aceita comandos livres.
- `--tool-log` mostra cada ferramenta usada.

**Ver artefactos pelo relay.** O hub guarda uma cópia de cada artefacto que o Claude publica num turno (vê a chamada à ferramenta `Artifact` e copia os ficheiros publicados para `artifacts/<id>` no estado do hub), sem gastar tokens. `artifact.files {url}`, `artifact.file {id, path}` e `artifact.list` servem essas cópias; `artifact.fetch {url}` (só com `--artifacts`) traz para a cache um artefacto feito noutro sítio, com um turno curto do Claude em Haiku. No COMPILOT, `/copia <link>` (ou «Cópia offline» no browser) abre a cópia numa janela sem rede: tudo o que não venha do esquema interno `compilot-art://` é cancelado. O JavaScript da página corre; o que depende do claude.ai (dados, conectores, comentários) não. Na janela, F5 (ou Ctrl+R) pede a versão atual: a do hub, ou de novo ao claude.ai se a cópia foi buscada lá.

**Navegar pelo hub (túnel).** Para usar uma rede pública (hotel, aeroporto) sem que essa rede veja ou mexa no que se abre: as ligações TCP do browser vão pelo canal cifrado até ao hub, que as abre para a internet. Na rede local só se vê a ligação ao relay; os nomes resolvem-se no hub; o TLS dos sites continua de ponta a ponta (o hub vê o destino, não o conteúdo).

```
browser → proxy local (agent) ══ canal cifrado / relay ══ hub → site
```

- `controller-hub --tunnel` aceita túneis. Sem a opção, recusa-os.
- O hub só abre endereços públicos: recusa a rede local dele (privados, loopback, link-local, CGNAT `100.64/10`, NAT64, …) e a porta 25. Resolve o nome, verifica os IPs e liga-se ao IP verificado, para o DNS não trocar o destino entre as duas coisas.
- `controller-agent --proxy 127.0.0.1:8899` (com as opções de ligação de sempre) abre um proxy HTTP local (CONNECT e `http://`) que leva tudo pelo túnel e escreve no stdout `proxy: http://utilizador:senha@endereço`. Só escuta em loopback e exige essa senha, gerada a cada arranque, para outros programas da máquina não o usarem. Se o relay cair, a ligação seguinte reabre o túnel.
- O hub regista a abertura e o fecho de cada túnel, os destinos recusados e os KB trocados.
- No COMPILOT, o botão **Browser** (ou `/browser [endereço]`) abre uma janela com barra de endereço (endereço ou pesquisa no DuckDuckGo), retroceder, avançar, recarregar e o estado do túnel («via hub», «a ligar ao hub…», «sem túnel» com o motivo e «Religar»). A app lança `controller-agent --proxy 127.0.0.1:0` quando a janela abre e para-o quando fecha; a senha do proxy fica no processo principal. Para não haver fugas: o proxy é a única saída da sessão (sem DIRECT, e todos os pedidos de rede são cancelados enquanto o túnel não está de pé), o WebRTC só pode usar o proxy (na prática não há chamadas de vídeo), `file://` e outros esquemas são recusados, e as permissões (câmara, localização, notificações…) são negadas. Os cookies e sessões iniciadas ficam guardados (`persist:compilot-browser`). Por agora é uma janela só: o que abriria um separador novo abre na mesma; uma janela pedida pela página com tamanho (os logins) abre à parte, na mesma sessão e também só pelo túnel.
- **Quando não liga.** Sem túnel, a área da página mostra o que aconteceu e o que fazer (por exemplo «O relay respondeu, mas o hub não está ligado a ele», «O hub está ligado, mas não tem o browser ligado» para um hub sem `--tunnel`, ou a ligação ao relay intercetada por um proxy de inspeção), a mensagem original e «Tentar de novo». Cada tentativa fica em `%APPDATA%\COMPILOT\browser.log`: relay, sala, proxy do sistema, tempo até o túnel ficar de pé, erro e uma linha `diagnóstico: [código] …`, e as páginas que não abriram com o motivo dado pelo hub (sem segredos; passa a `browser.log.1` ao fim de 1 MB). `scripts/diagnostico-browser.ps1`, corrido nessa máquina (à mão ou pelo `controller-client`), junta esse registo, as definições sem segredos e o proxy do sistema, e testa o caminho até ao relay: DNS, porta 443, quem emitiu o certificado TLS (vê o Zscaler) e `/healthz`.
- **Integração.** Os links nas respostas do Claude abrem neste browser, nunca no do sistema. Um artefacto (link numa resposta ou `/artefacto <link>`) abre ao vivo no claude.ai, com sessão iniciada no próprio browser; «Cópia offline» abre a cópia guardada no hub, que funciona sem túnel.

**Modo interface.** `controller-agent --serve` abre um WebSocket em `127.0.0.1` (porta livre) e escreve no stdout uma linha JSON com o URL e um token. Não se liga ao hub até a interface enviar `link.connect`, e desliga com `link.disconnect`. Os restantes métodos (`project.list`, `chat.send`, …) são reencaminhados para o hub.

**Modo administração.** Com `--serve` e relay, a interface pode pedir `admin.start` (`{"minutes": 30}`): o agent passa a esperar na sala `--admin-room` (omissão `admin`) e copia cada ligação para o controller-server local (`--admin-target`, omissão `127.0.0.1:3000`). É o que permite usar `controller-client --relay` contra essa máquina sem o servidor ter `--relay`. Nunca liga sozinho e desliga ao fim do prazo ou com `admin.stop`. A ponte só copia bytes: o canal cifrado do controller continua ponta a ponta.

**Opções de um pedido.** `chat.send` aceita `model`, `effort` (`low`…`max`), `mode` (`bypassPermissions`, a omissão, ou `plan`), `fork` (continua a conversa `session` numa cópia nova) e `attachments` (`{name, media_type, data}` em base64: imagens PNG/JPEG/GIF/WebP, PDF, ou texto até 400 KB; 10 anexos e 12 MB por pedido).

**Pedidos que sobrevivem à ligação.** Um `chat.send` com `"detach": true` (é assim que a interface os faz) não acaba quando a ligação de quem o fez cai: o Claude ou o Codex, com os seus agentes, continuam a correr no hub. As ferramentas da máquina remota esperam que o COMPILOT volte, até 15 minutos a contar da queda; uma chamada que a queda apanhou a meio não é repetida (pode ter corrido): o modelo é avisado para confirmar. O primeiro evento, `compilot_session`, traz `turn`, o id do pedido. Para o retomar, `chat.attach` com `session`, `turn` e `from` (quantos eventos já foram recebidos): o hub envia os que faltam e depois os seguintes, e responde `{"state": "done", "result": …}`, `"failed"` (com `error`), `"replaced"` (outra ligação passou a acompanhá-lo) ou `"none"` (já não o tem). O agent dá a esse pedido um bilhete novo, como num `chat.send` (`write`, `root`). O hub guarda os eventos de cada pedido (até 32 MB) enquanto corre e 15 minutos depois de acabar. Em `session.list`, uma conversa com um pedido destes a correr traz `running` (`turn`, `prompt`, `started`, `write`), mesmo que seja nova e ainda não esteja no índice, e `session.history` devolve só o que havia antes dele. Sem `detach` (os planos, por exemplo) o pedido acaba com a ligação, como dantes. Se o hub reiniciar, os pedidos em curso perdem-se, mas não o rasto deles: o hub guarda um diário dos pedidos (`turns.json`, 7 dias) com o estado de cada um (`running`, `done`, `failed`, `interrupted`; ao arrancar, os que estavam a correr passam a `interrupted`). Quando já não tem os eventos, o `chat.attach` responde `"none"` com `last` (o estado final) e `session`, e quem pediu sabe se basta reler a conversa ou se o pedido ficou a meio. Um `chat.send` pode levar `key` (8 a 64 letras, dígitos ou hífenes, escolhida por quem pede): uma chave repetida é recusada («pedido repetido»), e `chat.lookup {key}` (ou `{turn}`) diz `{state, session, turn, error}`; serve a quem perdeu a ligação antes de saber o `turn` para não fazer o mesmo pedido duas vezes (`features: ["turn.lookup"]`).

**Imagens na conversa.** O modelo pode mostrar uma imagem a quem está na conversa, no COMPILOT ou na app móvel, com duas ferramentas da máquina:

```
modelo ── show_image / screenshot ──► agent da máquina ── a imagem, aos blocos de 256 KiB ──► hub
hub: guarda-a, dá-a ao modelo (reduzida, se for grande) e avisa a conversa (compilot_image)
app ── image.get ──► hub        (os bytes, aos blocos; o histórico traz as imagens de cada resposta)
```

- `show_image {path}` mostra um ficheiro PNG, JPEG, GIF ou WebP das pastas autorizadas (até 8 MiB). Está sempre disponível, mesmo em pedidos só de leitura.
- `screenshot {all}` tira uma captura do ecrã da máquina: o monitor principal, ou todos com `"all": true`. Só existe em pedidos com escrita, porque o ecrã mostra o que estiver aberto, dentro ou fora das pastas do projeto. Funciona no Windows e no macOS; a captura sai em PNG (JPEG se passar de 8 MiB).
- Exemplo: «tira um print do ecrã» → o modelo chama `screenshot`, a imagem aparece na resposta e o modelo também a vê, por isso pode dizer o que lá está.
- O hub guarda os bytes em `images/blobs/<id>` e a lista de cada conversa em `images/`; saem com a conversa quando ela é apagada. Aos clientes vai o evento `{"type":"compilot_image","image":{id,name,media_type,size,width,height,time,host}}` e, no `session.history`, cada resposta traz em `images` as que foram mostradas antes dela. Os bytes nunca vão nos eventos: pedem-se com `image.get`. Uma imagem que não chegue inteira ao hub não é mostrada, e o modelo é avisado.
- **Imagens que o Codex gera** (a ferramenta de imagens dele, `image_gen`): o Codex grava-as no hub, em `CODEX_HOME/generated_images/<conversa>/`, e o hub não as recebe pelos eventos do `codex exec`. O hub procura lá as que o pedido gravou, a cada item que acaba e no fim, e mostra-as como as do `show_image` (com o nome do hub como máquina). As de pedidos anteriores da mesma conversa não voltam a aparecer. Vale para as conversas com o Codex e para os agentes do Codex lançados pelo Claude. Exemplo: «faz uma paisagem mística em Marte» numa conversa do Codex → a imagem aparece na resposta, no COMPILOT e na app.

```
codex exec ── image_gen ──► generated_images/<conversa>/exec-….png (no hub)
hub (cada item acabado, e no fim) ── as novas ──► compilot_image ──► apps
```

- Vale para o Claude e para o Codex: as ferramentas chegam aos dois pela mesma ponte, e o hub diz-lhes nas instruções que o utilizador só vê uma imagem se ela for mostrada com estas ferramentas (sem isso, o Codex copiava o ficheiro para o hub e abria-o só para si).
- Ao apagar uma conversa, sai também a pasta onde o Claude Code guarda o que o modelo viu (`~/.claude/projects/<projeto>/<conversa>/`). Uma imagem partilhada com uma conversa derivada fica enquanto alguma das duas existir.
- Ao modelo, o hub dá a imagem como bloco de imagem do MCP; acima de 1568 px de lado ou de 1 MiB vai reduzida, em JPEG. Quem está na conversa vê sempre a original.
- O agent só anuncia estas ferramentas a um hub que as peça (`tool.list` com `"images": true`), por isso um hub antigo não as vê. Imagens que o Claude leia com as ferramentas do próprio hub não aparecem na conversa.
- Quem entra por um link de coworking também as vê, mesmo num link só de ver: o histórico traz as imagens de cada resposta, as novas chegam com os eventos do pedido (`hub_image`) e os bytes pedem-se por `guest.image {id, offset}`, que só dá as imagens da conversa do link. A página nova vai dentro do relay, por isso precisa de um relay atualizado; com um relay antigo o convidado vê a conversa sem as imagens.

**O ecrã da máquina noutro dispositivo.** Para destravar à distância o que precisa de uma pessoa (uma autenticação, um diálogo à espera), a app móvel vê o ecrã principal de uma máquina e mexe-lhe o rato e o teclado:

```
app ── screen.start / frame / input / stop {machine} ──► hub ──► agent da máquina
                                                                 captura o ecrã (JPEG) · SendInput
```

- Quem manda é a máquina. No COMPILOT liga-se em Definições → Conversas → «Esta máquina» → «Deixar ver e controlar o ecrã desta máquina a partir da app móvel» (desligado por omissão); num agent sem interface, `--machine-screen`. Desligar a opção acaba logo a sessão em curso.
- Não aparece nenhum aviso no ecrã da máquina enquanto alguém vê, e não é precisa a janela do COMPILOT aberta: basta o COMPILOT (ou o agent) a correr e ligado ao hub, com a opção. Para impedir, desliga-se a opção. Use-a só em máquinas suas. A interface pode perguntar ao agent se há partilha (`screen.status`) e acabá-la (`screen.end`).
- O hub só passa o pedido a uma máquina da instância de quem pede, ligada e com a opção: uma máquina de outra instância responde como se não existisse, e um convidado de coworking não tem estes métodos. O hub regista quem começou e quem parou, nunca o que se escreveu. Anuncia-o como `features: ["screen"]`.
- `screen.start {machine}` → `{session, screen_w, screen_h}`. Uma sessão de cada vez por máquina: outro dispositivo que comece toma o lugar do primeiro. Acaba com `screen.stop`, com a opção desligada na máquina, quando a máquina perde o hub, ou ao fim de 30 s sem pedidos de quem vê.
- `screen.frame {machine, session, have?, side?, quality?, wait_ms?}` → `{changed, sum, width, height, screen_w, screen_h, data}`. Pede-se uma imagem de cada vez: com `have` (o `sum` da que já se tem) a máquina espera até `wait_ms` (máximo 2 s) por uma mudança e, sem ela, responde sem imagem. Uma rede lenta dá menos imagens, não imagens atrasadas. `side` é o lado maior (320 a 2560, omissão 1600) e `quality` a do JPEG (20 a 90, omissão 60).
- `screen.input {machine, session, events}` com até 200 eventos, em posições de 0 a 1 do ecrã: `move`, `down`, `up`, `click`, `double` (com `button`: `left`, `right`, `middle`), `wheel` (`delta`, 120 por dente), `key` (`key`: `Enter`, `Tab`, `Escape`, `Backspace`, `Delete`, `Space`, setas, `Home`, `End`, `PageUp`, `PageDown`, `F1`–`F12`, ou uma letra ou dígito; `mods`: `ctrl`, `alt`, `shift`, `win`) e `text` (até 2000 caracteres, escritos tal como vêm, seja qual for o teclado da máquina). Um evento mal formado recusa o pedido inteiro.
- **O ecrã da máquina do hub, sem COMPILOT:** com `controller-hub --screen` (no instalador, `-Screen`) o hub mostra ele próprio o ecrã da máquina onde corre. É a máquina `"machine": "hub"` nos pedidos `screen.*`, e o hub anuncia-o como `features: ["screen.hub"]`. Desligado por omissão; não é de instância nenhuma: basta a password do link. Precisa da sessão do Windows iniciada.

```
app ── screen.* {machine: "hub"} ──► controller-hub --screen ──► ecrã da máquina dele
app ── screen.* {machine: "<id>"} ─► hub ──► agent (COMPILOT) ─► ecrã dessa máquina
```

- **O ecrã de uma máquina com o COMPILOT fechado:** com `controller-server --screen` (no instalador, `-Screen -ScreenInstance <código>`) o servidor liga-se ao hub, como o COMPILOT, e oferece o ecrã da máquina à instância indicada (`screen.offer`; o hub anuncia `screen.offer` e marca a máquina com `screen_server`). A máquina tem de já ter aparecido uma vez no hub com um COMPILOT. O servidor é SYSTEM e não tem ecrã: lança um ajudante (o mesmo executável) na sessão de quem está a usar a máquina, com a conta dessa pessoa e sem privilégios de administrador, só enquanto alguém está a ver.

```
app ──► hub ─┬─► controller-server --screen ──► ajudante na sessão do utilizador ──► ecrã
             └─► agent (COMPILOT), se não houver servidor com --screen
```

- **Entrar no Windows à distância:** com `controller-server --screen --screen-login` (no instalador, `-ScreenLogin`) vê-se também o ecrã bloqueado e o de início de sessão, mesmo com a máquina acabada de reiniciar e sem ninguém. Desligado por omissão. Só nesses dois casos o ajudante corre como SYSTEM, porque o Windows não deixa lá chegar mais ninguém; mal se entra, passa sozinho para o ajudante normal, e quem está a ver continua na mesma sessão, também quando o Windows muda de sessão pelo caminho (trocar de utilizador, a página web de «Repor palavra-passe»). O que se escrever no instante da troca não é entregue, para o resto de uma password não ir parar a outra janela. Continua a ser precisa a password (ou o PIN) do Windows. Os pedidos de privilégios (UAC) não ficam acessíveis por aqui.

  ```text
  máquina reinicia ─► controller-server (SYSTEM, no arranque) ─► hub ─► app: ecrã de início de sessão
  password do Windows ─► sessão aberta ─► COMPILOT arranca ─► as conversas voltam a ter ferramentas
  ```

  Exemplo: a máquina reiniciou com uma atualização. Na app, «Remote» → a máquina → uma tecla para acordar o ecrã → password (o olho ao lado do campo esconde-a) → Enter. O hub tem de estar a correr: se for ele a máquina que reiniciou, não há por onde chegar.

  Opções: `--screen-instance`, `--screen-password-file` (a password do **link**, não a do servidor), `--screen-room` (omissão `compilot`), `--screen-hub host:porta` (o hub na rede local; por omissão só o relay do servidor). Só dá o ecrã: as ferramentas das conversas continuam a precisar do agent.

  **Rede local primeiro.** Sem `--screen-hub` as imagens vão sempre pelo relay, mesmo com a máquina e o hub na mesma rede (esta ligação é do servidor: não segue as Definições do COMPILOT). Com ele, por exemplo `--screen-hub localhost.local:5600` (o nome que o hub anuncia), o servidor liga-se em direto e o relay fica de reserva:

  ```
  hub ao alcance:   app ─► hub ───────────► máquina
  fora da rede:     app ─► hub ─► relay ─► máquina    (e de minuto a minuto vê se o hub já voltou)
  ```

  Só troca de caminho sem ninguém a ver o ecrã. No instalador é `-ScreenHub host:porta` (pode ir sozinho numa máquina que já tenha o ecrã ligado); num executável selado é o `-ScreenHub` do `build-sealed.ps1`.
- **Hub com `--screen` e COMPILOT no mesmo PC** não dão conflito: a app mostra uma só linha e abre pelo hub, e há sempre uma só sessão (a que começa por último acaba com a outra; quem via a do hub recebe «outro dispositivo passou a ver…», quem via a do COMPILOT «a sessão do ecrã acabou»). Cada um tem o seu interruptor: desligar a opção no COMPILOT não desliga a do hub.
- Limites: só Windows, só o ecrã principal; as janelas de administrador (UAC) não se deixam ver nem controlar, e o ecrã de bloqueio só com `--screen-login`; pela rede local dá para trabalhar, pelo relay são poucas imagens por segundo.
- **O que torna o ecrã mais leve** (tudo combinado entre a app e a máquina; uma das duas numa versão anterior continua a funcionar, à maneira antiga):
  - **Só o que mudou:** depois da primeira imagem, a máquina manda o retângulo que mudou e a app desenha-o por cima. Escrever ou mexer o rato custa poucos KiB em vez da imagem toda.
  - **Sem codificação dupla:** a imagem deixa de ir em texto dentro de texto entre a máquina e o núcleo da app (era ~78% maior do que o JPEG; fica ~33%).
  - **Tamanho ajustado à rede:** se as imagens inteiras demoram (mais de ~0,4 s), a app pede-as mais pequenas (1600 → 1280 → 960 píxeis); quando o ecrã pára, pede uma nítida outra vez. «Mais nitidez» continua a fixar 2560.
  - **Captura rápida:** a máquina usa a duplicação do ecrã do Windows (uns milissegundos, contra ~40 da cópia antiga) e nota as mudanças mais cedo. No ecrã bloqueado, num ecrã rodado ou em HDR, ou sem placa gráfica, usa a cópia antiga sozinha.
- Exemplo: o Claude diz que o browser da ALS está à espera do código da autenticação → na app, em «Remote» (ou na linha da máquina no cabeçalho da conversa, «Ver o ecrã») → toca-se no campo, escreve-se o código, e volta-se à conversa.

**Escrita.** Com `--serve`, um `chat.send` da interface com `"write": true` dá ao Claude, só nesse pedido, `write_file`, `edit_file`, `run_command` e `upload_file` dentro das pastas autorizadas (`"root"` limita o pedido a uma delas). Com `--unrestricted` e sem pasta nenhuma (nem `--root`, nem `"root"` no pedido), o ponto de partida é a pasta do utilizador, para o Claude poder sempre escrever e correr scripts nessa máquina. O agent emite um bilhete (`scope`) que viaja com o pedido e volta em cada chamada de ferramenta; o que o bilhete permite fica decidido no agent, não no hub, e deixa de valer quando o pedido acaba. `.git` e `.controller` nunca são escritos por `write_file`, `edit_file` ou `upload_file`.

**Copiar ficheiros.** `upload_file` (do hub para a máquina do agent) e `download_file` (ao contrário) copiam um ficheiro de qualquer tipo, até 100 MB, com `hub_path`, `remote_path` e `overwrite` (por omissão `false`: um destino que já existe dá erro e fica como está). O agent anuncia-as e o hub executa-as: lê blocos de 256 KB de um lado e escreve-os no outro, num temporário (`.compilot-*.part`) na pasta do destino, que só toma o nome final depois de confirmado o SHA-256. Uma cópia que falhe ou seja cancelada não mexe no destino. Num pedido com `detach`, se a ligação cair a meio, a cópia espera que o COMPILOT volte e continua de onde ia; sem `detach` e no controlo remoto, falha. Se o outro lado não voltar, o temporário fica lá, e a cópia seguinte para o mesmo destino apaga-o se tiver mais de uma hora; nunca entra nos commits dos planos. O log do agent regista o início e o fim de cada cópia, sem o conteúdo. O hub e o agent têm de ser ambos desta versão: com um agent antigo as ferramentas não aparecem; com um hub antigo, dão um erro a pedir para o atualizar.

**Pôr um ficheiro na lista da conversa.** O que um comando ou um script cria ou muda (`run_command`: um download, uma exportação, um build) não entra sozinho na lista de ficheiros da conversa, porque o hub só vê o comando. `share_file {path, action}` põe-no lá, e a app móvel abre-o dali como aos outros. `action` diz o que lhe aconteceu nesta conversa: `created`, `modified` ou `shared` (nada: só se quer abrir; fica «partilhado» e não tira um ficheiro de «Criados» ou de «Alterados»). O hub anuncia-a e executa-a com o `transfer.stat` das cópias, com o bilhete do pedido, por isso serve qualquer COMPILOT que tenha `download_file`, sem o atualizar; vale também nos pedidos só de leitura e no Codex. Recusa o que não existe, pastas, ficheiros acima de 100 MB e caminhos fora das pastas autorizadas.

```
modelo ── share_file {path, action} ──► hub ── transfer.stat ──► COMPILOT (existe? caminho real)
                                         └──► lista da conversa (session.files) ──► app: tocar abre
```

Exemplo: «baixa o anexo do PBI 266608 para eu abrir no tablet» → o script grava `Downloads\Story-266608-….pdf` → `share_file` com `created` → aparece em «Criados» na app, e tocar abre o leitor de PDF.

**Planos (orquestrador).** O Claude planeia e audita; quem escreve o código é o executor: `claude` (o próprio, com as ferramentas de escrita) ou `copilot` (o GitHub Copilot CLI local, `--copilot-cmd`). Métodos `orch.*` do agent, por pasta autorizada (`root`):

- `orch.plan.create` pede um plano ao Claude (`request`, e opcionalmente `session` para continuar uma conversa e `executor`). Fica em rascunho em `<pasta>/.controller/plans/<id>.json`; `.controller/` é acrescentado a `.git/info/exclude`.
- `orch.plan.start` aprova (ou retoma). O plano corre numa worktree à parte (`%LOCALAPPDATA%\compilot\worktrees`), a partir do último commit; a pasta de trabalho do utilizador não é tocada. Por tarefa: ramo `ctl/<plano>/<tarefa>` (encadeados), implementação, verificações da tarefa, auditoria numa conversa nova só de leitura (`aprovado` ou `corrigir`), commit. Até 3 tentativas; depois o plano fica em pausa. No fim há um relatório; a fusão é sempre manual.
- `orch.plan.stop`, `orch.plan.cancel`, `orch.plan.delete` (remove a worktree, mantém os ramos), `orch.plan.diff`, `orch.plan.log`, `orch.plan.save` (editar o rascunho, ou mudar executores).
- `orch.config.get`/`set`: `<pasta>/.controller/project.json` com o executor do projeto e as verificações (`nome` → comando) que as tarefas podem referir.

O executor é escolhido, do mais geral para o mais específico: `--executor` (definições), projeto, plano, tarefa. A pasta tem de ser um repositório git com pelo menos um commit.

**Sem limite de pastas.** Com `--unrestricted`, as pastas de `--root` deixam de ser um limite: a pasta do pedido (`"root"` em `chat.send`, qualquer pasta existente) é só o ponto de partida dos caminhos relativos e dos comandos, e o Claude pode ler e, com escrita, alterar ficheiros noutras pastas (nunca dentro de `.git` ou `.controller`). Os planos aceitam qualquer pasta e podem ler fora da worktree, mas só escrevem dentro dela. A aplicação Electron usa sempre este modo e mostra a pasta do projeto no cabeçalho da conversa, onde pode ser trocada sem reiniciar o agent.

A password do link deve ser diferente da do controller e do token do relay.

### A aplicação (Electron)

`app/` é a interface do COMPILOT. Lança o `controller-agent --serve` e fala com ele; o token do relay e a password do link ficam cifrados pelo Windows (DPAPI) nas definições do utilizador.

```powershell
scripts\build.ps1          # o agent tem de existir em bin\windows
cd app
npm install
npm start                  # desenvolvimento
npm run package            # app\dist\COMPILOT-win32-x64\COMPILOT.exe
```

- **Ligar ao relay** é um clique, com uma exceção: se o COMPILOT fechou ligado e arranca com o Windows, ou tem conversas em controlo remoto ou links de coworking, ao abrir liga-se sozinho (mesmo com o ecrã de bloqueio à frente) e devolve a essas conversas, em todos os projetos, as ferramentas desta máquina; se não conseguir logo, continua a tentar. Quem carregou em «Desligar», ou não tem conversas em controlo remoto nem links, liga à mão. Depois de ligada, se a ligação cair sem se carregar em «Desligar» (rede, relay, hub reiniciado), o agent dá conta logo que ela fecha (ou no ping seguinte, de 20 em 20 s, se morrer sem aviso) e tenta de novo sozinho (ao fim de 0,5 s, 2 s, 5 s, 10 s, 20 s e depois de 30 em 30 s) até conseguir. Com as duas rotas configuradas (rede local e relay), tenta-as ao mesmo tempo e fica com a direta se ela responder em 1,2 s. `link.check` confirma a ligação na hora (um ping com 4 s de prazo) e antecipa a tentativa seguinte: a app móvel chama-o quando volta a primeiro plano e quando a rede muda. `link.log` dá as últimas 400 linhas do registo do agent. Entretanto o estado mostra «A religar…», com o último erro, e «Desligar» para as tentativas.
- **Agentes**: quando o COMPILOT divide o trabalho por subagentes, cada um aparece na resposta como um bloco próprio (descrição, o que está a fazer agora, ferramentas, tempo e tokens), em vez de as ferramentas de todos ficarem misturadas. No cabeçalho da conversa, «N agentes» mostra quantos estão a correr; ao clicar abre o painel com todos os agentes da conversa, os que correm primeiro, e cada um abre para mostrar as ferramentas que usou, o que devolveu e o pedido que recebeu. A lista vale enquanto a janela está aberta: o histórico guardado no hub só tem o texto das conversas.
- **Agentes do Codex**: com o hub lançado com `--codex`, o COMPILOT também pode entregar trabalho a agentes do Codex (OpenAI), sozinhos ou ao lado dos seus subagentes. É ele que decide se vale a pena delegar, quantos lança em paralelo e com que modelo e esforço (a lista vem do próprio Codex CLI); também o faz quando lho pedes («lança um Codex para rever isto»). Cada um aparece no mesmo contador e no mesmo painel, com a etiqueta «Codex» e o modelo.
- **Conversas com o Codex**: com o hub lançado com `--codex`, o compositor ganha a lista «Claude | Codex». Escolhe-se o motor numa conversa nova e fica decidido no primeiro pedido; a lista de modelos e de esforços passa a ser a do Codex CLI do hub (cada modelo com os esforços que aceita). A conversa aparece na lista com a etiqueta «Codex», guarda o histórico e continua de onde ficou. O Codex chega ao projeto pelas mesmas ferramentas desta máquina e segue o modo de permissões do pedido; em «Plan mode» só lê e responde com o plano. O que estas conversas não têm: controlo remoto no telemóvel, bifurcação, mensagens a meio do pedido (ficam na fila para o pedido seguinte), anexos em PDF, artefactos e conectores do claude.ai, e «Copilot executa».
- **Memória** (com o hub lançado com `--memory`): o botão «Memória» abre o módulo, com o número de propostas à espera. «Hoje» mostra o que mudou desde a meia-noite, com as diferenças; «Por rever» aceita, edita (e muda de sítio), rejeita ou aceita todas as propostas; «Procurar» procura em todas as notas da instância; «Lixo» recupera notas apagadas. Cada projeto (e a empresa) mostra as suas notas, para abrir, editar, apagar e ver o histórico, e «Por conversa» mostra o que cada conversa mudou. «Pedir correção» numa nota: dizes o que está errado ou mudou, o hub corre um pedido curto ao modelo (que só pode ler a memória e as conversas, para conferir) e mostra a nota corrigida com as diferenças; nada é gravado sem «Aplicar» (também se pode «Editar» antes). No cabeçalho da conversa, o botão «Memória» escolhe de que outros projetos ela lê, e «Repor» volta à escolha do projeto. Com a memória automática: o «Hoje» mostra as leituras do dia, o uso das contas, as notas gravadas sozinhas (com o porquê, a citação e «Desfazer») e «Processar conversas anteriores»; «Por rever» mostra a citação, a confiança e de onde veio cada proposta; «Por conversa» mostra o resumo, até onde foi lida e «Ler agora»; «Procurar» procura também nos resumos das conversas. «Pedir correção» usa o motor, o modelo e o esforço das Definições da memória automática.
- **Memória externa** (hub com `--memory` e relay com `--mem-store`): partilhar notas com outra empresa (outra instância, noutro hub ou no mesmo), cifradas de ponta a ponta. O relay só guarda pacotes que não consegue ler. No módulo Memória:
  - **«Partilha»** cria um conector. Escolhem-se os projetos (ou todos, incluindo os que se criarem depois) e se vai a memória da empresa. A pré-visualização mostra o que vai e o que fica retido, por parecer um segredo; «enviar mesmo assim» autoriza uma nota retida naquela versão. O link e a password aparecem uma única vez. Daí em diante o hub publica sozinho quando as notas mudam. Há também «Sincronizar», «Revogar» e «Apagar».
  - **«Memória externa»** adiciona um link com a password, dá um nome local a cada projeto de fora e liga-o aos projetos de cá (ou a todos). O hub guarda uma cópia local e atualiza-a de 5 em 5 minutos (ou com «Atualizar»). Sem rede, a cópia fica «desatualizada»; com o acesso recusado, fica congelada; revogada, fica marcada até ser removida. Cada projeto externo mostra as suas notas, só para ler. Ao criar um projeto, «Ler memória externa de:» liga-o logo.
  - **Nas conversas** do Claude e do Codex, os projetos externos ligados aparecem com o scope `externo:<alias>/<nome>`, só de leitura. No arranque vai só uma linha por projeto externo; o texto de fora só chega pelas ferramentas (`memory_list`, `memory_read`, `search`). Uma conversa que leu memória externa deixa de gravar diretamente: o que escrever vai para «Por rever» com a etiqueta «Leu memória externa» e as origens, e «Aceitar todas» deixa-o de fora. Não leem memória externa os agentes do Codex, a memória automática, «Pedir correção» nem o orquestrador.
  - **Relay das memórias:** por omissão é o das salas. Em Definições → Relay das memórias pode escolher-se outro, um por hub (mesmo com o hub só em `--listen`). Ao mudar, os conectores mudam com ele e quem consome precisa do link novo («Atualizar um link»).
- **Aprovação automática** (Definições → Memória automática, as duas desligadas por omissão): aceitar sozinho o que vem de conversas que leram memória externa e/ou o que a memória automática propõe. Fica no diário, e em «Hoje», como «aceite sozinha», e pode ser desfeito. Ficam sempre em «Por rever»: o que parece ter um segredo, as propostas de convidados sem «pode corrigir a memória», as alterações da memória automática sem versão de base e o que não se consegue aplicar (conflito de versão, nome ocupado, nota que já não existe).
- **Botão «Por rever»** na barra de cima: aparece com o total quando há propostas à espera e abre a aprovação. O total relê-se no fim de cada pedido e de minuto a minuto. «Rejeitar» pede o motivo (opcional) na própria proposta, e recuperar do lixo com o nome ocupado pede o nome novo no mesmo sítio.
- **Variáveis de ambiente** (nas Definições): as desta máquina, do utilizador (que se criam, editam e apagam; ficam no registo, `HKCU\Environment`) e do sistema (só leitura). O valor só aparece com «mostrar». Com ligação ao hub, cada variável mostra as notas da memória que a referem, e há a lista das que a memória refere mas não existem nesta máquina, com «Criar». O agent do COMPILOT só vê as mudanças depois de «Reiniciar o agent».
- **Assessment** (nas Definições, com `--memory`): procura segredos guardados na memória desta empresa, com «só as regras», «regras + Claude» ou «regras + Codex» e o modelo e o esforço (guardados nesta máquina). Cada achado mostra a nota, o tipo, o segredo tapado, a linha onde está, quem o encontrou e o nome sugerido para a variável, que se pode mudar, e a nota como vai ficar, que se pode editar. «Aplicar» cria a variável de ambiente nesta máquina (recusa se já existir uma com o mesmo nome e outro valor) e só depois tira o segredo da memória; «Aplicar todos» faz um de cada vez; «Ignorar» esconde o achado. É o passo a dar antes de partilhar a memória com alguém.
- **A ligação cai, o trabalho continua**: se a ligação ao hub cair a meio de um pedido, ele continua a correr no hub, com os agentes que tiver lançado (subagentes do Claude e agentes do Codex). A resposta mostra «Sem ligação ao hub. O pedido continua a correr lá…» e, quando a ligação volta, o COMPILOT retoma-o de onde ficou, sem perder nada do que entretanto aconteceu. Enquanto a ligação está em baixo, o que o pedido precisar desta máquina (ler ficheiros, correr comandos) espera até 15 minutos por ela. Também vale se a janela for recarregada ou o COMPILOT fechar e voltar a abrir (o Windows reiniciou, por exemplo): ao ligar, a conversa aparece na lista ainda a trabalhar. O que não aguenta: um reinício do hub, e mais de 15 minutos sem esta máquina (o pedido segue sem ela e diz o que ficou por fazer).
- **Compositor recolhido**: a seta ao lado do botão de enviar esconde as opções (anexar, modo, motor, modelo, esforço, «Copilot executa») e deixa só a caixa e o botão, numa linha; fica assim entre arranques. Recolhido, os comandos `/` continuam a mudar as opções, colar e arrastar ficheiros continua a anexar, a dica da seta diz o que está escolhido e a seta fica amarela fora de «Bypass permissions».
- **Bloqueio**: o botão do cadeado (ou Ctrl+L) tapa a janela inteira até se escrever a password de bloqueio, definida nas Definições; o ecrã de bloqueio só tem a caixa da password e o botão, sem nada sobre o que está por baixo. O bloqueio não para nada: o agent, os pedidos em curso, as filas e o controlo remoto continuam, por isso dá para seguir no telemóvel com o ecrã bloqueado. Pode bloquear sozinho ao fim de algum tempo sem ninguém ao computador (e quando o Windows é bloqueado). Com password definida, a app abre sempre bloqueada, e recarregar a janela não a desbloqueia. Se havia conversas em controlo remoto, a ligação ao relay volta sozinha por trás do bloqueio; se não, só depois de desbloquear e carregar em «Ligar ao relay». Bloqueado, as janelas do browser e dos artefactos ficam escondidas, as Definições não mudam e as ferramentas de programador não abrem. Cinco passwords erradas seguidas obrigam a esperar (30 s, e o dobro a cada nova). É uma proteção de ecrã, não cifra: a password fica guardada como resumo scrypt em `settings.json`, e quem tiver acesso aos ficheiros desta conta do Windows não precisa dela. Password esquecida: com a app fechada, apagar as linhas `lockHash` e `locked` de `%APPDATA%\COMPILOT\settings.json`.
- **Log do agent**: além da janela «Atividade», fica em `%APPDATA%\COMPILOT\agent.log` (passados 2 MB passa a `agent.log.1`), com as quedas, as tentativas e as ferramentas usadas, para se saber depois porque é que a ligação caiu.
- **Definições**: endereço, sala e token do relay, password do link, código da instância, prefixo do título das conversas novas (ex.: `[WS]`), modelo e esforço por omissão, pastas que o Claude pode usar, executor por omissão, modo administração.
- **Esta máquina** (Definições → Conversas): o nome com que o computador aparece nos outros dispositivos (por omissão, o prefixo das conversas mais o nome na rede, ex.: `WS WSPTLWLB4M2W273`), o que aceita de pedidos feitos noutros dispositivos (nada, só leitura, ou leitura e escrita) e se aparece a quem está noutra instância do mesmo hub.
- **Bandeja e arranque** (nas Definições, «Esta máquina», ligados por omissão): fechar a janela no X deixa o COMPILOT a trabalhar junto ao relógio, com o agent e a ligação ao hub, por isso as conversas (também as da app móvel) não perdem as ferramentas da máquina e um pedido a meio continua. Sai-se por «Sair», no ícone. Com password de bloqueio, fechar a janela bloqueia-a. «Arrancar com o Windows» põe `COMPILOT.exe --hidden` em `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` (valor `COMPILOT`): começa na bandeja quando a sessão do Windows se inicia. Se o desligares no Gestor de Tarefas, a app respeita-o.
- **Aparência** (nas Definições): o título das janelas, o ícone (da janela e da bandeja: um dos que vêm com a app ou uma imagem carregada) e o fundo do ecrã de bloqueio (um dos da app ou uma imagem carregada). Com «Esconder a caixa da password», o ecrã de bloqueio mostra só o fundo, e a caixa aparece com 5 cliques seguidos nele. As imagens carregadas ficam em `%APPDATA%\COMPILOT\appearance`. Os ícones da app são desenhados por `app/icons.mjs` (`node icons.mjs` volta a gerá-los em `app/assets/icons`). Guardar reinicia o agent (exceto se só mudarem as pastas, o prefixo, ou o modelo e esforço por omissão).
- **Aviso sonoro** (nas Definições): um som curto e baixo quando um pedido é respondido (Suave, Gota ou Sino baixo, feitos pela app, sem ficheiros) e o volume; «ouvir» e largar o volume tocam o som antes de guardar. Vem desligado. Com «Só com o COMPILOT em segundo plano», não toca enquanto a janela estiver em primeiro plano. Vale para os pedidos feitos aqui, os retomados e os do controlo remoto.
- **Modelo e esforço por omissão**: o que «omissão» quer dizer no compositor, nos pedidos, nos planos e ao ligar o controlo remoto (ex.: `opus` e `high`). Vazio deixa o Claude Code escolher. O que se escolhe no compositor, ou com `/model` e `/effort`, continua a mandar. O compositor mostra o valor efetivo: «Modelo: omissão (opus)».
- **Compositor**: anexar ficheiros (botão `+`, arrastar, ou colar uma imagem), modo, modelo e esforço. Modos: «Bypass permissions» (omissão; pode alterar ficheiros e correr comandos nas pastas autorizadas), «Só leitura» e «Plan mode». Comandos: `/model`, `/effort`, `/plan`, `/bypass`, `/readonly`, `/copilot`, `/fork`, `/new`.
- **Várias conversas ao mesmo tempo**: um pedido a correr só ocupa a sua conversa; nas outras pode-se escrever e enviar logo, e cada uma continua a receber a resposta mesmo sem estar aberta (⟳ na lista). Na mesma conversa, o que se envia enquanto ela corre vai logo para o pedido em curso (`chat.inject`), como na CLI interativa: o Claude lê-o na pausa seguinte, entre ferramentas, ou trata-o logo a seguir se já só estiver a escrever. O hub mantém o stdin do Claude aberto (stream-json) até ao primeiro resultado. Se o pedido já não aceitar a mensagem (acabou entretanto, é um plano, ou o hub é anterior a isto), ela fica na fila, por cima da caixa («A seguir», com «×» para tirar), e segue como pedido novo quando a resposta atual acabar. O «■» para o pedido da conversa aberta, com o que lhe foi enviado a meio; a fila dela continua. Nota: o Haiku pode ignorar uma mensagem recebida a meio, por desconfiar de texto que chega junto ao resultado de uma ferramenta; o Sonnet e o Opus seguem-na.
- **Recolher o painel** dos projetos e conversas: o ícone ao lado de «+ novo», ou **Ctrl+B**. Recolhido fica uma faixa estreita com «mostrar» e «nova conversa»; o estado mantém-se entre arranques.
- **Mudar o nome de um projeto**: o lápis ao lado do nome (aparece ao passar o rato) ou duplo clique no projeto aberto. A pasta e as conversas ficam como estão.
- **Mover uma conversa para outro projeto**: o ícone de pasta no cabeçalho da conversa («Mover para»), ou arrastar a conversa na lista para cima de outro projeto. O hub muda o registo do Claude Code para a pasta do projeto novo (`session.move`), por isso a conversa continua lá; os ficheiros que ela criou na pasta antiga ficam onde estão. Não dá com um pedido a correr nem com o controlo remoto ligado.
- **Ficheiros da conversa**: «Ficheiros (N)» no cabeçalho lista, com filtros, os ficheiros que as ferramentas criaram, alteraram ou apagaram nessa conversa (Claude, Codex e agentes; só quando a ferramenta teve sucesso; o que um comando de shell alterar só aparece se o modelo o puser lá com `share_file`, e então vem como criado, alterado ou «partilhado»). O registo fica no hub (`session.files`), sobrevive ao reinício e acompanha o fork e a mudança de projeto. Um ficheiro de texto desta máquina abre num editor com cores, que grava sem mudar a codificação nem os fins de linha (escreve um temporário na mesma pasta e troca-o) e avisa se o ficheiro mudou em disco. Dentro de um repositório mostra o nome, a branch e o commit.
- **Imagens na conversa**: uma imagem que o modelo mostre (`show_image`, `screenshot`) aparece dentro da resposta, com o nome, as dimensões e a máquina de onde veio. Clicar abre-a inteira, com «Guardar»; Esc fecha.
- **O ecrã desta máquina na app móvel**: em Definições → Conversas → «Esta máquina», «Deixar ver e controlar o ecrã desta máquina a partir da app móvel» (desligado por omissão). Na app, a máquina aparece em «Remote» com o botão «Abrir». Não fica nenhum aviso neste ecrã enquanto alguém vê; para o impedir, desliga-se a opção (acaba logo a sessão em curso).
- **Respostas por ver**: a conversa cujo pedido acaba sem estar aberta e com a janela à frente fica com um ponto verde na lista, e o projeto dela também (mesmo recolhido); sai ao abrir a conversa. Junta-se ao aviso sonoro, que só diz que alguma acabou.
- **Cabeçalho da conversa** em duas linhas: em cima o projeto, o título e as ações (Fork, Controlo remoto e Coworking em ícones); em baixo a pasta do projeto, encurtada ao meio, e a memória ligada. Na lista, vários projetos podem estar expandidos ao mesmo tempo e voltam assim ao reabrir a app.
- **Conversas longas**: abrem com as últimas 40 mensagens; «Mostrar mensagens anteriores», no topo, traz mais 40 de cada vez.
- **Mudar o nome** de uma conversa: o lápis ao lado do título (ou duplo clique no título); Enter grava, Esc cancela. Com o controlo remoto ligado, o nome muda também no claude.ai, e um nome mudado lá aparece aqui.
- **Controlo remoto** («Controlo remoto» no cabeçalho de uma conversa já guardada): o hub mantém um processo do Claude vivo para essa conversa e liga nele o Remote Control do Claude Code. A conversa fica aberta na app do Claude (separador Code) e no claude.ai da conta do hub, e o que se escreve lá aparece no COMPILOT enquanto acontece. Os pedidos do COMPILOT vão para o mesmo processo; se trazem outro modelo, o hub troca-o no processo (o pedido de controlo `set_model`, o mesmo do `/model` do Claude Code) antes de entregar a mensagem, sem o relançar nem cortar o claude.ai, e guarda a troca para quando o hub o voltar a ligar (o esforço fica o de quando se ligou: o Claude só o muda gravando nas definições dele). Fica ligado até ser desligado ou a conversa ser apagada; se o hub reiniciar, volta a ligar sozinho, com o mesmo link, mas sem as ferramentas desta máquina até o COMPILOT se voltar a ligar (ao abrir fá-lo sozinho). Ligado na app móvel, usa as ferramentas da máquina da conversa (`machine` no `remote.set`); se ela estiver desligada, arranca sem elas e o hub relança-o quando ela voltar, com o mesmo link. Na app móvel o botão também se pode carregar a meio de um pedido: fica marcado (um relógio) e é o hub que o liga quando o pedido acabar, mesmo com a app já fechada; carregar outra vez desmarca-o, e se não ligar a conversa diz porquê (`when_done` no `remote.set`, `remote_later` em `session.list`, anunciado em `hub.info` como `remote.later`; um reinício do hub esquece a marca). No COMPILOT é preciso esperar que o pedido acabe. Requisitos: o Claude do hub tem de ter sessão iniciada no claude.ai (não serve chave de API). Por dentro: o pedido de controlo `remote_control` no stdin stream-json (o `--remote-control` não funciona com `-p`) e `--replay-user-messages`, que repete as mensagens com `origin: human` quando vêm do telemóvel; métodos `remote.set` e `remote.watch` do hub.
- **Coworking** («Coworking» no cabeçalho de uma conversa já guardada, do Claude ou do Codex): cria um link secreto, com uma password própria, que abre essa conversa no browser de outro computador ou do telemóvel. A página abre em branco e sem título; só mantendo Shift+A, ou um dedo no ecrã, durante 5 segundos é que aparece a caixa da password. Quem entra vê a conversa em direto, pede, para, escreve a meio (no Claude), anexa ficheiros, e em «Ficheiros» vê as pastas da máquina e traz ou leva ficheiros até 100 MB, confirmados com SHA-256. Também há links «só ver». Os pedidos feitos pelo link aparecem no COMPILOT com o nome do dispositivo, e os do COMPILOT aparecem no link. Funciona com o COMPILOT aberto e ligado, mesmo bloqueado; com ele fechado, pelo link só se lê. Não tem prazo: vale até ser revogado no mesmo botão (quem estiver ligado sai logo) ou a conversa ser apagada. Havendo links em vigor, o COMPILOT liga-se ao relay sozinho ao abrir, como no controlo remoto. O link tem a forma `https://<relay>/#<segredo>`. A página, com o JavaScript, o CSS e o WebAssembly embutidos, chega num único `GET /`. O browser abre o túnel WebSocket em `/` com uma chave derivada do segredo. O fragmento depois do `#` nunca chega ao relay. O hub guarda o segredo e a chave do canal de ponta a ponta derivada da password e do segredo (Argon2id) em `cowork.json`. A password não fica guardada. Cinco passwords erradas seguidas põem esse link à espera (30 s, e o dobro a cada nova, até 1 h). Até 32 links por hub e 8 dispositivos por link. Métodos `cowork.*` (o dono) e `guest.*` (quem entra) do hub.
- **Copilot executa** (caixa no compositor, por conversa, desligada nas conversas novas): com ela ligada, o pedido seguinte vira um plano com o Copilot como executor, a aprovar no ecrã de planos.
- **Planos**: pedir um plano, rever ou editar, aprovar, acompanhar tarefas, registo e alterações, e escolher o executor por projeto, plano e tarefa. Na interface o Claude aparece como «COMPILOT».
- **Remover**: o «×» ao lado de uma conversa ou de um projeto, na lista da esquerda, remove-o do hub depois de confirmar. Remover um projeto apaga todas as suas conversas; as pastas desta máquina não são tocadas.
- **Atividade** mostra cada ferramenta que o Claude usou nesta máquina.
- Num terminal lançado pelo VS Code, apague `ELECTRON_RUN_AS_NODE` antes de `npm start`.

### A app móvel (Flutter)

O COMPILOT no telemóvel e no tablet está em [mobile/](mobile/): fala com o mesmo hub (rede local primeiro, relay se não chegar), mostra as máquinas ligadas e faz pedidos que correm na máquina da conversa. O que faz, como se compila e como se instala num Android está no [mobile/README.md](mobile/README.md); o desenho, no [mobile/DESIGN.md](mobile/DESIGN.md).

## Instalar como serviço (SYSTEM) no Windows

[deploy/relocate-and-harden.ps1](deploy/relocate-and-harden.ps1) instala o servidor em `C:\Program Files\controller`, a correr como SYSTEM no arranque (elevado, sem tray), move a password para uma pasta só de administradores e regista a tarefa de atualização. Corre-se uma vez, na máquina do servidor, com o `controller-server.new.exe` ao lado. Pede a elevação sozinho.

A alternativa [deploy/setup-autostart-admin.ps1](deploy/setup-autostart-admin.ps1) corre na sessão do utilizador, com ícone no tray, mas só fica elevada se a política de UAC o permitir.

### Instruções para o Claude

Para dar acesso ao Claude, defina as três variáveis `CONTROLLER_*` no ambiente onde ele corre e acrescente algo assim ao `CLAUDE.md` do projeto. `CONTROLLER_SHELL` é opcional e fixa a shell de todos os pedidos desse cliente.

```markdown
Para executar comandos na máquina remota, usa `controller-client` via Bash.
Corre primeiro `controller-client --info` para ver a shell padrão e as disponíveis.
Usa `--shell <nome>` para escolher outra shell num comando.
Para scripts com várias linhas ou muitas aspas, usa `--stdin` com um heredoc.
Para ler ou escrever ficheiros binários, usa `--get`/`--local` e `--put`/`--remote`.
Exit 124 é timeout, 125 é erro do servidor, 255 é falha de ligação ou password.
```

## Segurança

- **Canal:** o handshake usa o Noise Protocol (`NNpsk0_25519_ChaChaPoly_BLAKE2s`). A chave pré-partilhada é derivada da password com Argon2id. Quem não souber a password não completa o handshake. Cada sessão usa chaves efémeras, com forward secrecy, e qualquer adulteração ou repetição de mensagens é detetada.
- **Força bruta:** depois de 5 passwords erradas em 5 minutos, o IP fica bloqueado durante 10 minutos. Cada falha também atrasa a resposta 1 segundo.
- **Password:** o servidor remove `CONTROLLER_PASSWORD` do seu ambiente, por isso os comandos executados não a herdam. No modo `--daemon`, a password chega ao processo por um pipe e não pelo ambiente.
- **Exposição:** quem tem a password tem uma shell com as permissões do utilizador que corre o servidor. Use uma password longa e única, `--allow` e a regra de firewall acima. Não exponha a porta à internet.
- **Ecrã da máquina do hub:** com `--screen`, basta a password do link (sem código de instância), e fica acessível sempre que o hub estiver a correr. O resto é como na linha seguinte.
- **Ecrã pelo controller-server:** com `--screen`, a password do link fica também na pasta do servidor (só administradores), e o ecrã fica acessível à instância mesmo com o COMPILOT fechado. A opção do COMPILOT não o desliga: desliga-se com `-NoScreen`.
- **Início de sessão à distância:** com `--screen-login`, quem tiver a password do link e o código da instância chega ao ecrã de início de sessão da máquina, como se estivesse sentado à frente dela, e pode tentar passwords (contam para o bloqueio de conta do Windows). Ligue-o só onde for preciso.
- **Ecrã da máquina:** com a opção ligada, quem tem a password do link e o código da instância vê o ecrã dessa máquina e mexe-lhe o rato e o teclado, com tudo o que a sessão do Windows aberta lá permite. Está desligada por omissão, cada máquina decide por si, não há aviso no ecrã dela enquanto alguém vê (o hub regista quem começou e quem parou), e o que se escreve não fica em registo nenhum. Não a ligue numa máquina que não é sua.
- **Links de coworking:** um link com acesso completo vale tanto como o COMPILOT dessa máquina (ficheiros e comandos), para quem tiver o link e a password; envie-os por caminhos diferentes. O relay não vê a conversa nem o segredo, mas é ele que serve a página: quem o controlasse podia servir uma alterada que apanhasse a password. Use-o só num relay seu.
- **Auditoria:** o log regista cada sessão, cada comando, o código de saída, a duração e as falhas de autenticação.

## Protocolo

Depois do handshake, cada mensagem é JSON cifrado, partido em registos de até 64 KiB com prefixo de tamanho de 2 bytes. O cliente envia um `Request` e espera pelo `Response` antes de enviar o seguinte. A mesma ligação pode transportar vários pedidos. Ver [internal/protocol/protocol.go](internal/protocol/protocol.go).

## Desenvolvimento

```bash
go vet ./...
go test ./...
```

Os testes cobrem o canal cifrado, a execução de comandos em PowerShell e bash, timeouts, truncagem, bloqueio por password errada, lista de IPs, clientes em paralelo e a ausência de texto em claro no tráfego.
