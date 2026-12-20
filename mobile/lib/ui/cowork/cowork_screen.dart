// Coworking: todos os links da instância, agrupados por conversa, e a folha
// de uma conversa para criar e gerir os dela. A lista vem inteira do hub
// (cowork.watch, mantido pelo AppState); aqui só se mostra e se pedem as três
// ações do dono: criar, «pode corrigir a memória» e revogar.
//
// Esta app nunca chama cowork.attach: o porquê está em share_tile.dart.

import 'package:flutter/material.dart';

import '../../api/models.dart';
import '../common.dart';
import '../theme.dart';
import 'cowork_sheet.dart';
import 'share_tile.dart';

class CoworkScreen extends StatelessWidget {
  const CoworkScreen({super.key});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final list = app.cowork;
    final shares = list?.shares ?? const <Share>[];
    final guests = shares.fold<int>(0, (n, s) => n + s.guests.length);

    final Widget body;
    if (!app.connected) {
      body = const EmptyState(icon: Icons.cloud_off_outlined, text: 'Sem ligação ao hub.');
    } else if (list == null) {
      body = const EmptyState(icon: Icons.groups_outlined, text: 'Este hub não tem coworking.');
    } else if (shares.isEmpty && !list.enabled) {
      body = const EmptyState(
        icon: Icons.link_off,
        text: 'Este hub não está ligado a um relay: não há por onde abrir links de coworking.',
      );
    } else if (shares.isEmpty) {
      body = const EmptyState(
        icon: Icons.groups_outlined,
        text: 'Ainda não há links.\n\nUm link abre uma conversa no browser de outra pessoa, com uma password. '
            'Para criar um, abre a conversa e escolhe «Coworking».',
      );
    } else {
      // Um grupo por conversa, pela ordem em que o hub manda (a de criação).
      final groups = <String, List<Share>>{};
      for (final s in shares) {
        groups.putIfAbsent(s.session, () => []).add(s);
      }
      body = ListView(
        padding: const EdgeInsets.fromLTRB(12, 0, 12, 24),
        children: [
          if (!list.enabled)
            const Banner2('Este hub não está ligado a um relay: não dá para criar links novos.', kind: 'warn'),
          for (final g in groups.values) ...[
            _GroupHeader(first: g.first, canCreate: list.enabled),
            for (final s in g)
              Padding(
                padding: const EdgeInsets.only(bottom: 10),
                child: ShareTile(key: ValueKey(s.id), share: s),
              ),
          ],
        ],
      );
    }

    return Align(
      alignment: Alignment.topCenter,
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 820),
        child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 14, 16, 10),
            child: Row(children: [
              Expanded(
                child: Text('Coworking', style: TextStyle(color: p.text, fontSize: 20, fontWeight: FontWeight.w700)),
              ),
              if (shares.isNotEmpty)
                Text(
                  '${shares.length == 1 ? '1 link' : '${shares.length} links'}'
                  '${guests == 0 ? '' : ' · $guests ${guests == 1 ? 'ligado' : 'ligados'}'}',
                  style: TextStyle(color: guests > 0 ? p.ok : p.muted, fontSize: 13),
                ),
            ]),
          ),
          Expanded(child: body),
        ]),
      ),
    );
  }
}

/// O cabeçalho de um grupo: a conversa, o projeto e o atalho para lhe criar
/// outro link.
class _GroupHeader extends StatelessWidget {
  final Share first;
  final bool canCreate;
  const _GroupHeader({required this.first, required this.canCreate});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final known = app.session(first.session);
    final title = first.title.isNotEmpty ? first.title : (known?.title ?? '');
    final project = app.project(first.project)?.name ?? '';
    return Padding(
      padding: const EdgeInsets.fromLTRB(4, 12, 0, 6),
      child: Row(children: [
        Expanded(
          child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
            Text(title.isEmpty ? 'Conversa' : title,
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(color: p.text, fontSize: 15, fontWeight: FontWeight.w600)),
            if (project.isNotEmpty)
              Text(project,
                  maxLines: 1, overflow: TextOverflow.ellipsis, style: TextStyle(color: p.muted, fontSize: 12)),
          ]),
        ),
        if (canCreate)
          IconButton(
            tooltip: 'Criar outro link para esta conversa',
            // A lista de conversas pode ainda não ter chegado: o link traz o
            // que a folha precisa (id, projeto e título).
            onPressed: () => showCoworkSheet(context,
                session: known ?? Session(id: first.session, project: first.project, title: first.title)),
            icon: const Icon(Icons.add_link),
          ),
      ]),
    );
  }
}

/// Os links de coworking de uma conversa: ver, criar, revogar. Folha em baixo
/// nos telemóveis, diálogo nos ecrãs largos.
Future<void> showCoworkSheet(BuildContext context, {required Session session}) {
  // A folha vive noutra rota: leva o estado consigo, esteja o AppScope acima
  // ou abaixo do Navigator.
  final app = AppScope.read(context);
  Widget sheet() => AppScope(state: app, child: CoworkSheet(session: session));

  if (isWide(context)) {
    return showDialog<void>(
      context: context,
      builder: (_) => Dialog(
        clipBehavior: Clip.antiAlias,
        child: ConstrainedBox(constraints: const BoxConstraints(maxWidth: 560, maxHeight: 720), child: sheet()),
      ),
    );
  }
  return showModalBottomSheet<void>(
    context: context,
    isScrollControlled: true,
    useSafeArea: true,
    builder: (c) => SizedBox(height: MediaQuery.sizeOf(c).height * 0.88, child: sheet()),
  );
}
