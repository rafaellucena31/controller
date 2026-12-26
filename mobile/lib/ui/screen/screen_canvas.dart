import 'dart:typed_data';
import 'dart:ui' as ui;

/// Descodifica uma imagem (JPEG ou PNG). Quem recebe liberta-a.
Future<ui.Image> decodeImage(Uint8List bytes) async {
  final codec = await ui.instantiateImageCodec(bytes);
  try {
    return (await codec.getNextFrame()).image;
  } finally {
    codec.dispose();
  }
}

/// Uma imagem nova: [base] com [piece] desenhado por cima em ([x], [y]), píxel
/// a píxel. Não liberta nenhuma das duas.
Future<ui.Image> pasteImage(ui.Image base, ui.Image piece, int x, int y) async {
  final recorder = ui.PictureRecorder();
  final canvas = ui.Canvas(recorder);
  canvas.drawImage(base, ui.Offset.zero, ui.Paint());
  canvas.drawImage(piece, ui.Offset(x.toDouble(), y.toDouble()), ui.Paint()..blendMode = ui.BlendMode.src);
  final picture = recorder.endRecording();
  try {
    return await picture.toImage(base.width, base.height);
  } finally {
    picture.dispose();
  }
}
