# COMPILOT móvel (Flutter)

O COMPILOT no telemóvel e no tablet. Fala com o mesmo hub da app de secretária
e reaproveita o núcleo Go por FFI. O porquê das escolhas está no
[DESIGN.md](DESIGN.md).

```
Flutter (Dart)  ──ws local──►  núcleo Go (dentro da app)  ──Noise──►  relay / LAN  ──►  hub
```

## O que faz

| Módulo | O que tem |
|---|---|
| Ligação | Vários perfis; modo **Auto** (tenta o hub na rede local e, se não o alcançar, vai pelo relay), só rede local ou só relay; password só no cofre do sistema e só se pedires; religar sozinha, e os pedidos apanhados por uma queda continuam sozinhos |
| Máquinas | Os computadores ligados ao hub, com nome e estado; as conversas aparecem separadas por máquina; os pedidos usam os ficheiros dela enquanto estiver online |
| Conversas | Projetos, conversas, resposta a transmitir, ferramentas e agentes, anexos, fila, mensagens a meio do pedido, parar, bifurcar |
| Ficheiros | Os ficheiros que a conversa criou, alterou ou apagou, com filtro, e os que o modelo pôs na lista com `share_file` (o que um script baixou ou gerou, ou um que se quer só abrir: «partilhado»); os que entretanto deixaram de existir vêm riscados como apagados (há um filtro para os esconder) e os das pastas de temporários ficam num grupo fechado; tocar num abre o conteúdo, lido pelo hub na máquina onde ele está; um PDF ou um Excel abrem-se noutra app |
| Opções | Modo (bypass, só leitura, plan), motor (Claude ou Codex), modelo e esforço |
| Uso | Limites das contas e tamanho da conversa |
| Controlo remoto | Ligar e desligar (com as ferramentas da máquina da conversa), abrir no claude.ai, acompanhar o que lá se escreve |
| Memória | Por rever, notas, diário, pesquisa, grafo, lixo, memória externa, automática, pelo relay |
| Coworking | Criar e revogar links, ver quem está ligado |
| Artefactos | `/copia <link>`: ver os ficheiros da cópia guardada no hub |

O que **não** faz, e fica na app de secretária: Planos, o modo administrador, e
aplicar no computador o resultado de uma avaliação. O telemóvel não tem
ferramentas próprias: o modelo lê ficheiros e corre comandos no computador da
conversa, se ele estiver ligado ao hub.

## Máquinas

```
┌ ● ALS EUPTFWW069  online        Máquinas ▾ ┐   a barra por cima das conversas
│ GEL ▾                                       │
│ [ALS] Corrigir o build                      │   só as conversas desta máquina
└─────────────────────────────────────────────┘
```

- Cada computador com o COMPILOT aparece com o nome escolhido nas Definições
  dele (por omissão, o prefixo das conversas mais o nome na rede).
- Escolher uma máquina mostra os projetos e as conversas dela. Se for de outra
  instância do mesmo hub, a app volta a ligar com a instância dela.
- **Hub** são as conversas que não são de máquina nenhuma: correm só no hub.
  Um projeto novo criado aí fica no hub, sem ficheiros de um computador.
- Na conversa, a linha por baixo do título diz a máquina e o estado:

| Estado | O que acontece a um pedido |
|---|---|
| online | usa os ficheiros da máquina, como se fosse escrito lá |
| online · só leitura | lê, mas não altera ficheiros nem corre comandos |
| online · não aceita pedidos daqui | corre sem os ficheiros dela |
| offline | corre na mesma, sem os ficheiros dela; o modelo é avisado |

O que a máquina aceita escolhe-se nela: Definições → Conversas → «Esta
máquina» (nada, só leitura, ou leitura e escrita). A omissão é só leitura.

### Imagens na conversa

Pede-se ao modelo («tira um print do ecrã», «mostra-me o diagrama.png») e a
imagem aparece dentro da resposta:

```
modelo ── screenshot / show_image ──► máquina da conversa ──► hub ──► app (a imagem na resposta)
```

- A captura do ecrã é da **máquina da conversa** (o PC com o COMPILOT), não do
  telemóvel. Só há capturas em pedidos com escrita, e a máquina tem de aceitar
  «leitura e escrita» de outros dispositivos; mostrar um ficheiro de imagem
  basta «só leitura».
- Tocar na imagem abre-a em ecrã inteiro, com zoom por gestos; o ícone do
  cabeçalho abre-a noutra app (galeria, partilha).
- As imagens ficam no hub com a conversa: voltam a aparecer ao reabri-la, e
  saem quando a conversa é apagada. Precisa de um hub com `images` e do
  COMPILOT da máquina atualizado.

### Ver e controlar o ecrã da máquina

Para destravar o que precisa de ti sem saíres da app: uma autenticação no
browser da máquina, um diálogo à espera, um instalador parado.

```
app (toques, teclado, rato) ──► hub ──► máquina: mexe o rato e o teclado
app (imagem do ecrã)        ◄── hub ◄── máquina: captura o ecrã quando muda
```

- Entra-se por **«Remote»**, na calha (ou na barra de baixo), logo a seguir a
  «Coworking»: lista as máquinas do hub, diz se cada uma está online ou
  offline, e tem o botão «Abrir». Uma máquina que não se pode abrir diz
  porquê (desligada, ou sem a opção: Definições do COMPILOT dela → Conversas
  → «Esta máquina» → «Deixar ver e controlar o ecrã…», desligado por
  omissão). Abrir uma máquina de outra instância leva a app para lá.
- Também se entra pelo ícone do monitor na linha da máquina, no cabeçalho da
  conversa, ou na folha «Máquinas» (só nas desta instância).
- **A máquina do próprio hub** também aparece, com «pelo hub», se ele correr com
  `--screen`: não precisa do COMPILOT aberto. Se ela tiver os dois, há uma só
  linha e abre-se sempre pelo hub.
- **Com o COMPILOT fechado** o ecrã abre-se na mesma se o controller-server
  dessa máquina correr com `--screen`: a linha diz «pelo servidor».
- A máquina não mostra aviso nenhum enquanto durar. Sair da página (ou
  mandar a app para segundo plano) acaba a sessão.
- **Dedos**: toque = clique; dois toques = duplo clique; toque longo = botão
  direito; arrastar = deslocar a página (roda); com a mão ✋ ligada, arrastar
  é arrastar com o botão do rato (mover uma janela, selecionar texto); dois
  dedos aproximam e movem a vista, sem mexer na máquina (o dedo que fica
  no ecrã ao largar o outro também não).
- **Teclado do ecrã** (ícone do teclado): com «Ao vivo» cada letra segue
  logo, apagar apaga lá, e o «enviar» do teclado é o Enter; sem «Ao vivo»
  escreve-se a linha e manda-se com «Enviar» ou «Enviar + Enter». Há as
  teclas que o tablet não tem (Esc, Tab, setas, F5…) e Ctrl, Alt, Shift e
  Win, que ficam seguradas até à tecla seguinte: Ctrl e depois «v» cola. O
  olho esconde o que se escreve (passwords).
- **Rato e teclado físicos** ligados ao tablet funcionam diretamente: o rato
  mexe, carrega, larga e roda; o teclado escreve e faz atalhos (Ctrl+C,
  Shift+Tab), com o painel do teclado fechado.
- «Mais nitidez» (no menu) pede a imagem maior e com mais qualidade: melhor
  para ler texto pequeno, mais lento pelo relay.
- A página usa sempre o **ecrã inteiro**: sem barras do sistema e, no
  Samsung DeX, sem a barra de título da janela. Voltam ao fechar a página.
- Limites: só máquinas Windows, só o ecrã principal; o ecrã de bloqueio do
  Windows e as janelas de administrador não se deixam controlar. Precisa de
  um hub com `screen` e do COMPILOT da máquina atualizado.

### Tablet com teclado físico e Samsung DeX

A área **Ajuda** (na calha, abaixo de Definições) explica o que se acerta no
Android, com botões que abrem o ecrã certo:

- **Acentos, ? e ~ trocados**: o Android escolhe o esquema do teclado físico
  pela língua do Teclado Samsung, e em «Português (BR)» fica o «Brasileiro».
  Escolhe-se «Português» em Configurações → Gerenciamento geral → Teclado
  físico → o teclado → a língua.
- **A barra em baixo ao escrever** é do Teclado Samsung: desliga-se nas
  definições dele, «Estilo e formato» → «Exibir barra de ferramentas com
  teclado físico».

Em **Definições → Aparência**:

- **Ecrã inteiro** esconde as barras do sistema e, no DeX, a barra de título
  da janela (branca com o tema claro do tablet). Voltam por instantes ao
  deslizar do topo, ou com o rato lá em cima.
- **Sugestões do teclado**: desligadas, a caixa das mensagens pede ao teclado
  que não sugira nem corrija. Sozinhas não tiram a barra de baixo: no lugar
  das sugestões o Teclado Samsung mostra a barra de ferramentas (ver Ajuda).

Na conversa, com o teclado físico:

- Enter envia; Shift+Enter muda de linha.
- Uma letra carregada com o foco fora da caixa (depois de clicar numa
  mensagem ou num botão) vai para a caixa e fica lá escrita.
- **Shift+Tab** passa o foco da caixa para as mensagens (ficam com um
  contorno e, durante 2 s, a lista das teclas): ↑ ↓ rolam um pouco, PgUp e PgDn uma
  página, Home e End vão ao princípio e ao fim. Shift+Tab volta à caixa.
- O Teclado Samsung devolve à caixa o texto que acabou de seguir com o Enter
  (a palavra que estava «em composição», sublinhada); a app apaga esse
  regresso durante um segundo e meio depois de enviar.

### Ficheiros que já não existem e temporários

A lista é o diário do que as ferramentas escreveram. Um ficheiro apagado depois
por um comando (um `rm`, um build que refaz a pasta) continuava lá como
«criado». Com a folha aberta, a app pede a lista com `exists` e o hub pergunta
onde cada ficheiro está se ainda existe, sem ler o conteúdo:

```
Todos (6)  Criados (2)  Alterados (1)  Apagados (3)  [Esconder apagados]
InvoiceList.vue     alterado
~~Legacy.vue~~      apagado      ← criado pela conversa, já não existe
▸ Temporários (2)                ← AppData\Local\Temp, Windows\Temp, /tmp…
```

- «Esconder apagados» fica guardado; «Apagados» mostra-os na mesma.
- Uma máquina desligada, ou que não aceita outros dispositivos, fica por
  saber: os ficheiros dela aparecem como estavam.
- Precisa do hub novo; com um anterior, nada muda.

### Ver o conteúdo de um ficheiro

Na lista «Ficheiros» de uma conversa, tocar num ficheiro abre-o:

```
app ── session.file ──► hub ── lê aqui (ficheiro do hub)
                            └─ ou pede à máquina da conversa (COMPILOT ligado ao hub)
```

- O ficheiro não está no telemóvel: é lido **na altura**, onde está. A máquina
  tem de estar online e de aceitar pedidos de outros dispositivos (basta «só
  leitura»); offline, a app diz que não o consegue ler.
- Só se abrem os ficheiros que estão na lista dessa conversa, e só para ver.
- Texto com números de linha, com ou sem quebra de linhas; «Copiar o conteúdo»
  e «Copiar o caminho». Vem aos blocos de 256 KB («Carregar mais»), até 4 MB.
- O que não é texto (imagens, Excel, zip) não se mostra. UTF-8, UTF-16 com
  marca e Windows-1252 leem-se bem.
- **Abrir noutra app** (o ícone no cabeçalho, e o botão quando o ficheiro não
  é de texto): a app descarrega o ficheiro inteiro (até 100 MB) para a sua
  pasta temporária e entrega-o ao Android, que o abre na app que tiveres para
  esse tipo (PDF, Excel, imagem…); sem nenhuma, aparece a folha de partilha.
  Só fica guardado o último ficheiro aberto. Precisa de um hub com `files.raw`.
- Precisa de um hub que o saiba fazer (`files.read`); com um anterior, tocar
  copia o caminho, como antes. O COMPILOT das máquinas não precisa de mudar.

### Bloquear a app com password

Em **Definições → Bloqueio** define-se uma password só desta app. Não é a do
COMPILOT do computador nem a do link, e não sai do aparelho.

```
abrir a app · N minutos sem uso · «Bloquear» · Ctrl+L ──► só a caixa da password
```

- Com password, a app **abre sempre bloqueada**. Também se bloqueia sozinha:
  depois de 1, 5 (por omissão), 15, 30 ou 60 minutos sem se lhe mexer, logo
  que se sai dela, ou só ao abrir.
- À mão: **Bloquear** na calha (tablet), «Bloquear agora» nas Definições, ou
  Ctrl+L num teclado físico (menos no ecrã de uma máquina, onde vai para ela).
- Bloquear não para nada: os hubs continuam ligados, os pedidos seguem, e ao
  desbloquear está tudo onde estava, com o texto a meio.
- Bloqueada, o que acaba fica por ver, e a notificação diz só «Um pedido
  acabou.». Uma notificação que já lá estava antes de bloquear não muda.
- Com password, a lista das apps recentes não mostra o conteúdo da app
  (Android 13 ou mais recente).
- Cinco passwords erradas obrigam a esperar 30 s, e o dobro a cada nova, até
  1 h. Fechar a app não recomeça a conta.
- **Password esquecida**: não se recupera. Nas definições do Android, limpar os
  dados da app põe-na como nova, e é preciso voltar a escrever as ligações.

### Vários hubs ao mesmo tempo

Em **Definições → Ligação** estão os hubs guardados, cada um com um interruptor.
Podem ficar vários ligados; ligar ou desligar um não mexe nos outros.

```
app ─┬─ Casa   ligado, à vista    ← conversas, memória e coworking que se veem
     ├─ Mac    ligado             ← os pedidos seguem, e os que acabam avisam
     └─ Teste  desligado
```

- **Trocar de hub:** na barra das máquinas (por cima da lista de conversas), que
  mostra as máquinas de todos os hubs ligados, ou tocando no hub nas Definições.
  O botão ⇄ volta ao hub anterior, à conversa que lá estava aberta.
- **De todos ao mesmo tempo:** as «Concluídas» (a conta, os cartões e as respostas
  pelo cartão), as notificações e a área Remote. Memória, coworking e uso das
  contas são do hub à vista.
- **Ao abrir a app** voltam a ligar-se os que ficaram ligados e têm a password
  guardada. O que se desligou à mão fica desligado.
- Desligar um hub com pedidos a correr pede confirmação: eles continuam no hub.

### Quando a ligação cai

```
rede muda / app volta a primeiro plano ──► link.check (ping de 4 s) ──► caiu? religa já
religar: rede local e relay ao mesmo tempo; tentativas a 0,5 s, 2 s, 5 s, 10 s, 20 s, 30 s…
```

| O que aconteceu ao pedido | O que a app faz quando a ligação volta |
|---|---|
| Continuou a correr no hub | Retoma-o de onde ficou |
| Acabou entretanto | Relê a conversa e mostra a resposta |
| O hub reiniciou e ele ficou a meio | Envia sozinha «Continua de onde ficaste…» (marcado «automático»), no máximo 2 vezes seguidas |
| Nunca chegou ao hub | Envia-o outra vez (o hub recusa repetidos, por isso nunca corre duas vezes) |

- Sem ligação pode-se continuar a escrever: o pedido fica na fila e segue
  quando ela voltar.
- Se o pedido usava os ficheiros de uma máquina, o «continua» espera que ela
  volte a ligar-se ao hub (depois de um reinício do hub, a app volta primeiro
  do que os computadores). Passados 2 minutos sem ela, desiste e diz porquê;
  o botão de parar também acaba com a espera.
- «Continuar sozinho um pedido interrompido» desliga-se nas Definições.
- **Definições → Registo da ligação** mostra o que o núcleo registou (quedas,
  tentativas, por que rota ligou), para se perceber uma falha fora de casa.
- Precisa de um hub com `turn.lookup`; com um anterior, a app religa mais
  depressa mas um pedido cujo resultado o hub já não tenha dá o erro de antes.

### Memória: aceitar uma proposta quando a nota mudou

Se a nota mudou depois de a proposta ser feita, «Aceitar» já não fica num
erro sem saída: a app mostra «A nota mudou depois desta proposta», com «Ver
diferenças» (a nota de agora contra a proposta) e «Aceitar na mesma», que
substitui a nota atual pela proposta. Se a nota já não existir, oferece
rejeitar a proposta. Precisa de um hub com `memory.over`.

### Trabalhar em duas máquinas ao mesmo tempo

Para quem tem um pedido a correr numa empresa e trabalha noutra entretanto:

```
● WS WSPTLWLB4M2W273  online   ⇄ ▾      ⇄ volta à máquina anterior (um toque)
                                         um ponto no ⇄: ela tem pedidos a correr
┌──────────────────────────────────────┐
│ Um pedido acabou em «ALS EUPTFWW069». Ir │   o aviso, quando ele acaba
└──────────────────────────────────────┘
```

- **Cada máquina lembra-se de onde estavas**: o projeto e a conversa aberta.
  Ao voltar, reabre-se essa conversa (fica guardado no dispositivo). A app
  também abre onde estava da última vez.
- **⇄** alterna com a máquina anterior. Está na barra por cima da lista e na
  linha da máquina da conversa (para quando a lista está escondida).
- **O aviso** aparece quando um pedido acaba numa máquina que não é a que
  estás a ver, com o nome da conversa; «Abrir» leva lá. A folha das máquinas
  diz quantos pedidos cada uma tem a correr. Com um hub anterior (sem
  `turn.done`) o aviso diz só a máquina («Um pedido acabou em …», com «Ir»).
- Com a app atrás de outra janela chega a **notificação do sistema**; com a
  app fechada de todo, não (ver «Por fazer» no desenho).

### Respostas por ver

```
● Rever o aperto de mão do relay        ● = a resposta chegou e ainda não a viste
  Plano de migração do WSUS
Controller ●  ▾                          há respostas por ver noutros projetos
```

- A conversa cujo pedido acaba sem estar no ecrã (ou com a app atrás) fica
  com um **ponto verde**; sai quando a abres. O ponto sobe ao projeto (no
  cabeçalho e na folha dos projetos), e a conta vai para «Concluídas».
- Vale para um pedido feito noutro dispositivo, se a app viu a conversa a
  correr. Fica guardado no dispositivo: fechar a app não o perde.

### Concluídas

Na barra lateral, logo abaixo de «Coworking» (no telemóvel, na barra de
baixo). A conta verde é de conversas com resposta por ver, **das duas
empresas**. Um toque abre um painel por cima do que estás a ver:

```
Concluídas 2                         Marcar tudo como visto  ×
┌────────────────────────────────────────────────────────────┐
│ ✓ [WS] Migração                                    2 min   │
│   WS WSPTLWLB4M2W273 · Whitestar                           │
│   Criei a migração 0042 e corri os testes.                 │  o princípio da resposta
│   Faço o commit?                                           │  a pergunta com que acaba
│   [ Continuar…                        ] ➤  Abrir           │
└────────────────────────────────────────────────────────────┘
```

- **Continuar…**: escreves e Enter (ou ➤). O pedido segue para essa
  conversa sem a abrires e sem trocares de empresa; o cartão sai e volta
  quando esse pedido acabar.
- **Abrir** leva à conversa (troca de máquina, ou de empresa, se for preciso).
- A conta **desce** quando abres a conversa (pelo cartão, pela lista ou pela
  notificação) e quando lhe respondes pelo cartão.
- A **notificação do Android** (com som: o título, a máquina e o princípio
  da resposta) só vem com a app atrás ou o ecrã desligado. Tocar nela abre a
  conversa. Com a app à frente não há notificação: toca o som, a conta sobe
  e, se a conversa for de outra máquina ou empresa, aparece o aviso com
  «Abrir». Da primeira vez o Android pergunta se a app pode mostrar
  notificações. Tudo isto segue a opção «Avisar quando um pedido acaba».
- Um pedido em **controlo remoto** conta quando o Claude o acaba, mesmo que a
  app já tenha trocado de empresa entretanto (o hub tem de ter esta versão).
- As conversas da outra empresa só aparecem com um hub que tenha `turn.done`,
  e só para o aparelho que já entrou nas duas.

## Montar o ambiente (Windows)

Tudo cabe em `C:\src`, sem precisar de administrador:

| Peça | Onde |
|---|---|
| Flutter 3.50 | `C:\src\flutter` |
| JDK 21 | `C:\src\jdk21` |
| Android SDK + NDK 28 | `C:\src\android-sdk` |
| llvm-mingw (para a DLL do Windows) | `C:\src\llvm-mingw` |

```powershell
flutter config --android-sdk C:\src\android-sdk --jdk-dir C:\src\jdk21
flutter doctor
```

## Compilar e correr

```powershell
# 1. O núcleo Go, como biblioteca nativa (Android: 3 ABI; Windows: uma DLL)
powershell -File ..\scripts\build-mobile-core.ps1 all

# 2. A app
flutter pub get
flutter build apk --debug          # build\app\outputs\flutter-apk\app-debug.apk
flutter run                        # com um emulador ou um dispositivo ligado
```

O alvo Windows (`flutter run -d windows`) pede o **Modo de programador** do
Windows ligado, por causa dos plugins. Os testes não precisam dele.

## Instalar num telemóvel ou tablet Android

```powershell
powershell -File ..\scripts\build-mobile-core.ps1 android
flutter build apk --release --split-per-abi      # três .apk em build\app\outputs\flutter-apk
adb install -r build\app\outputs\flutter-apk\app-arm64-v8a-release.apk
```

| Ficheiro | Para |
|---|---|
| `app-arm64-v8a-release.apk` | quase todos os telemóveis e tablets |
| `app-armeabi-v7a-release.apk` | aparelhos antigos, de 32 bits |
| `app-x86_64-release.apk` | emuladores e alguns Chromebooks |

Precisa de Android 7.0 ou mais recente (`minSdk` 24).

- **Sem `adb`:** copiar o `.apk` para o aparelho, abri-lo na app «Ficheiros» e
  permitir «Instalar apps desconhecidas». O Play Protect pode avisar que não
  conhece o programador.
- **Com `adb`:** ligar a «Depuração USB» nas «Opções de programador». Se o PC
  não vir o aparelho por cabo, a «Depuração sem fios» serve: `adb pair
  IP:porta` com o código de 6 dígitos, e depois `adb connect IP:porta` com a
  porta do ecrã principal, que é outra e muda de cada vez.
- **Atualizar:** instalar o `.apk` novo por cima; as ligações guardadas ficam.
- **Assinatura:** o `release` é assinado com a chave de depuração do PC que
  compila (`android/app/build.gradle.kts`). Um `.apk` feito noutro PC não
  instala por cima: é preciso desinstalar primeiro, e perdem-se as ligações.

Antes de usar a app, o hub e o COMPILOT de cada máquina têm de conhecer as
máquinas (hub do commit `a2a2bae` ou posterior, COMPILOT do `eaeffde` ou
posterior). Em cada máquina, no COMPILOT:
Definições → «Esta máquina» → o nome e o que aceita em «Pedidos feitos noutros
dispositivos».

Primeira ligação, em «Nova ligação»:

| Campo | O que pôr |
|---|---|
| Modo | Auto: rede local primeiro, relay se não chegar |
| Hub na rede local | o nome mDNS do hub e a porta, por exemplo `localhost.local:5600` |
| Relay | o endereço do relay do hub, com a porta (`wss://...:8443`) |
| Token do relay | o do hub |
| Instância | vazio; só é precisa se a máquina não aparecer na lista |
| Password do link | a mesma dos COMPILOT |

## Testar sem gastar a conta

```powershell
# Um hub isolado com um Claude de faz-de-conta, em 127.0.0.1:5611
powershell -File ..\scripts\mobile-dev-hub.ps1
```

Na app: modo **Local**, hub `10.0.2.2:5611` (no emulador Android) ou
`127.0.0.1:5611`, password `compilot-dev`. A instância é opcional.
O Claude de faz-de-conta responde «Eco: …»; as palavras `markdown`,
`ferramenta`, `lento` e `erro` no pedido mudam a resposta.

Para ter máquinas por onde escolher, liga agentes de faz-de-conta ao hub de
desenvolvimento (um terminal cada):

```powershell
$d = "$env:TEMP\compilot-devhub"
& "$d\bin\controller-agent.exe" --serve --connect --hub 127.0.0.1:5611 --password-file "$d\password.txt" `
    --instance dev-instancia-0001 --machine-id maq-dev-0001 --machine-name "PC de teste" `
    --machine-share write --root C:\uma\pasta --unrestricted
```

Com `--machine-screen` a máquina de faz-de-conta também mostra o ecrã (o deste
PC, sem aviso): serve para experimentar «Ver o ecrã» na app.

Numa conversa dessa máquina, `ficheiros` lista a pasta e `escreve` grava lá o
`nota-da-app.txt`, pelas ferramentas da máquina (ou explica porque não pôde).

Com `-Relay` o script arranca também um relay de teste em `127.0.0.1:5612` e
mostra o token e o pin. Serve para ver o modo **Auto** a cair para o relay: na
app, um hub que não responde (`10.0.2.2:5999`), relay `wss://10.0.2.2:5612`,
o token, e o pin em «Avançado». Em Definições fica «Ligado por: relay».

```powershell
flutter test                                  # motor e ecrãs, com um hub simulado

# Com o núcleo verdadeiro e o hub de desenvolvimento:
$env:COMPILOT_CORE_LIB = "$PWD\native\windows\controllermobile.dll"
$env:COMPILOT_DEV_HUB  = '127.0.0.1:5611'
flutter test test\native_core_test.dart test\e2e_devhub_test.dart

# Capturas dos ecrãs (telemóvel e tablet) em build\shots:
$env:COMPILOT_SHOTS = '1'
flutter test --update-goldens test\app_ui_test.dart
```

## Estrutura

```
lib/
  core/      ponte FFI para o núcleo Go e o protocolo do WebSocket local
  api/       os métodos do hub, com tipos (hub_api, memory_api, modelos)
  state/     estado da app, motor das conversas, definições
  ui/        ecrãs: ligação, casca, conversas, chat, memória, coworking, definições
test/        hub simulado (fake_hub), motor, ecrãs, núcleo verdadeiro, ponta a ponta
```
