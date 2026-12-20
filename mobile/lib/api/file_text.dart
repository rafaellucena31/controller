// Passa os bytes de um ficheiro a texto, para o ver. O hub diz se o ficheiro
// começa com a marca de UTF-16; o resto decide-se aqui: UTF-8 se for válido,
// senão um byte por letra (Windows-1252 / Latin-1), como muito código antigo.

import 'dart:convert';
import 'dart:typed_data';

/// [complete]: os bytes vão até ao fim do ficheiro. Sem isso, o último
/// carácter pode ter ficado a meio e é deixado para o bloco seguinte.
String decodeFileText(Uint8List bytes, String encoding, {required bool complete}) {
  if (encoding == 'utf-16le' || encoding == 'utf-16be') {
    final little = encoding == 'utf-16le';
    final units = <int>[];
    for (var i = 2; i + 1 < bytes.length; i += 2) {
      units.add(little ? bytes[i] | (bytes[i + 1] << 8) : (bytes[i] << 8) | bytes[i + 1]);
    }
    // Meio par no fim de um bloco: fica para o seguinte.
    if (!complete && units.isNotEmpty && units.last >= 0xD800 && units.last <= 0xDBFF) units.removeLast();
    return String.fromCharCodes(units);
  }
  var end = bytes.length;
  if (!complete) end -= _cutTail(bytes);
  final view = Uint8List.sublistView(bytes, 0, end);
  try {
    return utf8.decode(view); // tira sozinho a marca de UTF-8 do princípio
  } on FormatException {
    return latin1.decode(view);
  }
}

/// Quantos bytes do fim pertencem a um carácter UTF-8 que ainda não chegou
/// inteiro.
int _cutTail(Uint8List b) {
  for (var back = 1; back <= 3 && back <= b.length; back++) {
    final c = b[b.length - back];
    if (c & 0xC0 == 0x80) continue; // um byte de continuação: o início está mais atrás
    final need = c >= 0xF0 ? 4 : c >= 0xE0 ? 3 : c >= 0xC0 ? 2 : 1;
    return need > back ? back : 0;
  }
  return 0;
}

/// As linhas de um texto, sem o fim de linha (\n ou \r\n). Um texto que acaba
/// em fim de linha não ganha uma linha vazia a mais.
List<String> fileLines(String text) {
  if (text.isEmpty) return const [];
  final lines = text.split('\n');
  if (lines.last.isEmpty) lines.removeLast();
  return [for (final l in lines) l.endsWith('\r') ? l.substring(0, l.length - 1) : l];
}
