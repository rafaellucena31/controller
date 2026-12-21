package screen

import (
	"bytes"
	"image/jpeg"
	"reflect"
	"strings"
	"testing"
)

func TestOptionsClean(t *testing.T) {
	for _, c := range []struct{ in, want Options }{
		{Options{}, Options{DefaultSide, DefaultQuality}},
		{Options{Side: 10, Quality: 1}, Options{MinSide, 20}},
		{Options{Side: 99999, Quality: 100}, Options{MaxSide, 90}},
		{Options{Side: 1280, Quality: 70}, Options{1280, 70}},
		{Options{Side: MinSide, Quality: 20}, Options{MinSide, 20}},
		{Options{Side: MaxSide, Quality: 90}, Options{MaxSide, 90}},
	} {
		if got := c.in.Clean(); got != c.want {
			t.Errorf("%+v -> %+v, queria %+v", c.in, got, c.want)
		}
	}
}

func TestFit(t *testing.T) {
	for _, c := range []struct{ w, h, side, ww, wh int }{
		{2560, 1440, 1600, 1600, 900},
		{1920, 1080, 1600, 1600, 900},
		{1280, 720, 1600, 1280, 720}, // nunca aumenta
		{1600, 900, 1600, 1600, 900},
		{1080, 1920, 1600, 900, 1600}, // ecrã ao alto
		{3000, 1, 1000, 1000, 1},      // nunca fica com zero
		{0, 100, 1000, 0, 0},
		{100, 0, 1000, 0, 0},
		{1366, 768, 683, 683, 384},
		{1000, 333, 500, 500, 167}, // 166,5 arredonda para cima
		{333, 1000, 500, 167, 500},
		{1000, 332, 500, 500, 166},
	} {
		if w, h := Fit(c.w, c.h, c.side); w != c.ww || h != c.wh {
			t.Errorf("Fit(%d, %d, %d) = %d x %d, queria %d x %d", c.w, c.h, c.side, w, h, c.ww, c.wh)
		}
	}
}

func TestEventCheck(t *testing.T) {
	good := []Event{
		{Type: "move", X: 0, Y: 0}, {Type: "move", X: 1, Y: 1},
		{Type: "down", X: 0.5, Y: 0.5}, {Type: "up", X: 0.5, Y: 0.5, Button: "right"},
		{Type: "click", X: 0.2, Y: 0.9, Button: "middle"}, {Type: "double", X: 0.2, Y: 0.9, Button: "left"},
		{Type: "wheel", X: 0.5, Y: 0.5, Delta: -120}, {Type: "wheel", X: 0.5, Y: 0.5, Delta: 12000},
		{Type: "key", Key: "Enter"}, {Type: "key", Key: "v", Mods: []string{"ctrl"}}, {Type: "key", Key: "7"},
		{Type: "key", Key: "Z", Mods: []string{"ctrl", "alt", "shift", "win"}}, {Type: "key", Key: "F12"},
		{Type: "text", Text: "olá"}, {Type: "text", Text: strings.Repeat("ç", MaxText)},
	}
	for _, e := range good {
		if err := e.Check(); err != nil {
			t.Errorf("%+v devia servir: %v", e, err)
		}
	}
	bad := map[string]Event{
		"evento desconhecido":  {Type: "apagar"},
		"evento desconhecido:": {},
		"posição fora":         {Type: "move", X: 1.01, Y: 0.5},
		"posição fora do":      {Type: "click", X: 0.5, Y: -0.01},
		"posição fora do ":     {Type: "down", X: nan(), Y: 0.5},
		"posição fora do e":    {Type: "wheel", X: 2, Y: 0, Delta: 120},
		"botão desconhecido":   {Type: "click", X: 0.5, Y: 0.5, Button: "x1"},
		"roda fora":            {Type: "wheel", X: 0.5, Y: 0.5},
		"roda fora dos":        {Type: "wheel", X: 0.5, Y: 0.5, Delta: 12001},
		"roda fora dos ":       {Type: "wheel", X: 0.5, Y: 0.5, Delta: -12001},
		"tecla desconhecida":   {Type: "key", Key: "Power"},
		"tecla desconhecida:":  {Type: "key", Key: "é"},
		"tecla desconhecida: ": {Type: "key", Key: ""},
		`"fn"`:                 {Type: "key", Key: "a", Mods: []string{"fn"}},
		"teclas a mais":        {Type: "key", Key: "a", Mods: []string{"ctrl", "ctrl", "ctrl", "ctrl", "ctrl"}},
		"texto vazio":          {Type: "text"},
		"texto vazio,":         {Type: "text", Text: strings.Repeat("a", MaxText+1)},
		"mal formado":          {Type: "text", Text: "a\xffb"},
	}
	for want, e := range bad {
		if err := e.Check(); err == nil || !strings.Contains(err.Error(), strings.TrimSpace(want)) {
			t.Errorf("%+v: %v, queria %q", e, err, want)
		}
	}
}

func nan() float64 {
	var z float64
	return z / z
}

func TestCheckAll(t *testing.T) {
	if err := CheckAll(nil); err == nil || err.Error() != "sem eventos" {
		t.Errorf("vazio: %v", err)
	}
	many := make([]Event, MaxEvents+1)
	for i := range many {
		many[i] = Event{Type: "move"}
	}
	if err := CheckAll(many); err == nil || !strings.Contains(err.Error(), "a mais") {
		t.Errorf("a mais: %v", err)
	}
	if err := CheckAll(many[:MaxEvents]); err != nil {
		t.Errorf("no limite: %v", err)
	}
	err := CheckAll([]Event{{Type: "move"}, {Type: "key", Key: "Enter"}, {Type: "voar"}})
	if err == nil || !strings.HasPrefix(err.Error(), "evento 3: ") {
		t.Errorf("o terceiro: %v", err)
	}
}

func TestKeyCode(t *testing.T) {
	for name, want := range map[string]uint16{"Enter": 0x0D, "a": 'A', "z": 'Z', "A": 'A', "Z": 'Z', "0": '0', "9": '9', "ArrowUp": 0x26, "F1": 0x70} {
		if vk, ok := keyCode(name); !ok || vk != want {
			t.Errorf("%s = %#x %v, queria %#x", name, vk, ok, want)
		}
	}
	for _, name := range []string{"", "ab", "-", "@", "[", "`", "{", "/", ":", "enter"} {
		if vk, ok := keyCode(name); ok {
			t.Errorf("%q não é tecla (%#x)", name, vk)
		}
	}
}

func TestPlan(t *testing.T) {
	abs := uint32(mouseMove | mouseAbsolute)
	m := func(x, y int32, flags uint32, data int32) step {
		return step{mouse: true, x: x, y: y, flags: abs | flags, data: data}
	}
	k := func(vk uint16, flags uint32) step { return step{vk: vk, flags: flags} }
	u := func(c uint16, flags uint32) step { return step{scan: c, flags: keyUnicode | flags} }
	for name, c := range map[string]struct {
		in   []Event
		want []step
	}{
		"mexer":            {[]Event{{Type: "move", X: 0, Y: 1}}, []step{m(0, 65535, 0, 0)}},
		"meio":             {[]Event{{Type: "move", X: 0.5, Y: 0.25}}, []step{m(32768, 16384, 0, 0)}},
		"carregar":         {[]Event{{Type: "down", X: 1, Y: 0}}, []step{m(65535, 0, mouseLeftDown, 0)}},
		"largar o direito": {[]Event{{Type: "up", X: 1, Y: 0, Button: "right"}}, []step{m(65535, 0, mouseRightUp, 0)}},
		"clique":           {[]Event{{Type: "click", X: 0, Y: 0, Button: "left"}}, []step{m(0, 0, mouseLeftDown, 0), m(0, 0, mouseLeftUp, 0)}},
		"clique direito":   {[]Event{{Type: "click", X: 0, Y: 0, Button: "right"}}, []step{m(0, 0, mouseRightDn, 0), m(0, 0, mouseRightUp, 0)}},
		"clique do meio":   {[]Event{{Type: "click", X: 0, Y: 0, Button: "middle"}}, []step{m(0, 0, mouseMidDown, 0), m(0, 0, mouseMidUp, 0)}},
		"duplo": {[]Event{{Type: "double", X: 0, Y: 0}},
			[]step{m(0, 0, mouseLeftDown, 0), m(0, 0, mouseLeftUp, 0), m(0, 0, mouseLeftDown, 0), m(0, 0, mouseLeftUp, 0)}},
		"roda":  {[]Event{{Type: "wheel", X: 0, Y: 0, Delta: -240}}, []step{m(0, 0, mouseWheel, -240)}},
		"tecla": {[]Event{{Type: "key", Key: "Enter"}}, []step{k(0x0D, 0), k(0x0D, keyUp)}},
		"seta":  {[]Event{{Type: "key", Key: "ArrowLeft"}}, []step{k(0x25, keyExtended), k(0x25, keyExtended|keyUp)}},
		// Sem a marca, o Delete seria o do teclado numérico (e Ctrl+Alt+Del não é este).
		"delete": {[]Event{{Type: "key", Key: "Delete"}}, []step{k(0x2E, keyExtended), k(0x2E, keyExtended|keyUp)}},
		// As teclas seguradas largam-se pela ordem inversa.
		"atalho": {[]Event{{Type: "key", Key: "v", Mods: []string{"ctrl", "shift"}}},
			[]step{k(0x11, 0), k(0x10, 0), k('V', 0), k('V', keyUp), k(0x10, keyUp), k(0x11, keyUp)}},
		"win": {[]Event{{Type: "key", Key: "d", Mods: []string{"win"}}},
			[]step{k(0x5B, keyExtended), k('D', 0), k('D', keyUp), k(0x5B, keyExtended|keyUp)}},
		// O texto vai carácter a carácter; fim de linha e tabulação são teclas.
		"texto": {[]Event{{Type: "text", Text: "é\r\n\t"}},
			[]step{u('é', 0), u('é', keyUp), k(0x0D, 0), k(0x0D, keyUp), k(0x09, 0), k(0x09, keyUp)}},
		// Fora do plano básico: duas metades, cada uma carregada e largada.
		"emoji":    {[]Event{{Type: "text", Text: "😀"}}, []step{u(0xD83D, 0), u(0xD83D, keyUp), u(0xDE00, 0), u(0xDE00, keyUp)}},
		"seguidos": {[]Event{{Type: "move", X: 1, Y: 1}, {Type: "text", Text: "a"}}, []step{m(65535, 65535, 0, 0), u('a', 0), u('a', keyUp)}},
	} {
		if got := plan(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n  deu    %+v\n  queria %+v", name, got, c.want)
		}
	}
	if got := plan(nil); len(got) != 0 {
		t.Errorf("sem eventos: %+v", got)
	}
}

func TestShot(t *testing.T) {
	pix := make([]byte, 8*4*4)
	for i := range pix {
		pix[i] = byte(i * 7)
	}
	a := &Shot{Width: 8, Height: 4, Pix: pix}
	b := &Shot{Width: 8, Height: 4, Pix: append([]byte(nil), pix...)}
	if a.Sum() != b.Sum() {
		t.Error("capturas iguais com somas diferentes")
	}
	b.Pix[17]++
	if a.Sum() == b.Sum() {
		t.Error("um píxel mudou e a soma ficou igual")
	}
	// A mesma memória com outra forma é outra imagem.
	if c := (&Shot{Width: 4, Height: 8, Pix: pix}); c.Sum() == a.Sum() {
		t.Error("formas diferentes com a mesma soma")
	}
	data, err := a.JPEG(60)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 8 || cfg.Height != 4 {
		t.Fatalf("JPEG de %dx%d: %v", cfg.Width, cfg.Height, err)
	}
	big, _ := a.JPEG(90)
	if len(big) <= len(data) {
		t.Errorf("mais qualidade devia pesar mais: %d e %d bytes", len(big), len(data))
	}
	for _, bad := range []*Shot{{Width: 8, Height: 4, Pix: pix[:10]}, {Width: 0, Height: 4}, {Width: 8, Height: 0}, {Width: -8, Height: -4, Pix: pix}} {
		if _, err := bad.JPEG(60); err == nil {
			t.Errorf("captura mal formada aceite: %dx%d com %d bytes", bad.Width, bad.Height, len(bad.Pix))
		}
	}
}
