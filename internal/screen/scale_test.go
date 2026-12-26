package screen

import (
	"testing"
)

func TestWeights(t *testing.T) {
	for _, c := range [][2]int{{1920, 1600}, {1200, 1000}, {2560, 320}, {3, 2}, {7, 7}, {1000, 999}, {5, 1}} {
		ws := newWeights(c[0], c[1])
		next := 0
		for i := 0; i < c[1]; i++ {
			sum := 0
			for _, k := range ws.w[ws.off[i] : ws.off[i]+ws.count[i]] {
				sum += int(k)
			}
			if sum != weightOne {
				t.Fatalf("%v: o píxel %d soma %d", c, i, sum)
			}
			a, b := int(ws.first[i]), int(ws.first[i]+ws.count[i])-1
			if a < 0 || b >= c[0] || a > next {
				t.Fatalf("%v: o píxel %d cobre %d..%d (o anterior acabou antes de %d)", c, i, a, b, next)
			}
			next = b + 1
		}
		if next != c[0] {
			t.Fatalf("%v: ficou origem por cobrir a partir de %d", c, next)
		}
	}
}

func TestScaleBGRA(t *testing.T) {
	// Sem reduzir: só troca o azul com o vermelho e põe o alfa.
	src := []byte{1, 2, 3, 0, 4, 5, 6, 0, 9, 9, 9, 9 /* sobra da linha */, 7, 8, 9, 0, 10, 11, 12, 0, 9, 9, 9, 9}
	pix, _ := scaleBGRA(src, 2, 2, 12, 2, 2, nil)
	want := []byte{3, 2, 1, 255, 6, 5, 4, 255, 9, 8, 7, 255, 12, 11, 10, 255}
	if string(pix) != string(want) {
		t.Fatalf("sem reduzir: %v", pix)
	}
	// A metade: cada píxel é a média de quatro.
	big := make([]byte, 4*4*4)
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			v := byte(0)
			if (x+y)%2 == 0 {
				v = 200
			}
			i := (y*4 + x) * 4
			big[i], big[i+1], big[i+2] = v, 100, byte(x*10)
		}
	}
	pix, tmp := scaleBGRA(big, 4, 4, 16, 2, 2, nil)
	for i := 0; i < 4; i++ {
		p := pix[i*4 : i*4+4]
		wantR := byte(5)
		if i%2 == 1 {
			wantR = 25
		}
		if p[2] != 100 || p[1] != 100 || p[0] != wantR || p[3] != 255 {
			t.Fatalf("metade, píxel %d: %v", i, p)
		}
	}
	// Uma cor lisa continua a mesma cor em qualquer redução, com o espaço de trabalho dado outra vez.
	flat := make([]byte, 1920*1200*4)
	for i := 0; i < len(flat); i += 4 {
		flat[i], flat[i+1], flat[i+2] = 10, 120, 250
	}
	for _, d := range [][2]int{{1600, 1000}, {960, 600}, {320, 200}, {1919, 1199}} {
		pix, tmp = scaleBGRA(flat, 1920, 1200, 1920*4, d[0], d[1], tmp)
		if len(pix) != d[0]*d[1]*4 {
			t.Fatalf("%v: tamanho %d", d, len(pix))
		}
		for i := 0; i < len(pix); i += 4 {
			if pix[i] != 250 || pix[i+1] != 120 || pix[i+2] != 10 || pix[i+3] != 255 {
				t.Fatalf("%v: o píxel %d ficou %v", d, i/4, pix[i:i+4])
			}
		}
	}
}

func BenchmarkScaleBGRA(b *testing.B) {
	src := make([]byte, 1920*1200*4)
	for i := range src {
		src[i] = byte(i * 31)
	}
	var tmp []byte
	for b.Loop() {
		_, tmp = scaleBGRA(src, 1920, 1200, 1920*4, 1600, 1000, tmp)
	}
}
