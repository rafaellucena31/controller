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
        │ dart:ffi (CoreStart / CoreStop)
        ▼
  libcontrollermobile (cmd/controller-mobile → internal/mobilecore)
```

Protocolo do WebSocket local, igual ao do Electron (`app/src/renderer/agent.ts`):

- Pedido: `{id, method, params}`
- Resposta: `{id, chunk}*` e depois `{id, result|error, done:true}`
- Evento: `{event, data}` (na prática só `link.status`)

O hub não empurra eventos. Tudo o que chega «sozinho» são pedaços de chamadas
que ficam abertas: `chat.send`, `chat.attach`, `remote.watch`, `cowork.watch`.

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

- ferramentas da máquina para o modelo (ler ficheiros, correr comandos);
- Planos (`orch.*`) e o modo administrador (`admin.*`);
- aplicar no computador o resultado de uma avaliação, e as variáveis de ambiente.

## Peças no repositório

| Caminho | O que é |
|---|---|
| `internal/mobilecore/core.go` | O núcleo em Go puro: `Start(Config)` abre o WebSocket local. Testado no host. |
| `internal/mobilecore/devclaude/` | Um Claude Code de faz-de-conta, para o hub de desenvolvimento. |
| `cmd/controller-mobile/` | A casca cgo: `CoreStart`, `CoreStop`, `CoreFree`. Só entra com `android`, `ios` ou a etiqueta `corelib`. |
| `scripts/build-mobile-core.ps1` | Compila a biblioteca: `.so` por ABI (NDK) e a DLL do Windows (llvm-mingw). |
| `scripts/mobile-dev-hub.ps1` | Arranca um hub isolado em `127.0.0.1:5611` com o Claude de faz-de-conta. |
| `mobile/lib/core/` | `native.dart` (FFI), `agent_client.dart` (protocolo), `core_session.dart`. |
| `mobile/lib/api/` | `hub_api.dart` e `memory_api.dart`: os métodos do hub com tipos. |
| `mobile/lib/state/` | `app_state.dart` (ligação, projetos, conversas), `chat_store.dart` (pedidos, fila, retoma), `settings.dart`. |
| `mobile/lib/ui/` | Os ecrãs. |

## Segredos

- A password do link e o token do relay só ficam no dispositivo se o perfil
  tiver «guardar» ligado, e nesse caso vão para o cofre do sistema
  (`flutter_secure_storage`: Keystore no Android, Keychain no iOS).
- O resto do perfil (endereços, instância) fica nas preferências.
- O WebSocket local só escuta em `127.0.0.1` e pede um token aleatório por arranque.

## Por fazer

- **iOS**: falta compilar o núcleo como `.a` e ligá-lo no Xcode (precisa de um Mac).
- **Avisos com a app fechada**: o sistema suspende a app em segundo plano; para
  avisar do fim de um pedido nesse caso é preciso um serviço em primeiro plano
  ou *push* a partir do hub.
- **Artefactos como página**: a app mostra os ficheiros da cópia; correr a
  página sem rede, como na secretária, pede uma WebView isolada.
