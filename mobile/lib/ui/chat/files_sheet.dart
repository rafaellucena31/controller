// Os ficheiros em que uma conversa mexeu: o que as ferramentas criaram,
// alteraram ou apagaram, na máquina do projeto ou no hub. A lista vem do hub
// (session.files); a app só a mostra. Tocar num ficheiro abre o conteúdo, que
// o hub vai ler onde o ficheiro está (file_view.dart); com um hub anterior,
// que não o sabe fazer, tocar copia o caminho.
//
// A lista é o diário do que as ferramentas escreveram: um ficheiro apagado
// depois por um comando continuava lá como «criado». Com a folha aberta, o hub
// pergunta onde cada um está se ainda existe, e os que faltam aparecem
// riscados como apagados (um filtro esconde-os). Os das pastas de temporários
// ficam à parte, num grupo fechado.
//
//   Todos (9)  Criados (4)  Alterados (2)  Apagados (3)   [Esconder apagados]
//   InvoiceList.vue                alterado
//   ~~notas.md~~                   apagado
//   ▸ Temporários (3)

import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../api/models.dart';
import '../../state/app_state.dart';
import '../../state/chat_store.dart';
import '../common.dart';
import '../theme.dart';
import 'file_view.dart';

const _actionLabel = {'created': 'criado', 'modified': 'alterado', 'deleted': 'apagado', 'shared': 'partilhado'};

/// Quantos ficheiros de cada tipo, para o resumo e para os filtros. Um que já
/// não existe conta como apagado.
int countFiles(List<ConversationFile> list, String action) =>
    action == 'all' ? list.length : list.where((f) => f.state == action).length;

Future<void> showFilesSheet(BuildContext context, Chat chat) => showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      builder: (_) => DraggableScrollableSheet(
        expand: false,
        initialChildSize: 0.6,
        maxChildSize: 0.92,
        builder: (context, scroll) => _FilesSheet(chat: chat, scroll: scroll),
      ),
    );

class _FilesSheet extends StatefulWidget {
  final Chat chat;
  final ScrollController scroll;
  const _FilesSheet({required this.chat, required this.scroll});

  @override
  State<_FilesSheet> createState() => _FilesSheetState();
}

class _FilesSheetState extends State<_FilesSheet> {
  String _filter = 'all';
  bool _showTemp = false;
  String _copied = '';
  Timer? _copiedTimer;
  Timer? _poll;
  late AppState _app;

  @override
  void initState() {
    super.initState();
    widget.chat.filesOpen++;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) unawaited(_app.chats.refreshFiles(widget.chat));
    });
    // Com a folha aberta e um pedido a correr, a lista vai crescendo.
    _poll = Timer.periodic(const Duration(seconds: 3), (_) {
      if (widget.chat.active) unawaited(_app.chats.refreshFiles(widget.chat));
    });
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _app = AppScope.read(context);
  }

  @override
  void dispose() {
    widget.chat.filesOpen--;
    _copiedTimer?.cancel();
    _poll?.cancel();
    super.dispose();
  }

  void _hideGone(bool hide) {
    final s = _app.settings;
    setState(() {
      s.hideGoneFiles = hide;
      if (hide && _filter == 'deleted') _filter = 'all';
    });
    unawaited(s.save().catchError((_) {}));
  }

  Widget _row(ConversationFile f) => _FileRow(
        key: ValueKey('${f.machine}|${f.host}|${f.path}'),
        file: f,
        where: _where(f),
        copied: _copied == f.path,
        onTap: () => _app.hub.filesRead ? _open(f) : _copy(f.path),
        onCopy: _app.hub.filesRead ? () => _copy(f.path) : null,
      );

  Future<void> _copy(String path) async {
    await Clipboard.setData(ClipboardData(text: path));
    if (!mounted) return;
    setState(() => _copied = path);
    _copiedTimer?.cancel();
    _copiedTimer = Timer(const Duration(seconds: 2), () {
      if (mounted) setState(() => _copied = '');
    });
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return ListenableBuilder(
      listenable: widget.chat,
      builder: (context, _) {
        final all = widget.chat.files;
        final hide = _app.settings.hideGoneFiles && _filter != 'deleted';
        final list = (all ?? const <ConversationFile>[])
            .where((f) => (_filter == 'all' || f.state == _filter) && !(hide && f.state == 'deleted'))
            .toList();
        final temp = list.where((f) => f.temporary).toList();
        final kept = list.where((f) => !f.temporary).toList();
        final removed = all == null ? 0 : countFiles(all, 'deleted');
        return ListView(
          controller: widget.scroll,
          // A folha vai até ao fundo do ecrã: o fim da lista tem de ficar
          // acima da barra do sistema (a taskbar, num tablet).
          padding: EdgeInsets.fromLTRB(0, 0, 0, 16 + MediaQuery.viewPaddingOf(context).bottom),
          children: [
            SectionTitle(
              'Ficheiros desta conversa',
              trailing: IconButton(
                tooltip: 'Atualizar',
                visualDensity: VisualDensity.compact,
                icon: const Icon(Icons.refresh, size: 20),
                onPressed: () => _app.chats.refreshFiles(widget.chat),
              ),
            ),
            if (all == null)
              const Padding(padding: EdgeInsets.all(32), child: Center(child: CircularProgressIndicator()))
            else if (all.isEmpty)
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 24, 16, 24),
                child: Text('Esta conversa ainda não criou nem alterou ficheiros.',
                    textAlign: TextAlign.center, style: TextStyle(color: p.muted)),
              )
            else ...[
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 0, 16, 8),
                child: Wrap(spacing: 8, runSpacing: 4, children: [
                  for (final f in const [
                    ('all', 'Todos'),
                    ('created', 'Criados'),
                    ('modified', 'Alterados'),
                    ('shared', 'Partilhados'),
                    ('deleted', 'Apagados'),
                  ])
                    if (f.$1 == 'all' || countFiles(all, f.$1) > 0)
                      ChoiceChip(
                        label: Text('${f.$2} (${countFiles(all, f.$1)})'),
                        selected: _filter == f.$1,
                        showCheckmark: false,
                        onSelected: (_) => setState(() => _filter = f.$1),
                      ),
                  if (removed > 0)
                    FilterChip(
                      label: const Text('Esconder apagados'),
                      selected: hide,
                      onSelected: _hideGone,
                    ),
                ]),
              ),
              for (final f in kept) _row(f),
              if (list.isEmpty)
                Padding(
                  padding: const EdgeInsets.fromLTRB(16, 16, 16, 8),
                  child: Text('Nenhum ficheiro com este filtro.', style: TextStyle(color: p.muted)),
                ),
              if (temp.isNotEmpty) ...[
                InkWell(
                  onTap: () => setState(() => _showTemp = !_showTemp),
                  child: Padding(
                    padding: const EdgeInsets.fromLTRB(12, 10, 16, 10),
                    child: Row(children: [
                      Icon(_showTemp ? Icons.expand_more : Icons.chevron_right, size: 22, color: p.muted),
                      const SizedBox(width: 6),
                      Expanded(
                        child: Text('Temporários (${temp.length})',
                            style: TextStyle(color: p.muted, fontSize: 14, fontWeight: FontWeight.w600)),
                      ),
                    ]),
                  ),
                ),
                if (_showTemp) for (final f in temp) _row(f),
              ],
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 12, 16, 0),
                child: Text(
                    _app.hub.filesRead
                        ? 'Toca num ficheiro para ver o conteúdo.'
                        : 'Toca num ficheiro para copiar o caminho.',
                    style: TextStyle(color: p.muted, fontSize: 12)),
              ),
            ],
          ],
        );
      },
    );
  }

  void _open(ConversationFile f) {
    if (widget.chat.isNew) return;
    final session = widget.chat.key;
    Navigator.of(context).push(MaterialPageRoute<void>(
        builder: (_) => FileViewPage(session: session, file: f, where: _where(f))));
  }

  /// Em que máquina está o ficheiro, pelo nome que ela tem na app.
  String _where(ConversationFile f) {
    if (f.onHub) return f.host.isEmpty ? 'no hub' : 'no hub (${f.host})';
    for (final m in _app.machines ?? const <Machine>[]) {
      if (m.isDesktop && m.host.isNotEmpty && m.host.toLowerCase() == f.host.toLowerCase()) return 'em ${m.name}';
    }
    return f.host.isEmpty ? '' : 'em ${f.host}';
  }
}

class _FileRow extends StatelessWidget {
  final ConversationFile file;
  final String where;
  final bool copied;
  final VoidCallback onTap;

  /// Com isto, a linha ganha um botão para copiar o caminho (tocar abre o ficheiro).
  final VoidCallback? onCopy;
  const _FileRow(
      {super.key, required this.file, required this.where, required this.copied, required this.onTap, this.onCopy});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final (icon, color) = switch (file.state) {
      'created' => (Icons.add_circle_outline, p.ok),
      'deleted' => (Icons.remove_circle_outline, p.bad),
      'shared' => (Icons.ios_share, p.warn),
      _ => (Icons.edit_outlined, p.accent),
    };
    final detail = [
      if (where.isNotEmpty) where,
      if (file.count > 1) '${file.count} vezes',
      if (file.last != null) fmtAgo(file.last),
    ].join(' · ');
    return InkWell(
      onTap: onTap,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 9),
        child: Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Padding(padding: const EdgeInsets.only(top: 2), child: Icon(icon, size: 20, color: color)),
          const SizedBox(width: 12),
          Expanded(
            child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
              Row(children: [
                Flexible(
                  child: Text(file.name,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        color: p.text,
                        fontSize: 14.5,
                        fontWeight: FontWeight.w600,
                        decoration: file.state == 'deleted' ? TextDecoration.lineThrough : null,
                      )),
                ),
                const SizedBox(width: 8),
                Tag(copied ? 'caminho copiado' : (_actionLabel[file.state] ?? file.state),
                    color: copied ? p.muted : color),
              ]),
              if (file.dir.isNotEmpty)
                Padding(
                  padding: const EdgeInsets.only(top: 2),
                  child: _TailText(file.dir, style: TextStyle(color: p.muted, fontSize: 12, fontFamily: 'monospace')),
                ),
              if (detail.isNotEmpty)
                Padding(
                  padding: const EdgeInsets.only(top: 2),
                  child: Text(detail, style: TextStyle(color: p.muted, fontSize: 12)),
                ),
            ]),
          ),
          if (onCopy != null)
            IconButton(
              tooltip: 'Copiar o caminho',
              visualDensity: VisualDensity.compact,
              icon: Icon(Icons.copy, size: 18, color: p.muted),
              onPressed: onCopy,
            ),
        ]),
      ),
    );
  }
}

/// Uma linha de texto que, se não couber, se corta pelo princípio («…\\src\\ui»):
/// numa pasta, o fim é o que a distingue.
class _TailText extends StatelessWidget {
  final String text;
  final TextStyle style;
  const _TailText(this.text, {required this.style});

  @override
  Widget build(BuildContext context) {
    final base = DefaultTextStyle.of(context).style.merge(style);
    final scaler = MediaQuery.textScalerOf(context);
    return LayoutBuilder(builder: (context, box) {
      final tp = TextPainter(textDirection: TextDirection.ltr, maxLines: 1, textScaler: scaler);
      bool fits(String v) {
        tp
          ..text = TextSpan(text: v, style: base)
          ..layout();
        return tp.width <= box.maxWidth;
      }

      var shown = text;
      if (!fits(text)) {
        // O menor corte com que «…resto» cabe.
        final r = text.runes.toList();
        var lo = 1, hi = r.length;
        while (lo < hi) {
          final mid = (lo + hi) ~/ 2;
          if (fits('…${String.fromCharCodes(r.sublist(mid))}')) {
            hi = mid;
          } else {
            lo = mid + 1;
          }
        }
        shown = '…${String.fromCharCodes(r.sublist(lo))}';
      }
      tp.dispose();
      return Text(shown, maxLines: 1, softWrap: false, overflow: TextOverflow.clip, style: style);
    });
  }
}
