// O uso das contas no cabeçalho da conversa: cada janela com a sua
// percentagem, para a semana de todos os modelos não ficar escondida atrás da
// do Fable (a mais gasta).
import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/ui/theme.dart';
import 'package:compilot_mobile/ui/usage.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

Widget _host(Widget child) => MaterialApp(theme: buildTheme(Brightness.dark), home: Scaffold(body: child));

AccountUsage _claude(List<AccountWindow> windows, {String status = 'allowed'}) =>
    AccountUsage(engine: 'claude', status: status, windows: windows);

/// A cor de cada pedaço do texto do cartão, pelo texto.
Map<String, Color?> _colors(WidgetTester tester) {
  final rich = tester.widget<RichText>(find.descendant(of: find.byType(AccountChip), matching: find.byType(RichText)));
  final out = <String, Color?>{};
  rich.text.visitChildren((span) {
    if (span is TextSpan && span.text != null) out[span.text!] = span.style?.color;
    return true;
  });
  return out;
}

void main() {
  test('nomes das janelas: a semana de todos os modelos e a do Fable', () {
    expect(windowLabel('seven_day'), 'semana');
    expect(windowLabel('seven_day_overage_included'), 'semana, Fable');
    expect(windowShort('seven_day_overage_included'), 'Fable');
    expect(windowShort('seven_day_opus'), 'Opus');
    expect(windowShort('seven_day_sonnet'), 'Sonnet');
    expect(windowShort('five_hour'), '5 h');
    expect(windowShort('seven_day'), 'semana');
    expect(windowShort('90_min'), '90 min');
  });

  test('ordem: 5 h, semana, e depois as dos modelos por nome', () {
    final w = headerWindows(const [
      AccountWindow(name: 'seven_day_overage_included', used: 91),
      AccountWindow(name: 'seven_day_opus', used: 3),
      AccountWindow(name: 'seven_day', used: 47),
      AccountWindow(name: 'five_hour', used: 12),
    ]);
    expect(w.map((x) => x.name), ['five_hour', 'seven_day', 'seven_day_opus', 'seven_day_overage_included']);
  });

  testWidgets('a semana de todos os modelos aparece ao lado da do Fable, cada uma com a sua cor', (tester) async {
    await tester.pumpWidget(_host(AccountChip(_claude(const [
      AccountWindow(name: 'seven_day_overage_included', used: 91),
      AccountWindow(name: 'seven_day', used: 47),
    ]))));
    expect(find.text('Claude semana 47% · Fable 91%', findRichText: true), findsOneWidget);
    final p = Palette.of(tester.element(find.byType(AccountChip)));
    final colors = _colors(tester);
    expect(colors['semana 47%'], p.muted);
    expect(colors['Fable 91%'], p.warn, reason: 'acima de 80% avisa');
  });

  testWidgets('esgotada e sem dados dizem-no', (tester) async {
    await tester.pumpWidget(
        _host(AccountChip(_claude(const [AccountWindow(name: 'seven_day', used: 100)], status: 'rejected'))));
    expect(find.text('Claude esgotada'), findsOneWidget);
    await tester.pumpWidget(_host(AccountChip(_claude(const []))));
    expect(find.text('Claude sem dados'), findsOneWidget);
  });
}
