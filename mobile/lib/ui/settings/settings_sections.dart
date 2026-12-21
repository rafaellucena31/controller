// As secções das Definições. Cada preferência é guardada logo que muda: não
// há botão «Guardar». As preferências ficam no dispositivo (AppSettings); só o
// prefixo do título segue também para o núcleo (ui.prefix), que o junta aos
// pedidos.

import 'dart:async';

import 'package:flutter/material.dart';

import '../../state/app_state.dart';
import '../../state/settings.dart';
import '../common.dart';
import '../memory/memory_auto_page.dart';
import '../memory/memory_relay_page.dart';
import 'link_log_page.dart';
import '../theme.dart';
import '../usage.dart';

/// Reconstrói com o estado da app e também com as preferências, que são outro
/// objeto (o AppScope só avisa das mudanças do primeiro).
class SettingsWatch extends StatelessWidget {
  final Widget Function(BuildContext context, AppState app, AppSettings settings) builder;
  const SettingsWatch({super.key, required this.builder});

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    return ListenableBuilder(listenable: app.settings, builder: (c, _) => builder(c, app, app.settings));
  }
}

/// O estado da ligação por palavras, como na app de secretária.
/// Devolve o texto e o tipo do ponto: on | wait | off.
(String, String) linkStatusText(AppState app) {
  final l = app.link;
  if (app.connecting) return ('A ligar…', 'wait');
  if (app.connected) return ('Ligado', 'on');
  if (l.reconnecting) return (l.attempts > 0 ? 'A religar… (${l.attempts})' : 'A religar…', 'wait');
  return ('Desligado', 'off');
}

/// O aviso enquanto o núcleo tenta voltar a ligar sozinho.
String reconnectingText(AppState app) {
  final l = app.link;
  final n = l.attempts;
  final tries = n > 0 ? ' ($n tentativa${n == 1 ? '' : 's'} falhada${n == 1 ? '' : 's'})' : '';
  return 'A ligação caiu. A app está a tentar de novo sozinha$tries; «Desligar» para de tentar.'
      '${l.lastError.isEmpty ? '' : ' Último erro: ${l.lastError}'}';
}

/// Uma linha «nome: valor». O valor parte-se em linhas se for comprido.
class InfoRow extends StatelessWidget {
  final String label;
  final String value;
  const InfoRow(this.label, this.value, {super.key});

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 5),
      child: Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
        SizedBox(width: 104, child: Text(label, style: TextStyle(color: p.muted, fontSize: 13))),
        const SizedBox(width: 8),
        Expanded(child: Text(value, style: TextStyle(color: p.text, fontSize: 13.5))),
      ]),
    );
  }
}

class _Hint extends StatelessWidget {
  final String text;
  const _Hint(this.text);

  @override
  Widget build(BuildContext context) =>
      Text(text, style: TextStyle(color: Palette.of(context).muted, fontSize: 12.5, height: 1.4));
}

const _buttonSize = Size(44, 44);

// --- Ligação ---

class LinkSection extends StatelessWidget {
  const LinkSection({super.key});

  Future<void> _change(BuildContext context, AppState app) async {
    final ok = await confirm(
      context,
      title: 'Mudar de ligação?',
      message: 'A app volta ao ecrã de ligação. Os pedidos a correr deixam de ser acompanhados aqui, '
          'mas continuam no hub: vês o resultado quando voltares a ligar.',
      ok: 'Mudar',
    );
    // Sem núcleo a app volta sozinha ao ecrã de ligação.
    if (ok) await app.close();
  }

  @override
  Widget build(BuildContext context) => SettingsWatch(builder: (context, app, settings) {
        final p = Palette.of(context);
        final profile = app.profile;
        final link = app.link;
        final (text, kind) = linkStatusText(app);
        final dot = switch (kind) { 'on' => p.ok, 'wait' => p.warn, _ => p.muted };
        // A religar, o botão é «Desligar»: serve para parar de tentar.
        final active = link.connected || link.reconnecting;

        return Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Row(children: [
            Container(width: 10, height: 10, decoration: BoxDecoration(color: dot, shape: BoxShape.circle)),
            const SizedBox(width: 8),
            Expanded(
              child: Text(text, style: TextStyle(color: p.text, fontSize: 15, fontWeight: FontWeight.w600)),
            ),
          ]),
          if (link.reconnecting && !app.connecting) Banner2(reconnectingText(app), kind: 'warn'),
          const SizedBox(height: 8),
          if (profile == null)
            const _Hint('Sem ligação escolhida.')
          else ...[
            InfoRow('Ligação', profile.label),
            InfoRow(
                'Modo',
                switch (profile.mode) {
                  'direct' => 'rede local',
                  'auto' => 'rede local, senão relay',
                  _ => 'relay',
                }),
            if (link.connected && link.routeLabel.isNotEmpty) InfoRow('Ligado por', link.routeLabel),
            if (profile.usesDirect) InfoRow('Hub', profile.hubAddr),
            if (profile.usesRelay) InfoRow('Relay', profile.relayUrl),
            if (profile.usesRelay && profile.relayRoom.trim().isNotEmpty) InfoRow('Sala', profile.relayRoom.trim()),
            InfoRow('Instância', app.instance.isEmpty ? 'a do hub (sem código)' : app.instance),
            if (app.hub.machines) ...[
              InfoRow('Máquina', app.currentMachine?.name ?? 'Hub (conversas sem máquina)'),
              _DeviceNameRow(app: app),
            ],
          ],
          const SizedBox(height: 10),
          Wrap(spacing: 8, runSpacing: 8, children: [
            if (active)
              OutlinedButton(
                style: OutlinedButton.styleFrom(minimumSize: _buttonSize),
                onPressed: () => guard(context, app.disconnect),
                child: const Text('Desligar'),
              )
            else
              FilledButton(
                style: FilledButton.styleFrom(minimumSize: _buttonSize),
                onPressed: app.connecting || !app.started ? null : () => guard(context, () => app.connect()),
                child: const Text('Ligar'),
              ),
            OutlinedButton(
              style: OutlinedButton.styleFrom(minimumSize: _buttonSize),
              onPressed: () => _change(context, app),
              child: const Text('Mudar de ligação'),
            ),
            if (app.started)
              OutlinedButton(
                style: OutlinedButton.styleFrom(minimumSize: _buttonSize),
                onPressed: () => Navigator.of(context, rootNavigator: true)
                    .push(MaterialPageRoute<void>(builder: (_) => LinkLogPage(app: app))),
                child: const Text('Registo da ligação'),
              ),
          ]),
          const SizedBox(height: 6),
          SwitchListTile(
            contentPadding: EdgeInsets.zero,
            title: const Text('Ligar sozinho ao abrir'),
            subtitle: const Text('Só se a password desta ligação estiver guardada no dispositivo.'),
            value: settings.autoConnect,
            onChanged: (v) {
              settings.autoConnect = v;
              unawaited(settings.save());
            },
          ),
          SwitchListTile(
            contentPadding: EdgeInsets.zero,
            title: const Text('Continuar sozinho um pedido interrompido'),
            subtitle: const Text('Se o hub parar a meio de um pedido feito aqui, a app pede para continuar '
                'assim que a ligação voltar.'),
            value: settings.autoContinue,
            onChanged: (v) {
              settings.autoContinue = v;
              unawaited(settings.save());
            },
          ),
        ]);
      });
}

// --- Conversas ---

/// O que o hub aceita como nome de modelo (hub.go).
final modelPattern = RegExp(r'^[A-Za-z0-9][A-Za-z0-9._\[\]-]{0,63}$');

class ChatSection extends StatefulWidget {
  const ChatSection({super.key});

  @override
  State<ChatSection> createState() => _ChatSectionState();
}

class _ChatSectionState extends State<ChatSection> {
  static const _other = '\u0000outro';

  late final AppState _app = AppScope.read(context);
  late final TextEditingController _prefix;
  final _focus = FocusNode();
  Timer? _debounce;
  bool _saved = false;

  @override
  void initState() {
    super.initState();
    _prefix = TextEditingController(text: _app.settings.sessionPrefix);
    _focus.addListener(() {
      if (!_focus.hasFocus) unawaited(_savePrefix());
    });
  }

  @override
  void dispose() {
    // O que estiver escrito e ainda não guardado não se perde ao sair.
    if (_debounce?.isActive ?? false) unawaited(_savePrefix());
    _debounce?.cancel();
    _focus.dispose();
    _prefix.dispose();
    super.dispose();
  }

  // Num telemóvel tocar fora da caixa não lhe tira o foco, por isso o prefixo
  // é também guardado pouco depois de se parar de escrever.
  void _prefixChanged(String _) {
    if (_saved) setState(() => _saved = false);
    _debounce?.cancel();
    _debounce = Timer(const Duration(milliseconds: 700), _savePrefix);
  }

  /// Guarda o prefixo no dispositivo e dá-o ao núcleo (ui.prefix), que o põe
  /// nos pedidos das conversas novas.
  Future<void> _savePrefix() async {
    _debounce?.cancel();
    final s = _app.settings;
    final v = _prefix.text.trim();
    if (v == s.sessionPrefix) return;
    s.sessionPrefix = v;
    try {
      await s.save();
      await _app.api?.setPrefix(v);
      if (mounted) setState(() => _saved = true);
    } catch (e) {
      if (mounted) showError(context, e);
    }
  }

  Future<void> _setModel(String? v) async {
    final s = _app.settings;
    if (v == null) return;
    if (v == _other) {
      final custom = claudeModels.contains(s.defaultModel) ? '' : s.defaultModel;
      final typed = await promptText(context,
          title: 'Modelo por omissão', label: 'nome ou id do modelo', initial: custom, maxLength: 64);
      if (typed == null || !mounted) return;
      v = typed.trim();
      if (v.isNotEmpty && !modelPattern.hasMatch(v)) {
        showError(context, 'Nome de modelo inválido: só letras, números, ponto, hífen, sublinhado e parênteses retos.');
        return;
      }
    }
    s.defaultModel = v;
    await s.save();
  }

  Widget _picker({
    required String label,
    required String value,
    required List<DropdownMenuItem<String>> items,
    required ValueChanged<String?> onChanged,
  }) =>
      InputDecorator(
        decoration: InputDecoration(labelText: label, contentPadding: const EdgeInsets.fromLTRB(12, 4, 8, 4)),
        child: DropdownButtonHideUnderline(
          child: DropdownButton<String>(
            value: value,
            isExpanded: true,
            itemHeight: 48,
            // O mesmo corpo da caixa de texto ao lado, não o de um título.
            style: Theme.of(context).textTheme.bodyLarge,
            items: items,
            onChanged: onChanged,
          ),
        ),
      );

  static DropdownMenuItem<String> _item(String value, String text) =>
      DropdownMenuItem(value: value, child: Text(text, overflow: TextOverflow.ellipsis));

  @override
  Widget build(BuildContext context) => SettingsWatch(builder: (context, app, settings) {
        final p = Palette.of(context);
        final model = settings.defaultModel;
        final effort = claudeEfforts.contains(settings.defaultEffort) ? settings.defaultEffort : '';
        return Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          TextField(
            controller: _prefix,
            focusNode: _focus,
            maxLength: 40,
            autocorrect: false,
            textInputAction: TextInputAction.done,
            onChanged: _prefixChanged,
            onSubmitted: (_) => _savePrefix(),
            decoration: InputDecoration(
              labelText: 'Prefixo do título das conversas novas',
              hintText: 'ex.: [Tel] ou ALS ·',
              suffixIcon: _saved ? Tooltip(message: 'Guardado', child: Icon(Icons.check, color: p.ok)) : null,
            ),
          ),
          const _Hint('Vai à frente do título de cada conversa nova criada nesta app, para as distinguires na lista. '
              'As conversas que já existem não mudam.'),
          const SizedBox(height: 18),
          _picker(
            label: 'Modelo por omissão (Claude)',
            value: model,
            items: [
              _item('', 'o do Claude Code'),
              for (final m in claudeModels) _item(m, m),
              if (model.isNotEmpty && !claudeModels.contains(model)) _item(model, model),
              _item(_other, 'outro…'),
            ],
            onChanged: _setModel,
          ),
          const SizedBox(height: 12),
          _picker(
            label: 'Esforço por omissão (Claude)',
            value: effort,
            items: [
              _item('', 'o do Claude Code'),
              for (final e in claudeEfforts) _item(e, e),
            ],
            onChanged: (v) {
              if (v == null) return;
              settings.defaultEffort = v;
              unawaited(settings.save());
            },
          ),
          const SizedBox(height: 8),
          const _Hint('Usados quando o compositor está em «omissão». «o do Claude Code» deixa o Claude Code '
              'escolher. Escolher outro valor no compositor continua a mandar.'),
        ]);
      });
}

// --- Memória ---

class MemorySection extends StatelessWidget {
  const MemorySection({super.key});

  // As páginas são do módulo de memória; levam o estado consigo porque vivem
  // noutra rota.
  void _push(BuildContext context, Widget page) {
    final app = AppScope.read(context);
    Navigator.of(context).push(MaterialPageRoute<void>(builder: (_) => AppScope(state: app, child: page)));
  }

  @override
  Widget build(BuildContext context) => Column(children: [
        ListTile(
          contentPadding: EdgeInsets.zero,
          minTileHeight: 48,
          leading: const Icon(Icons.auto_awesome_outlined),
          title: const Text('Memória automática'),
          subtitle: const Text('O que o hub guarda sozinho, e com que conta.'),
          trailing: const Icon(Icons.chevron_right),
          onTap: () => _push(context, const MemoryAutoPage()),
        ),
        ListTile(
          contentPadding: EdgeInsets.zero,
          minTileHeight: 48,
          leading: const Icon(Icons.hub_outlined),
          title: const Text('Relay das memórias'),
          subtitle: const Text('Partilha de memórias entre hubs.'),
          trailing: const Icon(Icons.chevron_right),
          onTap: () => _push(context, const MemoryRelayPage()),
        ),
      ]);
}

// --- Uso das contas ---

class UsageSection extends StatelessWidget {
  const UsageSection({super.key});

  @override
  Widget build(BuildContext context) => AccountsCard(AppScope.of(context).accounts);
}

// --- Aparência ---

class LookSection extends StatelessWidget {
  const LookSection({super.key});

  @override
  Widget build(BuildContext context) => SettingsWatch(builder: (context, app, settings) {
        return Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Text('Tema', style: TextStyle(color: Palette.of(context).muted, fontSize: 13)),
          const SizedBox(height: 8),
          SizedBox(
            width: double.infinity,
            child: SegmentedButton<String>(
              showSelectedIcon: false,
              style: SegmentedButton.styleFrom(minimumSize: _buttonSize),
              segments: const [
                ButtonSegment(value: 'system', label: Text('Sistema')),
                ButtonSegment(value: 'light', label: Text('Claro')),
                ButtonSegment(value: 'dark', label: Text('Escuro')),
              ],
              selected: {settings.theme},
              onSelectionChanged: (v) {
                settings.theme = v.first;
                unawaited(settings.save());
              },
            ),
          ),
          const SizedBox(height: 8),
          SwitchListTile(
            contentPadding: EdgeInsets.zero,
            title: const Text('Avisar quando um pedido acaba'),
            subtitle: const Text('Uma notificação do sistema, com som, se a conversa não estiver à vista (também '
                'noutra empresa); com ela à vista, só o som. Vibra nos aparelhos que vibram.'),
            value: settings.notify,
            onChanged: (v) {
              settings.notify = v;
              unawaited(settings.save());
            },
          ),
          SwitchListTile(
            contentPadding: EdgeInsets.zero,
            title: const Text('Ecrã inteiro'),
            subtitle: const Text('Esconde as barras do sistema e, no Samsung DeX, a barra de título da janela. '
                'Voltam por instantes ao deslizar do topo, ou com o rato lá em cima. O ecrã de uma máquina '
                'usa sempre o ecrã inteiro.'),
            value: settings.fullScreen,
            onChanged: (v) {
              settings.fullScreen = v;
              app.fullScreen.setting = v;
              unawaited(settings.save());
            },
          ),
          SwitchListTile(
            contentPadding: EdgeInsets.zero,
            title: const Text('Sugestões do teclado'),
            subtitle: const Text('O teclado sugere e corrige palavras na caixa das mensagens. A barra que o '
                'teclado mostra em baixo com um teclado físico tira-se nas definições dele: ver a Ajuda.'),
            value: settings.keyboardSuggestions,
            onChanged: (v) {
              settings.keyboardSuggestions = v;
              unawaited(settings.save());
            },
          ),
        ]);
      });
}

// --- Sobre ---

class AboutSection extends StatelessWidget {
  const AboutSection({super.key});

  static const _notHere = [
    'Dar ferramentas da máquina ao Claude (ler e escrever ficheiros, correr comandos): isso é do COMPILOT do computador.',
    'Planos: o orquestrador corre no computador.',
    'Modo de administração.',
    'Variáveis de ambiente e aplicar o Assessment.',
  ];

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final p = Palette.of(context);
    final hub = app.hub;
    final codex = (app.codex?.version ?? '').isNotEmpty ? app.codex!.version : hub.codex;
    String or(String v) => v.isEmpty ? (app.connected ? 'desconhecido' : 'sem ligação') : v;

    return Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
      InfoRow('Hub', or(hub.version)),
      InfoRow('Máquina', or(hub.hostname)),
      InfoRow('Claude Code', or(hub.claude)),
      InfoRow('Codex', codex.isEmpty ? 'desligado' : codex),
      InfoRow('Destino', or(app.link.target)),
      Padding(
        padding: const EdgeInsets.symmetric(vertical: 5),
        child: Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Expanded(
            child: Text('Acompanhar sem tomar o pedido', style: TextStyle(color: p.muted, fontSize: 13)),
          ),
          const SizedBox(width: 8),
          Text(!app.connected ? 'sem ligação' : (hub.attachWatch ? 'sim' : 'não'),
              style: TextStyle(color: p.text, fontSize: 13.5)),
        ]),
      ),
      if (app.connected && !hub.attachWatch)
        const Padding(
          padding: EdgeInsets.only(top: 2, bottom: 4),
          child: _Hint('Hub anterior: os pedidos feitos noutro dispositivo só aparecem aqui quando acabam.'),
        ),
      const SizedBox(height: 14),
      Text('O que esta app não faz', style: TextStyle(color: p.text, fontSize: 14, fontWeight: FontWeight.w600)),
      const SizedBox(height: 6),
      for (final line in _notHere)
        Padding(
          padding: const EdgeInsets.symmetric(vertical: 3),
          child: Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
            Text('•  ', style: TextStyle(color: p.muted, fontSize: 13)),
            Expanded(child: Text(line, style: TextStyle(color: p.muted, fontSize: 13, height: 1.4))),
          ]),
        ),
    ]);
  }
}

/// O nome com que este dispositivo aparece na lista das máquinas do hub.
class _DeviceNameRow extends StatelessWidget {
  final AppState app;
  const _DeviceNameRow({required this.app});

  Future<void> _rename(BuildContext context) async {
    final s = app.settings;
    final name = await promptText(context,
        title: 'Nome deste dispositivo', label: 'Nome', initial: s.deviceLabel, ok: 'Guardar', maxLength: 60);
    if (name == null || !context.mounted) return;
    await guard(context, () async {
      s.deviceName = name.replaceAll(RegExp(r'\s+'), ' ').trim();
      await s.save();
      // O núcleo volta a apresentar-se ao hub com o nome novo.
      await app.api?.rpc.call<dynamic>('ui.machine', {'id': s.deviceId, 'name': s.deviceLabel, 'kind': 'mobile'});
    });
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    return InkWell(
      onTap: () => _rename(context),
      child: Row(children: [
        Expanded(child: InfoRow('Este dispositivo', app.settings.deviceLabel)),
        Icon(Icons.edit_outlined, size: 16, color: p.muted),
      ]),
    );
  }
}
