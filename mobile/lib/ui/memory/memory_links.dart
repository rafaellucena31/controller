// «Ler também a memória de»: de que outros projetos (da mesma empresa) uma
// conversa lê memória. Sem escolha própria, a conversa segue a do projeto.

import 'package:flutter/material.dart';

import '../../state/chat_store.dart';
import '../common.dart';
import '../theme.dart';
import 'mem_common.dart';

/// Abre a folha das memórias de uma conversa. Numa conversa que já existe no
/// hub cada mudança é gravada logo (session.setMemory); numa conversa nova a
/// escolha fica em [Chat.memoryFrom] e vai com o primeiro pedido.
Future<void> showMemoryLinksSheet(BuildContext context, {required Chat chat}) => showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      builder: (_) => MemTheme(child: _LinksSheet(chat: chat)),
    );

class _LinksSheet extends StatefulWidget {
  final Chat chat;
  const _LinksSheet({required this.chat});

  @override
  State<_LinksSheet> createState() => _LinksSheetState();
}

class _LinksSheetState extends State<_LinksSheet> {
  bool _busy = false;
  String _error = '';

  /// O que esta folha gravou por último numa conversa do hub, enquanto a
  /// lista de conversas da app não o reflete.
  bool _saved = false;
  List<String>? _savedOwn;

  Chat get _chat => widget.chat;

  /// A escolha própria da conversa; null = segue o projeto.
  List<String>? _own() {
    if (_chat.isNew) return _chat.memoryFrom;
    return _saved ? _savedOwn : AppScope.read(context).session(_chat.key)?.memoryFrom;
  }

  /// [next] null = repor (voltar a seguir o projeto).
  Future<void> _set(List<String>? next) async {
    final app = AppScope.read(context);
    if (_chat.isNew) {
      setState(() => _chat.memoryFrom = next);
      _chat.touch();
      return;
    }
    setState(() {
      _busy = true;
      _error = '';
    });
    try {
      await app.api!.setSessionMemory(_chat.key, next);
      _saved = true;
      _savedOwn = next;
      _chat.touch();
      // A lista de conversas passa a trazer a escolha nova (o chip do cabeçalho lê-a de lá).
      app.refreshSessions(_chat.project, quiet: true);
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
    if (mounted) setState(() => _busy = false);
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    final others = app.projects.where((x) => x.id != _chat.project).toList();
    final own = _own();
    final links = own ?? app.project(_chat.project)?.memoryFrom ?? const <String>[];
    return SafeArea(
      child: Padding(
        padding: EdgeInsets.fromLTRB(16, 0, 16, 12 + MediaQuery.viewInsetsOf(context).bottom),
        child: Column(mainAxisSize: MainAxisSize.min, crossAxisAlignment: CrossAxisAlignment.stretch, children: [
          const Padding(
            padding: EdgeInsets.only(bottom: 8),
            child: Text('Ler também a memória de', style: TextStyle(fontSize: 16, fontWeight: FontWeight.w700)),
          ),
          if (_error.isNotEmpty) Banner2(_error),
          if (others.isEmpty) const Hint('Esta empresa não tem outros projetos.'),
          Flexible(
            child: ListView(shrinkWrap: true, children: [
              for (final o in others)
                CheckLine(
                  o.name,
                  value: links.contains(o.id),
                  onChanged: _busy
                      ? null
                      : (on) => _set(on ? [...links, o.id] : links.where((x) => x != o.id).toList()),
                ),
            ]),
          ),
          const SizedBox(height: 4),
          Row(children: [
            Expanded(
              child: Text(own != null ? 'Escolha só desta conversa' : 'Escolha do projeto',
                  style: TextStyle(color: p.muted, fontSize: 13)),
            ),
            if (own != null) TextButton(onPressed: _busy ? null : () => _set(null), child: const Text('Repor')),
          ]),
        ]),
      ),
    );
  }
}
