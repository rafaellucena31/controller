// As cores do COMPILOT (as mesmas da app de secretária, app/src/renderer/
// styles.css) e os dois temas. As vistas vão buscar as cores de estado a
// [Palette.of] em vez de as escreverem à mão.

import 'package:flutter/material.dart';

class Palette extends ThemeExtension<Palette> {
  final Color bg, panel, panel2, line, text, muted, accent, accentInk, ok, warn, bad;

  const Palette({
    required this.bg,
    required this.panel,
    required this.panel2,
    required this.line,
    required this.text,
    required this.muted,
    required this.accent,
    required this.accentInk,
    required this.ok,
    required this.warn,
    required this.bad,
  });

  static const dark = Palette(
    bg: Color(0xFF15171C),
    panel: Color(0xFF1B1E25),
    panel2: Color(0xFF22262F),
    line: Color(0xFF2C313C),
    text: Color(0xFFE3E6EC),
    muted: Color(0xFF8A92A3),
    accent: Color(0xFF5B9CF5),
    accentInk: Color(0xFF0B1524),
    ok: Color(0xFF3FB97A),
    warn: Color(0xFFE0A441),
    bad: Color(0xFFE5645F),
  );

  static const light = Palette(
    bg: Color(0xFFF6F7F9),
    panel: Color(0xFFFFFFFF),
    panel2: Color(0xFFEEF0F4),
    line: Color(0xFFD9DDE5),
    text: Color(0xFF1B1E25),
    muted: Color(0xFF5F6878),
    accent: Color(0xFF2F6FD0),
    accentInk: Color(0xFFFFFFFF),
    ok: Color(0xFF1F8F58),
    warn: Color(0xFFA86F0C),
    bad: Color(0xFFC9403B),
  );

  static Palette of(BuildContext context) => Theme.of(context).extension<Palette>() ?? dark;

  @override
  Palette copyWith() => this;

  @override
  Palette lerp(ThemeExtension<Palette>? other, double t) => t < 0.5 || other is! Palette ? this : other;
}

ThemeData buildTheme(Brightness brightness) {
  final p = brightness == Brightness.dark ? Palette.dark : Palette.light;
  final scheme = ColorScheme.fromSeed(seedColor: p.accent, brightness: brightness).copyWith(
    primary: p.accent,
    onPrimary: p.accentInk,
    surface: p.bg,
    onSurface: p.text,
    onSurfaceVariant: p.muted,
    surfaceContainerLowest: p.bg,
    surfaceContainerLow: p.panel,
    surfaceContainer: p.panel,
    surfaceContainerHigh: p.panel2,
    surfaceContainerHighest: p.panel2,
    outline: p.line,
    outlineVariant: p.line,
    error: p.bad,
  );
  final base = ThemeData(useMaterial3: true, brightness: brightness, colorScheme: scheme);
  return base.copyWith(
    extensions: [p],
    scaffoldBackgroundColor: p.bg,
    dividerColor: p.line,
    dividerTheme: DividerThemeData(color: p.line, thickness: 1, space: 1),
    appBarTheme: AppBarTheme(
      backgroundColor: p.panel,
      foregroundColor: p.text,
      elevation: 0,
      scrolledUnderElevation: 0,
      titleTextStyle: TextStyle(color: p.text, fontSize: 17, fontWeight: FontWeight.w600),
      shape: Border(bottom: BorderSide(color: p.line)),
    ),
    cardTheme: CardThemeData(
      color: p.panel,
      elevation: 0,
      margin: EdgeInsets.zero,
      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(12), side: BorderSide(color: p.line)),
    ),
    inputDecorationTheme: InputDecorationTheme(
      filled: true,
      fillColor: p.panel2,
      isDense: true,
      contentPadding: const EdgeInsets.symmetric(horizontal: 12, vertical: 12),
      border: OutlineInputBorder(borderRadius: BorderRadius.circular(10), borderSide: BorderSide(color: p.line)),
      enabledBorder: OutlineInputBorder(borderRadius: BorderRadius.circular(10), borderSide: BorderSide(color: p.line)),
      focusedBorder: OutlineInputBorder(borderRadius: BorderRadius.circular(10), borderSide: BorderSide(color: p.accent, width: 1.5)),
      labelStyle: TextStyle(color: p.muted),
      hintStyle: TextStyle(color: p.muted),
    ),
    listTileTheme: ListTileThemeData(iconColor: p.muted, textColor: p.text, dense: true),
    navigationRailTheme: NavigationRailThemeData(
      backgroundColor: p.panel,
      indicatorColor: p.accent.withValues(alpha: 0.18),
      selectedIconTheme: IconThemeData(color: p.accent),
      unselectedIconTheme: IconThemeData(color: p.muted),
      selectedLabelTextStyle: TextStyle(color: p.accent, fontSize: 12, fontWeight: FontWeight.w600),
      unselectedLabelTextStyle: TextStyle(color: p.muted, fontSize: 12),
    ),
    navigationBarTheme: NavigationBarThemeData(
      backgroundColor: p.panel,
      indicatorColor: p.accent.withValues(alpha: 0.18),
      height: 64,
      labelTextStyle: WidgetStateProperty.resolveWith(
          (s) => TextStyle(fontSize: 12, color: s.contains(WidgetState.selected) ? p.accent : p.muted)),
      iconTheme: WidgetStateProperty.resolveWith(
          (s) => IconThemeData(color: s.contains(WidgetState.selected) ? p.accent : p.muted)),
    ),
    snackBarTheme: SnackBarThemeData(
      behavior: SnackBarBehavior.floating,
      backgroundColor: p.panel2,
      contentTextStyle: (base.textTheme.bodyMedium ?? const TextStyle()).copyWith(color: p.text),
      actionTextColor: p.accent,
      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(10), side: BorderSide(color: p.line)),
    ),
    dialogTheme: DialogThemeData(
      backgroundColor: p.panel,
      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(16), side: BorderSide(color: p.line)),
    ),
    bottomSheetTheme: BottomSheetThemeData(backgroundColor: p.panel, showDragHandle: true),
    popupMenuTheme: PopupMenuThemeData(
      color: p.panel2,
      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(10), side: BorderSide(color: p.line)),
    ),
    chipTheme: base.chipTheme.copyWith(
      backgroundColor: p.panel2,
      side: BorderSide(color: p.line),
      // Parte do estilo do tema para herdar a família do tipo de letra.
      labelStyle: (base.textTheme.bodyMedium ?? const TextStyle()).copyWith(color: p.text, fontSize: 12),
    ),
  );
}
