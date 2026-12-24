// A área «Concluídas»: as conversas com uma resposta por ver, de todas as
// instâncias em que a app está (as duas empresas), com o princípio da resposta
// e uma caixa para continuar dali.
//
//   turn.watch ──► pedido novo? ──► no ecrã, com a app à frente? ── sim ──► visto
//                                          │ não
//                                          ▼
//          perfil.unseen + perfil.done ──► cartão, conta na lateral, notificação
//
// Um cartão sai quando a conversa se abre (ChatStore.show) ou quando se lhe
// responde pelo cartão; volta quando esse pedido acabar.

import 'dart:async';

import '../api/models.dart';
import '../core/agent_client.dart';
import 'app_state.dart';

/// Um cartão: uma conversa com resposta por ver.
class DoneItem {
  final String session;
  final String instance;
  final String project;
  final String projectName;
  final String machine;
  final String title;
  final String engine;
  final DateTime? ended;
  final bool error;
  final String summary;
  final String question;

  const DoneItem({
    required this.session,
    required this.instance,
    this.project = '',
    this.projectName = '',
    this.machine = '',
    this.title = '',
    this.engine = '',
    this.ended,
    this.error = false,
    this.summary = '',
    this.question = '',
  });

  factory DoneItem.of(DoneTurn d) => DoneItem(
        session: d.session,
        instance: d.instance,
        project: d.project,
        projectName: d.projectName,
        machine: d.machine,
        title: d.title,
        engine: d.engine,
        ended: d.ended,
        error: d.error,
        summary: d.summary,
        question: d.question,
      );
}

class DoneStore {
  final AppState app;
  DoneStore(this.app);

  /// Um pedido acabou e ficou por ver. [here]: na instância da ligação.
  void Function(DoneTurn d, bool here)? onDone;

  /// Quantas notificações se guardam no máximo (as mais antigas saem).
  static const cap = 300;

  /// As conversas a que se está a responder pelo cartão (até o pedido começar).
  final Set<String> sending = {};

  /// As notificações mostradas que ainda não se tiraram.
  final Set<String> _posted = {};

  /// Os cartões, do mais recente para o mais antigo. Uma conversa desta
  /// instância usa o que a lista dela diz (o título pode ter mudado); uma de
  /// outra, o que o hub disse no turn.watch.
  List<DoneItem> get items {
    final p = app.profile;
    if (p == null || p.unseen.isEmpty) return const [];
    final byId = {
      for (final list in app.sessions.values)
        for (final s in list) s.id: s
    };
    final out = <DoneItem>[];
    for (final key in p.unseen) {
      final d = p.done[key];
      final s = byId[key];
      if (s != null) {
        final same = d != null && d.instance == app.instance;
        out.add(DoneItem(
          session: s.id,
          instance: app.instance,
          project: s.project,
          projectName: app.project(s.project)?.name ?? (same ? d.projectName : ''),
          machine: app.machineOf(s),
          title: s.title,
          engine: s.engine,
          ended: (same ? d.ended : null) ?? s.updated,
          error: same && d.error,
          summary: same ? d.summary : '',
          question: same ? d.question : '',
        ));
      } else if (d != null && (d.instance != app.instance || !app.sessions.containsKey(d.project))) {
        // De outra instância, ou desta mas a lista do projeto ainda não
        // chegou. Desta e com a lista já cá, a conversa foi apagada.
        out.add(DoneItem.of(d));
      }
    }
    out.sort((a, b) {
      final x = a.ended, y = b.ended;
      if (x == null || y == null) return x == null ? (y == null ? 0 : 1) : -1;
      return y.compareTo(x);
    });
    return out;
  }

  int get count => items.length;

  /// O que o hub diz em turn.watch.
  void onList(List<DoneTurn> list) {
    final p = app.profile;
    if (p == null) return;
    var changed = false;
    var since = DateTime.tryParse(p.doneSince);
    if (since == null) {
      // A primeira vez: o que acabou antes não fica por ver.
      since = DateTime.now().toUtc();
      p.doneSince = since.toIso8601String();
      changed = true;
    }
    final fresh = <DoneTurn>[];
    for (final d in list.reversed) {
      if (d.session.isEmpty) continue;
      final old = p.done[d.session];
      if (old != null && old.turn == d.turn) {
        // O mesmo pedido: só o título, o projeto ou a máquina podem ter mudado.
        if (old.title != d.title || old.project != d.project || old.machine != d.machine) {
          p.done[d.session] = d;
          changed = true;
        }
        continue;
      }
      p.done[d.session] = d;
      changed = true;
      final ended = d.ended;
      if (ended != null && ended.isBefore(since)) continue;
      final here = d.instance == app.instance;
      if (app.chats.doneByHub(d.session, here: here)) fresh.add(d);
    }
    if (p.done.length > cap) {
      final old = p.done.values.toList()
        ..sort((a, b) => (a.ended ?? DateTime(0)).compareTo(b.ended ?? DateTime(0)));
      for (final d in old.take(p.done.length - cap)) {
        p.done.remove(d.session);
      }
    }
    if (changed) {
      unawaited(app.settings.save().catchError((_) {}));
      app.touch();
    }
    for (final d in fresh) {
      onDone?.call(d, d.instance == app.instance);
    }
  }

  /// Mostra a notificação de um pedido acabado.
  void post(String key, {required String title, required String text, String detail = ''}) {
    _posted.add(key);
    // Bloqueada, a notificação não diz de que conversa é nem o que ela tem.
    if (app.hubs.lock.locked) (title, text, detail) = ('COMPILOT', 'Um pedido acabou.', '');
    unawaited(app.device.notify(key, title: title, text: text, detail: detail).catchError((_) {}));
  }

  /// A conversa [key] foi vista (ou apagada): a notificação dela sai.
  void seen(String key) {
    if (!_posted.remove(key)) return;
    unawaited(app.device.cancelNotice(key).catchError((_) {}));
  }

  /// Tira todos os cartões (marca tudo como visto).
  void seeAll() {
    for (final it in items) {
      app.chats.markSeen(it.session);
    }
  }

  /// Responde pelo cartão: o pedido segue para a conversa sem a abrir. Numa
  /// desta instância vai pela fila dela (como se fosse escrito lá); numa de
  /// outra vai direto ao hub, que o corre nessa instância. Completa quando o
  /// pedido começou (e o cartão saiu); lança se não começou.
  Future<void> reply(DoneItem it, String text) async {
    final prompt = text.trim();
    if (prompt.isEmpty) return;
    final a = app.api;
    if (a == null || !app.connected) throw AgentException('Sem ligação ao hub: a resposta não seguiu.');
    if (it.instance == app.instance) {
      final s = app.session(it.session);
      if (s != null) {
        app.chats.send(app.chats.forSession(s), prompt);
        app.chats.markSeen(it.session);
        return;
      }
    }
    if (!app.hub.turnDone) {
      throw AgentException('Este hub ainda não aceita respostas a conversas de outra empresa: atualiza-o.');
    }
    sending.add(it.session);
    app.touch();
    final started = Completer<void>();
    // O pedido continua no hub sem a app (detach): daqui só interessa que começou.
    unawaited(a.send(_params(it, prompt), (ev) {
      if (!started.isCompleted && str(ev['type']) == 'compilot_session') started.complete();
    }).then((_) {
      if (!started.isCompleted) started.complete();
    }, onError: (Object e) {
      if (!started.isCompleted) started.completeError(e);
    }));
    try {
      await started.future;
      app.chats.markSeen(it.session);
    } finally {
      sending.remove(it.session);
      app.touch();
    }
  }

  /// O chat.send de uma resposta a uma conversa de outra instância, com as
  /// opções de um pedido feito na app (as mesmas que a caixa da conversa usa).
  Json _params(DoneItem it, String prompt) {
    final o = app.settings.options;
    final s = app.settings;
    final codex = it.engine == 'codex';
    final model = codex ? o.codexModel : (o.model.isNotEmpty ? o.model : s.defaultModel);
    final effort = codex ? o.codexEffort : (o.effort.isNotEmpty ? o.effort : s.defaultEffort);
    final via = it.machine == hubMachine ? '' : it.machine;
    return {
      'instance': it.instance,
      'project': it.project,
      'session': it.session,
      'prompt': prompt,
      'detach': true,
      'mode': o.mode == 'plan' ? 'plan' : 'bypassPermissions',
      if (o.mode == 'readonly') 'memory': 'read',
      if (model.isNotEmpty) 'model': model,
      if (effort.isNotEmpty) 'effort': effort,
      if (via.isNotEmpty) 'machine': via,
      if (via.isNotEmpty && o.mode == 'bypassPermissions') 'machine_write': true,
    };
  }
}
