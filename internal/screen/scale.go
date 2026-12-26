package screen

import (
	"runtime"
	"sync"
)

// weights reparte cada píxel de destino pelos de origem que ele cobre, a
// reduzir de from para to: quais (a partir de first, count seguidos) e com
// que peso (em 4096 avos; a soma de cada um dá 4096).
type weights struct {
	first, count []int32
	w            []uint16 // os pesos, uns a seguir aos outros
	off          []int32  // onde começam os de cada píxel de destino
}

const weightOne = 4096

func newWeights(from, to int) weights {
	ws := weights{first: make([]int32, to), count: make([]int32, to), off: make([]int32, to)}
	f := float64(from) / float64(to)
	for i := 0; i < to; i++ {
		lo, hi := float64(i)*f, float64(i+1)*f
		a, b := int(lo), int(hi)
		if float64(b) == hi {
			b--
		}
		b = min(b, from-1)
		a = min(a, b)
		ws.first[i], ws.count[i], ws.off[i] = int32(a), int32(b-a+1), int32(len(ws.w))
		sum := 0
		for s := a; s <= b; s++ {
			cover := min(hi, float64(s+1)) - max(lo, float64(s))
			w := int(cover/f*weightOne + 0.5)
			if s == b {
				w = weightOne - sum // o último acerta a soma
			}
			w = max(w, 0)
			sum += w
			ws.w = append(ws.w, uint16(w))
		}
	}
	return ws
}

// rows corre fn para faixas de linhas, em paralelo.
func rows(n int, fn func(from, to int)) {
	workers := min(runtime.GOMAXPROCS(0), 8, max(1, n/64))
	if workers <= 1 {
		fn(0, n)
		return
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		a, b := n*i/workers, n*(i+1)/workers
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(a, b)
		}()
	}
	wg.Wait()
}

// scaleBGRA reduz uma imagem BGRA (sw por sh, linhas de pitch bytes) para
// RGBA de w por h, fazendo a média dos píxeis que cada um cobre: o texto
// reduzido continua legível. Não aumenta. tmp é espaço de trabalho, que se
// pode dar outra vez na chamada seguinte.
func scaleBGRA(src []byte, sw, sh, pitch, w, h int, tmp []byte) (pix, work []byte) {
	pix = make([]byte, w*h*4)
	if w == sw && h == sh {
		rows(h, func(from, to int) {
			for y := from; y < to; y++ {
				s, d := src[y*pitch:y*pitch+w*4], pix[y*w*4:(y+1)*w*4]
				for x := 0; x < len(d); x += 4 {
					d[x], d[x+1], d[x+2], d[x+3] = s[x+2], s[x+1], s[x], 0xff
				}
			}
		})
		return pix, tmp
	}
	// 1.º na horizontal, para tmp (w por sh, três bytes por píxel, já em RGB).
	if cap(tmp) < w*sh*3 {
		tmp = make([]byte, w*sh*3)
	}
	tmp = tmp[:w*sh*3]
	hx := newWeights(sw, w)
	rows(sh, func(from, to int) {
		for y := from; y < to; y++ {
			s, d := src[y*pitch:y*pitch+sw*4], tmp[y*w*3:(y+1)*w*3]
			for x := 0; x < w; x++ {
				var b, g, r uint32
				i, ws := int(hx.first[x])*4, hx.w[hx.off[x]:hx.off[x]+hx.count[x]]
				for _, k := range ws {
					b += uint32(s[i]) * uint32(k)
					g += uint32(s[i+1]) * uint32(k)
					r += uint32(s[i+2]) * uint32(k)
					i += 4
				}
				d[x*3], d[x*3+1], d[x*3+2] = byte(r/weightOne), byte(g/weightOne), byte(b/weightOne)
			}
		}
	})
	// 2.º na vertical, de tmp para a imagem.
	vy := newWeights(sh, h)
	rows(h, func(from, to int) {
		acc := make([]uint32, w*3)
		for y := from; y < to; y++ {
			clear(acc)
			row, ws := int(vy.first[y]), vy.w[vy.off[y]:vy.off[y]+vy.count[y]]
			for _, k := range ws {
				s := tmp[row*w*3 : (row+1)*w*3]
				for i, v := range s {
					acc[i] += uint32(v) * uint32(k)
				}
				row++
			}
			d := pix[y*w*4 : (y+1)*w*4]
			for x := 0; x < w; x++ {
				d[x*4], d[x*4+1], d[x*4+2], d[x*4+3] = byte(acc[x*3]/weightOne), byte(acc[x*3+1]/weightOne), byte(acc[x*3+2]/weightOne), 0xff
			}
		}
	})
	return pix, tmp
}
