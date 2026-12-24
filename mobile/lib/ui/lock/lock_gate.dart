// O ecrã do bloqueio, por cima de toda a app (páginas, folhas e diálogos).
//
// A app continua montada por baixo, sem se ver, sem toques e sem teclado: ao
// desbloquear está tudo como ficou. O ecrã só tem a caixa da password: nada
// sobre o que está por baixo.

import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../state/app_lock.dart';
import '../theme.dart';

class LockGate extends StatefulWidget {
  final AppLock lock;
  final Widget child;
  const LockGate({super.key, required this.lock, required this.child});

  @override
  State<LockGate> createState() => _LockGateState();
}

class _LockGateState extends State<LockGate> {
  @override
  void initState() {
    super.initState();
    HardwareKeyboard.instance.addHandler(_key);
  }

  @override
  void dispose() {
    HardwareKeyboard.instance.removeHandler(_key);
    super.dispose();
  }

  /// Só para contar como uso: a tecla segue o seu caminho.
  bool _key(KeyEvent _) {
    widget.lock.touch();
    return false;
  }

  @override
  Widget build(BuildContext context) => ListenableBuilder(
        listenable: widget.lock,
        builder: (context, _) {
          final locked = widget.lock.locked;
          return Listener(
            behavior: HitTestBehavior.translucent,
            onPointerDown: (_) => widget.lock.touch(),
            onPointerHover: (_) => widget.lock.touch(),
            onPointerMove: (_) => widget.lock.touch(),
            onPointerSignal: (_) => widget.lock.touch(),
            child: Stack(fit: StackFit.expand, children: [
              Offstage(offstage: locked, child: ExcludeFocus(excluding: locked, child: widget.child)),
              // A caixa de texto precisa de um Overlay, e o da app está tapado.
              if (locked) Overlay.wrap(child: _LockScreen(lock: widget.lock)),
            ]),
          );
        },
      );
}

class _LockScreen extends StatefulWidget {
  final AppLock lock;
  const _LockScreen({required this.lock});

  @override
  State<_LockScreen> createState() => _LockScreenState();
}

class _LockScreenState extends State<_LockScreen> {
  final _text = TextEditingController();
  final _focus = FocusNode();
  String _error = '';
  bool _busy = false;
  bool _forgot = false;
  DateTime? _until;
  Timer? _tick;

  @override
  void initState() {
    super.initState();
    // Não chega o autofocus: ao abrir a app, a página por baixo pede o foco no
    // mesmo desenho, e ele cede a quem já o tem.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _focus.requestFocus();
    });
  }

  @override
  void dispose() {
    _tick?.cancel();
    _text.dispose();
    _focus.dispose();
    super.dispose();
  }

  int get _left {
    final u = _until;
    if (u == null) return 0;
    final ms = u.difference(DateTime.now()).inMilliseconds;
    return ms <= 0 ? 0 : (ms / 1000).ceil();
  }

  void _wait(Duration d) {
    _until = DateTime.now().add(d);
    _tick?.cancel();
    _tick = Timer.periodic(const Duration(seconds: 1), (t) {
      if (_left == 0) {
        t.cancel();
        _until = null;
        _error = '';
      }
      setState(() {});
    });
  }

  Future<void> _submit() async {
    if (_busy || _left > 0 || _text.text.isEmpty) return;
    final pw = _text.text;
    setState(() {
      _busy = true;
      _error = '';
    });
    try {
      await widget.lock.unlock(pw);
    } catch (e) {
      if (!mounted) return;
      _text.clear();
      _error = e is LockException ? e.message : 'Não consegui conferir a password: $e';
      if (e is LockException && e.wait > Duration.zero) _wait(e.wait);
    }
    if (!mounted) return;
    setState(() => _busy = false);
    _focus.requestFocus();
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final left = _left;
    return Material(
      color: p.bg,
      child: SafeArea(
        // Por cima do teclado do ecrã: senão ele tapa o botão e o erro.
        minimum: EdgeInsets.only(bottom: MediaQuery.viewInsetsOf(context).bottom),
        child: Center(
          child: SingleChildScrollView(
            padding: const EdgeInsets.all(24),
            child: ConstrainedBox(
              constraints: const BoxConstraints(maxWidth: 340),
              child: Column(mainAxisSize: MainAxisSize.min, crossAxisAlignment: CrossAxisAlignment.stretch, children: [
                Icon(Icons.lock_outline, size: 40, color: p.muted),
                const SizedBox(height: 20),
                TextField(
                  controller: _text,
                  focusNode: _focus,
                  obscureText: true,
                  enableSuggestions: false,
                  autocorrect: false,
                  textInputAction: TextInputAction.done,
                  inputFormatters: [LengthLimitingTextInputFormatter(maxLockPassword)],
                  decoration: const InputDecoration(labelText: 'Password da app'),
                  onEditingComplete: () {}, // o foco fica na caixa
                  onSubmitted: (_) => _submit(),
                ),
                const SizedBox(height: 12),
                FilledButton(
                  style: FilledButton.styleFrom(minimumSize: const Size(44, 48)),
                  onPressed: _busy || left > 0 ? null : _submit,
                  child: Text(left > 0 ? 'Espera $left s' : (_busy ? 'A conferir…' : 'Desbloquear')),
                ),
                if (_error.isNotEmpty)
                  Padding(
                    padding: const EdgeInsets.only(top: 12),
                    child: Text(_error, textAlign: TextAlign.center, style: TextStyle(color: p.bad, fontSize: 13)),
                  ),
                const SizedBox(height: 8),
                TextButton(
                  onPressed: () => setState(() => _forgot = !_forgot),
                  child: const Text('Esqueci-me da password'),
                ),
                if (_forgot)
                  Text(
                    'Não há forma de a recuperar. Nas definições do Android, em Aplicativos → COMPILOT → '
                    'Armazenamento, «Limpar dados» põe a app como nova: depois é preciso voltar a escrever as '
                    'ligações aos hubs. As conversas estão nos hubs e não se perdem.',
                    textAlign: TextAlign.center,
                    style: TextStyle(color: p.muted, fontSize: 13, height: 1.4),
                  ),
              ]),
            ),
          ),
        ),
      ),
    );
  }
}
