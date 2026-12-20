// «Pedir correção»: o utilizador diz o que está errado; um modelo, no hub,
// propõe a nota corrigida. O hub não grava nada: é aqui que a proposta se
// aplica (memory.write / memory.delete com a versão base) — salvo quando a
// correção foi para «Por rever» ou já foi aceite sozinha.

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../common.dart';
import '../theme.dart';
import 'mem_common.dart';
import 'mem_diff.dart';
import 'note_form.dart';

class CorrectPage extends StatefulWidget {
  /// O que a página devolve a quem a abriu.
  static const changed = 'changed';
  static const deleted = 'deleted';

  final String project;
  final MemNote note;
  const CorrectPage({super.key, required this.project, required this.note});

  @override
  State<CorrectPage> createState() => _CorrectPageState();
}

class _CorrectPageState extends State<CorrectPage> {
  final _text = TextEditingController();
  bool _asking = false;
  bool _busy = false;
  String _error = '';
  Correction? _c;

  @override
  void dispose() {
    _text.dispose();
    super.dispose();
  }

  /// Pode levar minutos e não tem tempo limite aqui: quem sair da página
  /// deixa o pedido acabar no hub.
  Future<void> _ask() async {
    final api = memApi(context);
    final app = AppScope.read(context);
    setState(() {
      _asking = true;
      _error = '';
      _c = null;
    });
    try {
      final c = await api.correct(widget.project, widget.note.name, widget.note.version, _text.text);
      // A correção pode ter ido para «Por rever», mesmo que já ninguém esteja a ver.
      if (c.proposal.isNotEmpty) app.refreshReviewCount();
      if (mounted) setState(() => _c = c);
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
    if (mounted) setState(() => _asking = false);
  }

  Future<void> _apply(Correction c, MemNote n) async {
    final api = memApi(context);
    setState(() {
      _busy = true;
      _error = '';
    });
    try {
      if (c.action == 'delete') {
        await api.delete(widget.project, widget.note.name, c.base);
      } else {
        await api.write(widget.project, n, version: c.base);
      }
      if (mounted) Navigator.pop(context, c.action == 'delete' ? CorrectPage.deleted : CorrectPage.changed);
    } catch (e) {
      if (mounted) {
        setState(() {
          _busy = false;
          _error = errorText(e);
        });
      }
    }
  }

  Future<void> _edit(Correction c) async {
    final api = memApi(context);
    final saved = await pushDetail<bool>(
      context,
      (_) => NoteFormPage(
        title: 'Editar a correção',
        initial: c.note,
        fixedName: true,
        onSave: (n, _) => api.write(widget.project, n, version: c.base),
      ),
    );
    if (saved == true && mounted) Navigator.pop(context, CorrectPage.changed);
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final c = _c;
    return Scaffold(
      appBar: AppBar(title: Text('Pedir correção · ${widget.note.name}')),
      body: ListView(padding: const EdgeInsets.all(16), children: [
        if (c == null) ...[
          TextField(
            controller: _text,
            enabled: !_asking,
            autofocus: true,
            minLines: 3,
            maxLines: 8,
            decoration: const InputDecoration(
              labelText: 'O que está errado ou mudou?',
              hintText: r'ex.: a pasta passou para D:\docs; a parte do VPN já não vale',
              alignLabelWithHint: true,
            ),
            onChanged: (_) => setState(() {}),
          ),
          if (_asking)
            const Waiting('O modelo está a corrigir a nota (pode levar um minuto)…')
          else
            const Hint(
                'O modelo pode consultar outras notas e conversas. Se a conversa leu memória externa e ligaste a aprovação automática para estas conversas, a correção pode ser aplicada logo.',
                padding: EdgeInsets.symmetric(vertical: 10)),
          if (_error.isNotEmpty) Banner2(_error),
          ButtonRow([
            TextButton(onPressed: _asking ? null : () => Navigator.pop(context), child: const Text('Cancelar')),
            FilledButton(
              onPressed: _asking || _text.text.trim().isEmpty ? null : _ask,
              child: Text(_asking ? 'A corrigir…' : 'Pedir correção'),
            ),
          ]),
        ] else ...[
          Text.rich(
            TextSpan(children: [
              if (c.engine.isNotEmpty)
                TextSpan(text: '${engineName(c.engine)}: ', style: const TextStyle(fontWeight: FontWeight.w700)),
              TextSpan(
                  text: c.reason.isNotEmpty
                      ? c.reason
                      : (c.action == 'none' ? 'O modelo acha que a nota não precisa de mudar.' : '')),
            ]),
            style: TextStyle(color: p.text, fontSize: 14, height: 1.4),
          ),
          if (c.action != 'none') NoteDiff(before: widget.note, after: c.action == 'delete' ? null : c.note),
          if (c.action == 'delete') const Hint('Proposta: apagar a nota (fica no lixo).'),
          if (c.action == 'update') const Hint('Proposta de correção.'),
          if (_error.isNotEmpty) Banner2(_error),
          ButtonRow([
            if (!c.applied)
              TextButton(onPressed: _busy ? null : () => setState(() => _c = null), child: const Text('Pedir de novo')),
            TextButton(
              // Uma correção já aplicada mudou a nota: quem abriu tem de a reler.
              onPressed: _busy ? null : () => Navigator.pop(context, c.applied ? CorrectPage.changed : null),
              child: Text(c.action == 'none' ? 'Fechar' : 'Descartar'),
            ),
            if (c.action == 'update')
              OutlinedButton(onPressed: _busy ? null : () => _edit(c), child: const Text('Editar')),
            if (c.action != 'none')
              FilledButton(
                style: c.action == 'delete'
                    ? FilledButton.styleFrom(backgroundColor: p.bad, foregroundColor: Theme.of(context).colorScheme.onError)
                    : null,
                onPressed: _busy ? null : () => _apply(c, c.note),
                child: Text(c.action == 'delete' ? 'Apagar' : 'Aplicar'),
              ),
          ]),
        ],
      ]),
    );
  }
}
