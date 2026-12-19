# App móvel do COMPILOT (Flutter) — desenho

Cliente do COMPILOT para telemóvel e tablet, a falar com o **mesmo hub** e a
reaproveitar todo o backend Go (cifra, link, métodos). Sem reescrever o hub.

Branch: `nova-app`.

## Decisões (porquê assim)

- **Novo cliente, mesmo backend.** O Flutter substitui só a interface Electron;
  o hub/relay/orquestrador ficam intactos.
- **Reutilizar o núcleo Go por FFI.** A ligação ao hub é um canal cifrado
  (Noise: Curve25519 + ChaCha20-Poly1305 + BLAKE2s, chave por Argon2id —
  `internal/secure`). Em vez de reimplementar essa cifra em Dart (sensível e
  demorado), **corremos o próprio `controller-agent` dentro da app** como
  biblioteca nativa. Ele abre um WebSocket local em `127.0.0.1/ui` e o Flutter
  liga-se a esse WebSocket tal como o renderer Electron, com o protocolo JSON
  simples. Assim a cifra e o multiplexador são reaproveitados tal como estão.

## Arquitetura

```
Flutter (Dart)                         núcleo Go (nativo, na mesma app)        hub
┌───────────────────────┐  ws JSON    ┌──────────────────────────────┐  Noise  ┌──────┐
│ AgentClient (porta do │ ─ 127.0.0.1 │ agent.Server (--serve)        │ ─ relay │ hub  │
│ agent.ts)             │   /ui?token │   WebSocket local + link ao   │  wss:// │      │
│ UI: ligar, conversas, │ ──────────► │   hub (internal/agent/secure) │ ──────► │      │
│ chat em streaming     │             └──────────────────────────────┘         └──────┘
└───────────────────────┘
        │ dart:ffi (CoreStart/CoreStop)
        ▼
  libcontrollermobile (cmd/controller-mobile)
```

Protocolo do WebSocket local (igual ao Electron, ver `app/src/renderer/agent.ts`):

- Pedido: `{id, method, params}`
- Resposta: `{id, chunk}*` e depois `{id, result|error, done:true}`
- Evento: `{event, data}`

O endereço do hub/relay e a password ficam fixos no arranque (como as flags do
`--serve`); a interface só manda `link.connect` para ligar de facto. Métodos
como `project.list`, `session.list`, `session.history`, `chat.send` são
reencaminhados para o hub pelo `agent.Server`.

## Peças no repositório

| Caminho | O que é |
|---|---|
| `internal/mobilecore/core.go` | Núcleo em Go puro: `Start(Config)` abre o WebSocket local; `StartJSON/StopJSON` para o cgo. Tem testes que correm no host. |
| `cmd/controller-mobile/` | Casca cgo (`//go:build android \|\| ios`) que expõe `CoreStart`/`CoreStop`/`CoreFree` em C. Fora de android/ios é um stub, para `go build ./...` continuar verde. |
| `mobile/` | App Flutter. `lib/core/agent_client.dart` (porta do agent.ts), `lib/core/native.dart` (FFI), `lib/controller.dart`, `lib/models.dart`, `lib/ui/*`. |

## Como compilar a biblioteca nativa

Pré-requisitos: Go, Flutter SDK, e por plataforma o Android NDK ou o Xcode.

**Android** (um `.so` por ABI, para `mobile/android/app/src/main/jniLibs/<abi>/`):

```bash
# exemplo para arm64; repetir para armeabi-v7a, x86_64
export CGO_ENABLED=1
export GOOS=android GOARCH=arm64
export CC=$NDK/toolchains/llvm/prebuilt/<host>/bin/aarch64-linux-android21-clang
go build -buildmode=c-shared -o libcontrollermobile.so ./cmd/controller-mobile
```

**iOS** (arquivo estático ligado ao binário; `DynamicLibrary.process()` no Dart):

```bash
CGO_ENABLED=1 GOOS=ios GOARCH=arm64 \
  go build -buildmode=c-archive -o libcontrollermobile.a ./cmd/controller-mobile
# juntar ao projeto Xcode gerado por `flutter create`.
```

Um script por plataforma deve entrar em `scripts/` quando o toolchain estiver
montado (ainda não há).

## Estado e passos

- [x] **Passo 1 — fundação.** Núcleo Go (`internal/mobilecore`, com testes),
  casca cgo, app Flutter com: ecrã de ligação (relay/sala/token/password/
  instância, password nunca guardada), estado da ligação, lista de projetos e
  conversas, e conversa com resposta em streaming. Responsivo (telemóvel vs
  tablet com lista + conversa lado a lado).
- [ ] **Passo 2 — plataforma e build.** `flutter create` para gerar `android/`
  e `ios/`; scripts de build do `.so`/`.a`; correr em emulador e confirmar um
  pedido ponta a ponta.
- [ ] **Passo 3 — memória.** Ecrãs de `memory.*` (notas, diário, «Por rever»,
  memória externa), espelhando o módulo Memória do Electron.
- [ ] **Passo 4 — coworking e convidados** (`cowork.*`, `guest.*`).
- [ ] **Passo 5 — artefactos, Codex, uso das contas, definições.**
- [ ] **Passo 6 — controlo remoto e notificações.**

## Fora do âmbito do cliente móvel (fica no lado do hub)

Ler ficheiros, correr testes e escrever código: o telemóvel não oferece
ferramentas (`tools.New(nil,nil)`), tal como o `--serve` sem `--root`.
