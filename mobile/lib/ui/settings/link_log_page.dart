// O registo do núcleo: as ligações ao hub, as quedas e as tentativas de
// voltar a ligar, tal como o núcleo as escreve. No Android esse registo não
// se vê em mais lado nenhum; aqui dá para o ler e copiar quando a ligação se
// porta mal.

import 'package:flutter/material.dart';

import '../../state/app_state.dart';
import '../common.dart';
import '../theme.dart';

class LinkLogPage extends StatefulWidget {
  /// A app, dada por quem abre a página: ela pode ficar por cima de tudo,
  /// fora do sítio onde o estado da app se encontra pelo contexto.
  final AppState app;
  const LinkLogPage({super.key, required this.app});

  @override
  State<LinkLogPage> createState() => _LinkLogPageState();
}

class _LinkLogPageState extends State<LinkLogPage> {
  List<String>? _lines;
  String _error = '';

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _load());
  }

  Future<void> _load() async {
    final api = widget.app.api;
    if (api == null) {
      setState(() => _error = 'O núcleo da app não está a correr.');
      return;
    }
    try {
      final lines = await api.linkLog();
      if (mounted) {
        setState(() {
          _lines = lines;
          _error = '';
        });
      }
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final lines = _lines;
    return Scaffold(
      appBar: AppBar(
        title: const Text('Registo da ligação'),
        actions: [
          if (lines != null && lines.isNotEmpty)
            IconButton(
              tooltip: 'Copiar tudo',
              icon: const Icon(Icons.copy),
              onPressed: () => copyText(context, lines.join('\n'), 'Registo copiado.'),
            ),
          IconButton(tooltip: 'Atualizar', icon: const Icon(Icons.refresh), onPressed: _load),
        ],
      ),
      body: SafeArea(
        top: false,
        child: _error.isNotEmpty
            ? EmptyState(icon: Icons.error_outline, text: _error)
            : lines == null
                ? const Center(child: CircularProgressIndicator())
                : lines.isEmpty
                    ? const EmptyState(icon: Icons.receipt_long_outlined, text: 'Ainda não há nada no registo.')
                    : SelectionArea(
                        // As mais recentes em cima: é o que se quer ver primeiro.
                        child: ListView.builder(
                          padding: const EdgeInsets.fromLTRB(12, 8, 12, 16),
                          itemCount: lines.length,
                          itemBuilder: (_, i) => Padding(
                            padding: const EdgeInsets.symmetric(vertical: 2),
                            child: Text(lines[lines.length - 1 - i],
                                style: TextStyle(fontFamily: 'monospace', fontSize: 12, height: 1.4, color: p.text)),
                          ),
                        ),
                      ),
      ),
    );
  }
}
