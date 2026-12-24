# App móvel do COMPILOT (Flutter): desenho

O COMPILOT para telemóvel e tablet, a falar com o **mesmo hub** e a reaproveitar
o backend Go (cifra, link, métodos). Como compilar e correr: [README.md](README.md).

## Decisões

- **Novo cliente, mesmo backend.** O Flutter substitui só a interface Electron.
  O hub, o relay e o orquestrador ficam como estão.
- **O núcleo Go corre dentro da app.** A ligação ao hub é um canal cifrado
  (Noise, chave por Argon2id, em `internal/secure`). Em vez de reescrever essa
  cifra em Dart, a app carrega o próprio `agent.Server` como biblioteca nativa.
  Ele abre um WebSocket em `127.0.0.1` e o Flutter fala com ele tal como o
  renderer Electron fala com o `controller-agent`.
- **Uma só base de código para telemóvel e tablet.** Abaixo de 720 px: barra em
  baixo e ecrãs empilhados. Acima: calha à esquerda, lista e conversa lado a lado.
- **Estado com `ChangeNotifier`**, sem bibliotecas de estado. `Rpc` e
  `CoreSession` são as duas interfaces que os testes trocam por um hub simulado.

## Arquitetura

```
Flutter (Dart)                        núcleo Go (nativo, na mesma app)        hub
┌──────────────────────┐  ws JSON    ┌──────────────────────────────┐  Noise  ┌──────┐
│ ui/      ecrãs       │ ─127.0.0.1─►│ agent.Server                 │ ─relay─►│ hub  │
│ state/   estado      │   /ui?token │   WebSocket local + link ao  │ ou LAN  │      │
│ api/     métodos     │             │   hub (internal/agent)       │         │      │
│ core/    AgentClient │             └──────────────────────────────┘         └──────┘
└──────────────────────┘
        │ dart:ffi (CoreStart / CoreStop), um núcleo por hub
        ▼
  libcontrollermobile (cmd/controller-mobile → internal/mobilecore)
```

Protocolo do WebSocket local, igual ao do Electron (`app/src/renderer/agent.ts`):

- Pedido: `{id, method, params}`
- Resposta: `{id, chunk}*` e depois `{id, result|error, done:true}`
- Evento: `{event, data}` (na prática só `link.status`)

O hub não empurra eventos. Tudo o que chega «sozinho» são pedaços de chamadas
que ficam abertas: `chat.send`, `chat.attach`, `remote.watch`, `cowork.watch`,
`machine.watch`.

## Máquinas: continuar «a partir do» computador

Uma conversa nascida num computador precisa dos ficheiros dele. A app não os
tem, por isso pede ao hub que o pedido corra com as ferramentas dessa máquina:

```
app ── chat.send {machine: id, machine_write} ──► hub
                                                  hub ── machine.grant ──► agent do PC   (bilhete para este pedido)
                                                  hub ── tool.list / tool.invoke ──► agent do PC
app ◄── 1.º evento: machine {state: online|offline|denied, write} ── hub
```

- **A máquina identifica-se** no `hub.hello` (`id`, nome, `desktop`/`mobile`,
  o que partilha). A app também: aparece em «Outros dispositivos».
- **A conversa guarda a máquina** onde nasceu (`Session.machine`). `hub` é a
  conversa só do hub. As conversas antigas, sem máquina, são da única máquina
  da instância; havendo mais do que uma, ficam em «Hub» até um computador as usar.
- **Quem decide é o computador**: sem partilha, o bilhete é recusado; com «só
  leitura», o pedido não leva `write_file`, `edit_file` nem `run_command`. A
  app só pede escrita no modo Bypass.
- **Offline não bloqueia**: o pedido corre sem ferramentas e o modelo é avisado
  no prompt, para não inventar o que não pode ver.
- **Instâncias**: a lista traz também as máquinas de outras instâncias do mesmo
  hub que aceitaram ser vistas. Escolher uma reabre o núcleo com a instância
  dela (a moldura da app fica; só a lista recomeça).

### Ficheiros que já não existem

`session.files` é o diário do que as ferramentas escreveram: um ficheiro que um
comando apagou continua lá. Com `exists: true`, o hub marca com `gone` os que
faltam (`internal/hub/fileexists.go`):

```
ficheiro do hub:          os.Lstat
ficheiro de uma máquina:  transfer.read com offset = MaxTransfer (nunca traz bytes)
                          «does not exist» → gone; outro erro → por saber
```

- **Sem mudar o COMPILOT**: o `transfer.read` já existe e falha com «does not
  exist» antes de ver as pastas autorizadas. O `transfer.stat` não serve: lê o
  ficheiro inteiro para o SHA-256.
- **Só com a folha aberta** (`Chat.filesOpen`): o cabeçalho relê a lista a cada
  5 s com um pedido a correr, e não deve pôr o hub a perguntar às máquinas.
- **Barato**: um bilhete por máquina antes de começar, 6 perguntas em
  paralelo, no máximo 300 ficheiros e 8 s; as respostas ficam 20 s em memória
  (a folha relê de 3 em 3 s com um pedido a correr).
- Na app, `ConversationFile.state` é `deleted` para os que faltam: contam como
  apagados, vêm riscados, e «Esconder apagados» (`hideGoneFiles`) tira-os.
  `ConversationFile.temporary` separa os das pastas de temporários num grupo
  fechado.

### Ver um ficheiro da conversa

A lista de ficheiros de uma conversa (`session.files`) só traz caminhos. Para
ver o conteúdo, a app pede-o ao hub, um bloco de cada vez:

```
app ── session.file {session, path, machine, host, offset} ──► hub
        ficheiro do hub:          lido no hub
        ficheiro de uma máquina:  hub ── machine.grant (leitura) + tool.invoke transfer.read ──► agent do PC
app ◄── {kind: text|binary|missing, data, eof, encoding, max, from} ── hub
```

- **O caminho não é escolhido por quem pede**: o hub só lê o que está no
  registo de ficheiros dessa conversa (caminho, máquina e nome na rede iguais).
- **Quem decide é o computador**, como nos pedidos: o bilhete é o mesmo
  `machine.grant`, só de leitura, e fica limitado à pasta do projeto. Por isso
  o COMPILOT das máquinas não mudou.
- **Um bilhete por máquina e projeto, não por bloco**: o agent só mantém 64
  bilhetes dados a outros dispositivos e deita fora os mais antigos; um por
  bloco lido acabava com o de um pedido a correr. O hub guarda o bilhete
  enquanto a ligação da máquina durar e pede outro se ele deixar de valer.
- **Só para ver**: blocos de 256 KB (o tamanho que as cópias já usam, por causa
  do ping da ligação), até 4 MB. Um byte nulo no primeiro bloco = binário, e o
  conteúdo não segue. A codificação decide-se na app: UTF-8 se for válido,
  senão um byte por letra; o hub só avisa da marca de UTF-16.
- Hubs que o sabem fazer anunciam `files.read`.
- **Abrir noutra app** (`files.raw`): o mesmo `session.file` com `raw: true`
  dá os bytes como estão (`kind: raw`, até 100 MiB), com as mesmas regras de
  quem pode ler o quê. A app junta os blocos num ficheiro da cache
  (`lib/api/file_fetch.dart`) e o Android abre-o por um `FileProvider`
  (`ACTION_VIEW`; sem app para o tipo, `ACTION_SEND`). O canal nativo é
  `compilot/device` (`lib/core/device.dart`, `MainActivity.kt`).

### Ficheiros que um comando criou

O que um script grava (`run_command`) não entra sozinho na lista: o hub só vê o
comando. O modelo põe-no lá com `share_file {path, action}`, que o hub executa
com o `transfer.stat` das cópias (o COMPILOT das máquinas não mudou). `action`
é `created`, `modified` ou `shared`; este último aparece como «partilhado», com
o filtro «Partilhados», e não muda um ficheiro que já estava como criado ou
alterado.

### Imagens na conversa

O modelo mostra uma imagem com as ferramentas `show_image` e `screenshot` da
máquina; o hub guarda-a e avisa a conversa:

```
hub ── {"type":"compilot_image","image":{id,name,media_type,size,width,height,time,host}} ──► app
app ── image.get {id, offset} ──► hub ──► {id, offset, size, data, eof}   (blocos de 256 KiB)
app ── session.history ──► mensagens com "images" (as mostradas antes de cada resposta)
```

- **As que o Codex gera** (`image_gen`) ficam no hub, em
  `CODEX_HOME/generated_images/<conversa>/`, sem evento: o hub vai lá buscá-las
  durante o pedido e no fim, e manda o mesmo `compilot_image`. A app não mudou.
- **O evento só traz a ficha**, nunca os bytes: a conversa não pesa mais por
  ter imagens, e um pedido retomado repete os eventos sem repetir downloads.
  `ChatModel` junta um `ImagePart` à resposta em curso, uma vez por id.
- **O espaço fica reservado** pelas dimensões da ficha (`ImageTile`), para a
  lista não saltar quando os bytes chegam.
- **Os bytes ficam em memória** (`ChatImages`, `lib/api/image_fetch.dart`): um
  download por imagem mesmo com vários pedidos ao mesmo tempo, 64 MiB no total
  (as mais antigas saem), e um erro não fica guardado, para «Tentar outra vez».
- **Ecrã inteiro** (`ImagePage`): `InteractiveViewer` até 8×; «Abrir noutra
  app» escreve os bytes num ficheiro da cache e usa o mesmo canal
  `compilot/device` dos ficheiros.
- O id traz a instância de quem a guardou; o hub recusa ids de outra instância.
- Hubs que o sabem fazer anunciam `images`.

### O ecrã da máquina

Ver o ecrã de uma máquina e mexer-lhe o rato e o teclado, para o que precisa
de uma pessoa. O hub só passa os pedidos; quem decide é a máquina.

```
app ── screen.start {machine} ──► hub ──► máquina ──► {session, screen_w, screen_h}
app ── screen.frame {session, have, side, quality, wait_ms} ──► {changed, sum, data (JPEG)}
app ── screen.input {session, events} ──► rato e teclado (SendInput)
app ── screen.stop  {session}
```

- **Uma imagem de cada vez, e só quando muda.** A app manda o resumo da que já
  tem (`have`); a máquina captura, compara e espera até 2 s por uma mudança.
  O pedido seguinte só sai quando este chega: é isso que regula o ritmo numa
  rede lenta, sem filas nem imagens atrasadas. Enquanto a app pede imagens, a
  sessão está viva; calada 30 s, a máquina acaba-a.
- **As contas ficam fora da interface** (`lib/ui/screen/screen_view.dart`):
  `ScreenView` encaixa a imagem na área, com zoom e deslocamento locais, e dá
  o ponto do ecrã (0..1) debaixo de um dedo; `ScreenInputQueue` junta
  movimentos seguidos e soma a roda, para a rede lenta não acumular eventos;
  `WheelMeter` dá dentes inteiros (há aplicações que só entendem esses);
  `liveTyping` transforma o que mudou na caixa em teclas; `hardwareKeyEvents`
  decide o que uma tecla física manda.
- **Dedos e rato são caminhos diferentes** (`screen_page.dart`): os dedos
  passam por um `GestureDetector` (toque, dois toques, toque longo, escala);
  o rato físico por um `Listener`, que manda `move`/`down`/`up`/`wheel` tal
  como acontecem. Dois toques esperam 300 ms pelo segundo para mandar um
  `double` de uma vez: dois cliques soltos dependiam da demora da rede.
- **O clique é de onde o dedo pousou**, não de onde o gesto foi reconhecido
  (uns pontos depois): o `Listener` guarda o primeiro ponto.
- **Depois de dois dedos, o que sobra não mexe na máquina**: ao largar um
  dedo depois de aproximar, o outro ainda está no ecrã; só volta a deslocar
  ou a arrastar depois de saírem todos.
- **O que se escreve pode ser uma password**: a caixa não tem correção nem
  sugestões, há um olho para a esconder, e o texto não entra em registo
  nenhum (nem na app, nem no hub, nem na máquina).
- **Em segundo plano a sessão para**; ao voltar recomeça. Um erro (a máquina parou a partilha, a opção foi desligada) fica
  à vista com «Tentar outra vez»: a app não insiste sozinha.
- Do lado da máquina: `internal/screen` (captura GDI com o cursor, plano do
  `SendInput`), `internal/agent/screen.go` (a sessão e os fins; sem aviso no ecrã) e
  `internal/hub/screen.go` (o encaminhamento e as recusas).

### Duas máquinas ao mesmo tempo

Uma ligação é de uma só instância, por isso estar em duas empresas é alternar.
Três coisas tornam isso prático, todas do lado da app menos a última:

```
perfil.places["instância|máquina"] = {projeto, conversa}   ← a moldura grava ao abrir/fechar
selectMachine(m) ──► reopen = conversa guardada ──► a moldura reabre-a quando a lista chega
machine.watch {all} ──► busy por máquina ──► desceu numa que não está à vista ⇒ aviso «Ir»
```

- **Sítio por máquina** (`Profile.places`): enquanto há uma conversa por
  reabrir (`AppState.reopen`), nada se grava, porque o ecrã ainda mostra o que
  era da máquina anterior. Uma conversa ou um projeto que já não existam dão
  uma máquina sem conversa aberta.
- **Máquina anterior** (`Profile.prevMachine`): o botão ⇄ chama o mesmo
  `selectMachine`.
- **`busy`** é o hub que conta (`machineBusy` em `internal/hub/machines.go`):
  os pedidos a correr nas conversas de cada máquina, também as de outras
  instâncias que aceitaram ser vistas. A conta fica na app de uma instância
  para a outra, e é a descida que dá o aviso. Um pedido feito na própria app
  já dá o seu aviso (com o nome da conversa), e esse não se repete.

### Respostas por ver

```
_endTurn (pedido que a app acompanha) ─┐
session.list: corria e já não corre ───┴─► no ecrã, com a app à frente? ─ não ─► perfil.unseen
show(conversa) / a app volta à frente com ela aberta ─────────────────────────► sai de unseen
```

- **Duas listas no perfil** (`Profile.unseen` e `Profile.awaiting`, em
  `chat_store.dart`): as conversas com resposta por ver e as que se viu a
  correr. A segunda é o que deixa dar pela resposta de um pedido de outro
  dispositivo, ou de um que acabou com a app fechada.
- **«Vista» é no ecrã e com a app à frente** (`ChatStore.foreground`, que o
  `main.dart` acerta com o ciclo de vida): um tablet com o ecrã desligado e a
  conversa aberta não viu nada.
- **O ponto sobe** pela conta: `unseenIn(projeto)` para o cabeçalho e a folha
  dos projetos (as conversas da máquina à vista, as mesmas que a lista
  mostra). A conta da calha é a das «Concluídas», que junta todas.
- Um pedido que passa para outro lado (o controlo remoto, outro dispositivo)
  não acabou: só marca quando a lista disser que já não corre.

### A área «Concluídas»

```
endRun / resultado do processo vivo (hub) ─► h.done (24 h, 200, o último de cada conversa) ─► turn.watch
turn.watch ─► DoneStore.onList ─► pedido novo? ─► no ecrã, com a app à frente? ─ não ─► unseen + done
                                                        └─ onDone ─► app atrás: notificação
                                                                     app à frente: som (+ aviso, se for de outra máquina)
cartão: «Continuar…» ─► desta instância: ChatStore.send   │  de outra: chat.send {instance} (detach)
        «Abrir»      ─► desta: _openThere                 │  de outra: places[inst|máquina] + selectMachine
```

- **O hub guarda os pedidos acabados** (`internal/hub/done.go`), só em
  memória: o princípio da resposta (sem markdown nem código) e a pergunta
  com que acaba. O título, o projeto e a máquina vêm do índice na hora de
  enviar. Um cancelado não entra. No controlo remoto conta o `result` do
  processo, e não o fim do `chat.send`: a app que fez o pedido pode ter
  trocado de empresa a meio (a ligação fecha-se e o turno continua no hub).
- **A outra instância só vai para a app móvel que também lá está** (o mesmo
  id de aparelho, apresentado nas duas): o título de uma empresa não chega ao
  computador da outra. A mesma regra deixa `chat.send` com `instance`
  responder a uma conversa que já existe nessa instância.
- **Uma só lista de «por ver»**: `Profile.unseen` já servia as duas
  instâncias (os ids das conversas não se repetem). `Profile.done` guarda o
  último pedido de cada conversa (o cartão, e por onde se sabe que um pedido
  já contou); `Profile.doneSince` evita que, na primeira vez, o que acabou
  antes fique por ver.
- **Os cartões** (`DoneStore.items`): os desta instância com o título da
  lista dela; os de outra com o que o hub disse. Uma conversa desta instância
  que já não está na lista (apagada) não aparece.
- **Notificação**: só com a app atrás (`ChatStore.foreground` falso, ou seja,
  fora de `resumed`); com ela à frente, o som do aparelho e o aviso chegam.
  Uma por conversa (a etiqueta é o id), com o som do canal
  «Pedidos concluídos». Sai quando a conversa é vista (`ChatStore._see`).
  Um pedido que acabou há mais de 5 min (a app esteve fechada) fica só no
  cartão. Tocar nela chama `notice` (ou `takeNotice`, se a app arrancou por
  ela) e a moldura abre a conversa quando já há lista de máquinas.
- **Sem `turn.done`** (hub anterior): os cartões são só os desta instância, a
  notificação de um pedido feito aqui sai do `_onTurnDone`, e o aviso de outra
  máquina é o antigo, pela descida do `busy`.

### A área «Remote»

- Lista `AppState.desktops` (as desta instância primeiro), com o estado e
  «Abrir». `remoteBlocked` diz porque é que uma não se abre.
- **O hub só passa o ecrã dentro da instância da máquina.** Abrir uma de
  outra instância faz primeiro `selectMachine` (a app muda para lá), espera
  que a lista das máquinas chegue pela ligação nova, e limpa `reopen`: quem
  veio abrir o ecrã não quer a conversa que lá estava aberta por cima dele.

### Teclado físico na conversa

- **Uma letra fora da caixa vai para ela.** A conversa regista um tratador
  tardio (`FocusManager.addLateKeyEventHandler`): só é chamado quando nenhum
  widget com foco usou a tecla. Não faz nada com outra página ou janela por
  cima, nem com o foco numa caixa de texto (essa recebe o que se escreve pelo
  teclado do sistema). `typedText` decide o que escreve: o AltGr conta (só o
  Alt da esquerda é atalho, o @ e o € de um teclado português vêm do AltGr).
  `ComposerState.type` escreve no cursor e põe o foco na caixa.
- **Shift+Tab** troca o foco entre a caixa (`Composer.onLeave`) e as
  mensagens (um `Focus` «mensagens» com contorno e a lista das teclas). Lá,
  `scrollTarget` diz para onde rolar a lista de baixo para cima. A lista
  desenha as mensagens à medida e a altura cresce ao chegar ao princípio:
  Home volta lá, frame a frame, até ela parar de crescer.
- Limite: um acento «morto» (´, ~) carregado com o foco fora da caixa não se
  junta à letra seguinte, que já vai pelo teclado do sistema.

### A área «Ajuda»

- O que fica fora da app. Os botões usam o método `settings` do canal
  `compilot/device`: `physicalKeyboard` abre `ACTION_HARD_KEYBOARD_SETTINGS`,
  `keyboard` abre as definições do teclado do ecrã em uso (a
  `settingsActivity` do `InputMethodInfo`); se faltarem, a lista dos
  teclados. Os nomes dos menus no texto são os do tablet (Samsung, português
  do Brasil).

## Rede local primeiro, relay depois

Um perfil em modo **Auto** tem as duas rotas e o núcleo corre-as ao mesmo
tempo (`dialBoth` em `internal/agent`):

```
0 ms      liga direto ao hub
300 ms    ainda sem resposta? abre também o relay
1200 ms   o relay está pronto e a direta não? fica o relay
3 s       prazo da direta
```

A direta ganha sempre que responde a tempo, por isso em casa nada muda; fora
de casa deixam de se perder 3 s em cada tentativa. Uma password recusada na
rede local não é repetida pelo relay, para não contar duas vezes para o
bloqueio do hub. `link.status.route` diz por onde ficou.

## Vários hubs ligados

```
HubSet (state/hubs.dart) ─┬─ AppState «Casa» ─ núcleo 1 ─ hub   ◀── current (AppScope)
                          └─ AppState «Mac»  ─ núcleo 2 ─ hub
```

- **Um `AppState` por hub**, inteiro e vivo mesmo sem estar à vista. As vistas
  continuam a ler um só, pelo `AppScope`: o `HubSet.current`. Só três juntam os de
  todos: as «Concluídas», a folha das máquinas e a área Remote.
- **Um núcleo Go por hub.** `CoreStart` deixou de parar o anterior; `CoreStop`
  recebe o token do que é para parar. `CoreStopAll` corre no arranque, porque o
  Android pode recriar a app sem matar o processo. No registo, que é um só, cada
  linha leva o nome do hub.
- **Trocar de hub recria a navegação** (`navigatorKey` por `AppState`): uma página
  aberta era do hub anterior. A conversa volta pelo `reopen`, como ao trocar de
  máquina.
- **Os avisos passam pelo `HubSet`** (`onDone`, `onTurnDone`, `onMachineDone`), e
  é a moldura à vista que trata dos de todos.
- **`Profile.on`** é a vontade do utilizador, não o estado da ligação: um hub que
  não responde continua «ligado», a tentar. `null` = perfil de antes disto, e aí
  só o último usado se liga sozinho.
- **A primeira ligação** (`keep: false`) mostra o erro e deixa o hub desligado,
  sem tapar os outros.

## Quedas de ligação

```
núcleo: a ligação fecha ─► lost() ─► tentativas 0,5 s · 2 s · 5 s · 10 s · 20 s · 30 s…
        morre sem aviso ─► ping de 20 em 20 s
app:    onResume / a rede mudou (ConnectivityManager) ─► link.check ─► ping de 4 s; a meio das tentativas, antecipa a seguinte
```

Um pedido que a queda apanhou segue um destes caminhos (`chat_store.dart`):

| O que a app sabe | O que faz | Resultado possível |
|---|---|---|
| o `turn` | `chat.attach` | retoma; ou `none` + `last` |
| só a `key` (caiu antes do primeiro evento) | `chat.lookup {key}` | `running` → attach do princípio; `done` → relê; `none` → reenvia com a mesma chave (até 3 vezes) |
| `last`/`state` = `interrupted` (o hub reiniciou) | relê a conversa e põe na fila «Continua de onde ficaste…» | se o pedido original nem chegou ao histórico, reenvia o original |

- **A chave** (`Queued.key`, 24 letras ao acaso) vai em cada `chat.send`; o
  hub recusa uma repetida, por isso reenviar depois de uma queda nunca corre
  o mesmo pedido duas vezes.
- **Continuar sozinho** só para pedidos desta app, nunca numa bifurcação, no
  máximo `maxAutoContinue` (2) seguidas, e desliga-se nas Definições
  (`Settings.autoContinue`).
- **Esperar pela máquina** (`Queued.waitFor`, `_waitMachine`): depois de um
  reinício do hub a app religa em 1 s e os computadores mais tarde. Se o
  pedido interrompido tinha as ferramentas de uma máquina (`chat.via.online`),
  o pedido automático só é enviado quando ela aparece online na lista
  (`machine.watch`), até `machineWait` (2 min); sem isto corria «sem os
  ficheiros dela».
- **O registo do núcleo** fica num anel de 400 linhas do processo
  (`agent.LogRing`, método `link.log`), porque no Android o stderr não se vê.

## Memória: proposta sobre uma nota que mudou

`memory.review.accept` falha com «a nota mudou desde que foi lida» quando a
versão da nota já não é a que a proposta leu. A app relê a nota, mostra a
diferença para a proposta e, se a pessoa aceitar, manda `over: <versão que
viu>` (`Store.AcceptOver`): o hub aceita só se a nota ainda for essa versão,
por isso uma segunda mudança entretanto volta a perguntar em vez de ser
esmagada. Uma proposta de criação nunca usa `over`.

## Ser o segundo cliente da mesma instância

A app liga-se à mesma instância que o computador. Três chamadas do hub foram
feitas para um só cliente, e a app não as pode fazer às cegas:

| Chamada | O que faria ao computador | O que a app faz |
|---|---|---|
| `chat.attach` | Tira-lhe o pedido em curso e aponta as ferramentas da máquina para o telemóvel (que não as tem) | Usa `chat.attach {watch:true}`: só acompanha |
| `cowork.attach` | Fica com os pedidos dos convidados (ganha o último a chamar) | Nunca chama; só `cowork.watch` |
| `remote.set {enabled:true}` numa conversa já ligada | Relança o processo e muda as ferramentas de sítio | Só liga o que está desligado; o resto é `remote.watch` |

O `watch` é novo no hub (`internal/hub/detach.go`) e o hub anuncia-o em
`hub.info` como `features: ["attach.watch"]`. Num hub que ainda não o tem, a
app não se liga ao pedido: pergunta a `session.list` de 3 em 3 s e relê a
conversa quando ele acaba.

Um pedido começado no telemóvel é do telemóvel. Se a ligação cair a meio, a app
volta a ligar-se a ele pelo `turn` e continua de onde ia (`from`).

## O que o núcleo móvel não tem

O núcleo corre sem ferramentas (`tools.New(nil, nil)`), como o `--serve` sem
`--root`. Por isso ficam de fora, e a app não mostra:

- ferramentas do próprio telemóvel (as do computador da conversa usam-se, ver
  «Máquinas»);
- Planos (`orch.*`) e o modo administrador (`admin.*`);
- aplicar no computador o resultado de uma avaliação, e as variáveis de ambiente.

## Peças no repositório

| Caminho | O que é |
|---|---|
| `internal/mobilecore/core.go` | O núcleo em Go puro: `Start(Config)` abre o WebSocket local. Testado no host. |
| `internal/mobilecore/devclaude/` | Um Claude Code de faz-de-conta, para o hub de desenvolvimento. |
| `cmd/controller-mobile/` | A casca cgo: `CoreStart`, `CoreStop`, `CoreStopAll`, `CoreFree`. Só entra com `android`, `ios` ou a etiqueta `corelib`. |
| `scripts/build-mobile-core.ps1` | Compila a biblioteca: `.so` por ABI (NDK) e a DLL do Windows (llvm-mingw). |
| `scripts/mobile-dev-hub.ps1` | Arranca um hub isolado em `127.0.0.1:5611` com o Claude de faz-de-conta; com `-Relay`, também um relay de teste. |
| `internal/hub/machines.go` | As máquinas no hub: presença, lista, bilhetes e as ferramentas de um pedido «a partir de» uma máquina. |
| `internal/agent/machine.go` | O lado do computador: o que partilha e os bilhetes que dá. |
| `internal/screen/` | O ecrã de uma máquina: captura (JPEG, só quando muda) e rato/teclado (`SendInput`). Windows. |
| `internal/agent/screen.go`, `internal/hub/screen.go` | A sessão de ecrã na máquina (opção, fins) e o encaminhamento no hub. |
| `mobile/lib/ui/screen/` | `remote_screen.dart` (a área «Remote»: máquinas, estado, «Abrir»), `screen_page.dart` (a página) e `screen_view.dart` (as contas: encaixe, pontos, fila de eventos). |
| `mobile/lib/ui/chat/chat_keys.dart` | As teclas da conversa: o que rola as mensagens e o que escreve na caixa. |
| `mobile/lib/ui/help/` | `help_screen.dart`: a área «Ajuda» (teclado físico no Android, atalhos). |
| `internal/hub/done.go` | Os pedidos acabados há pouco (`turn.watch`) e a regra da outra instância. |
| `internal/hub/fileexists.go` | Que ficheiros da lista de uma conversa já não existem (`session.files` com `exists`). |
| `mobile/lib/state/done_store.dart`, `mobile/lib/ui/done/` | A área «Concluídas»: os cartões, a resposta pelo cartão e o painel. |
| `mobile/lib/core/` | `native.dart` (FFI), `agent_client.dart` (protocolo), `core_session.dart`. |
| `mobile/lib/api/` | `hub_api.dart` e `memory_api.dart`: os métodos do hub com tipos. |
| `mobile/lib/state/` | `app_state.dart` (ligação, projetos, conversas), `chat_store.dart` (pedidos, fila, retoma), `settings.dart`. |
| `mobile/lib/ui/` | Os ecrãs. `machines.dart` tem a barra, a folha e a linha da máquina. |

## Segredos

- A password do link e o token do relay só ficam no dispositivo se o perfil
  tiver «guardar» ligado, e nesse caso vão para o cofre do sistema
  (`flutter_secure_storage`: Keystore no Android, Keychain no iOS).
- O resto do perfil (endereços, instância) fica nas preferências.
- Do bloqueio da app (`state/app_lock.dart`) guarda-se no cofre um resumo da
  password (PBKDF2-HMAC-SHA256, 100 000 voltas, sal próprio) e as tentativas
  erradas; nas preferências, só que há bloqueio (`lockOn`). Se o cofre falhar,
  a app fica bloqueada em vez de abrir. Tapa o ecrã; não cifra o que a app
  guarda, que já está na pasta privada dela e no cofre.
- O ecrã do bloqueio (`ui/lock/lock_gate.dart`) está no `builder` do
  `MaterialApp`, por cima de todas as páginas e diálogos; a app fica montada
  por baixo, sem foco nem toques. Bloqueada conta como não estar à vista
  (`HubSet.foreground`), por isso nada se dá por visto.
- O WebSocket local só escuta em `127.0.0.1` e pede um token aleatório por arranque.

## Por fazer

- **iOS**: falta compilar o núcleo como `.a` e ligá-lo no Xcode (precisa de um Mac).
- **Avisos com a app fechada**: o sistema suspende a app em segundo plano; para
  avisar do fim de um pedido nesse caso (na máquina à vista ou noutra) é
  preciso um serviço em primeiro plano ou *push* a partir do hub.
- **Ver imagens e diferenças**: um ficheiro alterado abre-se como texto; não
  há realce de sintaxe, nem imagens, nem o que mudou em relação a antes.
- **Artefactos como página**: a app mostra os ficheiros da cópia; correr a
  página sem rede, como na secretária, pede uma WebView isolada.
