// Definições → Bloqueio: a password da app e quando ela se bloqueia sozinha.

import 'package:flutter/material.dart';

import '../../state/app_lock.dart';
import '../common.dart';
import '../theme.dart';

String lockAfterLabel(int minutes) => switch (minutes) {
      lockNever => 'Só ao abrir a app',
      0 => 'Logo que saio da app',
      1 => 'Depois de 1 minuto sem uso',
      60 => 'Depois de 1 hora sem uso',
      _ => 'Depois de $minutes minutos sem uso',
    };

class LockSection extends StatelessWidget {
  const LockSection({super.key});

  Future<void> _edit(BuildContext context, AppLock lock, {bool remove = false}) async {
    final had = lock.enabled;
    final ok = await showDialog<bool>(context: context, builder: (_) => _LockDialog(lock: lock, remove: remove));
    if (ok != true || !context.mounted) return;
    showInfo(
        context,
        remove
            ? 'A app deixou de ter password.'
            : had
                ? 'Password mudada.'
                : 'Password definida: a app passa a abrir bloqueada.');
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final lock = app.hubs.lock;
    final p = Palette.of(context);
    Widget hint(String t) => Text(t, style: TextStyle(color: p.muted, fontSize: 12.5, height: 1.4));
    return ListenableBuilder(
      listenable: Listenable.merge([lock, app.settings]),
      builder: (context, _) => Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
        hint('Uma password só desta app. Não é a do COMPILOT do computador, e fica só neste aparelho. Bloqueada, a app '
            'continua ligada e os pedidos seguem; as notificações dizem só que um pedido acabou.'),
        const SizedBox(height: 12),
        if (!lock.enabled)
          FilledButton.icon(
            icon: const Icon(Icons.lock_outline, size: 18),
            label: const Text('Definir password'),
            onPressed: () => _edit(context, lock),
          )
        else ...[
          DropdownButtonFormField<int>(
            initialValue: app.settings.lockAfter,
            isExpanded: true,
            decoration: const InputDecoration(labelText: 'Bloquear sozinha'),
            items: [
              for (final m in lockChoices) DropdownMenuItem(value: m, child: Text(lockAfterLabel(m))),
            ],
            onChanged: (v) {
              if (v != null) guard(context, () => lock.setAfter(v));
            },
          ),
          const SizedBox(height: 6),
          hint('Ao abrir, a app está sempre bloqueada.'
              '${app.settings.lockAfter == 0 ? ' Escolher um ficheiro para anexar também é sair da app.' : ''}'),
          const SizedBox(height: 12),
          Wrap(spacing: 8, runSpacing: 8, children: [
            FilledButton.icon(
              icon: const Icon(Icons.lock_outline, size: 18),
              label: const Text('Bloquear agora'),
              onPressed: lock.lock,
            ),
            OutlinedButton(onPressed: () => _edit(context, lock), child: const Text('Mudar password')),
            OutlinedButton(
              style: OutlinedButton.styleFrom(foregroundColor: p.bad),
              onPressed: () => _edit(context, lock, remove: true),
              child: const Text('Tirar password'),
            ),
          ]),
        ],
      ]),
    );
  }
}

/// Definir, mudar ou tirar a password. Fecha com true se ficou feito.
class _LockDialog extends StatefulWidget {
  final AppLock lock;
  final bool remove;
  const _LockDialog({required this.lock, required this.remove});

  @override
  State<_LockDialog> createState() => _LockDialogState();
}

class _LockDialogState extends State<_LockDialog> {
  final _current = TextEditingController();
  final _next = TextEditingController();
  final _repeat = TextEditingController();
  late final bool _had = widget.lock.enabled;
  String _error = '';
  bool _busy = false;

  @override
  void dispose() {
    _current.dispose();
    _next.dispose();
    _repeat.dispose();
    super.dispose();
  }

  Future<void> _save() async {
    if (_busy) return;
    if (!widget.remove && _next.text != _repeat.text) {
      setState(() => _error = 'As duas passwords não são iguais.');
      return;
    }
    setState(() {
      _busy = true;
      _error = '';
    });
    try {
      widget.remove
          ? await widget.lock.removePassword(_current.text)
          : await widget.lock.setPassword(_next.text, current: _current.text);
      if (mounted) Navigator.pop(context, true);
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _busy = false;
        _error = e is LockException
            ? '${e.message}${e.wait > Duration.zero ? ' Espera ${e.wait.inSeconds + 1} s.' : ''}'
            : 'Não consegui guardar: $e';
      });
    }
  }

  Widget _field(TextEditingController c, String label, {bool first = false, bool last = false}) => Padding(
        padding: const EdgeInsets.only(bottom: 12),
        child: TextField(
          controller: c,
          autofocus: first,
          obscureText: true,
          enableSuggestions: false,
          autocorrect: false,
          textInputAction: last ? TextInputAction.done : TextInputAction.next,
          decoration: InputDecoration(labelText: label),
          onSubmitted: last ? (_) => _save() : null,
        ),
      );

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return AlertDialog(
      title: Text(widget.remove ? 'Tirar a password' : (_had ? 'Mudar a password' : 'Password da app')),
      content: SizedBox(
        width: 360,
        child: SingleChildScrollView(
          child: Column(mainAxisSize: MainAxisSize.min, crossAxisAlignment: CrossAxisAlignment.stretch, children: [
            const SizedBox(height: 4),
            if (_had) _field(_current, 'Password atual', first: true, last: widget.remove),
            if (!widget.remove) ...[
              _field(_next, 'Password nova', first: !_had),
              _field(_repeat, 'Repetir a password nova', last: true),
              Text('Se te esqueceres dela, só limpando os dados da app se volta a entrar.',
                  style: TextStyle(color: p.muted, fontSize: 12.5, height: 1.4)),
            ],
            if (_error.isNotEmpty)
              Padding(
                padding: const EdgeInsets.only(top: 8),
                child: Text(_error, style: TextStyle(color: p.bad, fontSize: 13)),
              ),
          ]),
        ),
      ),
      actions: [
        TextButton(onPressed: _busy ? null : () => Navigator.pop(context), child: const Text('Cancelar')),
        FilledButton(onPressed: _busy ? null : _save, child: Text(widget.remove ? 'Tirar' : 'Guardar')),
      ],
    );
  }
}
