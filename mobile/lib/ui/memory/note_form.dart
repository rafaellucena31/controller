// O formulário de uma nota: nova, alteração, proposta em «Por rever» ou a
// correção que o modelo propôs. Se gravar falhar, o formulário fica aberto
// com o que foi escrito e o erro à vista.

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../api/memory_models.dart';
import '../common.dart';
import 'mem_common.dart';

class NoteFormPage extends StatefulWidget {
  final String title;
  final MemNote initial;

  /// O nome não se muda (alteração de uma nota que já existe).
  final bool fixedName;

  /// Âmbitos à escolha («Onde»): id → nome. null = não se escolhe.
  final Map<String, String>? scopes;
  final String scope;

  /// Grava. Se lançar, o erro aparece no formulário e ele não fecha.
  final Future<void> Function(MemNote note, String scope) onSave;

  const NoteFormPage({
    super.key,
    required this.title,
    required this.initial,
    this.fixedName = false,
    this.scopes,
    this.scope = '',
    required this.onSave,
  });

  @override
  State<NoteFormPage> createState() => _NoteFormPageState();
}

class _NoteFormPageState extends State<NoteFormPage> {
  late final _name = TextEditingController(text: widget.initial.name);
  late final _description = TextEditingController(text: widget.initial.description);
  late final _body = TextEditingController(text: widget.initial.body);
  late String _type = noteTypes.containsKey(widget.initial.type) ? widget.initial.type : 'project';
  late String _scope = widget.scope;
  bool _busy = false;
  String _error = '';

  @override
  void dispose() {
    _name.dispose();
    _description.dispose();
    _body.dispose();
    super.dispose();
  }

  bool get _valid => _name.text.isNotEmpty && _description.text.trim().isNotEmpty;

  Future<void> _save() async {
    setState(() {
      _busy = true;
      _error = '';
    });
    try {
      await widget.onSave(
        widget.initial.copyWith(name: _name.text, description: _description.text, type: _type, body: _body.text),
        _scope,
      );
      if (mounted) Navigator.pop(context, true);
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _busy = false;
        _error = errorText(e);
      });
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
        appBar: AppBar(title: Text(widget.title)),
        body: ListView(padding: const EdgeInsets.all(16), children: [
          if (_error.isNotEmpty) Banner2(_error),
          TextField(
            controller: _name,
            enabled: !widget.fixedName && !_busy,
            maxLength: 64,
            autocorrect: false,
            // O hub só aceita minúsculas: passam a minúsculas ao escrever.
            inputFormatters: [
              TextInputFormatter.withFunction((_, v) => v.copyWith(text: v.text.toLowerCase())),
            ],
            decoration: const InputDecoration(labelText: 'Nome', hintText: 'ex.: docs-da-119', counterText: ''),
            onChanged: (_) => setState(() {}),
          ),
          const SizedBox(height: 12),
          MemDropdown(
            label: 'Tipo',
            value: _type,
            items: noteTypes,
            onChanged: _busy ? null : (v) => setState(() => _type = v),
          ),
          if (widget.scopes != null) ...[
            const SizedBox(height: 12),
            MemDropdown(
              label: 'Onde',
              value: _scope,
              items: widget.scopes!,
              onChanged: _busy ? null : (v) => setState(() => _scope = v),
            ),
          ],
          const SizedBox(height: 12),
          TextField(
            controller: _description,
            enabled: !_busy,
            maxLength: 150,
            inputFormatters: [
              // Uma quebra de linha colada passa a espaço (um por um, para o cursor não sair do sítio).
              TextInputFormatter.withFunction((_, v) => v.copyWith(text: v.text.replaceAll(RegExp(r'[\r\n]'), ' '))),
            ],
            decoration: const InputDecoration(labelText: 'Descrição (uma linha, até 150 caracteres)'),
            onChanged: (_) => setState(() {}),
          ),
          const SizedBox(height: 4),
          TextField(
            controller: _body,
            enabled: !_busy,
            minLines: 8,
            maxLines: null,
            keyboardType: TextInputType.multiline,
            decoration: const InputDecoration(labelText: 'Texto', alignLabelWithHint: true),
          ),
          const Hint('Nunca guardes passwords nem chaves: escreve só onde elas estão.',
              padding: EdgeInsets.symmetric(vertical: 10)),
          ButtonRow([
            TextButton(onPressed: _busy ? null : () => Navigator.pop(context), child: const Text('Cancelar')),
            FilledButton(onPressed: _busy || !_valid ? null : _save, child: Text(_busy ? 'A guardar…' : 'Guardar')),
          ]),
        ]),
      );
}
