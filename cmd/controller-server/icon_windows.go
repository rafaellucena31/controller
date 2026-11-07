package main

import (
	"encoding/binary"
	"math"
)

// trayIcon gera um .ico de 32x32 (círculo verde com um prompt ">_") sem
// ficheiros externos. Usa o formato BMP dentro do ICO, que o Windows lê sempre.
func trayIcon() []byte {
	const n = 32
	px := make([]byte, n*n*4) // BGRA, linhas de baixo para cima

	type seg struct{ x1, y1, x2, y2 float64 }
	glyph := []seg{
		{9, 10, 15.5, 16}, {15.5, 16, 9, 22}, // >
		{17.5, 22.5, 23.5, 22.5}, // _
	}

	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			d := math.Hypot(fx-16, fy-16)
			circle := clamp(15.5 - d) // cobertura anti-aliased do círculo
			if circle == 0 {
				continue
			}
			r, g, b := 46.0, 160.0, 67.0
			if d > 13.5 {
				r, g, b = 28, 110, 45 // contorno
			}
			ink := 0.0
			for _, s := range glyph {
				ink = math.Max(ink, clamp(1.9-distSeg(fx, fy, s.x1, s.y1, s.x2, s.y2)))
			}
			r, g, b = mix(r, 255, ink), mix(g, 255, ink), mix(b, 255, ink)

			i := ((n-1-y)*n + x) * 4
			px[i+0] = byte(b)
			px[i+1] = byte(g)
			px[i+2] = byte(r)
			px[i+3] = byte(255 * circle)
		}
	}

	const maskSize = n * 4 // 1 bit por pixel, linhas alinhadas a 4 bytes
	bmpSize := 40 + len(px) + maskSize
	ico := make([]byte, 6+16+bmpSize)
	le := binary.LittleEndian
	le.PutUint16(ico[2:], 1) // tipo: ícone
	le.PutUint16(ico[4:], 1) // número de imagens
	e := ico[6:]
	e[0], e[1] = n, n
	le.PutUint16(e[4:], 1)  // planos
	le.PutUint16(e[6:], 32) // bits por pixel
	le.PutUint32(e[8:], uint32(bmpSize))
	le.PutUint32(e[12:], 22) // offset dos dados
	h := ico[22:]
	le.PutUint32(h[0:], 40)
	le.PutUint32(h[4:], n)
	le.PutUint32(h[8:], 2*n) // altura inclui a máscara AND
	le.PutUint16(h[12:], 1)
	le.PutUint16(h[14:], 32)
	le.PutUint32(h[20:], uint32(len(px)+maskSize))
	copy(h[40:], px) // a máscara AND fica a zeros: o alfa manda
	return ico
}

func clamp(v float64) float64 { return math.Max(0, math.Min(1, v)) }

func mix(a, b, t float64) float64 { return a + (b-a)*t }

func distSeg(px, py, x1, y1, x2, y2 float64) float64 {
	dx, dy := x2-x1, y2-y1
	t := clamp(((px-x1)*dx + (py-y1)*dy) / (dx*dx + dy*dy))
	return math.Hypot(px-(x1+t*dx), py-(y1+t*dy))
}
