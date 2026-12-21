// Uma imagem da conversa em ecrã inteiro: aproximar com dois dedos, arrastar,
// e abrir noutra app (a galeria, para a guardar ou partilhar).

import 'dart:typed_data';

import 'package:flutter/material.dart';

import '../../api/models.dart';
import '../common.dart';
import '../theme.dart';
import 'file_view.dart' show fmtBytes;

class ImagePage extends StatelessWidget {
  final ChatImage image;
  final Uint8List bytes;
  const ImagePage({super.key, required this.image, required this.bytes});

  Future<void> _openOutside(BuildContext context) async {
    final app = AppScope.read(context);
    await guard(context, () async {
      final file = await app.device.newFile(image.name.isEmpty ? 'imagem.png' : image.name);
      await file.writeAsBytes(bytes, flush: true);
      await app.device.open(file);
    });
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final details = [
      if (image.width > 0) '${image.width} × ${image.height}',
      fmtBytes(bytes.length),
      if (image.host.isNotEmpty) image.host,
    ].join(' · ');
    return Scaffold(
      backgroundColor: Colors.black,
      appBar: AppBar(
        title: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Text(image.name.isEmpty ? 'Imagem' : image.name, style: const TextStyle(fontSize: 15), overflow: TextOverflow.ellipsis),
          Text(details, style: TextStyle(fontSize: 11.5, color: p.muted)),
        ]),
        actions: [
          IconButton(
            tooltip: 'Abrir noutra app',
            icon: const Icon(Icons.open_in_new),
            onPressed: () => _openOutside(context),
          ),
        ],
      ),
      body: SafeArea(
        child: InteractiveViewer(
          minScale: 1,
          maxScale: 8,
          child: Center(child: Image.memory(bytes, gaplessPlayback: true, filterQuality: FilterQuality.medium)),
        ),
      ),
    );
  }
}
