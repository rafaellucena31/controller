import 'package:flutter/material.dart';

import 'core/device.dart';
import 'state/app_state.dart';
import 'state/settings.dart';
import 'ui/common.dart';
import 'ui/connect_screen.dart';
import 'ui/lock/lock_gate.dart';
import 'ui/shell.dart';
import 'package:flutter/services.dart';
import 'ui/theme.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  final settings = AppSettings();
  await settings.load();
  runApp(CompilotApp(state: AppState(settings: settings, device: NativeDevice())));
}

class CompilotApp extends StatefulWidget {
  final AppState state;
  const CompilotApp({super.key, required this.state});

  @override
  State<CompilotApp> createState() => _CompilotAppState();
}

class _CompilotAppState extends State<CompilotApp> with WidgetsBindingObserver {
  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    widget.state.hubs.dispose();
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    // Com a app atrás (ou o ecrã desligado), o que chega fica por ver.
    final hubs = widget.state.hubs;
    // Só «inactive» não chega: é outra janela com o foco (no DeX) ou um
    // diálogo do sistema, e a app continua à vista.
    hubs.lock.hidden(state != AppLifecycleState.resumed && state != AppLifecycleState.inactive);
    hubs.foreground = state == AppLifecycleState.resumed;
    if (state == AppLifecycleState.resumed) hubs.onResume();
  }

  /// Bloqueada, o «voltar» do sistema não mexe nas páginas que estão por baixo.
  /// Este observador entra antes do da navegação, por isso decide primeiro.
  @override
  Future<bool> didPopRoute() async => widget.state.hubs.lock.locked;

  @override
  Widget build(BuildContext context) {
    final hubs = widget.state.hubs;
    return ListenableBuilder(
      listenable: Listenable.merge([hubs, hubs.settings]),
      builder: (context, _) {
        // As vistas mostram um hub de cada vez: o que está à vista.
        final app = hubs.current;
        return AppScope(
          state: app,
          child: MaterialApp(
            // Outro hub, outra navegação: as páginas abertas eram do anterior.
            navigatorKey: GlobalObjectKey<NavigatorState>(app),
            title: 'COMPILOT',
            debugShowCheckedModeBanner: false,
            // Barra de estado transparente, com os ícones a contrastar com o tema.
            builder: (context, child) {
              final dark = Theme.of(context).brightness == Brightness.dark;
              return AnnotatedRegion<SystemUiOverlayStyle>(
                value: (dark ? SystemUiOverlayStyle.light : SystemUiOverlayStyle.dark).copyWith(
                  statusBarColor: Colors.transparent,
                  systemNavigationBarColor: Colors.transparent,
                ),
                child: LockGate(lock: hubs.lock, child: child!),
              );
            },
            theme: buildTheme(Brightness.light),
            darkTheme: buildTheme(Brightness.dark),
            themeMode: switch (app.settings.theme) {
              'light' => ThemeMode.light,
              'dark' => ThemeMode.dark,
              _ => ThemeMode.system,
            },
            // A chave muda com o perfil: ao trocar de ligação a navegação recomeça.
            home: hubs.apps.contains(app) ? Shell(key: ValueKey(app.shellKey)) : const ConnectScreen(),
          ),
        );
      },
    );
  }
}
