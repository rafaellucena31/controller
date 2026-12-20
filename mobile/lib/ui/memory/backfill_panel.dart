// «Processar conversas anteriores»: estimativa, confirmar, progresso e parar
// (memauto.tsx, BackfillPanel). O trabalho corre no hub; aqui só se pergunta
// pelo estado de 3 em 3 segundos enquanto estiver a correr.

import 'dart:async';

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../common.dart';
import '../theme.dart';
import 'mem_common.dart';

class BackfillPanel extends StatefulWidget {
  /// A aprovação automática do que a memória automática propõe está ligada.
  final bool autoAccept;

  /// Chamado quando a corrida acaba: há notas e propostas novas para mostrar.
  final VoidCallback? onChange;
  const BackfillPanel({super.key, this.autoAccept = false, this.onChange});

  @override
  State<BackfillPanel> createState() => _BackfillPanelState();
}

class _BackfillPanelState extends State<BackfillPanel> {
  BackfillStatus? _status;
  BackfillEstimate? _estimate;
  bool _busy = false;
  String _error = '';
  Timer? _timer;

  @override
  void initState() {
    super.initState();
    _poll();
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  Future<void> _poll() async {
    _timer?.cancel();
    try {
      final s = await memApi(context).backfillStatus();
      if (!mounted) return;
      _setStatus(s);
    } catch (_) {
      // Hub sem conversas anteriores, ou a ligação caiu: o painel fica como está.
    }
  }

  void _setStatus(BackfillStatus s) {
    if (!mounted) return;
    final wasRunning = _status?.running ?? false;
    setState(() => _status = s);
    _timer?.cancel();
    if (s.running) _timer = Timer(const Duration(seconds: 3), _poll);
    if (wasRunning && !s.running) widget.onChange?.call();
  }

  Future<void> _run(Future<void> Function() action) async {
    setState(() {
      _busy = true;
      _error = '';
    });
    try {
      await action();
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
    if (mounted) setState(() => _busy = false);
  }

  String _idleText(BackfillStatus? s) {
    if (s == null || s.finished == null || !s.mine) {
      return 'As conversas que já existiam quando a memória automática foi ligada só são lidas com este botão.';
    }
    if (s.error.isNotEmpty) return 'As conversas anteriores pararam com um erro: ${s.error}';
    if (s.stopped) {
      return 'Parado a meio (${s.chunksDone} de ${s.chunks} bocados). Começar de novo continua onde ficou.';
    }
    return 'Conversas anteriores lidas: ${plural(s.chunksDone, 'bocado', 'bocados')} em '
        '${plural(s.conversations, 'conversa', 'conversas')}. Consulta o histórico e «Por rever».';
  }

  String _estimateText(BackfillEstimate e) {
    final size = e.kb >= 1024 ? '${(e.kb / 1024).toStringAsFixed(1).replaceAll('.', ',')} MB' : '${e.kb} KB';
    final accounts = e.engines.map((x) => 'do ${engineName(x)}').join(' e a ');
    return '${plural(e.conversations, 'conversa', 'conversas')}, $size de texto, '
        '${plural(e.chunks, 'leitura', 'leituras')}, com ${e.models.join(' e ')}. '
        'Usa a conta $accounts e não conta para o limite diário. '
        '${widget.autoAccept ? 'A aprovação automática está ligada.' : 'Tudo vai para «Por rever».'}';
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final s = _status;
    final List<Widget> body;
    if (s != null && s.otherRunning) {
      body = [const Text('Outra instância está a processar as conversas anteriores dela.')];
    } else if (s != null && s.running) {
      body = [
        ClipRRect(
          borderRadius: BorderRadius.circular(4),
          child: LinearProgressIndicator(
            value: s.chunks == 0 ? 0 : (s.chunksDone / s.chunks).clamp(0, 1).toDouble(),
            minHeight: 6,
            backgroundColor: p.panel2,
            color: p.accent,
          ),
        ),
        const SizedBox(height: 8),
        Text('Conversas anteriores: ${s.chunksDone} de ${plural(s.chunks, 'bocado', 'bocados')} · '
            '${s.done} de ${plural(s.conversations, 'conversa', 'conversas')}'
            '${s.current.isEmpty ? '' : ' · a ler «${s.current}»'}'
            '${s.waiting ? ' · à espera (o hub está a ser usado)' : ''}'),
        ButtonRow([
          OutlinedButton(
            onPressed: _busy ? null : () => _run(() async => _setStatus(await memApi(context).backfillStop())),
            child: const Text('Parar'),
          ),
        ]),
      ];
    } else if (_estimate == null) {
      body = [
        Text(_idleText(s), style: TextStyle(color: p.muted, fontSize: 13, height: 1.35)),
        ButtonRow([
          OutlinedButton(
            onPressed: _busy
                ? null
                : () => _run(() async {
                      final e = await memApi(context).backfillEstimate();
                      if (mounted) setState(() => _estimate = e);
                    }),
            child: const Text('Processar conversas anteriores…'),
          ),
        ]),
      ];
    } else {
      final e = _estimate!;
      body = [
        Text(e.conversations == 0 ? 'Não há conversas anteriores por ler.' : _estimateText(e)),
        ButtonRow([
          TextButton(
            onPressed: _busy ? null : () => setState(() => _estimate = null),
            child: Text(e.conversations == 0 ? 'Fechar' : 'Cancelar'),
          ),
          if (e.conversations > 0)
            FilledButton(
              onPressed: _busy
                  ? null
                  : () => _run(() async {
                        final st = await memApi(context).backfillStart();
                        if (!mounted) return;
                        _estimate = null;
                        _setStatus(st);
                      }),
              child: const Text('Começar'),
            ),
        ]),
      ];
    }
    return MemCard(children: [
      ...body,
      if (_error.isNotEmpty) Banner2(_error),
    ]);
  }
}
