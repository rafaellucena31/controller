import 'package:flutter/material.dart';

import '../controller.dart';
import '../models.dart';
import 'chat_view.dart';

/// Ecrã principal. Responsivo: em tablet (largura >= 720) mostra a lista de
/// conversas ao lado da conversa aberta; em telemóvel, a lista e a conversa são
/// páginas separadas.
class HomeScreen extends StatefulWidget {
  final CompilotController controller;
  const HomeScreen({super.key, required this.controller});

  @override
  State<HomeScreen> createState() => _HomeScreenState();
}

class _HomeScreenState extends State<HomeScreen> {
  List<Project> _projects = [];
  Project? _project;
  List<Session> _sessions = [];
  Session? _selected;
  bool _newChat = false;
  bool _loading = true;

  @override
  void initState() {
    super.initState();
    widget.controller.status.addListener(_onStatus);
    _loadProjects();
  }

  void _onStatus() {
    // Quando a ligação fica pronta e ainda não há projetos, carrega-os.
    if (widget.controller.status.value.connected && _projects.isEmpty && !_loading) {
      _loadProjects();
    }
  }

  Future<void> _loadProjects() async {
    setState(() => _loading = true);
    try {
      final ps = await widget.controller.projects();
      setState(() {
        _projects = ps;
        _project = ps.isNotEmpty ? ps.first : null;
      });
      if (_project != null) await _loadSessions();
    } catch (_) {
      // sem ligação ainda: a barra de estado mostra o porquê
    } finally {
      if (mounted) setState(() => _loading = false);
    }
  }

  Future<void> _loadSessions() async {
    if (_project == null) return;
    final ss = await widget.controller.sessions(_project!.id);
    setState(() => _sessions = ss);
  }

  void _openSession(Session? s, {bool isNew = false}) {
    setState(() {
      _selected = s;
      _newChat = isNew;
    });
  }

  @override
  Widget build(BuildContext context) {
    final wide = MediaQuery.of(context).size.width >= 720;
    final pane = _buildListPane();
    final chat = _buildChatPane();

    if (wide) {
      return Scaffold(
        body: Row(
          children: [
            SizedBox(width: 320, child: pane),
            const VerticalDivider(width: 1),
            Expanded(child: chat),
          ],
        ),
      );
    }

    if (_selected != null || _newChat) {
      return chat;
    }
    return pane;
  }

  Widget _buildListPane() {
    return Scaffold(
      appBar: AppBar(
        title: const Text('COMPILOT'),
        actions: [
          IconButton(onPressed: _loadProjects, icon: const Icon(Icons.refresh)),
        ],
      ),
      body: Column(
        children: [
          _statusBar(),
          if (_projects.isNotEmpty)
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 12),
              child: DropdownButton<Project>(
                isExpanded: true,
                value: _project,
                items: _projects
                    .map((p) => DropdownMenuItem(value: p, child: Text(p.name, overflow: TextOverflow.ellipsis)))
                    .toList(),
                onChanged: (p) {
                  setState(() => _project = p);
                  _loadSessions();
                },
              ),
            ),
          Expanded(
            child: _loading
                ? const Center(child: CircularProgressIndicator())
                : ListView(
                    children: [
                      for (final s in _sessions)
                        ListTile(
                          selected: _selected?.id == s.id,
                          title: Text(s.title.isEmpty ? '(sem título)' : s.title, maxLines: 1, overflow: TextOverflow.ellipsis),
                          subtitle: s.updated != null ? Text(_fmt(s.updated!)) : null,
                          onTap: () => _openSession(s),
                        ),
                    ],
                  ),
          ),
        ],
      ),
      floatingActionButton: _project == null
          ? null
          : FloatingActionButton.extended(
              onPressed: () => _openSession(null, isNew: true),
              icon: const Icon(Icons.add),
              label: const Text('Nova conversa'),
            ),
    );
  }

  Widget _buildChatPane() {
    if (_project == null) {
      return const Scaffold(body: Center(child: Text('Cria ou escolhe um projeto.')));
    }
    if (_selected == null && !_newChat) {
      return const Scaffold(body: Center(child: Text('Escolhe uma conversa.')));
    }
    return ChatView(
      key: ValueKey(_selected?.id ?? 'nova'),
      controller: widget.controller,
      project: _project!,
      session: _selected,
      showBack: MediaQuery.of(context).size.width < 720,
      onBack: () => _openSession(null),
      onCreated: (newId) async {
        await _loadSessions();
        final s = _sessions.where((e) => e.id == newId).toList();
        if (s.isNotEmpty) _openSession(s.first);
      },
    );
  }

  Widget _statusBar() {
    return ValueListenableBuilder<LinkStatus>(
      valueListenable: widget.controller.status,
      builder: (_, st, __) {
        final (color, label) = st.connected
            ? (Colors.green, 'Ligado${st.target.isNotEmpty ? ' · ${st.target}' : ''}')
            : st.reconnecting
                ? (Colors.orange, 'A ligar… (${st.attempts})')
                : (Colors.red, st.lastError ?? 'Desligado');
        return Container(
          width: double.infinity,
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 6),
          color: color.withValues(alpha: 0.15),
          child: Row(
            children: [
              Icon(Icons.circle, size: 10, color: color),
              const SizedBox(width: 8),
              Expanded(child: Text(label, maxLines: 1, overflow: TextOverflow.ellipsis)),
            ],
          ),
        );
      },
    );
  }

  @override
  void dispose() {
    widget.controller.status.removeListener(_onStatus);
    super.dispose();
  }

  String _fmt(DateTime d) {
    final l = d.toLocal();
    String two(int n) => n.toString().padLeft(2, '0');
    return '${l.year}-${two(l.month)}-${two(l.day)} ${two(l.hour)}:${two(l.minute)}';
  }
}
