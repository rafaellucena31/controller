# COMPILOT móvel (Flutter)

Cliente do COMPILOT para telemóvel e tablet. Fala com o mesmo hub, reaproveitando
o núcleo Go por FFI. Visão geral e decisões: [`mobile/DESIGN.md`](DESIGN.md).

## Primeira vez

1. Instalar o [Flutter SDK](https://docs.flutter.dev/get-started/install) (traz o Dart).
2. Gerar as pastas de plataforma (mantém o `lib/` e o `pubspec.yaml` que já existem):
   ```bash
   cd mobile
   flutter create --platforms=android,ios --org com.compilot .
   flutter pub get
   ```
3. Compilar a biblioteca nativa do núcleo Go e colocá-la no sítio de cada
   plataforma — ver "Como compilar a biblioteca nativa" em `mobile/DESIGN.md`.
4. Correr:
   ```bash
   flutter run
   ```

## Ligar

No ecrã inicial: endereço do **relay** (`wss://…`), **sala**, **token**,
**password do link** e, se usares, o código da **instância**. Tudo é guardado
no dispositivo menos a password.

## Estrutura

```
lib/
  core/agent_client.dart   protocolo WebSocket (porta de app/src/renderer/agent.ts)
  core/native.dart         ponte FFI para o núcleo Go
  controller.dart          junta núcleo + cliente e expõe as operações
  models.dart              modelos (projeto, conversa, mensagem, resultado)
  ui/connect_screen.dart   ecrã de ligação
  ui/home_screen.dart      projetos e conversas (responsivo telemóvel/tablet)
  ui/chat_view.dart        a conversa, com resposta em streaming
```
