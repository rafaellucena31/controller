// A lista de conversas de um projeto: escolher o projeto, procurar, abrir,
// criar, renomear, mover e apagar. No tablet fica à esquerda da conversa; no
// telemóvel é o ecrã principal.

import 'package:flutter/material.dart';

import '../api/models.dart';
import '../state/app_state.dart';
import '../state/chat_store.dart';
import 'common.dart';
import 'cowork/cowork_screen.dart';
import 'machines.dart';
import 'shell.dart';
import 'theme.dart';

class ConversationList extends StatefulWidget {
  /// A conversa aberta ao lado (tablet), para a destacar.
  final Chat? selected;
  final void Function(Chat chat) onOpen;
  const ConversationList({super.key, required this.selected, required this.onOpen});

  @override
  State<ConversationList> createState() => _ConversationListState();
}

class _ConversationListState extends State<ConversationList> {
  final _search = TextEditingController();
  bool _searching = false;

  @override
  void dispose() {
    _search.dispose();
    super.dispose();
  }

  Future<void> _newProject() async {
    final app = AppScope.read(context);
    final name = await promptText(context, title: 'Novo projeto', label: 'Nome', ok: 'Criar', maxLength: 80);
    if (name == null || name.trim().isEmpty || !mounted) return;
    await guard(context, () => app.createProject(name));
  }

  Future<void> _pickProject() async {
    final app = AppScope.read(context);
    await showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      builder: (sheet) => _ProjectSheet(app: app, onNew: () {
        Navigator.pop(sheet);
        _newProject();
      }),
    );
  }

  void _newChat() {
    final app = AppScope.read(context);
    if (app.currentProject.isEmpty) return;
    widget.onOpen(app.chats.newChat(app.currentProject));
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final project = app.project(app.currentProject);
    final q = _search.text.trim().toLowerCase();
    final sessions = app.currentSessions.where((s) => q.isEmpty || s.title.toLowerCase().contains(q)).toList();
    final local = app.chats
        .unlisted(app.currentProject)
        .where((c) => !app.byMachine || c.machine == app.machineId)
        .where((c) => q.isEmpty || c.title.toLowerCase().contains(q))
        .toList();
    final here = app.currentMachine;
    // Respostas por ver nos projetos que não estão à vista: sobem ao cabeçalho.
    final unseenElsewhere = app.chats.unseenCount - app.chats.unseenIn(app.currentProject);
    // Há máquinas de outras instâncias a que se pode chegar a partir daqui.
    final elsewhere = app.chatDesktops.any((m) => m.instance != app.instance);

    return Material(
      color: p.panel,
      child: Column(children: [
        // De que máquina são as conversas à vista.
        const MachineBar(),
        // Cabeçalho: o projeto e as ações.
        Padding(
          padding: const EdgeInsets.fromLTRB(8, 8, 4, 4),
          child: Row(children: [
            Expanded(
              child: InkWell(
                borderRadius: BorderRadius.circular(10),
                onTap: app.connected ? _pickProject : null,
                child: Padding(
                  padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 10),
                  child: Row(children: [
                    if (!isWide(context)) ...[const LinkDot(), const SizedBox(width: 10)],
                    Flexible(
                      child: Text(project?.name ?? (app.connected ? 'Sem projetos' : 'COMPILOT'),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: const TextStyle(fontSize: 17, fontWeight: FontWeight.w600)),
                    ),
                    // Com a conta, para não se confundir com o ponto da ligação.
                    if (unseenElsewhere > 0) ...[
                      const SizedBox(width: 8),
                      Tooltip(
                        message: 'Há respostas por ver noutros projetos',
                        child: Badge(
                            label: Text('$unseenElsewhere'), backgroundColor: p.ok, textColor: Colors.white),
                      ),
                    ],
                    Icon(Icons.expand_more, color: p.muted),
                  ]),
                ),
              ),
            ),
            IconButton(
              tooltip: 'Procurar',
              icon: Icon(_searching ? Icons.search_off : Icons.search),
              onPressed: () => setState(() {
                _searching = !_searching;
                if (!_searching) _search.clear();
              }),
            ),
            IconButton(
              tooltip: 'Nova conversa',
              icon: const Icon(Icons.add_comment_outlined),
              onPressed: app.connected && project != null ? _newChat : null,
            ),
          ]),
        ),
        if (_searching)
          Padding(
            padding: const EdgeInsets.fromLTRB(12, 0, 12, 8),
            child: TextField(
              controller: _search,
              autofocus: true,
              decoration: const InputDecoration(hintText: 'Procurar no título', prefixIcon: Icon(Icons.search, size: 20)),
              onChanged: (_) => setState(() {}),
            ),
          ),
        const Divider(),
        Expanded(
          child: !app.connected && app.projects.isEmpty
              ? const EmptyState(icon: Icons.cloud_off_outlined, text: 'Sem ligação ao hub.')
              : project == null
                  ? EmptyState(
                      icon: Icons.folder_open_outlined,
                      text: elsewhere && here == null
                          ? 'Ainda não há projetos aqui. Escolhe uma máquina para ver os dela, ou cria um projeto só no hub.'
                          : 'Ainda não há projetos nesta instância.',
                      action: Wrap(spacing: 8, runSpacing: 8, alignment: WrapAlignment.center, children: [
                        if (elsewhere && here == null)
                          FilledButton.icon(
                              onPressed: () => showMachineSheet(context),
                              icon: const Icon(Icons.computer),
                              label: const Text('Escolher máquina')),
                        FilledButton.tonalIcon(
                            onPressed: _newProject, icon: const Icon(Icons.add), label: const Text('Novo projeto')),
                      ]),
                    )
                  : RefreshIndicator(
                      onRefresh: () => guard(context, () => app.refreshSessions(project.id)),
                      child: sessions.isEmpty && local.isEmpty
                          ? ListView(children: [
                              SizedBox(
                                height: 320,
                                child: EmptyState(
                                  icon: Icons.chat_bubble_outline,
                                  text: q.isNotEmpty
                                      ? 'Nada encontrado.'
                                      : !app.byMachine
                                          ? 'Ainda não há conversas neste projeto.'
                                          : here != null
                                              ? 'Ainda não há conversas de «${here.name}» neste projeto.'
                                              : 'Ainda não há conversas só do hub neste projeto.',
                                  action: q.isEmpty
                                      ? FilledButton.icon(
                                          onPressed: _newChat,
                                          icon: const Icon(Icons.add),
                                          label: const Text('Nova conversa'))
                                      : null,
                                ),
                              ),
                            ])
                          : ListView.builder(
                              padding: const EdgeInsets.only(bottom: 24),
                              itemCount: local.length + sessions.length,
                              itemBuilder: (context, i) {
                                if (i < local.length) {
                                  final c = local[i];
                                  return _LocalTile(
                                      chat: c, selected: widget.selected == c, onTap: () => widget.onOpen(c));
                                }
                                final s = sessions[i - local.length];
                                final chat = app.chats.byKey(s.id);
                                return _SessionTile(
                                  session: s,
                                  chat: chat,
                                  selected: widget.selected != null && widget.selected == chat,
                                  onTap: () => widget.onOpen(app.chats.forSession(s)),
                                );
                              },
                            ),
                    ),
        ),
      ]),
    );
  }
}

/// Uma conversa que ainda só existe na app (o hub lista-a quando o primeiro
/// pedido acabar).
class _LocalTile extends StatelessWidget {
  final Chat chat;
  final bool selected;
  final VoidCallback onTap;
  const _LocalTile({required this.chat, required this.selected, required this.onTap});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return ListenableBuilder(
      listenable: chat,
      builder: (context, _) => ListTile(
        dense: false,
        selected: selected,
        selectedTileColor: p.accent.withValues(alpha: 0.12),
        title: Text(chat.title.isEmpty ? 'Nova conversa' : chat.title, maxLines: 1, overflow: TextOverflow.ellipsis),
        subtitle: Text(chat.busy ? 'a correr…' : (chat.queue.isNotEmpty ? 'na fila' : 'nova'),
            style: TextStyle(color: p.muted, fontSize: 12)),
        trailing: chat.busy ? const _Spinner() : null,
        onTap: onTap,
      ),
    );
  }
}

class _Spinner extends StatelessWidget {
  const _Spinner();
  @override
  Widget build(BuildContext context) =>
      const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2));
}

class _SessionTile extends StatelessWidget {
  final Session session;
  final Chat? chat;
  final bool selected;
  final VoidCallback onTap;
  const _SessionTile({required this.session, required this.chat, required this.selected, required this.onTap});

  Future<void> _menu(BuildContext context, String action) async {
    final app = AppScope.read(context);
    final s = session;
    switch (action) {
      case 'rename':
        final t = await promptText(context, title: 'Renomear conversa', initial: s.title, maxLength: 120);
        if (t != null && context.mounted) await guard(context, () => app.renameSession(s, t));
      case 'move':
        final others = app.projects.where((x) => x.id != s.project).toList();
        if (others.isEmpty) return showInfo(context, 'Não há outro projeto para onde mover.');
        final to = await showModalBottomSheet<String>(
          context: context,
          builder: (c) => SafeArea(
            child: ListView(shrinkWrap: true, children: [
              const SectionTitle('Mover para'),
              for (final x in others)
                ListTile(
                    leading: const Icon(Icons.folder_outlined),
                    title: Text(x.name),
                    onTap: () => Navigator.pop(c, x.id)),
            ]),
          ),
        );
        if (to != null && context.mounted) await guard(context, () => app.moveSession(s, to));
      case 'cowork':
        await showCoworkSheet(context, session: s);
      case 'delete':
        final ok = await confirm(context,
            title: 'Apagar a conversa «${s.title}»?',
            message: 'Apaga a conversa no hub, para todos os dispositivos. Não pode ser desfeito.',
            ok: 'Apagar',
            danger: true);
        if (ok && context.mounted) await guard(context, () => app.deleteSession(s));
    }
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final s = session;
    final shares = app.cowork?.ofSession(s.id) ?? const <Share>[];
    final guests = shares.fold<int>(0, (n, x) => n + x.guests.length);
    final busy = s.running != null || (chat?.busy ?? false);
    final active = chat?.active ?? false;
    final unseen = app.chats.isUnseen(s.id);
    final title = Text(s.title.isEmpty ? '(sem título)' : s.title,
        maxLines: 2,
        overflow: TextOverflow.ellipsis,
        style: unseen ? const TextStyle(fontWeight: FontWeight.w600) : null);

    return ListTile(
      dense: false,
      selected: selected,
      selectedTileColor: p.accent.withValues(alpha: 0.12),
      contentPadding: const EdgeInsets.only(left: 16, right: 4),
      title: !unseen
          ? title
          : Row(children: [
              const UnseenDot(),
              const SizedBox(width: 8),
              Expanded(child: title),
            ]),
      subtitle: Padding(
        padding: const EdgeInsets.only(top: 3),
        child: Wrap(spacing: 8, runSpacing: 4, crossAxisAlignment: WrapCrossAlignment.center, children: [
          Text(fmtAgo(s.updated), style: TextStyle(color: p.muted, fontSize: 12)),
          if (s.isCodex) const Tag('Codex'),
          if (busy)
            Tag(s.running?.by.isNotEmpty == true ? 'a correr · ${s.running!.by}' : 'a correr', color: p.accent),
          if (s.remote != null) Tag('remoto', color: p.ok, icon: Icons.smartphone),
          if (shares.isNotEmpty)
            Tag(guests > 0 ? '$guests ligado${guests == 1 ? '' : 's'}' : 'link',
                color: guests > 0 ? p.ok : p.muted, icon: Icons.group_outlined),
        ]),
      ),
      trailing: PopupMenuButton<String>(
        tooltip: 'Opções',
        onSelected: (a) => _menu(context, a),
        itemBuilder: (_) => [
          const PopupMenuItem(value: 'rename', child: Text('Renomear')),
          PopupMenuItem(value: 'move', enabled: !active && s.remote == null, child: const Text('Mover para…')),
          if (app.cowork != null && (app.cowork!.enabled || shares.isNotEmpty))
            const PopupMenuItem(value: 'cowork', child: Text('Coworking…')),
          PopupMenuItem(value: 'delete', enabled: !active && s.running == null, child: const Text('Apagar')),
        ],
      ),
      onTap: onTap,
    );
  }
}

/// «1 resposta por ver», «3 respostas por ver».
String unseenText(int n) => n == 1 ? '1 resposta por ver' : '$n respostas por ver';

/// O ponto verde de uma conversa (ou de um projeto com conversas) cuja
/// resposta ainda não se viu.
class UnseenDot extends StatelessWidget {
  const UnseenDot({super.key});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Tooltip(
      message: 'Resposta por ver',
      child: Container(width: 10, height: 10, decoration: BoxDecoration(color: p.ok, shape: BoxShape.circle)),
    );
  }
}

/// A folha com os projetos da instância: escolher, criar, renomear, apagar.
class _ProjectSheet extends StatelessWidget {
  final AppState app;
  final VoidCallback onNew;
  const _ProjectSheet({required this.app, required this.onNew});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return ListenableBuilder(
      listenable: app,
      builder: (context, _) => SafeArea(
        child: ConstrainedBox(
          constraints: BoxConstraints(maxHeight: MediaQuery.sizeOf(context).height * 0.75),
          child: ListView(shrinkWrap: true, children: [
            const SectionTitle('Projetos'),
            for (final x in app.projects)
              ListTile(
                dense: false,
                leading: Icon(x.id == app.currentProject ? Icons.folder : Icons.folder_outlined,
                    color: x.id == app.currentProject ? p.accent : p.muted),
                title: Row(children: [
                  if (app.chats.unseenIn(x.id) > 0) ...[const UnseenDot(), const SizedBox(width: 8)],
                  Expanded(child: Text(x.name, maxLines: 1, overflow: TextOverflow.ellipsis)),
                ]),
                subtitle: Text.rich(
                  TextSpan(children: [
                    TextSpan(text: '${app.sessionsOf(x.id).length} conversas'),
                    if (app.chats.unseenIn(x.id) > 0)
                      TextSpan(
                          text: ' · ${unseenText(app.chats.unseenIn(x.id))}',
                          style: TextStyle(color: p.ok, fontWeight: FontWeight.w600)),
                  ]),
                  style: TextStyle(color: p.muted, fontSize: 12),
                ),
                trailing: PopupMenuButton<String>(
                  tooltip: 'Opções',
                  onSelected: (a) async {
                    if (a == 'rename') {
                      final n = await promptText(context, title: 'Renomear projeto', initial: x.name, maxLength: 80);
                      if (n != null && context.mounted) await guard(context, () => app.renameProject(x.id, n));
                    } else {
                      final n = (app.sessions[x.id] ?? const []).length;
                      final ok = await confirm(context,
                          title: 'Apagar o projeto «${x.name}»?',
                          message: 'Apaga o projeto e as suas $n conversas no hub, para todos os dispositivos. '
                              'Não pode ser desfeito.',
                          ok: 'Apagar',
                          danger: true);
                      if (ok && context.mounted) await guard(context, () => app.deleteProject(x.id));
                    }
                  },
                  itemBuilder: (_) => [
                    const PopupMenuItem(value: 'rename', child: Text('Renomear')),
                    PopupMenuItem(
                      value: 'delete',
                      enabled: !app.chats.all.any((c) => c.project == x.id && c.active),
                      child: const Text('Apagar'),
                    ),
                  ],
                ),
                onTap: () {
                  app.selectProject(x.id);
                  Navigator.pop(context);
                },
              ),
            ListTile(
              dense: false,
              leading: Icon(Icons.add, color: p.accent),
              title: Text('Novo projeto', style: TextStyle(color: p.accent)),
              onTap: onNew,
            ),
            const SizedBox(height: 8),
          ]),
        ),
      ),
    );
  }
}
