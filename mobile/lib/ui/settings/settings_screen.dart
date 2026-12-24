// Definições: a ligação em uso, as preferências das conversas, a memória, o
// uso das contas, a aparência e o que este hub tem.
//
//   telemóvel (< 720)        tablet (>= 720)
//   ┌──────────────┐         ┌──────────┬───────────────────┐
//   │ Ligação      │         │ Ligação  │ a secção escolhida│
//   │ ┌──────────┐ │         │ Conversas│                   │
//   │ └──────────┘ │         │ …        │                   │
//   │ Conversas  … │         └──────────┴───────────────────┘
//   └──────────────┘
//
// No telemóvel as secções vêm todas seguidas numa só lista: são poucas e
// curtas, e assim não há navegação dentro das Definições.

import 'package:flutter/material.dart';

import '../common.dart';
import '../theme.dart';
import 'lock_section.dart';
import 'settings_sections.dart';

class _Section {
  final String id;
  final String label;
  final IconData icon;
  final Widget body;
  const _Section(this.id, this.label, this.icon, this.body);
}

class SettingsScreen extends StatefulWidget {
  const SettingsScreen({super.key});

  @override
  State<SettingsScreen> createState() => _SettingsScreenState();
}

class _SettingsScreenState extends State<SettingsScreen> {
  String _selected = 'link';

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final sections = [
      const _Section('link', 'Ligação', Icons.link, LinkSection()),
      const _Section('chat', 'Conversas', Icons.forum_outlined, ChatSection()),
      // Só com a memória ligada no hub: sem ela as páginas não têm o que mostrar.
      if (app.memoryEnabled) const _Section('memory', 'Memória', Icons.psychology_alt_outlined, MemorySection()),
      const _Section('usage', 'Uso das contas', Icons.data_usage, UsageSection()),
      const _Section('look', 'Aparência', Icons.palette_outlined, LookSection()),
      const _Section('lock', 'Bloqueio', Icons.lock_outline, LockSection()),
      const _Section('about', 'Sobre', Icons.info_outline, AboutSection()),
    ];

    Widget card(_Section s) => Card(
          child: Padding(padding: const EdgeInsets.fromLTRB(14, 14, 14, 12), child: s.body),
        );

    final title = Text('Definições', style: TextStyle(color: p.text, fontSize: 20, fontWeight: FontWeight.w700));

    if (!isWide(context)) {
      // Uma coluna e não uma lista preguiçosa: são poucos cartões, e assim a
      // caixa do prefixo não perde o que tem ao sair do ecrã.
      return SingleChildScrollView(
        padding: const EdgeInsets.only(bottom: 24),
        child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
          Padding(padding: const EdgeInsets.fromLTRB(16, 14, 16, 0), child: title),
          for (final s in sections) ...[
            SectionTitle(s.label),
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 12),
              child: KeyedSubtree(key: ValueKey(s.id), child: card(s)),
            ),
          ],
        ]),
      );
    }

    // A secção escolhida pode deixar de existir (a memória foi desligada).
    final current = sections.firstWhere((s) => s.id == _selected, orElse: () => sections.first);
    return Row(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
      SizedBox(
        width: 260,
        // Os ListTile precisam de um Material por baixo para a tinta do toque.
        child: Material(
          color: p.panel,
          child: ListView(
            padding: const EdgeInsets.symmetric(vertical: 8),
            children: [
              Padding(padding: const EdgeInsets.fromLTRB(16, 8, 16, 12), child: title),
              for (final s in sections)
                ListTile(
                  minTileHeight: 48,
                  leading: Icon(s.icon),
                  title: Text(s.label),
                  selected: s.id == current.id,
                  selectedColor: p.accent,
                  selectedTileColor: p.accent.withValues(alpha: 0.12),
                  onTap: () => setState(() => _selected = s.id),
                ),
            ],
          ),
        ),
      ),
      const VerticalDivider(width: 1),
      Expanded(
        child: SingleChildScrollView(
          padding: const EdgeInsets.fromLTRB(20, 18, 20, 24),
          child: Align(
            alignment: Alignment.topLeft,
            child: ConstrainedBox(
              constraints: const BoxConstraints(maxWidth: 640),
              child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
                Text(current.label, style: TextStyle(color: p.text, fontSize: 18, fontWeight: FontWeight.w600)),
                const SizedBox(height: 12),
                // A chave troca o estado com a secção (a caixa do prefixo, por exemplo).
                KeyedSubtree(key: ValueKey(current.id), child: card(current)),
              ]),
            ),
          ),
        ),
      ),
    ]);
  }
}
