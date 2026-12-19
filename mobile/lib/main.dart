import 'package:flutter/material.dart';

import 'controller.dart';
import 'ui/connect_screen.dart';
import 'ui/home_screen.dart';

void main() => runApp(const CompilotApp());

class CompilotApp extends StatefulWidget {
  const CompilotApp({super.key});

  @override
  State<CompilotApp> createState() => _CompilotAppState();
}

class _CompilotAppState extends State<CompilotApp> {
  final controller = CompilotController();

  @override
  void dispose() {
    controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      title: 'COMPILOT',
      debugShowCheckedModeBanner: false,
      theme: ThemeData(
        useMaterial3: true,
        colorScheme: ColorScheme.fromSeed(
          seedColor: const Color(0xFF6C5CE7),
          brightness: Brightness.dark,
        ),
      ),
      home: ValueListenableBuilder<bool>(
        valueListenable: controller.started,
        builder: (_, started, __) =>
            started ? HomeScreen(controller: controller) : ConnectScreen(controller: controller),
      ),
    );
  }
}
