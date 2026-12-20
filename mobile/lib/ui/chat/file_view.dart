// O conteúdo de um ficheiro da lista de uma conversa. O ficheiro não está no
// telemóvel: o hub lê-o onde ele está (nele próprio, ou na máquina da
// conversa, que tem de estar ligada) e manda-o aos blocos. Só para ver.

import 'dart:async';
import 'dart:typed_data';

import 'package:flutter/material.dart';

import '../../api/file_fetch.dart';
import '../../api/file_text.dart';
import '../../api/models.dart';
import '../common.dart';
import '../theme.dart';

class FileViewPage extends StatefulWidget {
  final String session;
  final ConversationFile file;

  /// Onde está, como a lista o diz («em ALS EUPTFWW069»).
  final String where;
  const FileViewPage({super.key, required this.session, required this.file, this.where = ''});

  @override
  State<FileViewPage> createState() => _FileViewPageState();
}

class _FileViewPageState extends State<FileViewPage> {
  Uint8List _bytes = Uint8List(0); // o que já chegou do ficheiro
  String _encoding = '';
  String _kind = ''; // '' enquanto não chega o primeiro bloco
  String _error = '';
  bool _loading = false;
  bool _eof = false;
  int _max = 0;
  bool _wrap = true;
  List<String> _lines = const [];
  String _text = '';
  int _run = 0; // cada «Atualizar» recomeça; as respostas antigas ignoram-se

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _load(restart: true));
  }

  bool get _canLoadMore => _kind == 'text' && !_eof && _bytes.length < _max;

  Future<void> _load({bool restart = false}) async {
    if (_loading && !restart) return;
    final api = AppScope.read(context).api;
    if (api == null) {
      setState(() => _error = 'Sem ligação ao hub.');
      return;
    }
    final run = restart ? ++_run : _run;
    if (restart) _bytes = Uint8List(0);
    setState(() {
      _loading = true;
      _error = '';
      if (restart) {
        _kind = '';
        _lines = const [];
        _text = '';
        _eof = false;
      }
    });
    try {
      final c = await api.sessionFile(widget.session, widget.file, offset: _bytes.length);
      if (!mounted || run != _run) return;
      if (c.offset == 0) {
        _kind = c.kind;
        _encoding = c.encoding;
      }
      _bytes = Uint8List(_bytes.length + c.data.length)
        ..setAll(0, _bytes)
        ..setAll(_bytes.length, c.data);
      _eof = c.eof;
      _max = c.max;
      _text = decodeFileText(_bytes, _encoding, complete: _eof);
      _lines = fileLines(_text);
      setState(() => _loading = false);
    } catch (e) {
      if (!mounted || run != _run) return;
      setState(() {
        _loading = false;
        _error = errorText(e);
      });
    }
  }

  /// Descarrega o ficheiro inteiro para o aparelho e entrega-o a outra app
  /// (o leitor de PDF, o Excel, a galeria...).
  Future<void> _openOutside() async {
    final app = AppScope.read(context);
    final api = app.api;
    if (api == null) return showError(context, 'Sem ligação ao hub.');
    final received = ValueNotifier<int>(0);
    var cancelled = false;
    var open = true; // o aviso de progresso está no ecrã
    final nav = Navigator.of(context, rootNavigator: true);
    unawaited(showDialog<void>(
      context: context,
      barrierDismissible: false,
      builder: (c) => AlertDialog(
        title: const Text('A descarregar'),
        content: Row(children: [
          const SizedBox(width: 22, height: 22, child: CircularProgressIndicator(strokeWidth: 2.5)),
          const SizedBox(width: 16),
          Expanded(
            child: ValueListenableBuilder<int>(
              valueListenable: received,
              builder: (_, n, child) => Text('${widget.file.name}\n${fmtBytes(n)}'),
            ),
          ),
        ]),
        actions: [TextButton(onPressed: () => cancelled = true, child: const Text('Cancelar'))],
      ),
    ).whenComplete(() => open = false));
    Object? error;
    try {
      final file = await fetchSessionFile(api, app.device, widget.session, widget.file,
          onProgress: (n) => received.value = n, cancelled: () => cancelled);
      await app.device.open(file);
    } on FetchCancelled {
      // nada a dizer
    } catch (e) {
      error = e;
    }
    if (open) nav.pop();
    received.dispose();
    if (error != null && mounted) showError(context, error);
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final f = widget.file;
    final outside = AppScope.of(context).hub.filesRaw && _kind != 'missing';
    final under = [if (widget.where.isNotEmpty) widget.where, if (f.dir.isNotEmpty) f.dir].join(' · ');
    final text = Theme.of(context).textTheme;
    return Scaffold(
      appBar: AppBar(
        titleSpacing: Navigator.canPop(context) ? 0 : 16, // com a seta de voltar, o título encosta a ela
        title: Column(crossAxisAlignment: CrossAxisAlignment.start, mainAxisSize: MainAxisSize.min, children: [
          Text(f.name, maxLines: 1, overflow: TextOverflow.ellipsis, style: text.titleMedium?.copyWith(fontSize: 16)),
          if (under.isNotEmpty)
            Text(under,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: text.bodySmall?.copyWith(fontSize: 12, color: p.muted)),
        ]),
        actions: [
          if (_kind == 'text' && _lines.isNotEmpty)
            IconButton(
              tooltip: _wrap ? 'Não quebrar as linhas' : 'Quebrar as linhas',
              isSelected: _wrap,
              icon: const Icon(Icons.wrap_text),
              onPressed: () => setState(() => _wrap = !_wrap),
            ),
          if (_kind == 'text' && _text.isNotEmpty)
            IconButton(
              tooltip: 'Copiar o conteúdo',
              icon: const Icon(Icons.copy),
              onPressed: () => copyText(context, _text, _eof ? 'Conteúdo copiado.' : 'Copiada a parte carregada.'),
            ),
          // À vista e não no menu: um PDF feito só de texto abre aqui como
          // texto, e o que se quer é o leitor de PDF.
          if (outside)
            IconButton(
              tooltip: 'Abrir noutra app',
              icon: const Icon(Icons.open_in_new),
              onPressed: _openOutside,
            ),
          PopupMenuButton<String>(
            tooltip: 'Mais',
            onSelected: (v) => v == 'path' ? copyText(context, f.path, 'Caminho copiado.') : _load(restart: true),
            itemBuilder: (_) => const [
              PopupMenuItem(value: 'path', child: Text('Copiar o caminho')),
              PopupMenuItem(value: 'reload', child: Text('Atualizar')),
            ],
          ),
        ],
      ),
      body: SafeArea(top: false, child: _body(p)),
    );
  }

  Widget _body(Palette p) {
    if (_error.isNotEmpty && _kind.isEmpty) {
      return EmptyState(
        icon: Icons.cloud_off_outlined,
        text: _error,
        action: OutlinedButton(onPressed: () => _load(restart: true), child: const Text('Tentar outra vez')),
      );
    }
    switch (_kind) {
      case '':
        return const Center(child: CircularProgressIndicator());
      case 'missing':
        return const EmptyState(icon: Icons.delete_outline, text: 'O ficheiro já não existe nessa máquina.');
      case 'binary':
        final outside = AppScope.of(context).hub.filesRaw;
        return EmptyState(
          icon: Icons.insert_drive_file_outlined,
          text: outside
              ? 'Não é um ficheiro de texto: não se pode mostrar aqui, mas podes abri-lo noutra app.'
              : 'Não é um ficheiro de texto: não se pode mostrar aqui.',
          action: outside
              ? FilledButton.icon(
                  onPressed: _openOutside,
                  icon: const Icon(Icons.open_in_new, size: 18),
                  label: const Text('Abrir noutra app'),
                )
              : null,
        );
      case 'text':
        break;
      default:
        return EmptyState(icon: Icons.help_outline, text: 'Resposta do hub que esta versão da app não conhece ($_kind).');
    }
    if (_lines.isEmpty && _eof) {
      return const EmptyState(icon: Icons.insert_drive_file_outlined, text: 'O ficheiro está vazio.');
    }
    final mono = TextStyle(fontFamily: 'monospace', fontSize: 12.5, height: 1.45, color: p.text);
    final gutter = '${_lines.length}'.length;
    final list = SelectionArea(
      child: ListView.builder(
        padding: const EdgeInsets.symmetric(vertical: 8),
        itemCount: _lines.length + 1,
        itemBuilder: (context, i) => i == _lines.length ? _footer(p) : _line(i, gutter, mono, p),
      ),
    );
    if (_wrap) return list;
    // Sem quebra: a largura é a da linha mais comprida, e desliza-se de lado.
    final longest = _lines.fold<int>(0, (m, l) => l.length > m ? l.length : m);
    final tp = TextPainter(
        text: TextSpan(text: 'M', style: mono), textDirection: TextDirection.ltr, textScaler: MediaQuery.textScalerOf(context))
      ..layout();
    final width = (longest + gutter + 4) * tp.width + 32;
    tp.dispose();
    return LayoutBuilder(
      builder: (context, box) => SingleChildScrollView(
        scrollDirection: Axis.horizontal,
        child: SizedBox(width: width < box.maxWidth ? box.maxWidth : width, child: list),
      ),
    );
  }

  Widget _line(int i, int gutter, TextStyle mono, Palette p) => Padding(
        padding: const EdgeInsets.symmetric(horizontal: 12),
        child: Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
          SelectionContainer.disabled(
            child: Text('${i + 1}'.padLeft(gutter), style: mono.copyWith(color: p.muted)),
          ),
          const SizedBox(width: 12),
          Expanded(
            child: Text(_lines[i].isEmpty ? ' ' : _lines[i].replaceAll('\t', '    '),
                softWrap: _wrap, overflow: TextOverflow.visible, style: mono),
          ),
        ]),
      );

  Widget _footer(Palette p) {
    final size = fmtBytes(_bytes.length);
    final note = TextStyle(color: p.muted, fontSize: 12);
    Widget child;
    if (_loading) {
      child = const SizedBox(width: 20, height: 20, child: CircularProgressIndicator(strokeWidth: 2));
    } else if (_error.isNotEmpty) {
      child = Column(mainAxisSize: MainAxisSize.min, children: [
        Text(_error, textAlign: TextAlign.center, style: TextStyle(color: p.bad, fontSize: 13)),
        const SizedBox(height: 8),
        OutlinedButton(onPressed: _load, child: const Text('Tentar outra vez')),
      ]);
    } else if (_canLoadMore) {
      child = OutlinedButton(onPressed: _load, child: Text('Carregar mais (já tem $size)'));
    } else if (!_eof) {
      child = Text('O ficheiro é maior: aqui só se veem os primeiros ${fmtBytes(_max)}.', style: note);
    } else {
      child = Text('Fim do ficheiro · ${_lines.length} ${_lines.length == 1 ? 'linha' : 'linhas'} · $size', style: note);
    }
    return SelectionContainer.disabled(
      child: Padding(padding: const EdgeInsets.fromLTRB(16, 16, 16, 8), child: Center(child: child)),
    );
  }
}

/// Um tamanho por extenso: «812 B», «3,4 KB», «2 MB».
String fmtBytes(int n) {
  if (n < 1024) return '$n B';
  String one(double v) => v >= 10 || v == v.roundToDouble() ? v.round().toString() : v.toStringAsFixed(1).replaceAll('.', ',');
  if (n < 1024 * 1024) return '${one(n / 1024)} KB';
  return '${one(n / (1024 * 1024))} MB';
}
