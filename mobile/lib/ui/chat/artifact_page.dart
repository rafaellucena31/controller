// A cópia que o hub guarda de um artefacto do claude.ai: a lista dos ficheiros
// e o conteúdo de cada um (texto ou imagem). Abre-se com «/copia <link>».
//
// Diferente da app de secretária: lá a cópia é mostrada como página, numa
// janela sem rede. Aqui mostra-se o conteúdo dos ficheiros; para ver a página
// a correr há «Abrir no claude.ai».

import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/material.dart';

import '../../api/models.dart';
import '../common.dart';
import '../theme.dart';

class ArtifactPage extends StatefulWidget {
  final String url;
  const ArtifactPage({super.key, required this.url});

  @override
  State<ArtifactPage> createState() => _ArtifactPageState();
}

class _ArtifactPageState extends State<ArtifactPage> {
  ArtifactMeta? _meta;
  String _error = '';
  String _status = 'A procurar a cópia no hub…';

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _load());
  }

  Future<void> _load({bool refetch = false}) async {
    final api = AppScope.read(context).api;
    if (api == null) return setState(() => _error = 'Sem ligação ao hub.');
    setState(() {
      _error = '';
      _status = 'A procurar a cópia no hub…';
      if (!refetch) _meta = null;
    });
    try {
      var r = await api.artifactFiles(widget.url);
      if (!mounted) return;
      if (r['cached'] != true || refetch) {
        if (r['cached'] != true && r['fetch'] != true) {
          throw 'O hub não tem cópia deste artefacto e não está configurado para o ir buscar (--artifacts).';
        }
        final ok = await confirm(context,
            title: 'Buscar o artefacto ao claude.ai?',
            message: 'O hub faz um pedido curto (Haiku) com a conta dele para ler o artefacto.',
            ok: 'Buscar');
        if (!mounted) return;
        if (!ok) {
          if (_meta == null) Navigator.of(context).maybePop();
          return;
        }
        setState(() => _status = 'A buscar o artefacto ao claude.ai pelo hub…');
        r = await api.artifactFetch(widget.url);
        if (!mounted) return;
      }
      if (r['artifact'] is! Map) throw 'O hub não devolveu a cópia.';
      setState(() => _meta = ArtifactMeta.fromJson(asJson(r['artifact'])));
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final m = _meta;
    return Scaffold(
      appBar: AppBar(
        title: Text(m == null ? 'Artefacto' : (m.title.isEmpty ? 'Artefacto' : m.title)),
        actions: [
          if (m != null) ...[
            IconButton(
              tooltip: 'Atualizar',
              icon: const Icon(Icons.refresh),
              // Uma cópia publicada pelo hub já está em dia; só a buscada se volta a buscar.
              onPressed: () => _load(refetch: m.source == 'fetch'),
            ),
            IconButton(
              tooltip: 'Abrir no claude.ai',
              icon: const Icon(Icons.open_in_new),
              onPressed: () => openLink(context, m.url.isEmpty ? widget.url : m.url),
            ),
          ],
        ],
      ),
      body: _error.isNotEmpty
          ? EmptyState(
              icon: Icons.error_outline,
              text: _error,
              action: OutlinedButton(onPressed: _load, child: const Text('Tentar de novo')),
            )
          : m == null
              ? Center(
                  child: Column(mainAxisSize: MainAxisSize.min, children: [
                    const CircularProgressIndicator(),
                    const SizedBox(height: 16),
                    Text(_status, style: TextStyle(color: p.muted)),
                  ]),
                )
              : ListView(children: [
                  Padding(
                    padding: const EdgeInsets.fromLTRB(16, 14, 16, 4),
                    child: Text(
                      '${m.source == 'fetch' ? 'Cópia buscada ao claude.ai' : 'Cópia guardada no hub'}'
                      '${m.updated == null ? '' : ' · ${fmtTime(m.updated)}'}',
                      style: TextStyle(color: p.muted, fontSize: 13),
                    ),
                  ),
                  if (m.files.isEmpty)
                    const SizedBox(
                        height: 240,
                        child: EmptyState(icon: Icons.folder_open_outlined, text: 'A cópia não tem ficheiros.')),
                  for (final f in m.files)
                    ListTile(
                      dense: false,
                      leading: const Icon(Icons.insert_drive_file_outlined),
                      title: Text(f.path, style: const TextStyle(fontFamily: 'monospace', fontSize: 13.5)),
                      subtitle: Text('${(f.size / 1024).toStringAsFixed(1)} KB',
                          style: TextStyle(color: p.muted, fontSize: 12)),
                      trailing: const Icon(Icons.chevron_right),
                      onTap: () => Navigator.of(context).push(MaterialPageRoute<void>(
                          builder: (_) => _ArtifactFilePage(id: m.id, path: f.path))),
                    ),
                ]),
    );
  }
}

class _ArtifactFilePage extends StatefulWidget {
  final String id;
  final String path;
  const _ArtifactFilePage({required this.id, required this.path});

  @override
  State<_ArtifactFilePage> createState() => _ArtifactFilePageState();
}

class _ArtifactFilePageState extends State<_ArtifactFilePage> {
  String _error = '';
  String _type = '';
  Uint8List? _bytes;
  String? _text;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _load());
  }

  Future<void> _load() async {
    final api = AppScope.read(context).api;
    if (api == null) return setState(() => _error = 'Sem ligação ao hub.');
    try {
      final r = await api.artifactFile(widget.id, widget.path);
      final bytes = base64Decode(str(r['data']));
      String? text;
      final type = str(r['media_type']);
      if (!type.startsWith('image/')) {
        try {
          text = utf8.decode(bytes);
        } catch (_) {}
      }
      if (mounted) {
        setState(() {
          _type = type;
          _bytes = bytes;
          _text = text;
        });
      }
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Scaffold(
      appBar: AppBar(
        title: Text(widget.path, style: const TextStyle(fontSize: 15)),
        actions: [
          if (_text != null)
            IconButton(tooltip: 'Copiar', icon: const Icon(Icons.copy), onPressed: () => copyText(context, _text!)),
        ],
      ),
      body: _error.isNotEmpty
          ? EmptyState(icon: Icons.error_outline, text: _error)
          : _bytes == null
              ? const Center(child: CircularProgressIndicator())
              : _type.startsWith('image/') && _type != 'image/svg+xml'
                  ? InteractiveViewer(child: Center(child: Image.memory(_bytes!)))
                  : _text != null
                      ? SingleChildScrollView(
                          padding: const EdgeInsets.all(14),
                          child: SelectableText(_text!,
                              style: TextStyle(fontFamily: 'monospace', fontSize: 12.5, height: 1.4, color: p.text)),
                        )
                      : EmptyState(
                          icon: Icons.insert_drive_file_outlined,
                          text: 'Este ficheiro ($_type) não se pode mostrar aqui.'),
    );
  }
}
