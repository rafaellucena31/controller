import 'package:flutter/material.dart';

import 'core/device.dart';
import 'state/app_state.dart';
import 'state/settings.dart';
import 'ui/common.dart';
import 'ui/connect_screen.dart';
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
    widget.state.dispose();
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    // Com a app atrás (ou o ecrã desligado), o que chega fica por ver.
    widget.state.chats.foreground = state == AppLifecycleState.resumed;
    if (state == AppLifecycleState.resumed) widget.state.onResume();
  }

  @override
  Widget build(BuildContext context) {
    final app = widget.state;
    return AppScope(
      state: app,
      child: ListenableBuilder(
        listenable: Listenable.merge([app, app.settings]),
        builder: (context, _) => MaterialApp(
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
              child: child!,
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
          home: app.started || app.switching ? Shell(key: ValueKey(app.shellKey)) : const ConnectScreen(),
        ),
      ),
    );
  }
}
