import 'package:flutter/material.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../controller.dart';

/// Ecrã de arranque: endereço do relay (ou hub), sala, token, password e
/// instância. Guarda tudo menos a password, e arranca o núcleo.
class ConnectScreen extends StatefulWidget {
  final CompilotController controller;
  const ConnectScreen({super.key, required this.controller});

  @override
  State<ConnectScreen> createState() => _ConnectScreenState();
}

class _ConnectScreenState extends State<ConnectScreen> {
  final _relay = TextEditingController();
  final _room = TextEditingController(text: 'compilot');
  final _token = TextEditingController();
  final _password = TextEditingController();
  final _instance = TextEditingController();
  bool _busy = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    final p = await SharedPreferences.getInstance();
    setState(() {
      _relay.text = p.getString('relay') ?? '';
      _room.text = p.getString('relay_room') ?? 'compilot';
      _token.text = p.getString('relay_token') ?? '';
      _instance.text = p.getString('instance') ?? '';
    });
  }

  Future<void> _save() async {
    final p = await SharedPreferences.getInstance();
    await p.setString('relay', _relay.text.trim());
    await p.setString('relay_room', _room.text.trim());
    await p.setString('relay_token', _token.text.trim());
    await p.setString('instance', _instance.text.trim());
    // A password nunca é guardada.
  }

  Future<void> _start() async {
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await _save();
      await widget.controller.start({
        'relay': _relay.text.trim(),
        'relay_room': _room.text.trim(),
        'relay_token': _token.text.trim(),
        'password': _password.text,
        'instance': _instance.text.trim(),
      });
      await widget.controller.connect();
    } catch (e) {
      setState(() => _error = e.toString());
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(title: const Text('Ligar ao hub')),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 480),
          child: ListView(
            padding: const EdgeInsets.all(24),
            shrinkWrap: true,
            children: [
              _field(_relay, 'Relay', 'wss://relay.exemplo'),
              _field(_room, 'Sala', 'compilot'),
              _field(_token, 'Token do relay', ''),
              _field(_password, 'Password do link', '', obscure: true),
              _field(_instance, 'Instância (opcional)', ''),
              const SizedBox(height: 16),
              if (_error != null)
                Padding(
                  padding: const EdgeInsets.only(bottom: 12),
                  child: Text(_error!, style: TextStyle(color: Theme.of(context).colorScheme.error)),
                ),
              FilledButton(
                onPressed: _busy ? null : _start,
                child: _busy
                    ? const SizedBox(height: 20, width: 20, child: CircularProgressIndicator(strokeWidth: 2))
                    : const Text('Ligar'),
              ),
            ],
          ),
        ),
      ),
    );
  }

  Widget _field(TextEditingController c, String label, String hint, {bool obscure = false}) {
    return Padding(
      padding: const EdgeInsets.only(bottom: 12),
      child: TextField(
        controller: c,
        obscureText: obscure,
        autocorrect: false,
        enableSuggestions: false,
        decoration: InputDecoration(labelText: label, hintText: hint, border: const OutlineInputBorder()),
      ),
    );
  }

  @override
  void dispose() {
    _relay.dispose();
    _room.dispose();
    _token.dispose();
    _password.dispose();
    _instance.dispose();
    super.dispose();
  }
}
