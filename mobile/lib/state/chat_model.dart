// O que uma conversa mostra e como os eventos do hub a mudam. Lógica pura,
// sem rede nem widgets (testada em test/chat_model_test.dart). Segue o que a
// app Electron faz em app/src/renderer/chat.tsx e agents.ts.

import '../api/models.dart';

/// Um pedaço de uma resposta: texto, uma ferramenta, ou um agente lançado.
sealed class Part {}

class TextPart extends Part {
  String text;
  TextPart(this.text);
}

/// Uma ferramenta que o modelo chamou: uma linha com o nome e o essencial.
class ToolPart extends Part {
  final String id;
  String name;
  String detail;
  ToolPart(this.id, this.name, [this.detail = '']);
}

/// Uma imagem que o modelo mostrou: um ficheiro da máquina ou um print dela.
class ImagePart extends Part {
  final ChatImage image;
  ImagePart(this.image);
}

/// Um agente lançado pelo modelo; os dados estão em [AgentBook].
class AgentPart extends Part {
  final String id;
  AgentPart(this.id);
}

class ChatMsg {
  final String role; // user | assistant
  final List<Part> parts;
  bool streaming;

  /// Aviso em itálico por baixo (por exemplo, a ligação caiu).
  String note;
  String error;

  /// Dispositivo do convidado de coworking que escreveu; '' = o dono.
  final String by;
  final List<Attachment> atts;

  ChatMsg(this.role, {List<Part>? parts, this.streaming = false, this.note = '', this.error = '', this.by = '', this.atts = const []})
      : parts = parts ?? [];

  factory ChatMsg.user(String text, {String by = '', List<Attachment> atts = const []}) =>
      ChatMsg('user', parts: [TextPart(text)], by: by, atts: atts);

  factory ChatMsg.assistant([String text = '']) => ChatMsg('assistant', parts: text.isEmpty ? [] : [TextPart(text)]);

  factory ChatMsg.reply() => ChatMsg('assistant', streaming: true);

  bool get isUser => role == 'user';

  String get text => parts.whereType<TextPart>().map((p) => p.text).join();

  bool get hasText => text.trim().isNotEmpty;

  /// Nada para mostrar: uma resposta vazia e já fechada.
  bool get isEmpty => !isUser && parts.isEmpty && !streaming && note.isEmpty && error.isEmpty;

  void appendText(String t) {
    if (t.isEmpty) return;
    final last = parts.isEmpty ? null : parts.last;
    if (last is TextPart) {
      last.text += t;
    } else {
      parts.add(TextPart(t));
    }
  }
}

const turnErrorText = 'O COMPILOT terminou este pedido com erro.';

/// Fecha a resposta com o resultado do pedido. O texto final só entra se a
/// resposta ainda não tiver texto (o normal é ter chegado aos bocados).
void closeReply(ChatMsg reply, String text, bool isError) {
  reply.streaming = false;
  reply.note = '';
  if (!reply.hasText && text.trim().isNotEmpty) reply.appendText(text);
  if (isError) reply.error = turnErrorText;
}

/// Uma mensagem do histórico. Os anexos de texto vêm dentro do pedido como
/// <file name="x">…</file>; mostra-se só o nome.
ChatMsg fromHistory(HistoryMessage m) {
  if (m.role == 'user') {
    final text = m.text.replaceAllMapped(RegExp(r'<file name="([^"]*)">[\s\S]*?</file>'), (x) => '[anexo: ${x[1]}]');
    return ChatMsg.user(text.trim());
  }
  // As imagens foram mostradas antes de o modelo escrever esta resposta.
  return ChatMsg('assistant', parts: [
    for (final i in m.images)
      if (i.id.isNotEmpty) ImagePart(i),
    if (m.text.isNotEmpty) TextPart(m.text),
  ]);
}

final _mcpPrefix = RegExp(r'^mcp__[^_]+(?:_[^_]+)*__');

/// Nome curto de uma ferramenta: sem o prefixo do servidor MCP.
String toolName(String name) => name.replaceFirst(_mcpPrefix, '');

String _oneLine(String s) => s.replaceAll(RegExp(r'\s+'), ' ').trim();

/// O essencial dos argumentos de uma ferramenta, numa linha.
String toolDetail(dynamic input) {
  if (input is! Map) return '';
  final out = <String>[];
  final args = input['args'];
  if (args is List && args.isNotEmpty) out.add(_oneLine(args.join(' ')));
  for (final k in const ['name', 'pattern', 'path', 'file_path', 'glob', 'command', 'url', 'query', 'skill']) {
    final v = input[k];
    if (v is! String || v.trim().isEmpty) continue;
    var s = _oneLine(v);
    if ((k == 'path' || k == 'file_path') && s.length > 70) s = '…${s.substring(s.length - 68)}';
    out.add(s);
  }
  final line = out.join(' · ');
  return line.length > 140 ? '${line.substring(0, 140)}…' : line;
}

// --- agentes lançados pelo modelo ---

const _agentTools = {'Agent', 'Task', 'mcp__agents__codex'};

bool isAgentTool(String name) => _agentTools.contains(name);

class AgentTool {
  final String id;
  String name;
  String detail;

  /// running | ok | error
  String state;
  AgentTool(this.id, this.name, this.detail, this.state);
}

/// Um agente que o modelo lançou dentro de um pedido (sub-agente do Claude
/// Code ou agente do Codex). Só para ver: vive em memória.
class AgentRun {
  final String id;
  String engine; // claude | codex
  String type = '';
  String description = '';
  String prompt = '';
  String parent = '';
  bool background = false;

  /// running | completed | failed | stopped
  String status = 'running';
  String activity = '';
  final List<AgentTool> tools = [];
  String said = '';
  String summary = '';
  int tokens = 0;
  int toolUses = 0;
  int durationMs = 0;

  AgentRun(this.id, {this.engine = 'claude'});

  bool get running => status == 'running';
}

String _taskStatus(String s) => switch (s) {
      'completed' => 'completed',
      'failed' => 'failed',
      'killed' || 'stopped' || 'cancelled' || 'canceled' => 'stopped',
      _ => 'running',
    };

class AgentBook {
  final List<AgentRun> all = [];

  AgentRun? find(String id) {
    for (final a in all) {
      if (a.id == id) return a;
    }
    return null;
  }

  AgentRun ensure(String id, {String engine = 'claude'}) {
    final a = find(id);
    if (a != null) return a;
    final n = AgentRun(id, engine: engine);
    all.add(n);
    return n;
  }

  int get runningCount => all.where((a) => a.running).length;

  /// No fim do pedido: o que ainda corria parou com ele. Os de segundo plano
  /// continuam quando o processo fica vivo (controlo remoto).
  void settle({bool keepBackground = false}) {
    for (final a in all) {
      if (a.running && !(keepBackground && a.background)) a.status = 'stopped';
    }
  }

  void _fromInput(AgentRun a, dynamic input) {
    if (input is! Map) return;
    final d = input['description'];
    if (d is String && d.isNotEmpty) a.description = d;
    final t = input['subagent_type'] ?? input['model'];
    if (t is String && t.isNotEmpty) a.type = t;
    final p = input['prompt'];
    if (p is String && p.isNotEmpty) a.prompt = p;
    if (input['run_in_background'] == true) a.background = true;
  }

  void _usage(AgentRun a, dynamic u) {
    if (u is! Map) return;
    if (u['total_tokens'] is num) a.tokens = (u['total_tokens'] as num).toInt();
    if (u['tool_uses'] is num) a.toolUses = (u['tool_uses'] as num).toInt();
    if (u['duration_ms'] is num) a.durationMs = (u['duration_ms'] as num).toInt();
  }

  /// Trata o que num evento é só sobre agentes. Devolve true se o evento não
  /// tem mais nada a dizer à resposta.
  bool handle(Json ev) {
    final type = ev['type'];
    final parent = str(ev['parent_tool_use_id']);

    if (type == 'compilot_agent') {
      final a = ensure(str(ev['id']), engine: str(ev['engine']).isEmpty ? 'codex' : str(ev['engine']));
      a.toolUses = intOf(ev['tool_uses']);
      a.tokens = intOf(ev['tokens']);
      a.durationMs = intOf(ev['duration_ms']);
      switch (ev['event']) {
        case 'started':
          if (str(ev['description']).isNotEmpty) a.description = str(ev['description']);
          if (str(ev['prompt']).isNotEmpty) a.prompt = str(ev['prompt']);
          if (str(ev['model']).isNotEmpty) a.type = str(ev['model']);
        case 'tool':
          final t = asJson(ev['tool']);
          final id = str(t['id']);
          final old = a.tools.where((x) => x.id == id).firstOrNull;
          if (old == null) {
            a.tools.add(AgentTool(id, toolName(str(t['name'])), str(t['detail']), str(t['state'])));
          } else {
            old.state = str(t['state']);
            if (str(t['detail']).isNotEmpty) old.detail = str(t['detail']);
          }
          a.activity = '${toolName(str(t['name']))} ${str(t['detail'])}'.trim();
        case 'said':
          a.said = str(ev['text']);
        case 'done':
          a.status = _taskStatus(str(ev['status']));
          a.summary = str(ev['summary']);
      }
      return true;
    }

    if (type == 'system') {
      final sub = str(ev['subtype']);
      if (!sub.startsWith('task_')) return false;
      final id = str(ev['tool_use_id']);
      if (id.isEmpty) return true;
      if (sub == 'task_started') {
        final tt = str(ev['task_type']);
        if (tt.isNotEmpty && tt != 'local_agent') return true;
        final a = ensure(id);
        if (str(ev['description']).isNotEmpty) a.description = str(ev['description']);
        if (str(ev['subagent_type']).isNotEmpty) a.type = str(ev['subagent_type']);
        if (str(ev['prompt']).isNotEmpty) a.prompt = str(ev['prompt']);
        if (ev['is_backgrounded'] == true) a.background = true;
        return true;
      }
      final a = find(id);
      if (a == null) return true;
      switch (sub) {
        case 'task_progress':
          if (str(ev['description']).isNotEmpty) a.activity = str(ev['description']);
          _usage(a, ev['usage']);
        case 'task_updated':
          final patch = asJson(ev['patch']);
          if (str(patch['status']).isNotEmpty) a.status = _taskStatus(str(patch['status']));
          if (patch['is_backgrounded'] == true) a.background = true;
        case 'task_notification':
          a.status = _taskStatus(str(ev['status']).isEmpty ? 'completed' : str(ev['status']));
          a.summary = str(ev['summary']);
          _usage(a, ev['usage']);
      }
      return true;
    }

    if (type == 'stream_event') return parent.isNotEmpty; // texto dentro de um sub-agente

    final content = asJson(ev['message'])['content'];
    if (type == 'assistant' && parent.isNotEmpty) {
      final a = ensure(parent);
      if (content is List) {
        for (final b in content.whereType<Map>()) {
          if (b['type'] == 'tool_use') {
            final name = str(b['name']);
            if (isAgentTool(name)) {
              final child = ensure(str(b['id']), engine: name == 'mcp__agents__codex' ? 'codex' : 'claude');
              child.parent = parent;
              _fromInput(child, b['input']);
            } else {
              a.tools.add(AgentTool(str(b['id']), toolName(name), toolDetail(b['input']), 'running'));
              a.activity = '${toolName(name)} ${toolDetail(b['input'])}'.trim();
            }
          } else if (b['type'] == 'text' && str(b['text']).trim().isNotEmpty) {
            a.said = str(b['text']);
          }
        }
      }
      return true;
    }

    if (type == 'user' && content is List) {
      for (final b in content.whereType<Map>()) {
        if (b['type'] != 'tool_result') continue;
        final id = str(b['tool_use_id']);
        final bad = b['is_error'] == true;
        if (parent.isNotEmpty) {
          final t = find(parent)?.tools.where((x) => x.id == id).firstOrNull;
          if (t != null) t.state = bad ? 'error' : 'ok';
        } else if (ev['isReplay'] != true) {
          // A chamada que lançou um agente do Codex voltou: ele acabou.
          final a = find(id);
          if (a != null && a.engine == 'codex' && a.running) {
            a.status = bad ? 'failed' : 'completed';
            final c = b['content'];
            if (a.summary.isEmpty) {
              a.summary = c is String
                  ? c
                  : c is List
                      ? c.whereType<Map>().map((x) => str(x['text'])).join('\n').trim()
                      : '';
            }
          }
        }
      }
      return parent.isNotEmpty;
    }
    return false;
  }
}

/// Aplica um evento do Claude Code (ou do Codex, que o hub traduz para a mesma
/// forma) à resposta em curso. O texto só vem dos text_delta.
void applyClaudeEvent(ChatMsg reply, Json ev, AgentBook agents) {
  if (agents.handle(ev)) return;
  final type = ev['type'];
  if (type == 'compilot_image') {
    // Ao retomar um pedido os eventos repetem-se: cada imagem entra uma vez.
    final img = ChatImage.fromJson(asJson(ev['image']));
    if (img.id.isEmpty || reply.parts.any((p) => p is ImagePart && p.image.id == img.id)) return;
    reply.parts.add(ImagePart(img));
    return;
  }
  if (type == 'stream_event') {
    final e = asJson(ev['event']);
    switch (e['type']) {
      case 'content_block_delta':
        final d = asJson(e['delta']);
        if (d['type'] == 'text_delta') reply.appendText(str(d['text']));
      case 'content_block_start':
        final b = asJson(e['content_block']);
        if (b['type'] == 'tool_use') _upsertTool(reply, agents, str(b['id']), str(b['name']), null);
      case 'message_start':
        // Outra mensagem do modelo no mesmo pedido: começa um parágrafo novo.
        final last = reply.parts.isEmpty ? null : reply.parts.last;
        if (last is TextPart && last.text.trim().isNotEmpty && !last.text.endsWith('\n\n')) last.text += '\n\n';
    }
    return;
  }
  if (type == 'assistant') {
    final content = asJson(ev['message'])['content'];
    if (content is! List) return;
    for (final b in content.whereType<Map>()) {
      if (b['type'] == 'tool_use') _upsertTool(reply, agents, str(b['id']), str(b['name']), b['input']);
    }
  }
}

void _upsertTool(ChatMsg reply, AgentBook agents, String id, String name, dynamic input) {
  if (id.isEmpty) return;
  if (isAgentTool(name)) {
    final a = agents.ensure(id, engine: name == 'mcp__agents__codex' ? 'codex' : 'claude');
    agents._fromInput(a, input);
    if (!reply.parts.any((p) => p is AgentPart && p.id == id)) reply.parts.add(AgentPart(id));
    return;
  }
  final detail = toolDetail(input);
  for (final p in reply.parts) {
    if (p is ToolPart && p.id == id) {
      if (detail.isNotEmpty) p.detail = detail;
      return;
    }
  }
  reply.parts.add(ToolPart(id, toolName(name), detail));
}

/// Texto de uma mensagem escrita por uma pessoa noutro sítio (o telemóvel com
/// o claude.ai, um convidado): o conteúdo pode ser uma string ou blocos.
String userEventText(Json ev) {
  final c = asJson(ev['message'])['content'];
  if (c is String) return c.trim();
  if (c is List) {
    return c.whereType<Map>().where((b) => b['type'] == 'text').map((b) => str(b['text'])).join('\n').trim();
  }
  return '';
}

/// O evento é a repetição de uma mensagem que alguém escreveu no claude.ai ou
/// na app do Claude (controlo remoto).
bool isHumanReplay(Json ev) =>
    ev['type'] == 'user' && ev['isReplay'] == true && asJson(ev['origin'])['kind'] == 'human';
