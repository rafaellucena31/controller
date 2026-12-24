// Ajuda: como acertar o que fica fora da app e o que não se vê nela. Por
// agora, o teclado físico: o esquema das teclas e a barra do teclado do ecrã
// no Android, e os atalhos na conversa.
//
//   ┌──────────────────────────────────────┐
//   │ Ajuda                                │
//   │ TECLADO FÍSICO NO ANDROID            │
//   │ ┌──────────────────────────────────┐ │
//   │ │ Acentos, ? e ~ trocados          │ │
//   │ │ 1 … [Abrir «Teclado físico»]     │ │
//   │ └──────────────────────────────────┘ │
//   │ ┌──────────────────────────────────┐ │
//   │ │ Barra em baixo ao escrever       │ │
//   │ └──────────────────────────────────┘ │
//   │ ┌──────────────────────────────────┐ │
//   │ │ Atalhos na conversa              │ │
//   │ └──────────────────────────────────┘ │
//   └──────────────────────────────────────┘
//
// Os botões abrem o ecrã certo do Android (lib/core/device.dart). Os nomes
// entre «» são os de um Samsung com o sistema em português do Brasil, que é o
// que o tablet tem; noutras línguas mudam, e o botão continua a servir.

import 'package:flutter/material.dart';

import '../../core/device.dart';
import '../common.dart';
import '../theme.dart';

class HelpScreen extends StatelessWidget {
  const HelpScreen({super.key});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return SingleChildScrollView(
      padding: const EdgeInsets.only(bottom: 24),
      child: Align(
        alignment: Alignment.topLeft,
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 760),
          child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(16, 14, 16, 0),
              child: Text('Ajuda', style: TextStyle(color: p.text, fontSize: 20, fontWeight: FontWeight.w700)),
            ),
            const SectionTitle('Teclado físico no Android'),
            const Padding(padding: EdgeInsets.symmetric(horizontal: 12), child: KeyboardHelp()),
          ]),
        ),
      ),
    );
  }
}

/// Como pôr um teclado físico (Bluetooth ou USB) a escrever bem no Android.
class KeyboardHelp extends StatelessWidget {
  const KeyboardHelp({super.key});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    Future<void> open(SystemScreen s) => guard(context, () => AppScope.read(context).device.openSystemScreen(s));
    return Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
      Padding(
        padding: const EdgeInsets.fromLTRB(4, 0, 4, 8),
        child: Text(
          'Com um teclado físico ligado há duas coisas a acertar no Android. Os botões abrem o ecrã certo; os nomes '
          'entre «» são os de um Samsung em português do Brasil.',
          style: TextStyle(color: p.muted, fontSize: 13),
        ),
      ),
      _HelpCard(
        title: 'Acentos, ? e ~ trocados',
        intro: 'O Android escolhe o esquema das teclas pela língua do teclado do ecrã: com o Teclado Samsung em '
            '«Português (BR)» fica o esquema «Brasileiro». Num teclado português, Shift + \' não dá ?, o til não sai '
            'e os acentos trocam-se.',
        steps: [
          _Step(
            'Abre o teclado físico nas definições do Android.',
            also: 'Ou: Configurações → Gerenciamento geral → Teclado físico.',
            button: ('Abrir «Teclado físico»', () => open(SystemScreen.physicalKeyboard)),
          ),
          const _Step('Toca no teclado (por exemplo «Bluetooth Keyboard») e depois na língua («Português (BR)»).'),
          const _Step('Escolhe o esquema das teclas que o teclado tem: «Português» para um teclado português.'),
        ],
        footer: [
          Text.rich(
            TextSpan(children: [
              const TextSpan(text: 'Para confirmar, escreve na caixa das mensagens: '),
              TextSpan(text: '? ~ ã õ ç á à ê º', style: TextStyle(fontFamily: 'monospace', color: p.text)),
            ]),
            style: TextStyle(color: p.muted, fontSize: 13),
          ),
          const SizedBox(height: 6),
          Text(
            'O esquema fica guardado para cada língua do Teclado Samsung: ao juntar outra língua, escolhe também o '
            'esquema dela.',
            style: TextStyle(color: p.muted, fontSize: 13),
          ),
        ],
      ),
      _HelpCard(
        title: 'Barra em baixo ao escrever',
        intro: 'Com um teclado físico, o Teclado Samsung mostra em baixo uma barra de ferramentas (emojis, área de '
            'transferência, F1 a F6) ou sugestões de palavras, que tira espaço à app.',
        steps: [
          _Step(
            'Abre as definições do teclado do ecrã.',
            also: 'Ou: Configurações → Gerenciamento geral → Configurações Teclado Samsung.',
            button: ('Abrir «Teclado Samsung»', () => open(SystemScreen.keyboard)),
          ),
          const _Step('Em «Estilo e formato», desliga «Exibir barra de ferramentas com teclado físico».'),
          const _Step('Se ainda aparecerem sugestões de palavras: nesta app, Definições → Aparência → desliga '
              '«Sugestões do teclado».'),
        ],
      ),
      const _KeysCard(),
    ]);
  }
}

/// As teclas que servem numa conversa (ui/chat/chat_keys.dart).
class _KeysCard extends StatelessWidget {
  const _KeysCard();

  static const _keys = [
    ('Enter', 'envia'),
    ('Shift + Enter', 'muda de linha'),
    ('Shift + Tab', 'passa da caixa para as mensagens, e volta'),
    ('↑ ↓', 'nas mensagens: rolam um pouco'),
    ('PgUp PgDn', 'nas mensagens: rolam uma página'),
    ('Home End', 'nas mensagens: vão ao princípio (do que está carregado) e ao fim'),
    ('Ctrl + L', 'bloqueia a app, se tiver password (Definições → Bloqueio)'),
    ('uma letra', 'fora da caixa: volta à caixa e fica lá escrita'),
  ];

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(14),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Text('Atalhos na conversa', style: TextStyle(color: p.text, fontSize: 16, fontWeight: FontWeight.w600)),
          const SizedBox(height: 6),
          Text('Com o teclado físico o foco não se perde: as mensagens rolam sem sair do teclado.',
              style: TextStyle(color: p.text, fontSize: 14, height: 1.35)),
          const SizedBox(height: 8),
          for (final (k, what) in _keys)
            Padding(
              padding: const EdgeInsets.only(top: 6),
              child: Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
                SizedBox(
                  width: 120,
                  child: Text(k, style: TextStyle(color: p.text, fontFamily: 'monospace', fontSize: 13)),
                ),
                Expanded(child: Text(what, style: TextStyle(color: p.muted, fontSize: 13.5))),
              ]),
            ),
        ]),
      ),
    );
  }
}

class _Step {
  final String text;
  final String? also;
  final (String, VoidCallback)? button;
  const _Step(this.text, {this.also, this.button});
}

/// Um problema: o que se vê, porquê, e os passos numerados.
class _HelpCard extends StatelessWidget {
  final String title;
  final String intro;
  final List<_Step> steps;
  final List<Widget> footer;
  const _HelpCard({required this.title, required this.intro, required this.steps, this.footer = const []});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Card(
      child: Padding(
        padding: const EdgeInsets.fromLTRB(14, 14, 14, 14),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Text(title, style: TextStyle(color: p.text, fontSize: 16, fontWeight: FontWeight.w600)),
          const SizedBox(height: 6),
          Text(intro, style: TextStyle(color: p.text, fontSize: 14, height: 1.35)),
          const SizedBox(height: 10),
          for (final (i, s) in steps.indexed)
            Padding(
              padding: const EdgeInsets.only(top: 6),
              child: Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
                Container(
                  width: 22,
                  height: 22,
                  margin: const EdgeInsets.only(right: 10, top: 1),
                  alignment: Alignment.center,
                  decoration: BoxDecoration(color: p.accent.withValues(alpha: 0.18), shape: BoxShape.circle),
                  child: Text('${i + 1}',
                      style: TextStyle(color: p.accent, fontSize: 12, fontWeight: FontWeight.w700)),
                ),
                Expanded(
                  child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
                    Text(s.text, style: TextStyle(color: p.text, fontSize: 14, height: 1.35)),
                    if (s.button != null)
                      Padding(
                        padding: const EdgeInsets.only(top: 6),
                        child: FilledButton.tonalIcon(
                          onPressed: s.button!.$2,
                          icon: const Icon(Icons.open_in_new, size: 18),
                          label: Text(s.button!.$1),
                        ),
                      ),
                    if (s.also != null)
                      Padding(
                        padding: const EdgeInsets.only(top: 4),
                        child: Text(s.also!, style: TextStyle(color: p.muted, fontSize: 12.5)),
                      ),
                  ]),
                ),
              ]),
            ),
          if (footer.isNotEmpty) ...[const SizedBox(height: 12), ...footer],
        ]),
      ),
    );
  }
}
