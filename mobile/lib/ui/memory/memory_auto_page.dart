// «Memória automática»: as definições por instância (memauto.tsx,
// MemoryAutoSettings) e «Processar conversas anteriores». As definições vivem
// no hub; «Guardar» manda sempre a configuração INTEIRA (memory.config.set
// substitui tudo: um campo em falta ficava vazio).

import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../api/memory_models.dart';
import '../../api/models.dart';
import '../../state/settings.dart';
import '../common.dart';
import 'accounts_bar.dart';
import 'backfill_panel.dart';
import 'mem_common.dart';

const _engines = [
  ('claude', 'Só o Claude', false),
  ('split', 'Cada motor as suas conversas', true),
  ('codex', 'Só o Codex', true),
  ('auto', 'O Claude; o Codex acima de N %', true),
];

class MemoryAutoPage extends StatefulWidget {
  const MemoryAutoPage({super.key});

  @override
  State<MemoryAutoPage> createState() => _MemoryAutoPageState();
}

class _MemoryAutoPageState extends State<MemoryAutoPage> {
  /// O que o hub tem guardado.
  ExtractInfo? _info;

  /// O que está no formulário.
  ExtractConfig _c = const ExtractConfig();
  bool _loaded = false;
  bool _busy = false;
  String _error = '';
  final _daily = TextEditingController();
  final _threshold = TextEditingController();

  @override
  void initState() {
    super.initState();
    _load();
  }

  @override
  void dispose() {
    _daily.dispose();
    _threshold.dispose();
    super.dispose();
  }

  Future<void> _load() async {
    ExtractInfo? info;
    if (AppScope.read(context).connected) info = await loadExtract(memApi(context));
    if (mounted) _show(info);
  }

  void _show(ExtractInfo? info) => setState(() {
        _loaded = true;
        _info = info;
        if (info != null) {
          _c = info.config;
          _daily.text = '${_c.daily}';
          _threshold.text = '${_c.threshold}';
        }
      });

  bool get _dirty => _info != null && jsonEncode(_c.toJson()) != jsonEncode(_info!.config.toJson());

  void _set(ExtractConfig c) => setState(() {
        _c = c;
        _error = '';
      });

  Future<void> _save() async {
    final api = memApi(context);
    setState(() {
      _busy = true;
      _error = '';
    });
    try {
      final info = await api.setConfig(_c);
      if (!mounted) return;
      _show(info);
      showInfo(context, 'Guardado no hub.');
    } catch (e) {
      if (mounted) setState(() => _error = 'Memória automática: ${errorText(e)}');
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final info = _info;
    return Scaffold(
      appBar: AppBar(
        title: const Text('Memória automática'),
        actions: [
          if (info != null)
            Padding(
              padding: const EdgeInsets.only(right: 8),
              child: TextButton(onPressed: _busy || !_dirty ? null : _save, child: const Text('Guardar')),
            ),
        ],
      ),
      body: MemTheme(
        child: RefreshIndicator(
          onRefresh: _load,
          child: ListView(
            physics: const AlwaysScrollableScrollPhysics(),
            padding: const EdgeInsets.all(16),
            children: !_loaded
                ? const [Waiting()]
                : info == null
                    ? [
                        Hint(app.connected
                            ? 'O hub não tem a memória automática: tem de correr com --memory e --memory-extract.'
                            : 'Liga-te ao hub para ver a memória automática.'),
                      ]
                    : _form(app.codex, info, app.memoryExternal),
          ),
        ),
      ),
    );
  }

  List<Widget> _form(CodexInfo? codexInfo, ExtractInfo info, bool external) {
    final c = _c;
    final off = !info.allowed || _busy;
    final hasCodex = info.codex && codexInfo != null;
    final usesCodex = c.engine != 'claude';
    final connector = external && c.autoAcceptConnector != null;
    final extract = info.allowed && c.autoAcceptExtract != null;
    return [
      const Hint(
          'Quando uma conversa fica parada 20 minutos, um modelo lê o que é novo e guarda o que ficou por guardar. Por omissão, só grava sozinho notas novas do projeto com confiança alta e citação confirmada na conversa. O resto vai para «Por rever». Vale para esta instância e é guardado no hub.'),
      if (!info.allowed)
        const Banner2('O hub não permite a memória automática: arranca o controller-hub com «--memory-extract».',
            kind: 'warn'),
      CheckLine('Ligada nesta instância',
          value: c.enabled, onChanged: off ? null : (v) => _set(c.copyWith(enabled: v))),
      const SizedBox(height: 8),
      TextField(
        controller: _daily,
        enabled: !off,
        keyboardType: TextInputType.number,
        inputFormatters: [FilteringTextInputFormatter.digitsOnly, LengthLimitingTextInputFormatter(3)],
        decoration: const InputDecoration(labelText: 'Leituras por dia (no máximo)', helperText: '0 a 500'),
        onChanged: (v) => _set(c.copyWith(daily: (int.tryParse(v) ?? 0).clamp(0, 500))),
      ),
      const SizedBox(height: 12),
      MemDropdown(
        label: 'Quem lê as conversas',
        value: c.engine,
        // As opções com Codex só aparecem se o hub o tiver (ou se já for a guardada).
        items: {
          for (final e in _engines)
            if (hasCodex || !e.$3 || e.$1 == c.engine) e.$1: e.$2,
        },
        onChanged: off ? null : (v) => _set(c.copyWith(engine: v)),
      ),
      if (c.engine == 'auto') ...[
        const SizedBox(height: 12),
        TextField(
          controller: _threshold,
          enabled: !off,
          keyboardType: TextInputType.number,
          inputFormatters: [FilteringTextInputFormatter.digitsOnly, LengthLimitingTextInputFormatter(3)],
          decoration: const InputDecoration(labelText: 'N: uso do Claude (%)', helperText: '1 a 100'),
          onChanged: (v) => _set(c.copyWith(threshold: (int.tryParse(v) ?? 90).clamp(1, 100))),
        ),
      ],
      const SizedBox(height: 16),
      if (c.engine != 'codex') ...[
        _ModelPick(
          title: 'Claude · Todos os dias',
          models: claudeModels,
          efforts: claudeEfforts,
          model: c.claudeModel,
          effort: c.claudeEffort,
          omit: 'o do Claude Code',
          onChanged: off ? null : (m, e) => _set(c.copyWith(claudeModel: m, claudeEffort: e)),
        ),
        _ModelPick(
          title: 'Claude · Conversas anteriores',
          models: claudeModels,
          efforts: claudeEfforts,
          model: c.pastClaudeModel,
          effort: c.pastClaudeEffort,
          omit: 'como todos os dias',
          onChanged: off ? null : (m, e) => _set(c.copyWith(pastClaudeModel: m, pastClaudeEffort: e)),
        ),
      ],
      if (usesCodex && hasCodex) ...[
        _ModelPick(
          title: 'Codex · Todos os dias',
          models: [for (final m in codexInfo.models) m.slug],
          efforts: codexInfo.model(c.codexModel)?.efforts ?? const [],
          model: c.codexModel,
          effort: c.codexEffort,
          omit: 'o do Codex',
          onChanged: off ? null : (m, e) => _set(c.copyWith(codexModel: m, codexEffort: e)),
        ),
        _ModelPick(
          title: 'Codex · Conversas anteriores',
          models: [for (final m in codexInfo.models) m.slug],
          // Sem modelo próprio, os esforços são os do modelo de todos os dias.
          efforts: codexInfo.model(c.pastCodexModel.isEmpty ? c.codexModel : c.pastCodexModel)?.efforts ?? const [],
          model: c.pastCodexModel,
          effort: c.pastCodexEffort,
          omit: 'como todos os dias',
          onChanged: off ? null : (m, e) => _set(c.copyWith(pastCodexModel: m, pastCodexEffort: e)),
        ),
      ],
      const Hint(
          'Sugestão: Sonnet · medium e gpt-6.2-sol · medium todos os dias; low nas conversas anteriores, que são muito texto. Testado em conversas reais: as mesmas notas e citações, sem gastar mais conta. «Pedir correção» usa o modelo de todos os dias.'),
      if (!c.isSuggested)
        ButtonRow([
          TextButton(onPressed: off ? null : () => _set(c.suggested()), child: const Text('usar a sugestão')),
        ], alignment: WrapAlignment.start),
      const SizedBox(height: 8),
      AccountsBar(info.accounts, codex: hasCodex),
      if (connector || extract) ...[
        const Padding(
          padding: EdgeInsets.only(top: 20, bottom: 2),
          child: Text('Aprovação automática', style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700)),
        ),
        const Banner2(
            'Texto de terceiros ou conclusões do modelo podem entrar na memória sem tu veres. As alterações ficam no histórico e podes desfazê-las em «Hoje».',
            kind: 'warn'),
        if (connector)
          CheckLine('Aceitar sozinho o que vem de conversas que leram memória externa',
              value: c.autoAcceptConnector == true,
              onChanged: _busy ? null : (v) => _set(c.copyWith(autoAcceptConnector: v))),
        if (extract)
          CheckLine('Aceitar sozinho o que a memória automática propõe',
              value: c.autoAcceptExtract == true,
              onChanged: _busy ? null : (v) => _set(c.copyWith(autoAcceptExtract: v))),
        const Hint(
            'Possíveis segredos, propostas de convidados sem permissão para corrigir a memória e conflitos continuam em «Por rever».'),
      ],
      if (_error.isNotEmpty) Banner2(_error),
      ButtonRow([
        FilledButton(
          onPressed: _busy || !_dirty ? null : _save,
          child: Text(_busy ? 'A guardar…' : 'Guardar'),
        ),
      ]),
      // As conversas anteriores só se processam com a memória automática ligada (e guardada).
      if (info.on) ...[
        const Padding(
          padding: EdgeInsets.only(top: 20, bottom: 8),
          child: Text('Conversas anteriores', style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700)),
        ),
        BackfillPanel(autoAccept: info.config.autoAcceptExtract == true),
      ],
    ];
  }
}

/// Modelo e esforço de um motor, lado a lado. O valor vazio é «o do motor» ou
/// «como todos os dias».
class _ModelPick extends StatelessWidget {
  final String title;
  final List<String> models;
  final List<String> efforts;
  final String model;
  final String effort;
  final String omit;
  final void Function(String model, String effort)? onChanged;

  const _ModelPick({
    required this.title,
    required this.models,
    required this.efforts,
    required this.model,
    required this.effort,
    required this.omit,
    this.onChanged,
  });

  @override
  Widget build(BuildContext context) => Padding(
        padding: const EdgeInsets.only(bottom: 12),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Hint(title),
          Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
            Expanded(
              child: MemDropdown(
                label: 'Modelo',
                value: model,
                items: {'': omit, for (final m in models) m: m},
                onChanged: onChanged == null ? null : (v) => onChanged!(v, effort),
              ),
            ),
            const SizedBox(width: 10),
            Expanded(
              child: MemDropdown(
                label: 'Esforço',
                value: effort,
                items: {'': omit, for (final m in efforts) m: m},
                onChanged: onChanged == null ? null : (v) => onChanged!(model, v),
              ),
            ),
          ]),
        ]),
      );
}
