// As imagens que o modelo mostra numa conversa (um ficheiro da máquina ou um
// print do ecrã dela). O evento e o histórico só trazem a referência; os bytes
// vêm do hub aos blocos (image.get) e ficam em memória, para a conversa não os
// ir buscar outra vez a cada desenho.

import 'dart:typed_data';

import '../core/agent_client.dart';
import 'hub_api.dart';
import 'models.dart';

/// Descarrega uma imagem inteira.
Future<Uint8List> fetchImage(HubApi api, String id) async {
  final out = BytesBuilder(copy: false);
  while (true) {
    final b = await api.imageBlock(id, out.length);
    if (b.offset != out.length) throw AgentException('O hub respondeu com outra parte da imagem.');
    out.add(b.data);
    if (b.eof) break;
    // Um bloco vazio sem ser o fim não acabava nunca.
    if (b.data.isEmpty) throw AgentException('O hub deixou de mandar a imagem a meio.');
  }
  if (out.isEmpty) throw AgentException('A imagem veio vazia.');
  return out.takeBytes();
}

/// As imagens já descarregadas, as usadas há menos tempo primeiro a sair
/// quando passam de [maxBytes].
class ChatImages {
  final int maxBytes;
  ChatImages({this.maxBytes = 64 << 20});

  final _done = <String, Uint8List>{}; // por ordem de uso (a mais antiga primeiro)
  final _loading = <String, Future<Uint8List>>{};
  int _bytes = 0;

  /// Os bytes, se já cá estão.
  Uint8List? peek(ChatImage image) {
    final b = _done.remove(image.id);
    if (b != null) _done[image.id] = b;
    return b;
  }

  /// Os bytes da imagem; dois pedidos da mesma ao mesmo tempo dão um só
  /// descarregamento. Um erro não fica guardado: a seguir tenta-se outra vez.
  Future<Uint8List> get(HubApi api, ChatImage image) {
    final have = peek(image);
    if (have != null) return Future.value(have);
    return _loading[image.id] ??= fetchImage(api, image.id).then((b) {
      _done[image.id] = b;
      _bytes += b.length;
      while (_bytes > maxBytes && _done.length > 1) {
        _bytes -= _done.remove(_done.keys.first)!.length;
      }
      return b;
    }).whenComplete(() {
      // Com chavetas: devolver daqui o próprio pedido punha-o à espera de si mesmo.
      _loading.remove(image.id);
    });
  }

  void clear() {
    _done.clear();
    _bytes = 0;
  }
}
