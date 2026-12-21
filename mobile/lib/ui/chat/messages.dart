// Como se desenha uma mensagem da conversa: o pedido (texto simples, à
// direita) e a resposta (Markdown, com as ferramentas e os agentes pela ordem
// em que aconteceram).

import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/material.dart';

import '../../api/models.dart';
import '../../state/chat_model.dart';
import '../common.dart';
import '../theme.dart';
import 'image_view.dart';

class MessageView extends StatelessWidget {
  final ChatMsg msg;
  final AgentBook agents;
  final bool codex;
  const MessageView({super.key, required this.msg, required this.agents, this.codex = false});

  @override
  Widget build(BuildContext context) => msg.isUser ? _UserBubble(msg) : _Reply(msg: msg, agents: agents, codex: codex);
}

class _UserBubble extends StatelessWidget {
  final ChatMsg msg;
  const _UserBubble(this.msg);

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final width = MediaQuery.sizeOf(context).width;
    return Align(
      alignment: Alignment.centerRight,
      child: ConstrainedBox(
        constraints: BoxConstraints(maxWidth: width >= wideBreakpoint ? 620 : width * 0.86),
        child: Container(
          margin: const EdgeInsets.fromLTRB(40, 8, 12, 8),
          padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
          decoration: BoxDecoration(
            color: Color.alphaBlend(p.accent.withValues(alpha: 0.16), p.panel),
            borderRadius: BorderRadius.circular(14),
            border: Border.all(color: p.accent.withValues(alpha: 0.3)),
          ),
          child: Column(crossAxisAlignment: CrossAxisAlignment.start, mainAxisSize: MainAxisSize.min, children: [
            if (msg.by.isNotEmpty)
              Padding(
                padding: const EdgeInsets.only(bottom: 4),
                child: Row(mainAxisSize: MainAxisSize.min, children: [
                  Icon(Icons.group_outlined, size: 13, color: p.muted),
                  const SizedBox(width: 4),
                  Flexible(child: Text(msg.by, style: TextStyle(color: p.muted, fontSize: 11))),
                ]),
              ),
            if (msg.atts.isNotEmpty)
              Padding(
                padding: const EdgeInsets.only(bottom: 6),
                child: Wrap(spacing: 6, runSpacing: 6, children: [for (final a in msg.atts) AttachmentChip(a)]),
              ),
            // O pedido é texto simples: o que o utilizador escreveu, tal e qual.
            SelectableText(msg.text, style: TextStyle(color: p.text, fontSize: 14.5, height: 1.4)),
          ]),
        ),
      ),
    );
  }
}

/// Um anexo: miniatura se for imagem, senão o nome.
class AttachmentChip extends StatefulWidget {
  final Attachment att;
  final VoidCallback? onRemove;
  const AttachmentChip(this.att, {super.key, this.onRemove});

  @override
  State<AttachmentChip> createState() => _AttachmentChipState();
}

class _AttachmentChipState extends State<AttachmentChip> {
  Uint8List? _bytes; // descodificado uma vez, não a cada desenho

  @override
  void initState() {
    super.initState();
    if (widget.att.isImage) {
      try {
        _bytes = base64Decode(widget.att.data);
      } catch (_) {}
    }
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final a = widget.att;
    return Container(
      constraints: const BoxConstraints(maxWidth: 220),
      padding: const EdgeInsets.all(4),
      decoration: BoxDecoration(
          color: p.panel2, borderRadius: BorderRadius.circular(8), border: Border.all(color: p.line)),
      child: Row(mainAxisSize: MainAxisSize.min, children: [
        if (_bytes != null)
          ClipRRect(
            borderRadius: BorderRadius.circular(5),
            child: Image.memory(_bytes!, width: 40, height: 40, fit: BoxFit.cover, gaplessPlayback: true),
          )
        else
          Padding(padding: const EdgeInsets.all(6), child: Icon(Icons.insert_drive_file_outlined, size: 18, color: p.muted)),
        const SizedBox(width: 6),
        Flexible(
          child: Text(a.name, maxLines: 1, overflow: TextOverflow.ellipsis, style: TextStyle(color: p.text, fontSize: 12)),
        ),
        if (widget.onRemove != null)
          InkWell(
            onTap: widget.onRemove,
            borderRadius: BorderRadius.circular(12),
            child: Padding(padding: const EdgeInsets.all(6), child: Icon(Icons.close, size: 16, color: p.muted)),
          )
        else
          const SizedBox(width: 4),
      ]),
    );
  }
}

class _Reply extends StatelessWidget {
  final ChatMsg msg;
  final AgentBook agents;
  final bool codex;
  const _Reply({required this.msg, required this.agents, required this.codex});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    if (msg.isEmpty) return const SizedBox.shrink();
    final children = <Widget>[
      Padding(
        padding: const EdgeInsets.only(bottom: 4),
        child: Text(codex ? 'CODEX' : 'COMPILOT',
            style: TextStyle(color: p.muted, fontSize: 10.5, fontWeight: FontWeight.w700, letterSpacing: 1)),
      ),
    ];
    for (var i = 0; i < msg.parts.length; i++) {
      final part = msg.parts[i];
      final last = i == msg.parts.length - 1;
      switch (part) {
        case TextPart():
          if (part.text.trim().isEmpty) continue;
          children.add(Md(msg.streaming && last ? '${part.text}▍' : part.text));
        case ToolPart():
          children.add(_ToolLine(part));
        case ImagePart():
          children.add(ImageTile(part.image, key: ValueKey('img-${part.image.id}')));
        case AgentPart():
          final a = agents.find(part.id);
          if (a != null) children.add(AgentCard(agent: a));
      }
    }
    if (msg.streaming && msg.parts.isEmpty) {
      children.add(Row(mainAxisSize: MainAxisSize.min, children: [
        const SizedBox(width: 12, height: 12, child: CircularProgressIndicator(strokeWidth: 1.6)),
        const SizedBox(width: 8),
        Text('A pensar…', style: TextStyle(color: p.muted, fontSize: 13.5)),
      ]));
    } else if (msg.streaming && msg.parts.last is! TextPart && msg.parts.last is! ImagePart) {
      children.add(Padding(
        padding: const EdgeInsets.only(top: 4),
        child: Text('▍', style: TextStyle(color: p.muted)),
      ));
    }
    if (msg.note.isNotEmpty) {
      children.add(Padding(
        padding: const EdgeInsets.only(top: 8),
        child: Text(msg.note, style: TextStyle(color: p.warn, fontSize: 13, fontStyle: FontStyle.italic)),
      ));
    }
    if (msg.error.isNotEmpty) {
      children.add(Padding(
        padding: const EdgeInsets.only(top: 8),
        child: Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Icon(Icons.error_outline, size: 16, color: p.bad),
          const SizedBox(width: 6),
          Expanded(child: SelectableText(msg.error, style: TextStyle(color: p.bad, fontSize: 13.5))),
        ]),
      ));
    }
    return Padding(
      padding: const EdgeInsets.fromLTRB(16, 10, 16, 10),
      child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: children),
    );
  }
}

/// Uma imagem que o modelo mostrou. O espaço fica reservado pelas dimensões,
/// para a conversa não saltar quando os bytes chegam; tocar abre-a inteira.
class ImageTile extends StatefulWidget {
  final ChatImage image;
  const ImageTile(this.image, {super.key});

  @override
  State<ImageTile> createState() => _ImageTileState();
}

class _ImageTileState extends State<ImageTile> {
  Uint8List? _bytes;
  String _error = '';

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _load());
  }

  Future<void> _load() async {
    // Dois pedidos seguidos não fazem mal: a cache só descarrega uma vez.
    if (!mounted || _bytes != null) return;
    final app = context.getInheritedWidgetOfExactType<AppScope>()?.notifier;
    final api = app?.api;
    if (app == null || api == null) {
      setState(() => _error = 'Sem ligação ao hub.');
      return;
    }
    final have = app.images.peek(widget.image);
    if (have != null) {
      setState(() => _bytes = have);
      return;
    }
    setState(() => _error = '');
    try {
      final b = await app.images.get(api, widget.image);
      if (mounted) setState(() => _bytes = b);
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final img = widget.image;
    final bytes = _bytes;
    return LayoutBuilder(builder: (context, box) {
      // Cabe na largura da conversa e não passa de meio ecrã de altura.
      final maxH = (MediaQuery.sizeOf(context).height * 0.5).clamp(160.0, 520.0);
      var w = box.maxWidth.isFinite ? box.maxWidth.clamp(120.0, 640.0) : 640.0;
      if (img.width > 0 && img.width < w) w = img.width.toDouble().clamp(120.0, w);
      var h = w / img.aspect;
      if (h > maxH) {
        h = maxH;
        w = h * img.aspect;
      }
      final Widget inside;
      if (bytes != null) {
        inside = Image.memory(bytes,
            width: w,
            height: h,
            fit: BoxFit.contain,
            gaplessPlayback: true,
            filterQuality: FilterQuality.medium,
            errorBuilder: (_, __, ___) => _Notice(icon: Icons.broken_image_outlined, text: 'Não consegui mostrar ${img.name}', color: p.bad));
      } else if (_error.isNotEmpty) {
        inside = _Notice(icon: Icons.error_outline, text: _error, color: p.bad, action: 'Tentar outra vez', onAction: _load);
      } else {
        inside = const Center(child: SizedBox(width: 20, height: 20, child: CircularProgressIndicator(strokeWidth: 2)));
      }
      return Padding(
        padding: const EdgeInsets.symmetric(vertical: 6),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Material(
            color: p.panel2,
            shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(10), side: BorderSide(color: p.line)),
            clipBehavior: Clip.antiAlias,
            child: InkWell(
              onTap: bytes == null
                  ? null
                  : () => Navigator.of(context).push(MaterialPageRoute<void>(builder: (_) => ImagePage(image: img, bytes: bytes))),
              child: SizedBox(width: w, height: h, child: inside),
            ),
          ),
          Padding(
            padding: const EdgeInsets.only(top: 3, left: 2),
            child: Text(
              [if (img.name.isNotEmpty) img.name, if (img.width > 0) '${img.width} × ${img.height}', if (img.host.isNotEmpty) img.host].join(' · '),
              style: TextStyle(color: p.muted, fontSize: 11.5),
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
            ),
          ),
        ]),
      );
    });
  }
}

class _Notice extends StatelessWidget {
  final IconData icon;
  final String text;
  final Color color;
  final String action;
  final VoidCallback? onAction;
  const _Notice({required this.icon, required this.text, required this.color, this.action = '', this.onAction});

  @override
  Widget build(BuildContext context) => Center(
        child: Padding(
          padding: const EdgeInsets.all(10),
          child: Column(mainAxisSize: MainAxisSize.min, children: [
            Icon(icon, size: 20, color: color),
            const SizedBox(height: 6),
            Text(text, textAlign: TextAlign.center, maxLines: 3, overflow: TextOverflow.ellipsis, style: TextStyle(color: color, fontSize: 12.5)),
            if (onAction != null) TextButton(onPressed: onAction, child: Text(action)),
          ]),
        ),
      );
}

/// Uma ferramenta que o modelo chamou: nome e o essencial, numa linha.
class _ToolLine extends StatelessWidget {
  final ToolPart tool;
  const _ToolLine(this.tool);

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Container(
      margin: const EdgeInsets.symmetric(vertical: 3),
      padding: const EdgeInsets.symmetric(horizontal: 9, vertical: 5),
      decoration: BoxDecoration(color: p.panel2, borderRadius: BorderRadius.circular(8), border: Border.all(color: p.line)),
      child: Row(mainAxisSize: MainAxisSize.min, children: [
        Icon(Icons.build_outlined, size: 13, color: p.muted),
        const SizedBox(width: 6),
        Text(tool.name, style: TextStyle(color: p.text, fontSize: 12.5, fontWeight: FontWeight.w600)),
        if (tool.detail.isNotEmpty) ...[
          const SizedBox(width: 6),
          Flexible(
            child: Text(tool.detail,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(color: p.muted, fontSize: 12.5, fontFamily: 'monospace')),
          ),
        ],
      ]),
    );
  }
}

String _duration(int ms) {
  final s = ms ~/ 1000;
  return s >= 60 ? '${s ~/ 60}m ${s % 60}s' : '${s}s';
}

String agentStatusText(AgentRun a) => switch (a.status) {
      'completed' => 'Terminou',
      'failed' => 'Falhou',
      'stopped' => 'Interrompido',
      _ => a.activity.isEmpty ? 'A começar…' : a.activity,
    };

/// Um agente lançado pelo modelo: o que está a fazer e, ao abrir, as
/// ferramentas que usou, o que disse e o pedido que recebeu.
class AgentCard extends StatefulWidget {
  final AgentRun agent;
  final bool initiallyOpen;
  const AgentCard({super.key, required this.agent, this.initiallyOpen = false});

  @override
  State<AgentCard> createState() => _AgentCardState();
}

class _AgentCardState extends State<AgentCard> {
  late bool _open = widget.initiallyOpen;

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final a = widget.agent;
    final color = switch (a.status) { 'completed' => p.ok, 'failed' => p.bad, 'stopped' => p.muted, _ => p.accent };
    final counters = [
      if (a.toolUses > 0) '${a.toolUses} ferramenta${a.toolUses == 1 ? '' : 's'}',
      if (a.durationMs > 0) _duration(a.durationMs),
      if (a.tokens > 0) '${(a.tokens / 1000).toStringAsFixed(1).replaceAll('.', ',')} mil tokens',
    ].join(' · ');

    return Container(
      margin: const EdgeInsets.symmetric(vertical: 5),
      decoration: BoxDecoration(color: p.panel, borderRadius: BorderRadius.circular(10), border: Border.all(color: p.line)),
      child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
        InkWell(
          borderRadius: BorderRadius.circular(10),
          onTap: () => setState(() => _open = !_open),
          child: Padding(
            padding: const EdgeInsets.fromLTRB(12, 10, 8, 10),
            child: Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
              Padding(
                padding: const EdgeInsets.only(top: 3),
                child: a.running
                    ? SizedBox(width: 12, height: 12, child: CircularProgressIndicator(strokeWidth: 1.6, color: color))
                    : Icon(a.status == 'completed' ? Icons.check_circle : Icons.cancel, size: 14, color: color),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
                  Text(a.description.isEmpty ? 'Agente' : a.description,
                      style: TextStyle(color: p.text, fontSize: 13.5, fontWeight: FontWeight.w600)),
                  const SizedBox(height: 2),
                  Text([agentStatusText(a), if (counters.isNotEmpty) counters].join(' · '),
                      maxLines: 2, overflow: TextOverflow.ellipsis, style: TextStyle(color: p.muted, fontSize: 12)),
                  const SizedBox(height: 5),
                  Wrap(spacing: 6, runSpacing: 4, children: [
                    Tag(a.engine == 'codex' ? 'Codex' : 'Claude'),
                    if (a.type.isNotEmpty && a.type != 'general-purpose') Tag(a.type),
                    if (a.background) const Tag('2.º plano'),
                  ]),
                ]),
              ),
              Icon(_open ? Icons.expand_less : Icons.expand_more, color: p.muted),
            ]),
          ),
        ),
        if (_open)
          Padding(
            padding: const EdgeInsets.fromLTRB(12, 0, 12, 12),
            child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
              const Divider(),
              const SizedBox(height: 8),
              for (final t in a.tools)
                Padding(
                  padding: const EdgeInsets.only(bottom: 3),
                  child: Row(children: [
                    Icon(
                      t.state == 'ok' ? Icons.check : (t.state == 'error' ? Icons.close : Icons.more_horiz),
                      size: 13,
                      color: t.state == 'error' ? p.bad : p.muted,
                    ),
                    const SizedBox(width: 6),
                    Text(t.name, style: TextStyle(color: p.text, fontSize: 12, fontWeight: FontWeight.w600)),
                    const SizedBox(width: 6),
                    Expanded(
                      child: Text(t.detail,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(color: p.muted, fontSize: 12, fontFamily: 'monospace')),
                    ),
                  ]),
                ),
              if (a.running && a.said.trim().isNotEmpty) ..._block(p, 'A dizer', a.said),
              if (a.summary.trim().isNotEmpty) ..._block(p, 'O que devolveu', a.summary),
              if (a.prompt.trim().isNotEmpty) ..._block(p, 'O pedido que recebeu', a.prompt),
            ]),
          ),
      ]),
    );
  }

  List<Widget> _block(Palette p, String title, String text) => [
        const SizedBox(height: 10),
        Text(title.toUpperCase(),
            style: TextStyle(color: p.muted, fontSize: 10.5, fontWeight: FontWeight.w700, letterSpacing: 0.8)),
        const SizedBox(height: 4),
        SelectableText(text, style: TextStyle(color: p.text, fontSize: 13, height: 1.4)),
      ];
}
