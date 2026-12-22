// Peças partilhadas pelas vistas: acesso ao estado, diálogos, avisos, datas e
// o texto em Markdown. Todas as vistas usam estas em vez de repetirem código.

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_markdown_plus/flutter_markdown_plus.dart';
import 'package:markdown/markdown.dart' as md;
import 'package:url_launcher/url_launcher.dart';

import '../state/app_state.dart';
import 'theme.dart';

/// O lugar das Definições nas áreas da moldura (ver shell.dart).
const settingsTab = 4;

/// Dá o [AppState] às vistas e reconstrói-as quando ele muda.
class AppScope extends InheritedNotifier<AppState> {
  const AppScope({super.key, required AppState state, required super.child}) : super(notifier: state);

  /// O estado da app; quem chama fica a ouvir as mudanças.
  static AppState of(BuildContext context) => context.dependOnInheritedWidgetOfExactType<AppScope>()!.notifier!;

  /// O estado da app, sem ficar a ouvir (para usar em callbacks).
  static AppState read(BuildContext context) => context.getInheritedWidgetOfExactType<AppScope>()!.notifier!;
}

/// Largura a partir da qual a app mostra duas colunas (tablet, ou telemóvel deitado).
const wideBreakpoint = 720.0;

bool isWide(BuildContext context) => MediaQuery.sizeOf(context).width >= wideBreakpoint;

/// O texto de um erro, sem o prefixo «Exception: ».
String errorText(Object e) => e.toString().replaceFirst(RegExp(r'^Exception: '), '');

void showError(BuildContext context, Object e) {
  final p = Palette.of(context);
  ScaffoldMessenger.maybeOf(context)
    ?..hideCurrentSnackBar()
    ..showSnackBar(SnackBar(
      content: Text(errorText(e), style: TextStyle(color: p.text)),
      backgroundColor: Color.alphaBlend(p.bad.withValues(alpha: 0.25), p.panel2),
      duration: const Duration(seconds: 6),
    ));
}

void showInfo(BuildContext context, String text) {
  ScaffoldMessenger.maybeOf(context)
    ?..hideCurrentSnackBar()
    ..showSnackBar(SnackBar(content: Text(text), duration: const Duration(seconds: 3)));
}

Future<void> copyText(BuildContext context, String text, [String done = 'Copiado.']) async {
  await Clipboard.setData(ClipboardData(text: text));
  if (context.mounted) showInfo(context, done);
}

/// Pede confirmação. [danger] pinta o botão de vermelho (apagar, revogar).
Future<bool> confirm(
  BuildContext context, {
  required String title,
  String message = '',
  String ok = 'Confirmar',
  String cancel = 'Cancelar',
  bool danger = false,
}) async {
  final p = Palette.of(context);
  final r = await showDialog<bool>(
    context: context,
    builder: (c) => AlertDialog(
      title: Text(title),
      content: message.isEmpty ? null : Text(message),
      actions: [
        TextButton(onPressed: () => Navigator.pop(c, false), child: Text(cancel)),
        FilledButton(
          style: danger ? FilledButton.styleFrom(backgroundColor: p.bad, foregroundColor: Colors.white) : null,
          onPressed: () => Navigator.pop(c, true),
          child: Text(ok),
        ),
      ],
    ),
  );
  return r == true;
}

/// Pede um texto de uma linha. Devolve null se o utilizador cancelar.
Future<String?> promptText(
  BuildContext context, {
  required String title,
  String initial = '',
  String label = '',
  String hint = '',
  String ok = 'Guardar',
  int? maxLength,
  bool obscure = false,
}) {
  final ctl = TextEditingController(text: initial);
  return showDialog<String>(
    context: context,
    builder: (c) => AlertDialog(
      title: Text(title),
      content: TextField(
        controller: ctl,
        autofocus: true,
        obscureText: obscure,
        maxLength: maxLength,
        decoration: InputDecoration(labelText: label.isEmpty ? null : label, hintText: hint.isEmpty ? null : hint),
        onSubmitted: (v) => Navigator.pop(c, v),
      ),
      actions: [
        TextButton(onPressed: () => Navigator.pop(c), child: const Text('Cancelar')),
        FilledButton(onPressed: () => Navigator.pop(c, ctl.text), child: Text(ok)),
      ],
    ),
  );
}

String _two(int n) => n.toString().padLeft(2, '0');

/// «HH:mm» se for de hoje, senão «dd/MM HH:mm».
String fmtTime(DateTime? t) {
  if (t == null) return '';
  final l = t.toLocal();
  final now = DateTime.now();
  final hm = '${_two(l.hour)}:${_two(l.minute)}';
  if (l.year == now.year && l.month == now.month && l.day == now.day) return hm;
  return '${_two(l.day)}/${_two(l.month)} $hm';
}

/// «dd/MM/aaaa».
String fmtDate(DateTime? t) {
  if (t == null) return '';
  final l = t.toLocal();
  return '${_two(l.day)}/${_two(l.month)}/${l.year}';
}

/// Há quanto tempo, por extenso curto: «agora», «5 min», «3 h», «2 d», ou a data.
String fmtAgo(DateTime? t) {
  if (t == null) return '';
  final d = DateTime.now().difference(t.toLocal());
  if (d.inMinutes < 1) return 'agora';
  if (d.inMinutes < 60) return '${d.inMinutes} min';
  if (d.inHours < 24) return '${d.inHours} h';
  if (d.inDays < 7) return '${d.inDays} d';
  return fmtDate(t);
}

/// Uma etiqueta pequena (tipo de nota, motor, estado).
class Tag extends StatelessWidget {
  final String text;
  final Color? color;
  final IconData? icon;
  const Tag(this.text, {super.key, this.color, this.icon});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final c = color ?? p.muted;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2),
      decoration: BoxDecoration(
        color: c.withValues(alpha: 0.14),
        borderRadius: BorderRadius.circular(6),
        border: Border.all(color: c.withValues(alpha: 0.35)),
      ),
      child: Row(mainAxisSize: MainAxisSize.min, children: [
        if (icon != null) ...[Icon(icon, size: 12, color: c), const SizedBox(width: 4)],
        Text(text, style: TextStyle(color: c, fontSize: 11, fontWeight: FontWeight.w600)),
      ]),
    );
  }
}

/// Uma faixa de aviso ou de erro dentro de uma vista.
class Banner2 extends StatelessWidget {
  final String text;

  /// bad | warn | info
  final String kind;
  final Widget? action;
  const Banner2(this.text, {super.key, this.kind = 'bad', this.action});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final c = switch (kind) { 'warn' => p.warn, 'info' => p.accent, _ => p.bad };
    return Container(
      width: double.infinity,
      margin: const EdgeInsets.symmetric(vertical: 6),
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
      decoration: BoxDecoration(
        color: c.withValues(alpha: 0.12),
        borderRadius: BorderRadius.circular(10),
        border: Border.all(color: c.withValues(alpha: 0.4)),
      ),
      child: Row(children: [
        Expanded(child: Text(text, style: TextStyle(color: p.text, fontSize: 13))),
        if (action != null) action!,
      ]),
    );
  }
}

/// O que se mostra quando uma lista está vazia ou algo não está disponível.
class EmptyState extends StatelessWidget {
  final IconData icon;
  final String text;
  final Widget? action;
  const EmptyState({super.key, required this.icon, required this.text, this.action});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Center(
      child: Padding(
        padding: const EdgeInsets.all(32),
        child: Column(mainAxisSize: MainAxisSize.min, children: [
          Icon(icon, size: 40, color: p.muted),
          const SizedBox(height: 12),
          Text(text, textAlign: TextAlign.center, style: TextStyle(color: p.muted, fontSize: 14, height: 1.4)),
          if (action != null) ...[const SizedBox(height: 16), action!],
        ]),
      ),
    );
  }
}

/// Texto em Markdown (respostas do modelo, notas da memória). Os links abrem
/// no browser do dispositivo.
class Md extends StatelessWidget {
  final String text;
  final bool selectable;
  const Md(this.text, {super.key, this.selectable = true});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final base = Theme.of(context).textTheme.bodyMedium!.copyWith(color: p.text, fontSize: 14.5, height: 1.45);
    final mono = TextStyle(fontFamily: 'monospace', fontSize: 13, color: p.text, height: 1.4);
    return MarkdownBody(
      data: text,
      selectable: selectable,
      softLineBreak: true,
      onTapLink: (_, href, __) => openLink(context, href),
      builders: {'pre': _CodeBlock(mono)},
      imageBuilder: (_, __, ___) => const SizedBox.shrink(), // sem imagens remotas, como na app de secretária
      styleSheet: MarkdownStyleSheet(
        p: base,
        a: TextStyle(color: p.accent),
        h1: base.copyWith(fontSize: 20, fontWeight: FontWeight.w700),
        h2: base.copyWith(fontSize: 18, fontWeight: FontWeight.w700),
        h3: base.copyWith(fontSize: 16, fontWeight: FontWeight.w700),
        h4: base.copyWith(fontWeight: FontWeight.w700),
        code: mono.copyWith(backgroundColor: p.panel2),
        // O bloco de código é desenhado à parte, senão herda o fundo do código em linha.

        codeblockPadding: const EdgeInsets.all(12),
        codeblockDecoration:
            BoxDecoration(color: p.bg, borderRadius: BorderRadius.circular(8), border: Border.all(color: p.line)),
        blockquoteDecoration: BoxDecoration(border: Border(left: BorderSide(color: p.line, width: 3))),
        blockquotePadding: const EdgeInsets.only(left: 12, top: 2, bottom: 2),
        blockquote: base.copyWith(color: p.muted),
        tableBorder: TableBorder.all(color: p.line),
        tableCellsPadding: const EdgeInsets.symmetric(horizontal: 8, vertical: 5),
        tableHead: base.copyWith(fontWeight: FontWeight.w700),
        tableBody: base,
        tableColumnWidth: const IntrinsicColumnWidth(),
        horizontalRuleDecoration: BoxDecoration(border: Border(top: BorderSide(color: p.line))),
        listBullet: base,
      ),
    );
  }
}

/// Um bloco de código: letra de largura fixa, sem partir as linhas, e a
/// deslizar para o lado quando não cabe.
class _CodeBlock extends MarkdownElementBuilder {
  final TextStyle style;
  _CodeBlock(this.style);

  @override
  bool isBlockElement() => true;

  @override
  Widget? visitText(md.Text text, TextStyle? preferredStyle) => const SizedBox.shrink();

  @override
  Widget? visitElementAfter(md.Element element, TextStyle? preferredStyle) => SingleChildScrollView(
        scrollDirection: Axis.horizontal,
        padding: const EdgeInsets.all(12),
        child: Text(element.textContent.trimRight(), style: style, softWrap: false),
      );
}

/// Abre um link fora da app (browser do dispositivo). Só http(s) e mailto.
Future<void> openLink(BuildContext context, String? href) async {
  if (href == null) return;
  final uri = Uri.tryParse(href);
  if (uri == null || !const ['http', 'https', 'mailto'].contains(uri.scheme)) return;
  try {
    if (!await launchUrl(uri, mode: LaunchMode.externalApplication) && context.mounted) {
      showError(context, 'Não consegui abrir $href');
    }
  } catch (e) {
    if (context.mounted) showError(context, 'Não consegui abrir $href');
  }
}

/// Corre uma ação e mostra o erro, se houver. Devolve true se correu bem.
Future<bool> guard(BuildContext context, Future<void> Function() action) async {
  try {
    await action();
    return true;
  } catch (e) {
    if (context.mounted) showError(context, e);
    return false;
  }
}

/// Um título de secção dentro de uma lista.
class SectionTitle extends StatelessWidget {
  final String text;
  final Widget? trailing;
  const SectionTitle(this.text, {super.key, this.trailing});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Padding(
      padding: const EdgeInsets.fromLTRB(16, 16, 12, 6),
      child: Row(children: [
        Expanded(
          child: Text(text.toUpperCase(),
              style: TextStyle(color: p.muted, fontSize: 11, fontWeight: FontWeight.w700, letterSpacing: 0.8)),
        ),
        if (trailing != null) trailing!,
      ]),
    );
  }
}
