// Descarregar um ficheiro da lista de uma conversa para o aparelho, inteiro e
// tal como está, para o abrir noutra app (um PDF, um Excel, uma imagem: o que
// o visualizador da app não mostra). Vem do hub aos blocos (session.file com
// raw), como o texto, mas vai direto para um ficheiro.

import 'dart:io';

import '../core/agent_client.dart';
import '../core/device.dart';
import 'hub_api.dart';
import 'models.dart';

/// O utilizador desistiu a meio.
class FetchCancelled implements Exception {}

/// Descarrega [file] para a pasta da app e devolve onde ficou. [onProgress]
/// recebe os bytes já recebidos; [cancelled] é perguntado entre blocos.
Future<File> fetchSessionFile(
  HubApi api,
  Device device,
  String session,
  ConversationFile file, {
  void Function(int received)? onProgress,
  bool Function()? cancelled,
}) async {
  final out = await device.newFile(file.name.isEmpty ? file.path : file.name);
  final sink = await out.open(mode: FileMode.write);
  var received = 0;
  var done = false;
  try {
    while (true) {
      if (cancelled?.call() ?? false) throw FetchCancelled();
      final c = await api.sessionFile(session, file, offset: received, raw: true);
      if (c.kind == 'missing') throw AgentException('O ficheiro já não existe nessa máquina.');
      if (c.kind != 'raw') throw AgentException('Este hub não deixa descarregar ficheiros para o aparelho.');
      if (c.offset != received) throw AgentException('O hub respondeu com outra parte do ficheiro.');
      await sink.writeFrom(c.data);
      received += c.data.length;
      onProgress?.call(received);
      if (c.eof) break;
      // Um bloco vazio sem ser o fim não acabava nunca.
      if (c.data.isEmpty) throw AgentException('O hub deixou de mandar o ficheiro a meio.');
    }
    done = true;
    return out;
  } finally {
    await sink.close();
    if (!done) {
      try {
        await out.delete();
      } catch (_) {}
    }
  }
}
