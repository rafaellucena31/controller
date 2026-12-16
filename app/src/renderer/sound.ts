// O aviso sonoro de pedido respondido. Os sons são feitos aqui, com Web Audio:
// notas curtas de onda sinusoidal, baixas, que entram e saem sem estalido.

let ctx: AudioContext | null = null;

/** Pico de uma nota (0 a 1) no volume 100: 50 dá cerca de −12 dB, discreto mas audível. */
const MAX_LEVEL = 0.5;
let level = MAX_LEVEL / 2;

function note(ac: AudioContext, freq: number, start: number, dur: number, gain = 1): void {
  const osc = ac.createOscillator();
  const g = ac.createGain();
  osc.type = 'sine';
  osc.frequency.value = freq;
  const t = ac.currentTime + 0.02 + start;
  g.gain.setValueAtTime(0.0001, t);
  g.gain.exponentialRampToValueAtTime(level * gain, t + 0.015);
  g.gain.exponentialRampToValueAtTime(0.0001, t + dur);
  osc.connect(g).connect(ac.destination);
  osc.start(t);
  osc.stop(t + dur + 0.05);
}

/** Toca um dos NOTIFY_SOUNDS com o volume dado (1 a 100); um id desconhecido (ou '') não toca nada. */
export function playNotifySound(id: string, volume = 50): void {
  if (!id) return;
  level = (MAX_LEVEL * Math.min(100, Math.max(1, volume))) / 100;
  try {
    ctx ??= new AudioContext();
    if (ctx.state === 'suspended') void ctx.resume();
    switch (id) {
      case 'soft': // duas notas a subir, muito leves
        note(ctx, 660, 0, 0.3, 0.9);
        note(ctx, 880, 0.14, 0.4, 0.8);
        break;
      case 'drop': // uma nota que desce depressa
        {
          const osc = ctx.createOscillator();
          const g = ctx.createGain();
          const t = ctx.currentTime + 0.02;
          osc.type = 'sine';
          osc.frequency.setValueAtTime(1200, t);
          osc.frequency.exponentialRampToValueAtTime(500, t + 0.15);
          g.gain.setValueAtTime(0.0001, t);
          g.gain.exponentialRampToValueAtTime(level, t + 0.01);
          g.gain.exponentialRampToValueAtTime(0.0001, t + 0.25);
          osc.connect(g).connect(ctx.destination);
          osc.start(t);
          osc.stop(t + 0.3);
        }
        break;
      case 'chime': // uma nota com um harmónico, que se apaga devagar
        note(ctx, 784, 0, 0.8, 0.9);
        note(ctx, 1568, 0, 0.45, 0.3);
        break;
    }
  } catch {
    // sem áudio nesta máquina: o aviso não toca
  }
}
