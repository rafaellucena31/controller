// «Assessment»: procurar segredos (passwords, tokens, chaves) guardados nas
// notas da memória.
//
// Diferente da app de secretária, de propósito: aqui é SÓ DE LEITURA. Lá,
// «Aplicar» pede o valor verdadeiro ao hub (memory.secrets.take), cria uma
// variável de ambiente na máquina do COMPILOT e só depois troca o segredo pela
// referência (memory.secrets.apply). Um telemóvel não tem onde criar essa
// variável, por isso esta vista não chama nenhum dos dois: mostra os achados
// (com o valor mascarado) e manda tratar deles no computador.

import 'package:flutter/material.dart';

import '../../api/memory_models.dart';
import '../../state/settings.dart';
import '../common.dart';
import '../theme.dart';
import 'mem_common.dart';

const _kinds = {
  'password': 'password',
  'url-password': 'password num endereço',
  'github-token': 'token do GitHub',
  'azure-pat': 'PAT do Azure DevOps',
  'api-key': 'chave de API',
  'aws-key': 'chave da AWS',
  'slack-token': 'token do Slack',
  'jwt': 'JWT',
  'private-key': 'chave privada',
  'token': 'token',
  'connection-string': 'connection string',
};
const _sources = {'rules': 'regras', 'claude': 'Claude', 'codex': 'Codex'};

String _sourceLabel(String s) => s.split('+').map((x) => _sources[x] ?? x).join(' + ');

/// As escolhas de «Quem lê» ficam só enquanto a app está aberta.
class _Prefs {
  static String engine = 'claude';
  static String claudeModel = 'sonnet';
  static String claudeEffort = '';
  static String codexModel = '';
  static String codexEffort = '';
}

class AssessmentView extends StatefulWidget {
  const AssessmentView({super.key});

  @override
  State<AssessmentView> createState() => _AssessmentViewState();
}

class _AssessmentViewState extends State<AssessmentView> with MemLoader {
  List<SecretFinding> _findings = const [];

  /// A última procura feita aqui (quantas notas leu, com quê).
  SecretScan? _scan;
  bool _scanning = false;
  String _error = '';

  /// Os achados de uma procura anterior: o hub guarda-os até à próxima.
  @override
  Future<void> fetch() async {
    try {
      _findings = await memApi(context).secretsList();
    } catch (_) {
      // Hub sem assessment: a vista fica só com o botão de procurar.
    }
  }

  /// Sem tempo limite: com um modelo a ler, a procura leva minutos.
  Future<void> _search() async {
    final api = memApi(context);
    final e = _Prefs.engine;
    setState(() {
      _scanning = true;
      _error = '';
    });
    try {
      final r = await api.secretsScan(
        engine: e,
        model: e == 'claude' ? _Prefs.claudeModel : (e == 'codex' ? _Prefs.codexModel : ''),
        effort: e == 'claude' ? _Prefs.claudeEffort : (e == 'codex' ? _Prefs.codexEffort : ''),
      );
      if (mounted) {
        setState(() {
          _scan = r;
          _findings = r.findings;
        });
      }
    } catch (err) {
      if (mounted) setState(() => _error = errorText(err));
    }
    if (mounted) setState(() => _scanning = false);
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final app = AppScope.of(context);
    final codex = app.codex;
    if (_Prefs.engine == 'codex' && codex == null) _Prefs.engine = 'claude';
    final engine = _Prefs.engine;
    final codexModel = codex?.model(_Prefs.codexModel);
    final scan = _scan;
    void set(VoidCallback f) => setState(f);
    return MemList(onRefresh: reload, children: [
      const Hint(
          'Procura segredos (passwords, tokens, chaves) guardados nas notas da memória desta empresa. É o passo a dar antes de partilhar a memória com alguém.'),
      const Banner2('Passar um segredo para uma variável de ambiente faz-se no COMPILOT do computador.', kind: 'info'),
      MemCard(children: [
        MemDropdown(
          label: 'Quem lê',
          value: engine,
          items: {'': 'só as regras', 'claude': 'regras + Claude', if (codex != null) 'codex': 'regras + Codex'},
          onChanged: _scanning ? null : (v) => set(() => _Prefs.engine = v),
        ),
        if (engine == 'claude') ...[
          const SizedBox(height: 10),
          MemDropdown(
            label: 'Modelo',
            value: _Prefs.claudeModel,
            items: {for (final m in claudeModels) m: m},
            onChanged: _scanning ? null : (v) => set(() => _Prefs.claudeModel = v),
          ),
          const SizedBox(height: 10),
          MemDropdown(
            label: 'Esforço',
            value: _Prefs.claudeEffort,
            items: {'': 'o da memória automática', for (final m in claudeEfforts) m: m},
            onChanged: _scanning ? null : (v) => set(() => _Prefs.claudeEffort = v),
          ),
        ],
        if (engine == 'codex' && codex != null) ...[
          const SizedBox(height: 10),
          MemDropdown(
            label: 'Modelo',
            value: _Prefs.codexModel,
            items: {'': 'o da memória automática', for (final m in codex.models) m.slug: m.slug},
            onChanged: _scanning
                ? null
                : (v) => set(() {
                      _Prefs.codexModel = v;
                      _Prefs.codexEffort = '';
                    }),
          ),
          const SizedBox(height: 10),
          MemDropdown(
            label: 'Esforço',
            value: _Prefs.codexEffort,
            items: {'': 'o da memória automática', for (final m in codexModel?.efforts ?? const <String>[]) m: m},
            onChanged: _scanning ? null : (v) => set(() => _Prefs.codexEffort = v),
          ),
        ],
        Hint(
            engine.isEmpty
                ? 'Só as regras: encontram tokens, chaves e «password: …». Rápido e sem gastar a conta, mas não vê um segredo escrito em texto corrido.'
                : (engine == 'claude'
                    ? 'As regras e uma leitura pelo Claude, que vê também segredos escritos em texto corrido. Se o Claude falhar (limite, erro) e o hub tiver o Codex, lê o Codex.'
                    : 'As regras e uma leitura pelo Codex.'),
            padding: const EdgeInsets.only(top: 10)),
        ButtonRow([
          FilledButton(
            onPressed: _scanning ? null : _search,
            child: Text(_scanning ? 'A procurar…' : 'Procurar segredos'),
          ),
        ]),
        if (_scanning && engine.isNotEmpty) const Waiting('A leitura pelo modelo pode levar alguns minutos.'),
      ]),
      if (_error.isNotEmpty) Banner2(_error),
      if (scan != null && scan.modelError.isNotEmpty)
        Banner2('A leitura pelo modelo falhou: ${scan.modelError}. Os achados abaixo são só os das regras.', kind: 'warn'),
      if (scan != null)
        Hint('${scan.notes} nota${scan.notes == 1 ? '' : 's'} lida${scan.notes == 1 ? '' : 's'}'
            '${scan.engine.isEmpty ? ' (só regras)' : ' (regras + ${_sources[scan.engine] ?? scan.engine})'}.'),
      if (scan != null && _findings.isEmpty) const Hint('Nenhum segredo por tratar.'),
      if (_findings.isNotEmpty)
        Padding(
          padding: const EdgeInsets.symmetric(vertical: 8),
          child: Text(
              '${_findings.length} segredo${_findings.length == 1 ? '' : 's'} encontrado${_findings.length == 1 ? '' : 's'}',
              style: const TextStyle(fontWeight: FontWeight.w700)),
        ),
      for (final f in _findings)
        MemCard(key: ValueKey(f.id), children: [
          HeadWrap([
            Text(scopeName(app, f.project), style: TextStyle(color: p.muted, fontSize: 13)),
            NoteName(f.note),
            Tag(_kinds[f.kind] ?? f.kind, color: p.warn),
            Tag(_sourceLabel(f.source)),
          ]),
          const SizedBox(height: 6),
          Text('${f.masked}  (${f.length} caracteres)',
              style: TextStyle(fontFamily: 'monospace', fontSize: 13, color: p.text)),
          if (f.context.isNotEmpty) PlainBox(f.context, mono: true),
          if (f.reason.isNotEmpty) Hint(f.reason),
          if (f.variable.isNotEmpty) Hint('Variável sugerida: ${f.variable}'),
        ]),
    ]);
  }
}
