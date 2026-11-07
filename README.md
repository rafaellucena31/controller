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
- **Auditoria:** o log regista cada sessão, cada comando, o código de saída, a duração e as falhas de autenticação.

## Protocolo

Depois do handshake, cada mensagem é JSON cifrado, partido em registos de até 64 KiB com prefixo de tamanho de 2 bytes. O cliente envia um `Request` e espera pelo `Response` antes de enviar o seguinte. A mesma ligação pode transportar vários pedidos. Ver [internal/protocol/protocol.go](internal/protocol/protocol.go).

## Desenvolvimento

```bash
go vet ./...
go test ./...
```

Os testes cobrem o canal cifrado, a execução de comandos em PowerShell e bash, timeouts, truncagem, bloqueio por password errada, lista de IPs, clientes em paralelo e a ausência de texto em claro no tráfego.
