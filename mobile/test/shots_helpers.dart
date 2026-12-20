// Apoio aos testes de widgets: tipos de letra verdadeiros (sem eles o texto
// sai em blocos), tamanhos de ecrã e um hub de faz-de-conta com dados.
import 'dart:io';

import 'package:compilot_mobile/api/models.dart';
import 'package:compilot_mobile/state/app_state.dart';
import 'package:compilot_mobile/ui/common.dart';
import 'package:compilot_mobile/ui/theme.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_hub.dart';

const phone = Size(390, 844);
const tablet = Size(1180, 820);

bool _fontsLoaded = false;

/// Carrega o Roboto e os ícones do SDK do Flutter, para as capturas de ecrã.
Future<void> loadFonts() async {
  if (_fontsLoaded) return;
  _fontsLoaded = true;
  final root = Platform.environment['FLUTTER_ROOT'] ?? r'C:\src\flutter';
  final dir = '$root/bin/cache/artifacts/material_fonts';
  Future<ByteData> read(String name) async => ByteData.view((await File('$dir/$name').readAsBytes()).buffer);
  if (!File('$dir/Roboto-Regular.ttf').existsSync()) return;
  final roboto = FontLoader('Roboto')
    ..addFont(read('Roboto-Regular.ttf'))
    ..addFont(read('Roboto-Medium.ttf'))
    ..addFont(read('Roboto-Bold.ttf'))
    ..addFont(read('Roboto-Italic.ttf'));
  await roboto.load();
  await (FontLoader('MaterialIcons')..addFont(read('MaterialIcons-Regular.otf'))).load();
  // O tema pede 'monospace', que não existe nos testes: fica o Roboto.
  await (FontLoader('monospace')..addFont(read('Roboto-Regular.ttf'))).load();
}

/// Põe o ecrã do teste com este tamanho lógico.
void setSurface(WidgetTester tester, Size size) {
  tester.view.devicePixelRatio = 2;
  tester.view.physicalSize = size * 2;
  addTearDown(tester.view.reset);
}

/// A app inteira à volta de [child], com o tema escuro e o estado dado.
Widget host(AppState app, Widget child, {Brightness brightness = Brightness.dark}) => AppScope(
      state: app,
      child: MaterialApp(
        debugShowCheckedModeBanner: false,
        theme: buildTheme(brightness).copyWith(
            textTheme: buildTheme(brightness).textTheme.apply(fontFamily: 'Roboto')),
        home: child,
      ),
    );

String _ago(Duration d) => DateTime.now().toUtc().subtract(d).toIso8601String();

/// Um hub com projetos, conversas (uma a correr, uma em remoto, uma do Codex),
/// histórico, uso das contas, links de coworking e memória ligada.
FakeHub demoHub() {
  final hub = FakeHub();
  hub.on('project.list', (p, _) => [
        {'id': 'p1', 'name': 'Controller', 'dir': r'C:\hub\controller'},
        {'id': 'p2', 'name': 'Documentação GEL', 'dir': r'C:\hub\gel'},
        {'id': 'p3', 'name': 'Site', 'dir': r'C:\hub\site'},
      ]);
  hub.on('session.list', (p, _) => p['project'] != 'p1'
      ? null
      : [
          {
            'id': 's1',
            'project': 'p1',
            'title': 'Rever o aperto de mão do relay',
            'updated': _ago(const Duration(minutes: 4)),
            'context_window': 200000,
          },
          {
            'id': 's2',
            'project': 'p1',
            'title': 'App móvel: testes do motor das conversas',
            'updated': _ago(const Duration(minutes: 40)),
            'running': {'turn': 't2', 'prompt': 'corre os testes todos', 'started': _ago(const Duration(minutes: 2))},
          },
          {
            'id': 's3',
            'project': 'p1',
            'title': 'Plano de migração do WSUS',
            'updated': _ago(const Duration(hours: 5)),
            'remote': {'url': 'https://claude.ai/code/session_abc'},
          },
          {
            'id': 's4',
            'project': 'p1',
            'title': 'Comparar bibliotecas de Markdown',
            'updated': _ago(const Duration(days: 2)),
            'engine': 'codex',
          },
          {
            'id': 's5',
            'project': 'p1',
            'title': 'Ícone da bandeja não atualiza no Windows 11',
            'updated': _ago(const Duration(days: 9)),
          },
        ]);
  hub.on('session.history', (p, _) => [
        {'role': 'user', 'text': 'O aperto de mão do relay às vezes demora 40 s. Onde está o timeout?'},
        {
          'role': 'assistant',
          'text': 'Está em `internal/agent/agent.go`: o `link.connect` dá **40 s** ao todo, e dentro disso '
              '15 s para o aperto de mão e 15 s para o `hub.hello`.\n\n'
              '```go\nctx, cancel := context.WithTimeout(ctx, 40*time.Second)\ndefer cancel()\n```\n\n'
              'Três pontos a rever:\n\n1. O *timeout* total é fixo.\n2. Falta um teste para a queda a meio.\n'
              '3. O registo não diz qual foi o relay.',
        },
        {'role': 'user', 'text': 'Faz o ponto 2.'},
      ]);
  hub.on('session.usage', (p, _) => {
        'engine': 'claude',
        'context': {'used': 45300, 'window': 200000, 'compacted': false, 'pre': 0},
        'total': {'input': 12000, 'output': 8400, 'cache_read': 310000, 'cache_write': 22000},
        'compactions': 0,
        'accounts': _accounts,
      });
  hub.on('memory.info', (p, _) => {'enabled': true, 'external': true, 'accounts': _accounts});
  hub.on('memory.review.list', (p, _) => [
        {'id': 'r1'},
        {'id': 'r2'},
      ]);
  hub.on('cowork.watch', (p, emit) {
    emit({
      'enabled': true,
      'shares': [
        {
          'id': 'a' * 32,
          'url': 'https://relay.exemplo/#${'x' * 43}',
          'session': 's1',
          'project': 'p1',
          'title': 'Rever o aperto de mão do relay',
          'level': 'full',
          'created': _ago(const Duration(days: 1)),
          'memory_write': false,
          'online': true,
          'guests': ['Chrome · Android'],
          'pending': false,
        },
      ],
    });
    return Future<dynamic>.delayed(const Duration(days: 1));
  });
  hub.on('codex.info', (p, _) => {
        'version': '0.9',
        'default': 'gpt-6.2-sol',
        'models': [
          {'slug': 'gpt-6.2-sol', 'description': '', 'default_effort': 'medium', 'efforts': ['low', 'medium', 'high']},
        ],
      });
  return hub;
}

final List<Json> _accounts = [
  {
    'engine': 'claude',
    'plan': 'max',
    'status': 'allowed',
    'seen': _ago(const Duration(minutes: 1)),
    'windows': [
      {'name': 'five_hour', 'used': 42.0, 'resets_at': _ago(const Duration(hours: -3))},
      {'name': 'seven_day', 'used': 17.0, 'resets_at': _ago(const Duration(days: -4))},
    ],
  },
  {
    'engine': 'codex',
    'status': 'allowed',
    'seen': _ago(const Duration(hours: 2)),
    'windows': [
      {'name': 'five_hour', 'used': 7.0},
    ],
  },
];
