// O módulo Memória: as notas que as conversas guardam no hub, da empresa (a
// instância) e de cada projeto. Aqui vê-se o que mudou hoje, aprova-se o que
// ficou «Por rever», procura-se, corrige-se e recupera-se do lixo.
//
// Não há eventos de memória no hub: cada vista pede os dados ao abrir, depois
// de cada ação e quando se puxa a lista para baixo.
//
// Num ecrã largo são dois painéis (a lista das vistas e a vista escolhida);
// num telemóvel a lista é o primeiro ecrã e cada vista abre por cima.
//
// Diferente da app de secretária, de propósito:
//  - «Assessment» é só de leitura (ver assessment_view.dart);
//  - não há «Variáveis de ambiente»: esse ecrã gere o registo do Windows da
//    máquina do COMPILOT, coisa que não existe num telemóvel.

import 'package:flutter/material.dart';

import '../common.dart';
import '../theme.dart';
import 'assessment_view.dart';
import 'external_view.dart';
import 'mem_common.dart';
import 'review_view.dart';
import 'scope_view.dart';
import 'search_view.dart';
import 'sharing_view.dart';
import 'today_view.dart';
import 'trash_view.dart';

class MemoryScreen extends StatefulWidget {
  /// 'review' abre logo em «Por rever».
  final String? initialView;
  const MemoryScreen({super.key, this.initialView});

  @override
  State<MemoryScreen> createState() => _MemoryScreenState();
}

Widget _buildView(MemView v, MemNav nav) => switch (v.kind) {
      MemKind.today => TodayView(nav: nav),
      MemKind.review => const ReviewView(),
      MemKind.search => SearchView(nav: nav),
      MemKind.trash => const TrashView(),
      MemKind.assessment => const AssessmentView(),
      MemKind.sharing => const SharingView(),
      MemKind.external => const ExternalView(),
      MemKind.scope => ScopeView(project: v.project, open: v.open, sessions: v.sessions),
    };

class _MemoryScreenState extends State<MemoryScreen> {
  late MemView _view = _initial;

  /// Muda a cada escolha: a vista recomeça mesmo que seja a mesma (por
  /// exemplo, o mesmo projeto com outra nota para abrir).
  int _gen = 0;

  /// Falta abrir a vista pedida por [MemoryScreen.initialView] (no telemóvel).
  late bool _wantInitial = widget.initialView == 'review';

  MemView get _initial => MemView(widget.initialView == 'review' ? MemKind.review : MemKind.today);

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) AppScope.read(context).refreshReviewCount();
    });
  }

  @override
  void didUpdateWidget(MemoryScreen old) {
    super.didUpdateWidget(old);
    if (widget.initialView != old.initialView && widget.initialView == 'review') {
      _view = _initial;
      _gen++;
      _wantInitial = true;
    }
  }

  void _open(MemView v) {
    if (isWide(context)) {
      setState(() {
        _view = v;
        _gen++;
      });
    } else {
      Navigator.of(context).push(MaterialPageRoute<void>(builder: (_) => MemViewPage(view: v)));
    }
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    if (!app.connected) return const EmptyState(icon: Icons.cloud_off_outlined, text: 'Sem ligação ao hub.');
    if (!app.memoryKnown) return const Center(child: CircularProgressIndicator());
    if (!app.memoryEnabled) {
      return const EmptyState(
        icon: Icons.psychology_outlined,
        text:
            'Este hub não tem a memória ligada. Arranca o controller-hub com «--memory» (e uma instância nas Definições).',
      );
    }
    final wide = isWide(context);
    if (_wantInitial) {
      _wantInitial = false;
      if (!wide) {
        WidgetsBinding.instance.addPostFrameCallback((_) {
          // Só se o módulo estiver à frente: não se abre uma página por cima de outro ecrã.
          if (mounted && (ModalRoute.of(context)?.isCurrent ?? true)) _open(_initial);
        });
      }
    }
    if (!wide) {
      return MemTheme(
        child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
          const _Header('Memória'),
          Expanded(child: _SideList(selected: null, onSelect: _open)),
        ]),
      );
    }
    // Uma vista que deixou de existir (memória externa desligada, projeto apagado) volta a «Hoje».
    var view = _view;
    if (((view.kind == MemKind.sharing || view.kind == MemKind.external) && !app.memoryExternal) ||
        (view.kind == MemKind.scope && view.project.isNotEmpty && app.project(view.project) == null)) {
      view = const MemView(MemKind.today);
    }
    final p = Palette.of(context);
    return MemTheme(
      child: Row(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
        SizedBox(
          width: 260,
          child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
            const _Header('Memória'),
            Expanded(child: _SideList(selected: view, onSelect: _open)),
          ]),
        ),
        VerticalDivider(width: 1, color: p.line),
        Expanded(
          child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
            _Header(viewTitle(app, view)),
            Expanded(
              child: KeyedSubtree(
                key: ValueKey('${view.kind.name}/${view.project}/$_gen'),
                child: _buildView(view, _open),
              ),
            ),
          ]),
        ),
      ]),
    );
  }
}

/// Uma vista do módulo como página (telemóvel).
class MemViewPage extends StatelessWidget {
  final MemView view;
  const MemViewPage({super.key, required this.view});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    return Scaffold(
      appBar: AppBar(title: Text(viewTitle(app, view))),
      body: !app.connected
          ? const EmptyState(icon: Icons.cloud_off_outlined, text: 'Sem ligação ao hub.')
          : MemTheme(
              child: _buildView(
                view,
                (v) => Navigator.of(context).push(MaterialPageRoute<void>(builder: (_) => MemViewPage(view: v))),
              ),
            ),
    );
  }
}

/// A linha de título no topo de um painel (o módulo não é dono da AppBar).
class _Header extends StatelessWidget {
  final String text;
  const _Header(this.text);

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Container(
      constraints: const BoxConstraints(minHeight: 52),
      padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 10),
      alignment: Alignment.centerLeft,
      decoration: BoxDecoration(border: Border(bottom: BorderSide(color: p.line))),
      child: Text(text,
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          style: TextStyle(color: p.text, fontSize: 18, fontWeight: FontWeight.w700)),
    );
  }
}

/// A lista das vistas: as fixas e, por baixo de «Notas», a empresa e os projetos.
class _SideList extends StatelessWidget {
  /// A vista escolhida (ecrã largo); null = nenhuma fica marcada.
  final MemView? selected;
  final MemNav onSelect;
  const _SideList({required this.selected, required this.onSelect});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    Widget item(IconData icon, String text, MemView v, {int badge = 0}) => _SideItem(
          icon: icon,
          text: text,
          badge: badge,
          selected: selected?.same(v) ?? false,
          onTap: () => onSelect(v),
        );
    // Puxar a lista volta a pedir os projetos e a contagem de «Por rever».
    return RefreshIndicator(
      onRefresh: () async {
        await Future.wait([
          app.refreshProjects().catchError((_) {}),
          app.refreshReviewCount(),
        ]);
      },
      child: ListView(
          physics: const AlwaysScrollableScrollPhysics(),
          padding: const EdgeInsets.symmetric(vertical: 6),
          children: [
      item(Icons.today_outlined, 'Hoje', const MemView(MemKind.today)),
      item(Icons.rule_outlined, 'Por rever', const MemView(MemKind.review), badge: app.pendingReviews),
      item(Icons.search, 'Procurar', const MemView(MemKind.search)),
      item(Icons.delete_outline, 'Lixo', const MemView(MemKind.trash)),
      item(Icons.key_outlined, 'Assessment', const MemView(MemKind.assessment)),
      if (app.memoryExternal) ...[
        item(Icons.ios_share_outlined, 'Partilha', const MemView(MemKind.sharing)),
        item(Icons.cloud_download_outlined, 'Memória externa', const MemView(MemKind.external)),
      ],
      const SectionTitle('Notas'),
      item(Icons.apartment_outlined, 'Empresa', const MemView.scope('')),
            for (final x in app.projects) item(Icons.folder_outlined, x.name, MemView.scope(x.id)),
          ]),
    );
  }
}

class _SideItem extends StatelessWidget {
  final IconData icon;
  final String text;
  final int badge;
  final bool selected;
  final VoidCallback onTap;
  const _SideItem({required this.icon, required this.text, this.badge = 0, this.selected = false, required this.onTap});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 1),
      child: Material(
        color: selected ? p.accent.withValues(alpha: 0.14) : Colors.transparent,
        borderRadius: BorderRadius.circular(10),
        child: InkWell(
          borderRadius: BorderRadius.circular(10),
          onTap: onTap,
          child: ConstrainedBox(
            constraints: const BoxConstraints(minHeight: 48),
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 10),
              child: Row(children: [
                Icon(icon, size: 20, color: selected ? p.accent : p.muted),
                const SizedBox(width: 12),
                Expanded(
                  child: Text(text,
                      maxLines: 2,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                          color: selected ? p.accent : p.text,
                          fontSize: 14.5,
                          fontWeight: selected ? FontWeight.w600 : FontWeight.w400)),
                ),
                if (badge > 0) Tag('$badge', color: p.warn),
              ]),
            ),
          ),
        ),
      ),
    );
  }
}
