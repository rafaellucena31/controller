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
| Ligação | Vários perfis (relay ou rede local), password só no cofre do sistema e só se pedires, religar sozinha |
| Conversas | Projetos, conversas, resposta a transmitir, ferramentas e agentes, anexos, fila, mensagens a meio do pedido, parar, bifurcar |
| Opções | Modo (bypass, só leitura, plan), motor (Claude ou Codex), modelo e esforço |
| Uso | Limites das contas e tamanho da conversa |
| Controlo remoto | Ligar e desligar, abrir no claude.ai, acompanhar o que lá se escreve |
| Memória | Por rever, notas, diário, pesquisa, grafo, lixo, memória externa, automática, pelo relay |
| Coworking | Criar e revogar links, ver quem está ligado |
| Artefactos | `/copia <link>`: ver os ficheiros da cópia guardada no hub |

O que **não** faz, e fica na app de secretária: dar ao modelo as ferramentas da
máquina (ler ficheiros, correr comandos), Planos, o modo administrador, e
aplicar no computador o resultado de uma avaliação.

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

## Testar sem gastar a conta

```powershell
# Um hub isolado com um Claude de faz-de-conta, em 127.0.0.1:5611
powershell -File ..\scripts\mobile-dev-hub.ps1
```

Na app: ligação **direta**, hub `10.0.2.2:5611` (no emulador Android) ou
`127.0.0.1:5611`, instância `dev-instancia-0001`, password `compilot-dev`.
O Claude de faz-de-conta responde «Eco: …»; as palavras `markdown`,
`ferramenta`, `lento` e `erro` no pedido mudam a resposta.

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
