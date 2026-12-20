// Um link de coworking como o dono o vê, e o que se pode fazer com ele: copiar,
// dar ou tirar «pode corrigir a memória» e revogar. É a mesma peça no ecrã de
// Coworking e na folha de cada conversa; os textos são os da app de secretária
// (app/src/renderer/coworking.tsx).
//
// O que esta app NUNCA faz: chamar cowork.attach. No hub o attach é «o último
// a chamar fica dono do link», e esta app não tem ferramentas de máquina: se
// o chamasse, tirava sem aviso as ferramentas ao COMPILOT do computador que
// serve o link (e a lista continuava a dizer «online»). Por isso o método nem
// existe em lib/api; quem dá as ferramentas a um link é sempre um computador.

import 'package:flutter/material.dart';

import '../../api/models.dart';
import '../../core/agent_client.dart';
import '../common.dart';
import '../theme.dart';

/// O estado de um link, com as palavras da app de secretária.
String shareStateText(Share s) {
  if (s.pending) return 'A aguardar registo no relay';
  if (s.guests.isNotEmpty) return 'Ligado agora: ${s.guests.join(', ')}';
  return 'Ninguém ligado';
}

String shareLevelText(Share s) => s.level == 'view' ? 'só ver' : 'acesso completo';

/// «dd/MM/aaaa HH:mm»: um link não tem prazo, por isso o dia conta sempre.
String shareWhen(DateTime? t) {
  if (t == null) return '';
  final l = t.toLocal();
  return '${fmtDate(l)} ${l.hour.toString().padLeft(2, '0')}:${l.minute.toString().padLeft(2, '0')}';
}

/// Botões com pelo menos 44 px de altura, para o dedo.
ButtonStyle _touch({Color? color}) => TextButton.styleFrom(
      minimumSize: const Size(44, 44),
      padding: const EdgeInsets.symmetric(horizontal: 10),
      foregroundColor: color,
    );

class ShareTile extends StatefulWidget {
  final Share share;

  /// A password de um link criado agora mesmo nesta folha. O hub não a guarda:
  /// só existe na memória de quem a mostra, e nunca é escrita em lado nenhum.
  final String? password;

  const ShareTile({super.key, required this.share, this.password});

  @override
  State<ShareTile> createState() => _ShareTileState();
}

class _ShareTileState extends State<ShareTile> {
  bool _busy = false;

  /// Corre uma chamada ao hub com os botões parados; o erro vai para o aviso.
  /// A lista não é mexida aqui: o hub manda-a inteira pelo cowork.watch.
  Future<void> _run(Future<void> Function() action) async {
    setState(() => _busy = true);
    await guard(context, action);
    if (mounted) setState(() => _busy = false);
  }

  Future<void> _setMemory(bool on) async {
    final app = AppScope.read(context);
    if (on) {
      final ok = await confirm(
        context,
        title: 'Dar a este link «pode corrigir a memória»?',
        message: 'O que o convidado pedir passa a gravar, alterar e apagar notas da memória deste projeto como tu, '
            'sem passar por «Por rever». Fica no histórico com o nome dele. Para alguém de confiança.',
        ok: 'Dar',
      );
      if (!ok || !mounted) return;
    }
    await _run(() async {
      final api = app.api;
      if (api == null) throw AgentException('Sem ligação ao hub.');
      await api.setShareMemory(widget.share.id, on);
    });
  }

  Future<void> _revoke() async {
    final app = AppScope.read(context);
    final s = widget.share;
    final title = s.title.isNotEmpty ? s.title : (app.session(s.session)?.title ?? '');
    final ok = await confirm(
      context,
      title: 'Revogar este link${title.isEmpty ? '' : ' de «$title»'}?',
      message: 'Deixa de funcionar já, e quem estiver ligado por ele sai.',
      ok: 'Revogar',
      danger: true,
    );
    if (!ok || !mounted) return;
    await _run(() async {
      final api = app.api;
      if (api == null) throw AgentException('Sem ligação ao hub.');
      final revoked = await api.revokeShare(s.id);
      if (!revoked && mounted) showInfo(context, 'Este link já não existia.');
    });
  }

  @override
  Widget build(BuildContext context) {
    final p = Palette.of(context);
    final s = widget.share;
    final password = widget.password;
    final live = !s.pending && s.guests.isNotEmpty;
    final full = s.level != 'view';
    // «online» é ter um COMPILOT do computador agarrado ao link. Sem ele os
    // convidados entram e leem, mas o hub recusa-lhes os pedidos.
    final ownerless = !s.pending && !s.online;
    final muted = TextStyle(color: p.muted, fontSize: 12, height: 1.35);

    return Card(
      child: Padding(
        padding: const EdgeInsets.fromLTRB(14, 12, 14, 6),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Row(crossAxisAlignment: CrossAxisAlignment.start, children: [
            Padding(
              padding: const EdgeInsets.only(top: 5, right: 8),
              child: Container(
                width: 9,
                height: 9,
                decoration: BoxDecoration(
                  color: live ? p.ok : (s.pending ? p.warn : p.muted),
                  shape: BoxShape.circle,
                ),
              ),
            ),
            Expanded(
              child: Text(shareStateText(s),
                  style: TextStyle(color: live ? p.ok : p.text, fontSize: 14, fontWeight: FontWeight.w600)),
            ),
          ]),
          const SizedBox(height: 8),
          Wrap(spacing: 6, runSpacing: 6, crossAxisAlignment: WrapCrossAlignment.center, children: [
            Tag(shareLevelText(s), icon: full ? Icons.edit_outlined : Icons.visibility_outlined),
            if (full && s.memoryWrite) Tag('pode corrigir a memória', color: p.accent),
            if (s.turn.isNotEmpty) Tag('pedido a correr', color: p.ok),
            if (ownerless) Tag('computador desligado', color: p.warn, icon: Icons.warning_amber_rounded),
            if (s.created != null) Text('criado a ${shareWhen(s.created)}', style: muted),
          ]),
          if (ownerless)
            Padding(
              padding: const EdgeInsets.only(top: 8),
              child: Text(
                  'Nenhum COMPILOT do computador está agarrado a este link: quem entrar lê a conversa, '
                  'mas não consegue pedir nada até um voltar a ligar.',
                  style: muted),
            ),
          if (s.url.isNotEmpty)
            Container(
              width: double.infinity,
              margin: const EdgeInsets.only(top: 10),
              padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
              decoration: BoxDecoration(
                color: p.panel2,
                borderRadius: BorderRadius.circular(8),
                border: Border.all(color: p.line),
              ),
              child: Text(s.url,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(color: p.text, fontFamily: 'monospace', fontSize: 12)),
            ),
          if (password != null)
            Container(
              width: double.infinity,
              margin: const EdgeInsets.only(top: 8),
              padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
              decoration: BoxDecoration(
                color: p.accent.withValues(alpha: 0.10),
                borderRadius: BorderRadius.circular(8),
                border: Border.all(color: p.accent.withValues(alpha: 0.4)),
              ),
              child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
                Text('Password', style: muted),
                const SizedBox(height: 2),
                SelectableText(password,
                    style: TextStyle(color: p.text, fontFamily: 'monospace', fontSize: 15, fontWeight: FontWeight.w600)),
                const SizedBox(height: 4),
                Text('Guarda-a agora: não volta a aparecer.', style: muted),
              ]),
            ),
          const SizedBox(height: 4),
          Wrap(spacing: 2, children: [
            TextButton.icon(
              style: _touch(),
              onPressed: s.pending || s.url.isEmpty ? null : () => copyText(context, s.url, 'Link copiado.'),
              icon: const Icon(Icons.link, size: 18),
              label: const Text('Copiar link'),
            ),
            if (password != null)
              TextButton.icon(
                style: _touch(),
                onPressed: () => copyText(context, password, 'Password copiada.'),
                icon: const Icon(Icons.key_outlined, size: 18),
                label: const Text('Copiar password'),
              ),
            if (full && !s.pending)
              TextButton(
                style: _touch(),
                onPressed: _busy ? null : () => _setMemory(!s.memoryWrite),
                child: Text(s.memoryWrite ? 'Tirar «pode corrigir a memória»' : 'Dar «pode corrigir a memória»'),
              ),
            TextButton(
              style: _touch(color: p.bad),
              onPressed: _busy ? null : _revoke,
              child: const Text('Revogar'),
            ),
          ]),
        ]),
      ),
    );
  }
}
