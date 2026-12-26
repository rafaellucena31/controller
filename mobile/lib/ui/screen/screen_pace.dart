/// O tamanho das imagens do ecrã, ajustado à rede.
///
/// No topo (1600 píxeis) a imagem é nítida, e enquanto só chegam bocados (o
/// que mudou) fica-se lá: custam pouco. Quando o ecrã muda todo (deslocar uma
/// página, trocar de janela) vêm imagens inteiras; se a rede as traz devagar,
/// passa-se a pedi-las mais pequenas, e quando o ecrã pára pede-se uma nítida
/// outra vez.
///
/// Só se ajusta com máquinas que dizem quanto o pedido esperou por uma mudança
/// do ecrã: sem isso não se sabe quanto custou a rede.
class ScreenPace {
  /// Do mais nítido para o mais leve: lado maior (píxeis) e qualidade JPEG.
  static const levels = <({int side, int quality})>[
    (side: 1600, quality: 60),
    (side: 1280, quality: 50),
    (side: 960, quality: 45),
  ];

  /// Uma imagem inteira que demora mais do que isto é lenta; menos do que
  /// [fast], rápida.
  static const slow = Duration(milliseconds: 380);
  static const fast = Duration(milliseconds: 170);

  /// Quantas imagens inteiras se medem antes de mudar de nível.
  static const samples = 3;

  int _level = 0;
  bool _moving = false;
  double _avg = 0;
  int _n = 0;

  /// O nível a usar enquanto o ecrã muda todo (0 = o topo).
  int get level => _level;

  /// A imagem que se está a pedir é mais pequena do que a do topo.
  bool get reduced => _moving && _level > 0;

  /// O que pedir agora.
  ({int side, int quality}) get ask => levels[reduced ? _level : 0];

  void _reset() {
    _avg = 0;
    _n = 0;
  }

  void _sample(Duration net) {
    final ms = net.inMicroseconds / 1000;
    _avg = _n == 0 ? ms : _avg * 0.6 + ms * 0.4;
    _n++;
  }

  /// Chegou uma imagem. [net] é o tempo do pedido sem a espera por uma
  /// mudança (null = a máquina não o diz); [full], se veio inteira.
  void changed({required Duration? net, required bool full}) {
    if (!full || net == null) return; // um bocado diz pouco sobre a rede
    final wasReduced = reduced;
    _sample(net);
    if (!wasReduced) {
      // Imagens do topo. Se já se sabe que a rede é lenta, uma chega para
      // voltar ao nível mais leve; senão espera-se por algumas.
      final enough = _level > 0 ? 1 : samples;
      if (_n >= enough && _avg > slow.inMilliseconds) {
        if (_level == 0) _level = 1;
        _moving = true;
        _reset();
      } else if (_n >= samples && _avg < fast.inMilliseconds) {
        _level = 0; // a rede está boa: não é preciso reduzir
        _moving = false;
        _reset();
      }
      return;
    }
    if (_n < samples) return;
    if (_avg > slow.inMilliseconds && _level < levels.length - 1) {
      _level++;
      _reset();
    } else if (_avg < fast.inMilliseconds) {
      _level--;
      if (_level == 0) _moving = false;
      _reset();
    }
  }

  /// O ecrã parou. Devolve true se a imagem que se vê é reduzida: vale a pena
  /// pedir uma nítida.
  bool still() {
    if (!reduced) return false;
    _moving = false;
    _reset();
    return true;
  }
}
