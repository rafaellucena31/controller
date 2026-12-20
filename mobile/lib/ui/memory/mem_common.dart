// Peças comuns às vistas da memória: os nomes que se mostram (iguais aos da
// app de secretária, memory.tsx), a navegação entre vistas e os blocos de
// que todas as listas são feitas.

import 'dart:math' as math;

import 'package:flutter/material.dart';

import '../../api/memory_api.dart';
import '../../api/memory_models.dart';
import '../../core/agent_client.dart';
import '../../state/app_state.dart';
import '../common.dart';
import '../theme.dart';

/// A API da memória sobre a ligação atual. Lança o erro do núcleo se já não
/// houver ligação (a vista mostra-o como qualquer outro erro).
MemoryApi memApi(BuildContext context) {
  final api = AppScope.read(context).api;
  if (api == null) throw AgentException('sem ligação ao hub: ligue primeiro');
  return MemoryApi(api.rpc);
}

/// As definições da memória automática, ou null se o hub não as tiver (hub
/// anterior, ou sem --memory-extract nem a configuração).
Future<ExtractInfo?> loadExtract(MemoryApi api) async {
  try {
    return await api.config();
  } catch (_) {
    return null;
  }
}

// --- nomes ---

const noteTypes = {'user': 'Utilizador', 'feedback': 'Como trabalhar', 'project': 'Projeto', 'reference': 'Referência'};
const _entryActions = {
  'create': 'Criada',
  'update': 'Alterada',
  'delete': 'Apagada',
  'restore': 'Recuperada',
  'external': 'Mudou por fora',
};
const _proposalActions = {'create': 'Nova', 'update': 'Alterar', 'delete': 'Apagar'};
const _authors = {
  'user': 'tu',
  'claude': 'Claude',
  'codex': 'Codex',
  'import': 'importação',
  'external': 'mudou por fora',
  'extract': 'memória automática',
  'assessment': 'assessment (segredo → variável)',
};
const _confidence = {'high': 'confiança alta', 'medium': 'confiança média', 'low': 'confiança baixa'};

/// Avisos de uma proposta, por marca (as de «connector» e «secret» têm texto próprio na vista).
const proposalFlagTexts = {
  'no-quote': 'A citação não foi encontrada tal e qual na conversa: confirma antes de aceitar.',
  'reread': 'De uma conversa que foi reescrita e relida: pode repetir o que já foi lido.',
  'past': 'De uma conversa anterior à memória automática («Processar conversas anteriores»).',
  'guest':
      'Pedida por um convidado de coworking, ou de uma conversa onde um convidado escreveu: aceita-se uma a uma (fica fora de «Aceitar todas»).',
};

String typeLabel(String t) => noteTypes[t] ?? t;
String entryActionLabel(String a) => _entryActions[a] ?? a;
String proposalActionLabel(String a) => _proposalActions[a] ?? a;
String confidenceLabel(String c) => _confidence[c] ?? c;

/// «Claude» / «Codex»; outro valor fica como veio.
String engineName(String e) => e == 'codex' ? 'Codex' : (e == 'claude' ? 'Claude' : e);

/// «1 nota» / «3 notas».
String plural(int n, String one, String many) => '$n ${n == 1 ? one : many}';

/// O nome de um âmbito: «Empresa» ou o nome do projeto.
String scopeName(AppState app, String project) =>
    project.isEmpty ? 'Empresa' : (app.project(project)?.name ?? 'projeto $project');

/// Quem fez: autor, convidado e conversa.
String whoLabel(AppState app, MemOrigin o) {
  final author = (_authors[o.author] ?? o.author) + (o.by.isEmpty ? '' : ' (pedido pelo convidado ${o.by})');
  if (o.session.isEmpty) return author;
  final s = app.session(o.session);
  final title = s != null
      ? (s.title.isEmpty ? 'Conversa' : s.title)
      : (o.session.startsWith('fork-') ? 'fork' : o.session.substring(0, math.min(8, o.session.length)));
  return '$author · «$title»';
}

/// As memórias externas lidas: «id/alias/projeto, …» → «alias/projeto, …».
String sourceLabels(String sources) => sources.split(',').map((source) {
      final parts = source.trim().split('/');
      if (parts.length != 3) return 'fonte desconhecida';
      try {
        return '${Uri.decodeComponent(parts[1])}/${Uri.decodeComponent(parts[2])}';
      } catch (_) {
        return 'fonte desconhecida';
      }
    }).join(', ');

String _two(int n) => n.toString().padLeft(2, '0');

/// «dd/MM/aaaa, HH:mm».
String fmtDateTime(DateTime? t) {
  if (t == null) return '';
  final l = t.toLocal();
  return '${fmtDate(l)}, ${_two(l.hour)}:${_two(l.minute)}';
}

/// «HH:mm», com « de dd/MM/aaaa» se não for de hoje.
String fmtClock(DateTime? t) {
  if (t == null) return '';
  final l = t.toLocal();
  final now = DateTime.now();
  final hm = '${_two(l.hour)}:${_two(l.minute)}';
  return l.year == now.year && l.month == now.month && l.day == now.day ? hm : '$hm de ${fmtDate(l)}';
}

/// O estado da cópia de uma memória externa, numa linha.
String externalStateLabel({required String state, String reason = '', DateTime? checked, DateTime? staleAt, DateTime? frozenAt}) {
  if (state == 'frozen') {
    return '${reason == 'revoked' ? 'Revogada em ' : 'Sem acesso desde '}${fmtDateTime(frozenAt)} · cópia congelada';
  }
  if (state == 'stale') return 'Desatualizada desde ${fmtClock(staleAt)}';
  return 'Em dia${checked == null ? '' : ', verificada às ${fmtClock(checked)}'}';
}

// --- navegação ---

enum MemKind { today, review, search, trash, assessment, sharing, external, scope }

/// Uma vista do módulo. [project], [open] e [sessions] só contam em [MemKind.scope].
class MemView {
  final MemKind kind;

  /// '' = empresa.
  final String project;

  /// Nota a abrir logo.
  final String open;

  /// Abrir no separador «Por conversa».
  final bool sessions;

  const MemView(this.kind)
      : project = '',
        open = '',
        sessions = false;
  const MemView.scope(this.project, {this.open = '', this.sessions = false}) : kind = MemKind.scope;

  bool same(MemView o) => kind == o.kind && project == o.project;
}

typedef MemNav = void Function(MemView view);

String viewTitle(AppState app, MemView v) => switch (v.kind) {
      MemKind.today => 'Hoje',
      MemKind.review => 'Por rever',
      MemKind.search => 'Procurar',
      MemKind.trash => 'Lixo',
      MemKind.assessment => 'Assessment',
      MemKind.sharing => 'Partilha',
      MemKind.external => 'Memória externa',
      MemKind.scope => scopeName(app, v.project),
    };

/// Os botões do módulo têm sempre pelo menos 44 px de altura (alvo de toque),
/// também no computador, onde o Material os encolhe.
class MemTheme extends StatelessWidget {
  final Widget child;
  const MemTheme({super.key, required this.child});

  @override
  Widget build(BuildContext context) {
    const min = Size(44, 44);
    final t = Theme.of(context);
    return Theme(
      data: t.copyWith(
        materialTapTargetSize: MaterialTapTargetSize.padded,
        textButtonTheme: TextButtonThemeData(style: TextButton.styleFrom(minimumSize: min)),
        filledButtonTheme: FilledButtonThemeData(style: FilledButton.styleFrom(minimumSize: min)),
        outlinedButtonTheme: OutlinedButtonThemeData(style: OutlinedButton.styleFrom(minimumSize: min)),
      ),
      child: child,
    );
  }
}

/// Abre um detalhe (uma nota, umas diferenças, um formulário). No telemóvel é
/// uma página por cima; num ecrã largo é uma janela ao centro, para o resto do
/// módulo continuar à vista. [builder] dá sempre um Scaffold com AppBar.
Future<T?> pushDetail<T>(BuildContext context, WidgetBuilder builder) {
  if (!isWide(context)) {
    return Navigator.of(context).push<T>(MaterialPageRoute(builder: (c) => MemTheme(child: builder(c))));
  }
  return showDialog<T>(
    context: context,
    builder: (c) {
      final size = MediaQuery.sizeOf(c);
      return Dialog(
        clipBehavior: Clip.antiAlias,
        insetPadding: const EdgeInsets.all(24),
        child: SizedBox(
          width: 760,
          height: math.min(size.height - 48, 900),
          child: MemTheme(child: builder(c)),
        ),
      );
    },
  );
}

// --- blocos ---

/// Uma lista que se puxa para atualizar. Todas as vistas do módulo são isto.
class MemList extends StatelessWidget {
  final Future<void> Function() onRefresh;
  final List<Widget> children;
  const MemList({super.key, required this.onRefresh, required this.children});

  @override
  Widget build(BuildContext context) => RefreshIndicator(
        onRefresh: onRefresh,
        child: ListView(
          physics: const AlwaysScrollableScrollPhysics(),
          padding: const EdgeInsets.fromLTRB(12, 12, 12, 32),
          children: children,
        ),
      );
}

/// O cartão de um item (nota, entrada do diário, proposta, conector).
class MemCard extends StatelessWidget {
  final List<Widget> children;
  final VoidCallback? onTap;
  const MemCard({super.key, required this.children, this.onTap});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final body = Padding(
      padding: const EdgeInsets.all(12),
      child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: children),
    );
    return Padding(
      padding: const EdgeInsets.only(bottom: 10),
      child: Material(
        color: p.panel,
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(12), side: BorderSide(color: p.line)),
        clipBehavior: Clip.antiAlias,
        child: onTap == null ? body : InkWell(onTap: onTap, child: body),
      ),
    );
  }
}

/// Texto de ajuda, a cinzento.
class Hint extends StatelessWidget {
  final String text;
  final EdgeInsets padding;
  const Hint(this.text, {super.key, this.padding = const EdgeInsets.symmetric(vertical: 4)});

  @override
  Widget build(BuildContext context) => Padding(
        padding: padding,
        child: Text(text, style: TextStyle(color: Palette.of(context).muted, fontSize: 13, height: 1.35)),
      );
}

/// O nome de uma nota (ou outro identificador), em letra de código.
class NoteName extends StatelessWidget {
  final String text;
  const NoteName(this.text, {super.key});

  @override
  Widget build(BuildContext context) => Text(text,
      style: TextStyle(fontFamily: 'monospace', fontWeight: FontWeight.w700, fontSize: 14, color: Palette.of(context).text));
}

/// Cabeça de um cartão: etiquetas e nomes que passam para a linha seguinte
/// quando não cabem (nada transborda a 360 px).
class HeadWrap extends StatelessWidget {
  final List<Widget> children;
  const HeadWrap(this.children, {super.key});

  @override
  Widget build(BuildContext context) =>
      Wrap(spacing: 8, runSpacing: 6, crossAxisAlignment: WrapCrossAlignment.center, children: children);
}

/// Fila de botões de um cartão, encostada à direita e que parte em linhas.
class ButtonRow extends StatelessWidget {
  final List<Widget> children;
  final WrapAlignment alignment;
  const ButtonRow(this.children, {super.key, this.alignment = WrapAlignment.end});

  @override
  Widget build(BuildContext context) => Padding(
        padding: const EdgeInsets.only(top: 6),
        child: SizedBox(
          width: double.infinity,
          child: Wrap(
              alignment: alignment,
              spacing: 8,
              runSpacing: 4,
              crossAxisAlignment: WrapCrossAlignment.center,
              children: children),
        ),
      );
}

/// «A carregar…» ou outro estado de espera, com a roda.
class Waiting extends StatelessWidget {
  final String text;
  const Waiting([this.text = 'A carregar…', Key? key]) : super(key: key);

  @override
  Widget build(BuildContext context) => Padding(
        padding: const EdgeInsets.symmetric(vertical: 16),
        child: Row(children: [
          const SizedBox(width: 18, height: 18, child: CircularProgressIndicator(strokeWidth: 2)),
          const SizedBox(width: 12),
          Expanded(child: Text(text, style: TextStyle(color: Palette.of(context).muted, fontSize: 13))),
        ]),
      );
}

/// Texto simples dentro de uma caixa: o corpo de uma nota externa (texto de
/// terceiros, nunca Markdown) ou uma linha de contexto.
class PlainBox extends StatelessWidget {
  final String text;
  final bool mono;
  const PlainBox(this.text, {super.key, this.mono = false});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Container(
      width: double.infinity,
      margin: const EdgeInsets.symmetric(vertical: 6),
      padding: const EdgeInsets.all(10),
      decoration: BoxDecoration(color: p.bg, borderRadius: BorderRadius.circular(8), border: Border.all(color: p.line)),
      child: SelectableText(text,
          style: TextStyle(color: p.text, fontSize: 13.5, height: 1.4, fontFamily: mono ? 'monospace' : null)),
    );
  }
}

/// Uma lista pendente com rótulo, com o aspeto dos outros campos.
class MemDropdown extends StatelessWidget {
  final String label;
  final String value;

  /// valor → texto. Um valor que não esteja na lista continua a aparecer.
  final Map<String, String> items;
  final ValueChanged<String>? onChanged;
  const MemDropdown({super.key, required this.label, required this.value, required this.items, this.onChanged});

  @override
  Widget build(BuildContext context) {
    final all = items.containsKey(value) ? items : {...items, value: value};
    return InputDecorator(
      decoration: InputDecoration(labelText: label, enabled: onChanged != null),
      child: DropdownButtonHideUnderline(
        child: DropdownButton<String>(
          value: value,
          isExpanded: true,
          isDense: true,
          items: [
            for (final e in all.entries)
              DropdownMenuItem(value: e.key, child: Text(e.value, overflow: TextOverflow.ellipsis)),
          ],
          onChanged: onChanged == null ? null : (v) => onChanged!(v ?? value),
        ),
      ),
    );
  }
}

/// Uma caixa de escolha com o texto ao lado; a linha toda é o alvo de toque.
class CheckLine extends StatelessWidget {
  final String text;
  final bool value;
  final ValueChanged<bool>? onChanged;
  final String? subtitle;
  const CheckLine(this.text, {super.key, required this.value, this.onChanged, this.subtitle});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return InkWell(
      onTap: onChanged == null ? null : () => onChanged!(!value),
      borderRadius: BorderRadius.circular(8),
      child: ConstrainedBox(
        constraints: const BoxConstraints(minHeight: 44),
        child: Row(children: [
          Checkbox(value: value, onChanged: onChanged == null ? null : (v) => onChanged!(v ?? false)),
          Expanded(
            child: Padding(
              padding: const EdgeInsets.symmetric(vertical: 6),
              child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
                Text(text, style: TextStyle(color: onChanged == null ? p.muted : p.text, fontSize: 14)),
                if (subtitle != null) Text(subtitle!, style: TextStyle(color: p.muted, fontSize: 12)),
              ]),
            ),
          ),
        ]),
      ),
    );
  }
}

/// O que as vistas partilham: carregar, correr ações uma de cada vez e
/// mostrar o erro. Como na app de secretária, cada ação volta a carregar a
/// vista e a contagem de «Por rever».
/// O hub recusou porque a nota já não está na versão em que se baseava quem a
/// quis mudar (memory.ErrConflict).
bool noteChanged(String error) => error.contains('mudou desde que foi lida');

/// O hub diz que a nota não existe (memory.ErrNotFound).
bool noteGone(String error) => error.contains('a nota não existe');

mixin MemLoader<T extends StatefulWidget> on State<T> {
  /// Uma ação (ou o primeiro carregamento) está a correr.
  bool busy = false;

  /// Já houve pelo menos um carregamento com resposta.
  bool loaded = false;

  /// O erro do último carregamento; '' = nenhum.
  String loadError = '';
  Future<void>? _loading;
  bool _again = false;

  /// Pede os dados da vista ao hub e guarda-os (sem setState: o mixin trata disso).
  Future<void> fetch();

  /// As ações desta vista podem mexer nas propostas à espera: depois de cada
  /// uma, a app volta a contar «Por rever». (A vista «Por rever» conta ela
  /// própria, ao carregar.)
  bool get countsReview => true;

  @override
  void initState() {
    super.initState();
    reload();
  }

  /// Volta a carregar. Os carregamentos não se sobrepõem: um pedido feito a
  /// meio de outro espera e corre a seguir, para o ecrã ficar sempre com a
  /// resposta mais recente e nunca com uma que chegou atrasada.
  Future<void> reload() {
    if (_loading != null) {
      _again = true;
      return _loading!;
    }
    return _loading = _load();
  }

  Future<void> _load() async {
    do {
      _again = false;
      String error = '';
      try {
        await fetch();
      } catch (e) {
        error = errorText(e);
      }
      if (!mounted) return;
      setState(() {
        loaded = true;
        loadError = error;
      });
    } while (_again);
    _loading = null;
  }

  /// Corre uma ação: mostra o erro se falhar; no fim recarrega a vista e a
  /// contagem de «Por rever». Devolve true se correu bem.
  Future<bool> act(Future<void> Function() action, {bool refresh = true}) async {
    if (busy) return false;
    setState(() => busy = true);
    var ok = true;
    try {
      await action();
    } catch (e) {
      ok = false;
      if (mounted) showError(context, e);
    }
    if (!mounted) return ok;
    setState(() => busy = false);
    if (refresh) {
      if (countsReview) AppScope.read(context).refreshReviewCount();
      await reload();
    }
    return ok;
  }

  /// A faixa do erro de carregamento, para pôr no topo da lista.
  List<Widget> get loadErrorBanner => [if (loadError.isNotEmpty) Banner2(loadError)];
}
