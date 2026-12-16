// Gera os ícones que vêm com o COMPILOT: assets/icons/<id>.png, 256×256.
// São desenhos próprios, feitos de formas simples; os ids e os nomes estão em
// src/shared.ts (ICON_PRESETS) e têm de bater com os daqui.
//
// Uso: node icons.mjs [folha.png]
//   folha.png (opcional): junta todos numa imagem, para os ver de uma vez.
import { deflateSync } from 'node:zlib';
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

const SIZE = 256;
const SS = 4; // sobreamostragem por eixo: as arestas saem suaves
const N = SIZE * SS;
const M = 12; // margem do quadrado
const R = 52; // raio dos cantos

const hex = (h) => [parseInt(h.slice(1, 3), 16), parseInt(h.slice(3, 5), 16), parseInt(h.slice(5, 7), 16)];
const mix = (a, b, t) => a.map((v, i) => Math.round(v + (b[i] - v) * t));

function inTile(x, y) {
  const lo = M;
  const hi = SIZE - M;
  if (x < lo || x > hi || y < lo || y > hi) return false;
  const cx = Math.min(Math.max(x, lo + R), hi - R);
  const cy = Math.min(Math.max(y, lo + R), hi - R);
  return (x - cx) ** 2 + (y - cy) ** 2 <= R * R;
}

// ---------------------------------------------------------------- formas
// Coordenadas no espaço 0..256. Cada forma tem a caixa onde pode haver pontos.

function capsule(ax, ay, bx, by, r) {
  const dx = bx - ax;
  const dy = by - ay;
  const len = dx * dx + dy * dy || 1;
  return {
    box: [Math.min(ax, bx) - r, Math.min(ay, by) - r, Math.max(ax, bx) + r, Math.max(ay, by) + r],
    hit(x, y) {
      const t = Math.max(0, Math.min(1, ((x - ax) * dx + (y - ay) * dy) / len));
      return (x - ax - t * dx) ** 2 + (y - ay - t * dy) ** 2 <= r * r;
    },
  };
}
const disk = (cx, cy, r) => ({ box: [cx - r, cy - r, cx + r, cy + r], hit: (x, y) => (x - cx) ** 2 + (y - cy) ** 2 <= r * r });
const ellipse = (cx, cy, rx, ry) => ({ box: [cx - rx, cy - ry, cx + rx, cy + ry], hit: (x, y) => ((x - cx) / rx) ** 2 + ((y - cy) / ry) ** 2 <= 1 });
const rect = (x0, y0, x1, y1) => ({ box: [x0, y0, x1, y1], hit: (x, y) => x >= x0 && x <= x1 && y >= y0 && y <= y1 });
const minus = (a, b) => ({ box: a.box, hit: (x, y) => a.hit(x, y) && !b.hit(x, y) });
const polyline = (pts, r) => pts.slice(1).map((p, i) => capsule(pts[i][0], pts[i][1], p[0], p[1], r));
const polar = (a, d) => [128 + d * Math.cos(a), 128 + d * Math.sin(a)];

// ---------------------------------------------------------------- ícones
// color 'tile' repinta o fundo (para buracos e riscas).

const W = '#ffffff';
const ICONS = [
  {
    id: 'compilot',
    top: '#4f46e5',
    bottom: '#0e7490',
    layers: [...polyline([[76, 80], [124, 128], [76, 176]], 15), ...polyline([[132, 80], [180, 128], [132, 176]], 15)].map((s) => [s, W]),
  },
  {
    id: 'code',
    top: '#0ea5e9',
    bottom: '#0369a1',
    layers: [...polyline([[86, 88], [48, 128], [86, 168]], 13), ...polyline([[170, 88], [208, 128], [170, 168]], 13), capsule(140, 78, 116, 178, 11)].map((s) => [s, W]),
  },
  {
    id: 'terminal',
    top: '#1f2937',
    bottom: '#0b1020',
    layers: [...polyline([[66, 92], [110, 128], [66, 164]], 14), capsule(126, 166, 190, 166, 14)].map((s) => [s, '#4ade80']),
  },
  {
    id: 'database',
    top: '#3b82f6',
    bottom: '#1e40af',
    layers: [
      [rect(68, 78, 188, 178), W],
      [ellipse(128, 178, 60, 22), W],
      [ellipse(128, 78, 60, 22), '#dbeafe'],
      [minus(ellipse(128, 112, 60, 22), ellipse(128, 103, 60, 22)), 'tile'],
      [minus(ellipse(128, 146, 60, 22), ellipse(128, 137, 60, 22)), 'tile'],
    ],
  },
  {
    id: 'gear',
    top: '#64748b',
    bottom: '#334155',
    layers: [
      [disk(128, 128, 62), '#f1f5f9'],
      ...Array.from({ length: 8 }, (_, k) => {
        const a = (k * Math.PI) / 4 + Math.PI / 8;
        return [capsule(...polar(a, 56), ...polar(a, 72), 20), '#f1f5f9'];
      }),
      [disk(128, 128, 27), 'tile'],
    ],
  },
  {
    id: 'chart',
    top: '#10b981',
    bottom: '#047857',
    layers: [capsule(84, 176, 84, 128, 17), capsule(128, 176, 128, 80, 17), capsule(172, 176, 172, 108, 17)].map((s) => [s, W]),
  },
  {
    id: 'spark',
    top: '#f59e0b',
    bottom: '#c2410c',
    layers: [90, 30, 150].map((deg) => {
      const a = (deg * Math.PI) / 180;
      return [capsule(...polar(a + Math.PI, 74), ...polar(a, 74), 15), W];
    }),
  },
];

// ---------------------------------------------------------------- desenho

function render(icon) {
  const top = hex(icon.top);
  const bottom = hex(icon.bottom);
  const tileAt = (y) => mix(top, bottom, Math.min(1, Math.max(0, (y - M) / (SIZE - 2 * M))));
  const big = new Uint8ClampedArray(N * N * 4);
  const put = (i, j, c) => {
    const o = (j * N + i) * 4;
    big[o] = c[0];
    big[o + 1] = c[1];
    big[o + 2] = c[2];
    big[o + 3] = 255;
  };
  for (let j = 0; j < N; j++) {
    const y = (j + 0.5) / SS;
    const c = tileAt(y);
    for (let i = 0; i < N; i++) if (inTile((i + 0.5) / SS, y)) put(i, j, c);
  }
  for (const [shape, color] of icon.layers) {
    const solid = color === 'tile' ? null : hex(color);
    const [x0, y0, x1, y1] = shape.box;
    const i0 = Math.max(0, Math.floor(x0 * SS));
    const i1 = Math.min(N - 1, Math.ceil(x1 * SS));
    const j0 = Math.max(0, Math.floor(y0 * SS));
    const j1 = Math.min(N - 1, Math.ceil(y1 * SS));
    for (let j = j0; j <= j1; j++) {
      const y = (j + 0.5) / SS;
      for (let i = i0; i <= i1; i++) {
        const x = (i + 0.5) / SS;
        if (inTile(x, y) && shape.hit(x, y)) put(i, j, solid ?? tileAt(y));
      }
    }
  }
  // Média de cada bloco SS×SS, pesada pela opacidade.
  const out = Buffer.alloc(SIZE * SIZE * 4);
  for (let y = 0; y < SIZE; y++) {
    for (let x = 0; x < SIZE; x++) {
      let r = 0;
      let g = 0;
      let b = 0;
      let a = 0;
      for (let dy = 0; dy < SS; dy++) {
        for (let dx = 0; dx < SS; dx++) {
          const o = ((y * SS + dy) * N + (x * SS + dx)) * 4;
          const w = big[o + 3];
          r += big[o] * w;
          g += big[o + 1] * w;
          b += big[o + 2] * w;
          a += w;
        }
      }
      const o = (y * SIZE + x) * 4;
      if (a > 0) {
        out[o] = Math.round(r / a);
        out[o + 1] = Math.round(g / a);
        out[o + 2] = Math.round(b / a);
        out[o + 3] = Math.round(a / (SS * SS));
      }
    }
  }
  return out;
}

// ---------------------------------------------------------------- PNG

const CRC = new Uint32Array(256).map((_, n) => {
  let c = n;
  for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
  return c >>> 0;
});
function crc32(buf) {
  let c = 0xffffffff;
  for (const b of buf) c = CRC[(c ^ b) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}
function chunk(type, data) {
  const len = Buffer.alloc(4);
  len.writeUInt32BE(data.length);
  const body = Buffer.concat([Buffer.from(type, 'ascii'), data]);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(body));
  return Buffer.concat([len, body, crc]);
}
function png(w, h, rgba) {
  const raw = Buffer.alloc((w * 4 + 1) * h);
  for (let y = 0; y < h; y++) rgba.copy(raw, y * (w * 4 + 1) + 1, y * w * 4, (y + 1) * w * 4); // filtro 0 em cada linha
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(w, 0);
  ihdr.writeUInt32BE(h, 4);
  ihdr[8] = 8; // bits por canal
  ihdr[9] = 6; // RGBA
  return Buffer.concat([Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]), chunk('IHDR', ihdr), chunk('IDAT', deflateSync(raw, { level: 9 })), chunk('IEND', Buffer.alloc(0))]);
}

// ---------------------------------------------------------------- saída

const dir = join(import.meta.dirname, 'assets', 'icons');
mkdirSync(dir, { recursive: true });
const done = [];
for (const icon of ICONS) {
  const rgba = render(icon);
  writeFileSync(join(dir, `${icon.id}.png`), png(SIZE, SIZE, rgba));
  done.push(rgba);
  console.log(`ok  assets/icons/${icon.id}.png`);
}

// Folha: os ícones lado a lado num fundo escuro, e em ponto pequeno por baixo.
const sheet = process.argv[2];
if (sheet) {
  const GAP = 24;
  const SMALL = 32;
  const w = GAP + done.length * (SIZE + GAP);
  const h = GAP + SIZE + GAP + SMALL + GAP;
  const bg = hex('#15171c');
  const px = Buffer.alloc(w * h * 4);
  for (let i = 0; i < w * h; i++) px.set([...bg, 255], i * 4);
  const blend = (x, y, r, g, b, a) => {
    const o = (y * w + x) * 4;
    const t = a / 255;
    px[o] = Math.round(px[o] * (1 - t) + r * t);
    px[o + 1] = Math.round(px[o + 1] * (1 - t) + g * t);
    px[o + 2] = Math.round(px[o + 2] * (1 - t) + b * t);
  };
  done.forEach((rgba, k) => {
    const ox = GAP + k * (SIZE + GAP);
    for (let y = 0; y < SIZE; y++) for (let x = 0; x < SIZE; x++) {
      const o = (y * SIZE + x) * 4;
      blend(ox + x, GAP + y, rgba[o], rgba[o + 1], rgba[o + 2], rgba[o + 3]);
    }
    // Em 32 px, como na bandeja com o ecrã a 200%: média de blocos 8×8.
    const f = SIZE / SMALL;
    for (let y = 0; y < SMALL; y++) for (let x = 0; x < SMALL; x++) {
      let r = 0, g = 0, b = 0, a = 0;
      for (let dy = 0; dy < f; dy++) for (let dx = 0; dx < f; dx++) {
        const o = ((y * f + dy) * SIZE + (x * f + dx)) * 4;
        r += rgba[o] * rgba[o + 3];
        g += rgba[o + 1] * rgba[o + 3];
        b += rgba[o + 2] * rgba[o + 3];
        a += rgba[o + 3];
      }
      if (a) blend(ox + (SIZE - SMALL) / 2 + x, GAP + SIZE + GAP + y, r / a, g / a, b / a, a / (f * f));
    }
  });
  writeFileSync(sheet, png(w, h, px));
  console.log(`ok  ${sheet}`);
}
