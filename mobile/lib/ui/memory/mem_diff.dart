// Diferenças entre duas versões de uma nota, linha a linha, como na app de
// secretária (memory.tsx: noteText, lineDiff, NoteDiff).

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../common.dart';
import '../theme.dart';
import 'mem_common.dart';

/// O texto inteiro de uma nota, para comparar versões.
String noteText(MemNote? n) => n == null ? '' : '${n.description}\n[${n.type}]\n\n${n.body}';

class DiffLine {
  /// ' ' igual, '+' entrou, '-' saiu.
  final String kind;
  final String text;
  const DiffLine(this.kind, this.text);
}

/// Diferenças linha a linha (LCS); em textos muito grandes, tudo sai e tudo entra.
List<DiffLine> lineDiff(String a, String b) {
  final x = a.isEmpty ? <String>[] : a.split('\n');
  final y = b.isEmpty ? <String>[] : b.split('\n');
  if (x.length * y.length > 400000) {
    return [for (final l in x) DiffLine('-', l), for (final l in y) DiffLine('+', l)];
  }
  final m = x.length, n = y.length;
  final dp = List.generate(m + 1, (_) => List<int>.filled(n + 1, 0));
  for (var i = m - 1; i >= 0; i--) {
    for (var j = n - 1; j >= 0; j--) {
      dp[i][j] = x[i] == y[j] ? dp[i + 1][j + 1] + 1 : (dp[i + 1][j] >= dp[i][j + 1] ? dp[i + 1][j] : dp[i][j + 1]);
    }
  }
  final out = <DiffLine>[];
  var i = 0, j = 0;
  while (i < m && j < n) {
    if (x[i] == y[j]) {
      out.add(DiffLine(' ', x[i]));
      i++;
      j++;
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      out.add(DiffLine('-', x[i++]));
    } else {
      out.add(DiffLine('+', y[j++]));
    }
  }
  while (i < m) {
    out.add(DiffLine('-', x[i++]));
  }
  while (j < n) {
    out.add(DiffLine('+', y[j++]));
  }
  return out;
}

/// As diferenças entre duas notas; null = a nota não existe desse lado.
class NoteDiff extends StatelessWidget {
  final MemNote? before;
  final MemNote? after;
  const NoteDiff({super.key, this.before, this.after});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final lines = lineDiff(noteText(before), noteText(after));
    return Container(
      width: double.infinity,
      margin: const EdgeInsets.symmetric(vertical: 6),
      decoration: BoxDecoration(color: p.bg, borderRadius: BorderRadius.circular(8), border: Border.all(color: p.line)),
      clipBehavior: Clip.antiAlias,
      child: lines.isEmpty
          ? Padding(padding: const EdgeInsets.all(10), child: Text('Sem diferenças.', style: TextStyle(color: p.muted)))
          : Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
              for (final d in lines)
                Container(
                  color: d.kind == '+'
                      ? p.ok.withValues(alpha: 0.16)
                      : (d.kind == '-' ? p.bad.withValues(alpha: 0.16) : null),
                  padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 1),
                  // As linhas compridas partem em vez de obrigarem a deslizar para o lado.
                  child: Text('${d.kind} ${d.text}',
                      style: TextStyle(
                          fontFamily: 'monospace',
                          fontSize: 12.5,
                          height: 1.4,
                          color: d.kind == ' ' ? p.muted : p.text)),
                ),
            ]),
    );
  }
}

/// Página das diferenças. Cada lado ou já se sabe ([before], [after]) ou é a
/// nota tal como está agora, que se vai buscar ([loadBefore], [loadAfter]).
class DiffPage extends StatefulWidget {
  final String title;
  final MemNote? before;
  final MemNote? after;
  final Future<MemNote> Function()? loadBefore;
  final Future<MemNote> Function()? loadAfter;

  /// Com [loadAfter]: a versão que a entrada deixou, para avisar se a nota
  /// voltou a mudar depois.
  final String entryVersion;

  const DiffPage({
    super.key,
    required this.title,
    this.before,
    this.after,
    this.loadBefore,
    this.loadAfter,
    this.entryVersion = '',
  });

  @override
  State<DiffPage> createState() => _DiffPageState();
}

class _DiffPageState extends State<DiffPage> {
  late MemNote? _before = widget.before;
  late MemNote? _after = widget.after;
  late bool _loading = widget.loadBefore != null || widget.loadAfter != null;

  @override
  void initState() {
    super.initState();
    if (_loading) _load();
  }

  /// A nota atual; se já não existir, compara-se com nada.
  Future<MemNote?> _current(Future<MemNote> Function() load) async {
    try {
      return await load();
    } catch (_) {
      return null;
    }
  }

  Future<void> _load() async {
    final before = widget.loadBefore == null ? _before : await _current(widget.loadBefore!);
    final after = widget.loadAfter == null ? _after : await _current(widget.loadAfter!);
    if (!mounted) return;
    setState(() {
      _before = before;
      _after = after;
      _loading = false;
    });
  }

  @override
  Widget build(BuildContext context) {
    final moved = widget.loadAfter != null &&
        !_loading &&
        _after != null &&
        widget.entryVersion.isNotEmpty &&
        _after!.version != widget.entryVersion;
    return Scaffold(
      appBar: AppBar(title: Text(widget.title)),
      body: ListView(padding: const EdgeInsets.all(12), children: [
        if (_loading) const Waiting() else NoteDiff(before: _before, after: _after),
        if (moved) const Hint('A nota voltou a mudar depois disto: as diferenças são até à versão atual.'),
      ]),
    );
  }
}

/// Página só de leitura com o texto de uma nota em Markdown (nota no lixo,
/// texto de uma proposta).
class NoteTextPage extends StatelessWidget {
  final String title;
  final MemNote note;
  const NoteTextPage({super.key, required this.title, required this.note});

  @override
  Widget build(BuildContext context) => Scaffold(
        appBar: AppBar(title: Text(title)),
        body: ListView(padding: const EdgeInsets.all(16), children: [
          if (note.description.isNotEmpty) ...[
            Text(note.description, style: const TextStyle(fontWeight: FontWeight.w600)),
            const SizedBox(height: 10),
          ],
          if (note.body.isEmpty) const Hint('Sem texto.') else Md(note.body),
        ]),
      );
}
