// A área «Concluídas»: um painel por cima da app, com um cartão por conversa
// com resposta por ver (de todas as instâncias em que a app está, em todos os
// hubs ligados). Cada cartão
// tem o princípio da resposta, a pergunta com que ela acaba, uma caixa para
// continuar dali e «Abrir».
//
//   tablet: ao lado da barra lateral            telemóvel: folha de baixo
//   ┌────┬──────────────────────┐               ┌──────────────────┐
//   │rail│ Concluídas 2   ✓  ×  │               │ Concluídas 2 ✓ × │
//   │    │ ┌──────────────────┐ │               │ ┌──────────────┐ │
//   │    │ │ título · há 2 min│ │               │ │ cartão       │ │
//   │    │ │ máquina · projeto│ │               │ └──────────────┘ │
//   │    │ │ princípio…       │ │               └──────────────────┘
//   │    │ │ pergunta?        │ │
//   │    │ │ [Continuar…] ➤ Abrir │
//   │    │ └──────────────────┘ │
//   └────┴──────────────────────┘

import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../api/models.dart';
import '../../state/app_state.dart';
import '../../state/done_store.dart';
import '../../state/hubs.dart';
import '../common.dart';
import '../theme.dart';

/// Onde está a conversa de um cartão: o nome da máquina, «Hub», ou '' se não
/// se sabe. Com vários hubs ligados, começa pelo nome do hub.
String doneWhere(AppState app, DoneItem it) => [
      if (app.hubs.several) app.profile?.label ?? '',
      _machineName(app, it),
    ].where((s) => s.isNotEmpty).join(' · ');

String _machineName(AppState app, DoneItem it) {
  if (it.machine == hubMachine) return 'Hub';
  for (final m in app.machines ?? const <Machine>[]) {
    if (m.id == it.machine && m.instance == it.instance) return m.name;
  }
  return '';
}

class DonePanel extends StatelessWidget {
  final void Function(AppState app, DoneItem item) onOpen;
  final VoidCallback onClose;
  const DonePanel({super.key, required this.onOpen, required this.onClose});

  @override
  Widget build(BuildContext context) {
    final hubs = AppScope.of(context).hubs;
    return ListenableBuilder(listenable: hubs, builder: (context, _) => _panel(context, hubs));
  }

  Widget _panel(BuildContext context, HubSet hubs) {
    final p = Palette.of(context);
    final items = [
      for (final a in hubs.apps)
        for (final it in a.done.items) (a, it)
    ]..sort((x, y) => (y.$2.ended ?? DateTime(0)).compareTo(x.$2.ended ?? DateTime(0)));
    return Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
      Container(
        color: p.panel,
        padding: const EdgeInsets.fromLTRB(16, 10, 6, 10),
        child: Row(children: [
          Text('Concluídas', style: TextStyle(color: p.text, fontSize: 18, fontWeight: FontWeight.w700)),
          if (items.isNotEmpty) ...[
            const SizedBox(width: 8),
            Badge(label: Text('${items.length}'), backgroundColor: p.ok, textColor: Colors.white),
          ],
          const Spacer(),
          if (items.isNotEmpty)
            TextButton(
                onPressed: () {
                  for (final a in hubs.apps) {
                    a.done.seeAll();
                  }
                },
                child: const Text('Marcar tudo como visto')),
          IconButton(tooltip: 'Fechar', icon: const Icon(Icons.close), onPressed: onClose),
        ]),
      ),
      Divider(height: 1, color: p.line),
      Expanded(
        child: items.isEmpty
            ? const EmptyState(
                icon: Icons.check_circle_outline,
                text: 'Nada por ver.\nQuando um pedido acabar numa conversa que não está à vista, '
                    'de qualquer das empresas e dos hubs ligados, aparece aqui.')
            : ListView.separated(
                padding: const EdgeInsets.all(12),
                itemCount: items.length,
                separatorBuilder: (_, __) => const SizedBox(height: 10),
                itemBuilder: (_, i) {
                  final (a, it) = items[i];
                  // Cada cartão fala com o hub dele.
                  return AppScope(
                    key: ValueKey('${a.shellKey}|${it.instance}|${it.session}'),
                    state: a,
                    child: DoneCard(item: it, onOpen: () => onOpen(a, it)),
                  );
                },
              ),
      ),
    ]);
  }
}

/// O cartão de uma conversa com resposta por ver.
class DoneCard extends StatefulWidget {
  final DoneItem item;
  final VoidCallback onOpen;
  const DoneCard({super.key, required this.item, required this.onOpen});

  @override
  State<DoneCard> createState() => _DoneCardState();
}

class _DoneCardState extends State<DoneCard> {
  final _text = TextEditingController();
  final _focus = FocusNode(debugLabel: 'continuar');
  String _error = '';

  @override
  void dispose() {
    _text.dispose();
    _focus.dispose();
    super.dispose();
  }

  Future<void> _send() async {
    final app = AppScope.read(context);
    final text = _text.text.trim();
    if (text.isEmpty || app.done.sending.contains(widget.item.session)) return;
    setState(() => _error = '');
    try {
      await app.done.reply(widget.item, text);
      // O cartão sai da lista: este estado vai-se com ele.
      if (mounted) _text.clear();
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final it = widget.item;
    final sending = app.done.sending.contains(it.session);
    final where = [
      doneWhere(app, it),
      if (it.projectName.isNotEmpty) it.projectName,
    ].where((s) => s.isNotEmpty).join(' · ');
    return Container(
      padding: const EdgeInsets.fromLTRB(12, 10, 8, 8),
      decoration: BoxDecoration(
        color: p.panel,
        borderRadius: BorderRadius.circular(10),
        border: Border.all(color: p.line),
      ),
      child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
        Row(children: [
          Icon(it.error ? Icons.error_outline : Icons.check_circle, size: 18, color: it.error ? p.bad : p.ok),
          const SizedBox(width: 8),
          Expanded(
            child: Text(it.title.isEmpty ? 'Conversa sem título' : it.title,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(color: p.text, fontWeight: FontWeight.w600, fontSize: 15)),
          ),
          const SizedBox(width: 8),
          Text(fmtAgo(it.ended), style: TextStyle(color: p.muted, fontSize: 12)),
          const SizedBox(width: 4),
        ]),
        if (where.isNotEmpty || it.error)
          Padding(
            padding: const EdgeInsets.only(left: 26, top: 2),
            child: Text(
              [if (it.error) 'Acabou com erro', where].where((s) => s.isNotEmpty).join(' · '),
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(color: it.error ? p.bad : p.muted, fontSize: 12),
            ),
          ),
        if (it.summary.isNotEmpty)
          Padding(
            padding: const EdgeInsets.only(left: 26, top: 6, right: 4),
            child: Text(it.summary,
                maxLines: 3,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(color: p.text, fontSize: 13, height: 1.35)),
          ),
        if (it.question.isNotEmpty)
          Padding(
            padding: const EdgeInsets.only(left: 26, top: 6, right: 4),
            child: Text(it.question,
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(color: p.text, fontSize: 13, height: 1.35, fontWeight: FontWeight.w600)),
          ),
        const SizedBox(height: 8),
        Row(crossAxisAlignment: CrossAxisAlignment.end, children: [
          const SizedBox(width: 26),
          Expanded(
            child: Focus(
              // Com teclado físico: Enter envia, Shift+Enter muda de linha.
              onKeyEvent: (_, ev) {
                if (ev is KeyDownEvent &&
                    ev.logicalKey == LogicalKeyboardKey.enter &&
                    !HardwareKeyboard.instance.isShiftPressed) {
                  unawaited(_send());
                  return KeyEventResult.handled;
                }
                return KeyEventResult.ignored;
              },
              child: TextField(
                controller: _text,
                focusNode: _focus,
                enabled: !sending,
                minLines: 1,
                maxLines: 4,
                textInputAction: TextInputAction.send,
                onSubmitted: (_) => _send(),
                enableSuggestions: app.settings.keyboardSuggestions,
                autocorrect: app.settings.keyboardSuggestions,
                decoration: const InputDecoration(
                  hintText: 'Continuar…',
                  isDense: true,
                  contentPadding: EdgeInsets.symmetric(horizontal: 10, vertical: 9),
                  border: OutlineInputBorder(),
                ),
              ),
            ),
          ),
          const SizedBox(width: 4),
          sending
              ? const Padding(
                  padding: EdgeInsets.all(12),
                  child: SizedBox(width: 18, height: 18, child: CircularProgressIndicator(strokeWidth: 2)))
              : IconButton(tooltip: 'Enviar', icon: const Icon(Icons.send), onPressed: _send),
          TextButton(onPressed: sending ? null : widget.onOpen, child: const Text('Abrir')),
        ]),
        if (_error.isNotEmpty)
          Padding(
            padding: const EdgeInsets.only(left: 26, top: 6),
            child: Text(_error, style: TextStyle(color: p.bad, fontSize: 12)),
          ),
      ]),
    );
  }
}
