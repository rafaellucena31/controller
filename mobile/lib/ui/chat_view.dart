import 'package:flutter/material.dart';

import '../controller.dart';
import '../models.dart';

/// A conversa: histórico, caixa de texto e resposta em streaming.
class ChatView extends StatefulWidget {
  final CompilotController controller;
  final Project project;
  final Session? session; // null = conversa nova
  final bool showBack;
  final VoidCallback onBack;
  final void Function(String newSessionId) onCreated;

  const ChatView({
    super.key,
    required this.controller,
    required this.project,
    required this.session,
    required this.showBack,
    required this.onBack,
    required this.onCreated,
  });

  @override
  State<ChatView> createState() => _ChatViewState();
}

class _ChatViewState extends State<ChatView> {
  final _input = TextEditingController();
  final _scroll = ScrollController();
  final List<HistoryMessage> _messages = [];
  String _sessionId = '';
  bool _sending = false;
  bool _loading = false;

  @override
  void initState() {
    super.initState();
    _sessionId = widget.session?.id ?? '';
    if (_sessionId.isNotEmpty) _loadHistory();
  }

  Future<void> _loadHistory() async {
    setState(() => _loading = true);
    try {
      final h = await widget.controller.history(_sessionId);
      setState(() => _messages
        ..clear()
        ..addAll(h));
      _toBottom();
    } finally {
      if (mounted) setState(() => _loading = false);
    }
  }

  Future<void> _send() async {
    final text = _input.text.trim();
    if (text.isEmpty || _sending) return;
    _input.clear();
    setState(() {
      _messages.add(HistoryMessage('user', text));
      _messages.add(HistoryMessage('assistant', ''));
      _sending = true;
    });
    _toBottom();

    final idx = _messages.length - 1;
    final buf = StringBuffer();
    try {
      final res = await widget.controller.send(
        project: widget.project.id,
        session: _sessionId,
        prompt: text,
        onDelta: (d) {
          buf.write(d);
          setState(() => _messages[idx] = HistoryMessage('assistant', buf.toString()));
          _toBottom();
        },
      );
      final wasNew = _sessionId.isEmpty;
      _sessionId = res.sessionId;
      if (res.text.isNotEmpty && buf.isEmpty) {
        setState(() => _messages[idx] = HistoryMessage('assistant', res.text));
      }
      if (wasNew && _sessionId.isNotEmpty) widget.onCreated(_sessionId);
    } catch (e) {
      setState(() => _messages[idx] = HistoryMessage('assistant', 'Erro: $e'));
    } finally {
      if (mounted) setState(() => _sending = false);
      _toBottom();
    }
  }

  void _toBottom() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (_scroll.hasClients) {
        _scroll.animateTo(_scroll.position.maxScrollExtent,
            duration: const Duration(milliseconds: 200), curve: Curves.easeOut);
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        leading: widget.showBack ? IconButton(onPressed: widget.onBack, icon: const Icon(Icons.arrow_back)) : null,
        title: Text(widget.session?.title ?? 'Nova conversa', maxLines: 1, overflow: TextOverflow.ellipsis),
      ),
      body: Column(
        children: [
          Expanded(
            child: _loading
                ? const Center(child: CircularProgressIndicator())
                : ListView.builder(
                    controller: _scroll,
                    padding: const EdgeInsets.all(12),
                    itemCount: _messages.length,
                    itemBuilder: (_, i) => _bubble(_messages[i]),
                  ),
          ),
          SafeArea(
            top: false,
            child: Padding(
              padding: const EdgeInsets.all(8),
              child: Row(
                crossAxisAlignment: CrossAxisAlignment.end,
                children: [
                  Expanded(
                    child: TextField(
                      controller: _input,
                      minLines: 1,
                      maxLines: 6,
                      textInputAction: TextInputAction.newline,
                      decoration: const InputDecoration(
                        hintText: 'Escreve um pedido…',
                        border: OutlineInputBorder(),
                        isDense: true,
                      ),
                    ),
                  ),
                  const SizedBox(width: 8),
                  _sending
                      ? const Padding(
                          padding: EdgeInsets.all(12),
                          child: SizedBox(height: 20, width: 20, child: CircularProgressIndicator(strokeWidth: 2)),
                        )
                      : IconButton.filled(onPressed: _send, icon: const Icon(Icons.send)),
                ],
              ),
            ),
          ),
        ],
      ),
    );
  }

  Widget _bubble(HistoryMessage m) {
    final mine = m.role == 'user';
    final scheme = Theme.of(context).colorScheme;
    return Align(
      alignment: mine ? Alignment.centerRight : Alignment.centerLeft,
      child: Container(
        margin: const EdgeInsets.symmetric(vertical: 4),
        padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
        constraints: BoxConstraints(maxWidth: MediaQuery.of(context).size.width * 0.78),
        decoration: BoxDecoration(
          color: mine ? scheme.primaryContainer : scheme.surfaceContainerHighest,
          borderRadius: BorderRadius.circular(14),
        ),
        child: SelectableText(m.text.isEmpty ? '…' : m.text),
      ),
    );
  }

  @override
  void dispose() {
    _input.dispose();
    _scroll.dispose();
    super.dispose();
  }
}
