// O compositor: escrever o pedido, anexar ficheiros, escolher o modo, o motor,
// o modelo e o esforço, enviar e parar. Enquanto um pedido corre, o que se
// enviar segue como mensagem a meio (ou fica na fila, com o Codex).

import 'dart:async';
import 'dart:convert';

import 'package:file_selector/file_selector.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../api/models.dart';
import '../../state/app_state.dart';
import '../../state/chat_store.dart';
import '../../state/settings.dart';
import '../common.dart';
import '../theme.dart';
import 'chat_keys.dart';
import 'messages.dart';

const maxAttachments = 10;
const maxAttachBytes = 12 * 1024 * 1024;

/// Quanto tempo, depois de enviar, o texto enviado que volte à caixa (o
/// teclado a devolvê-lo) se apaga outra vez.
const sentEcho = Duration(milliseconds: 1500);

const _modeLabels = {
  'bypassPermissions': 'Bypass permissions',
  'readonly': 'Só leitura',
  'plan': 'Plan mode',
};

final _modelPattern = RegExp(r'^[A-Za-z0-9][A-Za-z0-9._\[\]-]{0,63}$');

/// O tipo de um ficheiro pelo nome, quando o sistema não o dá. O hub trata
/// como texto tudo o que não for imagem nem PDF.
String guessMediaType(String name) {
  final ext = name.contains('.') ? name.split('.').last.toLowerCase() : '';
  return switch (ext) {
    'png' => 'image/png',
    'jpg' || 'jpeg' => 'image/jpeg',
    'gif' => 'image/gif',
    'webp' => 'image/webp',
    'pdf' => 'application/pdf',
    _ => 'text/plain',
  };
}

/// O resumo das escolhas, para o botão das opções: «Bypass · opus · high».
String optionsSummary(ChatOptions o, {required bool codex}) => [
      switch (o.mode) { 'readonly' => 'Só leitura', 'plan' => 'Plan', _ => 'Bypass' },
      if (codex) 'Codex',
      if ((codex ? o.codexModel : o.model).isNotEmpty) codex ? o.codexModel : o.model,
      if ((codex ? o.codexEffort : o.effort).isNotEmpty) codex ? o.codexEffort : o.effort,
    ].join(' · ');

class Composer extends StatefulWidget {
  final Chat chat;

  /// Comandos que mudam de conversa: «/new» e «/fork».
  final VoidCallback onNew;
  final VoidCallback? onFork;
  final void Function(String url) onArtifact;

  /// Shift+Tab na caixa: o foco passa para a conversa (para a rolar).
  final VoidCallback? onLeave;
  const Composer(
      {super.key,
      required this.chat,
      required this.onNew,
      required this.onFork,
      required this.onArtifact,
      this.onLeave});

  @override
  State<Composer> createState() => ComposerState();
}

class ComposerState extends State<Composer> {
  final _text = TextEditingController();
  final _focus = FocusNode();
  final List<Attachment> _atts = [];

  // O que acabou de seguir, e até quando. O Teclado Samsung, com uma palavra
  // ainda «em composição» (sublinhada, para as sugestões), devolve à caixa o
  // texto todo logo depois de a app a limpar; esse regresso apaga-se.
  String _sent = '';
  DateTime _sentUntil = DateTime(0);

  @override
  void initState() {
    super.initState();
    _text.addListener(() {
      if (_sent.isNotEmpty && _text.text.trim() == _sent && DateTime.now().isBefore(_sentUntil)) {
        scheduleMicrotask(_text.clear); // depois de o teclado acabar de escrever
      }
      AppScope.read(context).hubs.lock.touch(); // o teclado do ecrã não dá teclas nem toques à app
      setState(() {});
    });
  }

  /// Põe o foco na caixa (o teclado volta a escrever nela).
  void focus() => _focus.requestFocus();

  /// Escreve [chars] onde está o cursor (no fim, se a caixa nunca o teve) e
  /// põe lá o foco: uma tecla carregada com o foco fora da caixa.
  void type(String chars) {
    final v = _text.value;
    final sel = v.selection.isValid ? v.selection : TextSelection.collapsed(offset: v.text.length);
    _text.value = TextEditingValue(
      text: v.text.replaceRange(sel.start, sel.end, chars),
      selection: TextSelection.collapsed(offset: sel.start + chars.length),
    );
    _focus.requestFocus();
  }

  /// A caixa fica vazia: [text] seguiu (ou era um comando da app).
  void _clear(String text) {
    _sent = text;
    _sentUntil = DateTime.now().add(sentEcho);
    _text.clear();
  }

  @override
  void dispose() {
    _text.dispose();
    _focus.dispose();
    super.dispose();
  }

  AppState get _app => AppScope.read(context);

  /// O motor desta conversa: o que ela já tem, ou o escolhido para a nova.
  bool get _codex {
    final c = widget.chat;
    if (c.engine.isNotEmpty) return c.isCodex;
    return _app.codex != null && _app.settings.options.engine == 'codex';
  }

  Future<void> _attach() async {
    try {
      final files = await openFiles();
      var total = _atts.fold<int>(0, (n, a) => n + a.size);
      for (final f in files) {
        if (_atts.length >= maxAttachments) {
          if (mounted) showError(context, 'No máximo $maxAttachments anexos por pedido.');
          break;
        }
        final bytes = await f.readAsBytes();
        if (bytes.isEmpty) continue;
        if (total + bytes.length > maxAttachBytes) {
          if (mounted) showError(context, '${f.name} não cabe: o limite é 12.0 MB por pedido.');
          continue;
        }
        total += bytes.length;
        final type = (f.mimeType ?? '').isNotEmpty ? f.mimeType! : guessMediaType(f.name);
        _atts.add(Attachment(
            name: f.name.isEmpty ? 'anexo' : f.name, mediaType: type, data: base64Encode(bytes), size: bytes.length));
      }
      if (mounted) setState(() {});
    } catch (e) {
      if (mounted) showError(context, 'Não consegui ler o ficheiro: ${errorText(e)}');
    }
  }

  /// Trata os comandos «/…» que são da app. Devolve true se o texto era um.
  bool _command(String text) {
    final m = RegExp(r'^/(\S+)\s*(.*)$', dotAll: true).firstMatch(text);
    if (m == null) return false;
    final arg = m[2]!.trim();
    final o = _app.settings.options;
    // Sem aviso: taparia o botão de enviar, e o resumo por baixo do compositor
    // já mostra a escolha nova.
    void saved() {
      _app.settings.save();
      setState(() {});
    }

    switch (m[1]!.toLowerCase()) {
      case 'model':
        if (arg.isEmpty || arg == 'default' || arg == 'omissão') {
          o.model = '';
          saved();
        } else if (_modelPattern.hasMatch(arg)) {
          o.model = arg;
          saved();
        } else {
          showError(context, 'Nome de modelo inválido.');
        }
      case 'effort':
        if (arg.isEmpty || arg == 'default' || arg == 'omissão') {
          o.effort = '';
          saved();
        } else if (claudeEfforts.contains(arg)) {
          o.effort = arg;
          saved();
        } else {
          showError(context, 'Esforço inválido: use ${claudeEfforts.join(', ')}.');
        }
      case 'plan':
        o.mode = 'plan';
        saved();
      case 'bypass':
        o.mode = 'bypassPermissions';
        saved();
      case 'readonly':
        o.mode = 'readonly';
        saved();
      case 'new':
        widget.onNew();
      case 'fork':
        if (widget.onFork == null) {
          showError(context, 'Esta conversa não pode ser bifurcada agora.');
        } else {
          widget.onFork!();
        }
      case 'copia' || 'cópia' || 'artefacto' || 'artifact':
        if (arg.isEmpty) {
          showError(context, 'Indica o link do artefacto.');
        } else {
          widget.onArtifact(arg);
        }
      default:
        return false; // não é da app: segue para o modelo tal como está
    }
    return true;
  }

  void _send() {
    final text = _text.text.trim();
    if (text.isEmpty && _atts.isEmpty) return;
    if (_atts.isEmpty && text.startsWith('/') && _command(text)) {
      _clear(text);
      return;
    }
    try {
      _app.chats.send(widget.chat, text, atts: List.of(_atts));
      _clear(text);
      setState(_atts.clear);
    } catch (e) {
      showError(context, e);
    }
  }

  Future<void> _options() async {
    await showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      builder: (_) => OptionsSheet(app: _app, chat: widget.chat),
    );
    if (mounted) setState(() {});
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final chat = widget.chat;
    final hasDraft = _text.text.trim().isNotEmpty || _atts.isNotEmpty;
    final connected = app.connected;

    return Material(
      color: p.panel,
      child: SafeArea(
        top: false,
        child: Padding(
          padding: const EdgeInsets.fromLTRB(8, 6, 8, 8),
          child: Column(mainAxisSize: MainAxisSize.min, crossAxisAlignment: CrossAxisAlignment.stretch, children: [
            if (_atts.isNotEmpty)
              Padding(
                padding: const EdgeInsets.fromLTRB(4, 2, 4, 6),
                child: Wrap(spacing: 6, runSpacing: 6, children: [
                  for (final a in _atts) AttachmentChip(a, onRemove: () => setState(() => _atts.remove(a))),
                ]),
              ),
            Row(crossAxisAlignment: CrossAxisAlignment.end, children: [
              IconButton(
                tooltip: 'Anexar ficheiros',
                icon: const Icon(Icons.attach_file),
                onPressed: connected ? _attach : null,
              ),
              Expanded(
                child: Focus(
                  // Com teclado físico (tablet): Enter envia, Shift+Enter muda de linha e
                  // Shift+Tab passa o foco para a conversa.
                  onKeyEvent: (_, ev) {
                    if (isShiftTab(ev) && widget.onLeave != null) {
                      widget.onLeave!();
                      return KeyEventResult.handled;
                    }
                    if (ev is KeyDownEvent &&
                        ev.logicalKey == LogicalKeyboardKey.enter &&
                        !HardwareKeyboard.instance.isShiftPressed) {
                      _send();
                      return KeyEventResult.handled;
                    }
                    return KeyEventResult.ignored;
                  },
                  child: TextField(
                    controller: _text,
                    focusNode: _focus,
                    minLines: 1,
                    maxLines: 6,
                    textCapitalization: TextCapitalization.sentences,
                    keyboardType: TextInputType.multiline,
                    enableSuggestions: app.settings.keyboardSuggestions,
                    autocorrect: app.settings.keyboardSuggestions,
                    decoration: InputDecoration(
                      hintText: !connected
                          ? 'Sem ligação: o que escreveres segue quando ela voltar…'
                          : chat.busy
                              ? (chat.canInject ? 'Escrever a meio do pedido…' : 'Fica na fila até o pedido acabar…')
                              : 'Pede alguma coisa…',
                    ),
                  ),
                ),
              ),
              const SizedBox(width: 4),
              if (chat.busy)
                IconButton(
                  tooltip: 'Parar o pedido',
                  icon: Icon(Icons.stop_circle_outlined, color: p.bad),
                  onPressed: chat.hubSession.isEmpty ? null : () => guard(context, () => app.chats.cancel(chat)),
                ),
              if (!chat.busy || hasDraft)
                IconButton.filled(
                  tooltip: !connected
                      ? 'Pôr na fila: segue quando a ligação voltar'
                      : chat.busy
                          ? (chat.canInject ? 'Enviar já: é lido na próxima pausa do pedido em curso' : 'Pôr na fila')
                          : 'Enviar',
                  icon: const Icon(Icons.arrow_upward),
                  onPressed: hasDraft ? _send : null,
                ),
            ]),
            Align(
              alignment: Alignment.centerLeft,
              child: TextButton.icon(
                style: TextButton.styleFrom(
                  foregroundColor: p.muted,
                  padding: const EdgeInsets.symmetric(horizontal: 10),
                  minimumSize: const Size(0, 36),
                  tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                ),
                onPressed: _options,
                icon: const Icon(Icons.tune, size: 16),
                label: Text(optionsSummary(app.settings.options, codex: _codex),
                    maxLines: 1, overflow: TextOverflow.ellipsis, style: const TextStyle(fontSize: 12.5)),
              ),
            ),
          ]),
        ),
      ),
    );
  }
}

/// As escolhas do compositor: modo, motor, modelo e esforço.
class OptionsSheet extends StatefulWidget {
  final AppState app;
  final Chat chat;
  const OptionsSheet({super.key, required this.app, required this.chat});

  @override
  State<OptionsSheet> createState() => _OptionsSheetState();
}

class _OptionsSheetState extends State<OptionsSheet> {
  ChatOptions get _o => widget.app.settings.options;

  void _set(void Function() change) {
    setState(change);
    widget.app.settings.save();
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = widget.app;
    final chat = widget.chat;
    final codexInfo = app.codex;
    // O motor fica fixo quando a conversa começa.
    final engineFixed = chat.engine.isNotEmpty;
    final codex = engineFixed ? chat.isCodex : (codexInfo != null && _o.engine == 'codex');
    final defModel = app.settings.defaultModel;
    final defEffort = app.settings.defaultEffort;

    Widget label(String t) => Padding(
          padding: const EdgeInsets.fromLTRB(4, 14, 4, 6),
          child: Text(t, style: TextStyle(color: p.muted, fontSize: 12, fontWeight: FontWeight.w600)),
        );

    Widget choices(List<(String, String)> items, String current, void Function(String) pick) => Wrap(
          spacing: 8,
          runSpacing: 8,
          children: [
            for (final (value, text) in items)
              ChoiceChip(label: Text(text), selected: current == value, onSelected: (_) => _set(() => pick(value))),
          ],
        );

    final codexModel = codexInfo?.model(_o.codexModel);
    return SafeArea(
      child: SingleChildScrollView(
        padding: EdgeInsets.fromLTRB(16, 0, 16, 16 + MediaQuery.viewInsetsOf(context).bottom),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, mainAxisSize: MainAxisSize.min, children: [
          label('Modo'),
          choices([for (final e in _modeLabels.entries) (e.key, e.value)], _o.mode, (v) => _o.mode = v),
          Padding(
            padding: const EdgeInsets.only(top: 6, left: 4),
            child: Text(
              switch (_o.mode) {
                'plan' => 'O modelo só planeia: não altera nada.',
                'readonly' => 'O pedido só lê a memória; não a altera.',
                _ => 'O modelo trabalha sem pedir autorização.',
              },
              style: TextStyle(color: p.muted, fontSize: 12),
            ),
          ),
          if (codexInfo != null || chat.isCodex) ...[
            label(engineFixed ? 'Motor (fixo nesta conversa)' : 'Motor'),
            IgnorePointer(
              ignoring: engineFixed,
              child: Opacity(
                opacity: engineFixed ? 0.6 : 1,
                child: choices(const [('claude', 'Claude'), ('codex', 'Codex')], codex ? 'codex' : 'claude',
                    (v) => _o.engine = v),
              ),
            ),
          ],
          if (!codex) ...[
            label('Modelo'),
            choices([
              ('', defModel.isEmpty ? 'omissão' : 'omissão ($defModel)'),
              for (final m in claudeModels) (m, m),
              if (_o.model.isNotEmpty && !claudeModels.contains(_o.model)) (_o.model, _o.model),
            ], _o.model, (v) => _o.model = v),
            label('Esforço'),
            choices([
              ('', defEffort.isEmpty ? 'omissão' : 'omissão ($defEffort)'),
              for (final e in claudeEfforts) (e, e),
            ], _o.effort, (v) => _o.effort = v),
          ] else if (codexInfo != null) ...[
            label('Modelo do Codex'),
            choices([
              ('', 'omissão (${codexInfo.defaultModel})'),
              for (final m in codexInfo.models) (m.slug, m.slug),
            ], _o.codexModel, (v) {
              _o.codexModel = v;
              // O esforço só se mantém se o modelo novo o aceitar.
              final next = codexInfo.model(v);
              if (next != null && !next.efforts.contains(_o.codexEffort)) _o.codexEffort = '';
            }),
            if (codexModel != null && codexModel.efforts.isNotEmpty) ...[
              label('Esforço do Codex'),
              choices([
                ('', 'omissão (${codexModel.defaultEffort})'),
                for (final e in codexModel.efforts) (e, e),
              ], _o.codexEffort, (v) => _o.codexEffort = v),
            ],
          ],
          const SizedBox(height: 8),
        ]),
      ),
    );
  }
}
