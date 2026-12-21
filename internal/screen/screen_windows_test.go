package screen

import (
	"os"
	"strings"
	"testing"
	"unsafe"
)

// A estrutura INPUT tem de ter a forma do Windows, senão o SendInput recusa tudo.
func TestInputLayout(t *testing.T) {
	want := map[uintptr]uintptr{8: 40, 4: 28}[unsafe.Sizeof(uintptr(0))]
	if got := unsafe.Sizeof(mouseInput{}); got != want {
		t.Errorf("mouseInput tem %d bytes, o Windows quer %d", got, want)
	}
	if got := unsafe.Sizeof(keybdInput{}); got != want {
		t.Errorf("keybdInput tem %d bytes, o Windows quer %d", got, want)
	}
	if a, b := unsafe.Offsetof(mouseInput{}.mi), unsafe.Offsetof(keybdInput{}.ki); a != b || a != unsafe.Sizeof(uintptr(0)) {
		t.Errorf("a união começa em %d e %d", a, b)
	}
}

func TestSend(t *testing.T) {
	real := sendInput
	defer func() { sendInput = real }()
	var got []mouseInput
	calls := 0
	sendInput = func(in []mouseInput) (int, error) {
		calls++
		got = append([]mouseInput(nil), in...)
		return len(in), nil
	}
	err := Send([]Event{{Type: "click", X: 0.5, Y: 1, Button: "right"}, {Type: "wheel", X: 0, Y: 0, Delta: -120}, {Type: "key", Key: "ArrowUp"}, {Type: "text", Text: "ã"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 7 {
		t.Fatalf("%d entradas", len(got))
	}
	if got[0].typ != 0 || got[0].mi.dx != 32768 || got[0].mi.dy != 65535 || got[0].mi.flags != mouseMove|mouseAbsolute|mouseRightDn {
		t.Errorf("carregar: %+v", got[0])
	}
	if got[1].mi.flags != mouseMove|mouseAbsolute|mouseRightUp {
		t.Errorf("largar: %+v", got[1])
	}
	if got[2].mi.flags != mouseMove|mouseAbsolute|mouseWheel || int32(got[2].mi.mouseData) != -120 {
		t.Errorf("roda: %+v", got[2])
	}
	key := func(i int) *keybdInput { return (*keybdInput)(unsafe.Pointer(&got[i])) }
	if k := key(3); k.typ != 1 || k.ki.vk != 0x26 || k.ki.flags != keyExtended {
		t.Errorf("seta: %+v", k)
	}
	if k := key(4); k.typ != 1 || k.ki.vk != 0x26 || k.ki.flags != keyExtended|keyUp {
		t.Errorf("largar a seta: %+v", k)
	}
	if k := key(5); k.typ != 1 || k.ki.vk != 0 || k.ki.scan != 'ã' || k.ki.flags != keyUnicode {
		t.Errorf("letra: %+v", k)
	}
	if k := key(6); k.ki.scan != 'ã' || k.ki.flags != keyUnicode|keyUp {
		t.Errorf("largar a letra: %+v", k)
	}

	// Um evento mau não deixa passar nenhum.
	got = nil
	if err := Send([]Event{{Type: "click", X: 0.5, Y: 0.5}, {Type: "key", Key: "Power"}}); err == nil || got != nil {
		t.Errorf("evento mau: %v, entradas %d", err, len(got))
	}
	// Só fins de linha soltos: nada para entregar, e não é erro.
	calls = 0
	if err := Send([]Event{{Type: "text", Text: "\r"}}); err != nil || calls != 0 {
		t.Errorf("sem entradas: %v, %d chamadas ao Windows", err, calls)
	}
	// O Windows aceitou menos do que foi pedido.
	sendInput = func(in []mouseInput) (int, error) { return len(in) - 1, nil }
	if err := Send([]Event{{Type: "click", X: 0.5, Y: 0.5}}); err == nil || !strings.Contains(err.Error(), "não aceitou") {
		t.Errorf("recusado: %v", err)
	}
}

// A captura verdadeira: precisa de um ecrã (falta em máquinas sem sessão).
func TestCapture(t *testing.T) {
	s, err := Capture(Options{Side: 640})
	if err != nil {
		t.Skip("sem ecrã:", err)
	}
	if s.ScreenW <= 0 || s.ScreenH <= 0 || max(s.Width, s.Height) > 640 || len(s.Pix) != s.Width*s.Height*4 {
		t.Fatalf("captura de %dx%d (ecrã %dx%d) com %d bytes", s.Width, s.Height, s.ScreenW, s.ScreenH, len(s.Pix))
	}
	if w, h := Fit(s.ScreenW, s.ScreenH, 640); w != s.Width || h != s.Height {
		t.Errorf("tamanho %dx%d, queria %dx%d", s.Width, s.Height, w, h)
	}
	for i := 3; i < len(s.Pix); i += 4 {
		if s.Pix[i] != 0xff {
			t.Fatalf("píxel %d com alfa %d", i/4, s.Pix[i])
		}
	}
	data, err := s.JPEG(DefaultQuality)
	if err != nil || len(data) < 500 {
		t.Fatalf("JPEG: %d bytes, %v", len(data), err)
	}
	// Sem redução vem o ecrã inteiro.
	full, err := Capture(Options{Side: MaxSide})
	if err != nil {
		t.Fatal(err)
	}
	if w, h := Fit(full.ScreenW, full.ScreenH, MaxSide); full.Width != w || full.Height != h {
		t.Errorf("inteiro: %dx%d, queria %dx%d", full.Width, full.Height, w, h)
	}
}

// O SendInput verdadeiro, só a pedido: mexe o rato para onde já está e toca
// no Shift, o que não muda nada no ecrã.
//
//	$env:COMPILOT_TEST_REAL_INPUT=1; go test ./internal/screen -run RealInput -v
func TestRealInput(t *testing.T) {
	if os.Getenv("COMPILOT_TEST_REAL_INPUT") == "" {
		t.Skip("só com COMPILOT_TEST_REAL_INPUT=1")
	}
	sw, sh := metric(0), metric(1)
	ci := cursorInfo{Size: uint32(unsafe.Sizeof(cursorInfo{}))}
	if ok, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); ok == 0 || sw <= 1 || sh <= 1 {
		t.Skip("sem rato ou sem ecrã")
	}
	x, y := float64(ci.X)/float64(sw-1), float64(ci.Y)/float64(sh-1)
	if x < 0 || x > 1 || y < 0 || y > 1 {
		t.Skip("o rato está noutro monitor")
	}
	in := make([]mouseInput, 1)
	in[0].mi.dx, in[0].mi.dy, in[0].mi.flags = int32(x*65535+0.5), int32(y*65535+0.5), mouseMove|mouseAbsolute
	if n, err := sendInput(in); n != 1 {
		t.Fatalf("o Windows recusou o rato: %v", err)
	}
	k := (*keybdInput)(unsafe.Pointer(&in[0]))
	*k = keybdInput{typ: 1}
	k.ki.vk = 0x10
	if n, err := sendInput(in); n != 1 {
		t.Fatalf("o Windows recusou a tecla: %v", err)
	}
	k.ki.flags = keyUp
	if n, err := sendInput(in); n != 1 {
		t.Fatalf("o Windows recusou largar a tecla: %v", err)
	}
}
