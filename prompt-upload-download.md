# Prompt: `upload_file` e `download_file` nas ferramentas remotas

Copia tudo o que está abaixo da linha para o Claude Code, aberto em `C:\git\controller`.

---

Trabalhas no projeto `controller` (Go 1.27, hub e agent do COMPILOT), ramo `compilot-instancias`. Responde em português de Portugal. Quero duas ferramentas novas no servidor MCP `remote`, para copiar ficheiros de qualquer tipo entre a máquina do hub e a máquina onde corre o COMPILOT:

- `mcp__remote__upload_file`: do hub para a máquina remota.
- `mcp__remote__download_file`: da máquina remota para o hub.

## Porquê

As ferramentas atuais só tratam texto, e as instruções dadas ao modelo dizem que as duas máquinas não partilham ficheiros sem dizer como copiar um. Na prática, um agente teve de recriar um Excel à mão na máquina remota. O `--get`/`--put` do `controller-client` não serve para isto: corre como SYSTEM e precisa da password do `controller-server`.

## Estado de partida

Nada disto está implementado; só houve leitura do código (commit `e82ed3f`), e nesse commit `go test ./...` passa todo. O desenho abaixo é uma proposta: confirma-o no código antes de o seguir e diz-me se encontrares razão para mudar.

## Regras

- Não instales nem reinicies o hub, o agent ou a app, e não faças commit nem push, sem eu pedir. Os pedidos do COMPILOT em curso dependem do hub que está a correr.
- Nunca abras nem mostres `controller.txt`, `controller-103.txt`, `link-password.txt` nem `relay-token`.
- Commits sem `Co-Authored-By` e sem menções a IA na mensagem. Segue o estilo dos comentários e dos commits que já existem (português).

## Como funciona hoje

- `internal/tools/tools.go`: `Set` (as ferramentas do agent), `List()` e `Invoke()`. `Set.Write` liga a escrita; `Roots`, `Unrestricted` e `ReadAnywhere` limitam os caminhos.
- `internal/tools/write.go`: `resolve` valida caminhos de leitura, `resolveNew` os de escrita (segue ligações simbólicas e recusa `.git` e `.controller`).
- `internal/agent/agent.go`, `registerTools`: responde a `tool.list` e `tool.invoke`. O bilhete (`scope`) decide o que o pedido pode. Regista no log os primeiros 200 caracteres dos argumentos.
- `internal/hub/mcp.go`: `handle` recebe `tools/call` e `mcpSession.invoke` reencaminha para o agent. `mcpArgs` monta a lista de ferramentas e as instruções do sistema.
- `internal/hub/hub.go`: `agentTools` pede a lista ao agent e `turnArgs` prepara o turno (`LocalTools`, `Artifacts`, modo de permissões).
- `internal/hub/codexchat.go` e `codex.go`: o Codex usa as mesmas ferramentas remotas e tem instruções próprias (`codexInstructions`).
- `internal/hub/live.go`: no controlo remoto, `remoteSet` compara a lista de nomes com `lv.names` para decidir se relança o processo. Se filtrares ferramentas, filtra também aí, senão relança sempre.

## Desenho proposto

**Ferramentas.** Argumentos de ambas: `hub_path`, `remote_path` e `overwrite` (por omissão `false`). As descrições têm de dizer claramente o sentido da cópia. O resultado traz os dois caminhos, o tamanho e o SHA-256.

**Quem anuncia.** O agent inclui-as em `List()`: `download_file` sempre, `upload_file` só com `Write`. Assim um hub novo com um agent antigo não as oferece. Se um hub antigo reencaminhar a chamada para um agent novo, este responde com um erro a dizer que é preciso atualizar o hub.

**Quem executa.** O hub interceta as duas chamadas (não as reencaminha) e copia em blocos, por chamadas internas a `tool.invoke` que não aparecem em `List()`:

- `transfer.stat`: caminho real, tamanho e SHA-256.
- `transfer.read`: um bloco a partir de um offset.
- `transfer.begin`: valida o destino e cria um ficheiro temporário na mesma pasta.
- `transfer.write`: escreve um bloco num offset.
- `transfer.commit`: confirma tamanho e SHA-256 e só então muda o nome para o destino.
- `transfer.abort`: apaga o temporário.

Para não duplicar código, o lado do hub pode ser também um `tools.Set`, com a mesma função de cópia nos dois sentidos. As operações devem ser sem estado (o temporário identifica-se pelo destino e por um id validado), porque quando o COMPILOT volta a ligar-se há um bilhete e um `Set` novos.

**Limites.** Blocos de cerca de 1 MB e máximo de 100 MB por ficheiro, em constantes. Aceitar ficheiros vazios.

## Segurança

- **Acesso ao hub.** É o ponto mais sensível: `hub_path` dá acesso a ficheiros da máquina do hub. Só pode ser livre quando o turno já tem esse acesso, ou seja, `LocalTools` ligado e modo `bypassPermissions` (a mesma condição de `codexOpen`). Com apenas `--artifacts`, fica limitado à pasta de artefactos do projeto. Em qualquer outro caso, o hub tira as duas ferramentas da lista e recusa a chamada.
- **Permissões na máquina remota.** Decide o agent, pelo bilhete: sem `Write` não há upload nem nenhuma operação interna de escrita, mesmo que o hub as peça. Vale o mesmo `resolve`/`resolveNew` das outras ferramentas, incluindo nos planos, em que a escrita fica na worktree.
- **Substituir.** Sem `overwrite`, um destino existente dá erro e fica intacto. Uma cópia falhada ou cancelada nunca deixa o destino a meio.
- **Log.** O conteúdo dos blocos não pode ir para o log do agent.

## Queda da ligação

Nos pedidos com `detach`, `mcpSession.invoke` espera pelo COMPILOT e devolve `toolDropped` quando a chamada caiu a meio. Ler e escrever um bloco num offset pode repetir-se sem risco, por isso a cópia deve continuar de onde ia. O `commit` não se repete às cegas: confirma com `transfer.stat` se o destino já tem o SHA-256 certo. No fim ou em caso de erro, apaga o temporário, e limpa os temporários antigos do mesmo destino.

## Instruções ao modelo

Em `mcpArgs` (três sítios: geral, artefactos e ferramentas locais) e em `codexInstructions`, quando as ferramentas existirem, diz que as duas máquinas não partilham ficheiros, que se copiam com `upload_file` e `download_file`, e que nunca se reescreve nem recria o conteúdo de um ficheiro para o mover.

## Testes

Segue o estilo de `internal/tools/write_test.go`, `internal/hub/mcp_test.go` e `internal/hub/detach_test.go` (tem um agent falso em `agentLink`). Cobre pelo menos:

1. Ida e volta de um binário maior do que um bloco, e de um ficheiro vazio, com SHA-256 igual.
2. Destino existente sem e com `overwrite`.
3. Caminhos fora das pastas autorizadas, `.git` e `.controller`, nos dois lados.
4. Pedido só de leitura: sem `upload_file`, e as operações internas de escrita recusadas.
5. Turno sem acesso ao hub: ferramentas fora da lista e chamada recusada. Só com artefactos: limitado a essa pasta.
6. SHA-256 errado no `commit`, e ficheiro acima do limite: o destino não muda e não fica temporário.
7. Queda da ligação a meio, com retoma.
8. Agent antigo, sem as ferramentas: o hub não as oferece.
9. O log do agent não contém o conteúdo.

No fim corre `gofmt`, `go vet ./...` e `go test ./...`, e atualiza o `README.md` nas secções de segurança do hub, do agent e «Escrita».

## Entrega

Mostra-me o resumo das alterações e o resultado dos testes. Depois diz-me os passos para instalar o hub nesta máquina e o `controller-agent.exe` na máquina do COMPILOT, e por que ordem, e espera pelo meu OK. Depois de instalado, o teste final é copiar um `.xlsx` nos dois sentidos e comparar o SHA-256.
