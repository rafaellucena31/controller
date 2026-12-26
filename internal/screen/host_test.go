package screen

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"sync"
	"testing"
	"time"
)

// fakeDesk é um ecrã de 640x480 que os testes pintam.
type fakeDesk struct {
	mu  sync.Mutex
	pix []byte
}

const fw, fh = 640, 480

func newFakeDesk() *fakeDesk {
	d := &fakeDesk{pix: make([]byte, fw*fh*4)}
	for i := range d.pix {
		d.pix[i] = byte(i * 7)
	}
	return d
}

func (d *fakeDesk) paint(r image.Rectangle, c byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			i := (y*fw + x) * 4
			d.pix[i], d.pix[i+1], d.pix[i+2], d.pix[i+3] = c, c, c, 255
		}
	}
}

func (d *fakeDesk) env() Env {
	return Env{
		Supported: func() bool { return true },
		Capture: func(Options) (*Shot, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			return &Shot{Width: fw, Height: fh, ScreenW: fw, ScreenH: fh, Pix: bytes.Clone(d.pix)}, nil
		},
		Send: func([]Event) error { return nil },
		Idle: time.Minute, Poll: 2 * time.Millisecond, MaxWait: 2 * time.Second,
	}
}

func startShare(t *testing.T, h *Host) string {
	t.Helper()
	out, err := h.Call(context.Background(), "screen.start", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Session string `json:"session"`
	}
	json.Unmarshal(out, &s)
	return s.Session
}

func askFrame(t *testing.T, h *Host, req map[string]any) Frame {
	t.Helper()
	b, _ := json.Marshal(req)
	out, err := h.Call(context.Background(), "screen.frame", b)
	if err != nil {
		t.Fatal(err)
	}
	var f Frame
	if IsRaw(out) {
		if f, err = DecodeRaw(out); err != nil {
			t.Fatal(err)
		}
		return f
	}
	if err := json.Unmarshal(out, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func jpegSize(t *testing.T, data []byte) image.Point {
	t.Helper()
	c, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("não é um JPEG: %v", err)
	}
	return image.Pt(c.Width, c.Height)
}

func TestDiff(t *testing.T) {
	mk := func() *Shot { return &Shot{Width: 100, Height: 60, Pix: make([]byte, 100*60*4)} }
	a, b := mk(), mk()
	if r := Diff(a, b); !r.Empty() {
		t.Fatalf("iguais deram %v", r)
	}
	set := func(s *Shot, x, y int) { s.Pix[(y*100+x)*4+1] = 9 }
	set(b, 17, 33)
	if r := Diff(a, b); r != image.Rect(16, 32, 32, 48) {
		t.Fatalf("um píxel: %v", r)
	}
	set(b, 70, 5)
	if r := Diff(a, b); r != image.Rect(16, 0, 80, 48) {
		t.Fatalf("dois píxeis: %v", r)
	}
	// O canto de baixo, à direita: a grelha não sai da imagem.
	c := mk()
	set(c, 99, 59)
	if r := Diff(a, c); r != image.Rect(96, 48, 100, 60) {
		t.Fatalf("canto: %v", r)
	}
	// O canto de cima, à esquerda, e uma linha inteira.
	d := mk()
	set(d, 0, 0)
	if r := Diff(a, d); r != image.Rect(0, 0, 16, 16) {
		t.Fatalf("origem: %v", r)
	}
	e := mk()
	for x := 0; x < 100; x++ {
		set(e, x, 20)
	}
	if r := Diff(a, e); r != image.Rect(0, 16, 100, 32) {
		t.Fatalf("linha: %v", r)
	}
	// Tamanhos diferentes, ou uma em falta: não há bocado.
	if r := Diff(a, &Shot{Width: 50, Height: 60, Pix: make([]byte, 50*60*4)}); !r.Empty() {
		t.Fatalf("tamanhos diferentes deram %v", r)
	}
	if r := Diff(nil, b); !r.Empty() {
		t.Fatalf("sem anterior deu %v", r)
	}
}

func TestJPEGRect(t *testing.T) {
	s := &Shot{Width: 64, Height: 48, Pix: make([]byte, 64*48*4)}
	b, err := s.JPEGRect(image.Rect(16, 16, 48, 32), 60)
	if err != nil {
		t.Fatal(err)
	}
	if p := jpegSize(t, b); p != image.Pt(32, 16) {
		t.Fatalf("tamanho %v", p)
	}
	for _, r := range []image.Rectangle{{}, image.Rect(0, 0, 65, 10), image.Rect(-1, 0, 10, 10)} {
		if _, err := s.JPEGRect(r, 60); err == nil {
			t.Fatalf("%v devia ser recusado", r)
		}
	}
}

func TestFramePatch(t *testing.T) {
	d := newFakeDesk()
	h := &Host{Env: d.env}
	s := startShare(t, h)
	first := askFrame(t, h, map[string]any{"session": s, "patch": true})
	if !first.Changed || first.Patch || jpegSize(t, first.Data) != image.Pt(fw, fh) {
		t.Fatalf("a primeira tem de vir inteira: %+v", first)
	}

	// Mudou um bocado pequeno: vem só ele, acertado à grelha.
	d.paint(image.Rect(100, 50, 110, 60), 200)
	f := askFrame(t, h, map[string]any{"session": s, "patch": true, "have": first.Sum})
	if !f.Changed || !f.Patch || f.X != 96 || f.Y != 48 || f.W != 16 || f.H != 16 || f.Width != fw || f.Height != fh {
		t.Fatalf("bocado: %+v", f)
	}
	if jpegSize(t, f.Data) != image.Pt(16, 16) {
		t.Fatalf("o bocado tem %v", jpegSize(t, f.Data))
	}
	if len(f.Data) >= len(first.Data)/4 {
		t.Fatalf("o bocado (%d) devia ser muito menor do que a imagem (%d)", len(f.Data), len(first.Data))
	}

	// Quem pede não tem a última imagem mandada (perdeu uma resposta): inteira.
	d.paint(image.Rect(300, 300, 310, 310), 10)
	g := askFrame(t, h, map[string]any{"session": s, "patch": true, "have": first.Sum})
	if !g.Changed || g.Patch || jpegSize(t, g.Data) != image.Pt(fw, fh) {
		t.Fatalf("com a imagem errada tem de vir inteira: patch=%v", g.Patch)
	}

	// Mudou quase tudo: não compensa mandar um bocado.
	d.paint(image.Rect(0, 0, fw, fh-20), 77)
	k := askFrame(t, h, map[string]any{"session": s, "patch": true, "have": g.Sum})
	if !k.Changed || k.Patch {
		t.Fatalf("uma mudança grande vem inteira: %+v", k.Patch)
	}

	// Quem não pede bocados recebe sempre a imagem inteira.
	d.paint(image.Rect(10, 10, 20, 20), 5)
	old := askFrame(t, h, map[string]any{"session": s, "have": k.Sum})
	if !old.Changed || old.Patch || jpegSize(t, old.Data) != image.Pt(fw, fh) {
		t.Fatalf("sem patch: %+v", old.Patch)
	}
	// E a seguinte, a pedir bocados, também: a última com patch já não é a que tem.
	d.paint(image.Rect(30, 30, 40, 40), 5)
	n := askFrame(t, h, map[string]any{"session": s, "patch": true, "have": old.Sum})
	if n.Patch {
		t.Fatal("a imagem que quem pede tem não foi guardada: tinha de vir inteira")
	}
}

func TestFrameRaw(t *testing.T) {
	d := newFakeDesk()
	h := &Host{Env: d.env}
	s := startShare(t, h)
	req, _ := json.Marshal(map[string]any{"session": s, "raw": true, "patch": true})
	out, err := h.Call(context.Background(), "screen.frame", req)
	if err != nil {
		t.Fatal(err)
	}
	if !IsRaw(out) {
		t.Fatal("pedida em bruto, veio em JSON")
	}
	f, err := DecodeRaw(out)
	if err != nil || !f.Changed || f.Width != fw || jpegSize(t, f.Data) != image.Pt(fw, fh) {
		t.Fatalf("%+v %v", f.Changed, err)
	}
	// Em JSON a mesma imagem ocupa mais um terço.
	asJSON, err := RawToJSON(out)
	if err != nil {
		t.Fatal(err)
	}
	var back Frame
	if err := json.Unmarshal(asJSON, &back); err != nil || !bytes.Equal(back.Data, f.Data) || back.Sum != f.Sum {
		t.Fatalf("a passagem a JSON perdeu a imagem: %v", err)
	}
	if len(out) >= len(asJSON)*4/5 {
		t.Fatalf("em bruto (%d) devia ser bem menor do que em JSON (%d)", len(out), len(asJSON))
	}
	// Sem mudança não há imagem: a resposta é o JSON de sempre.
	same, _ := json.Marshal(map[string]any{"session": s, "raw": true, "have": f.Sum})
	out, err = h.Call(context.Background(), "screen.frame", same)
	if err != nil || IsRaw(out) || !json.Valid(out) {
		t.Fatalf("sem mudança: %q %v", out, err)
	}
	for _, bad := range [][]byte{nil, {0}, {0, 0, 0, 0, 9, '{', '}'}, {0, 0, 0, 0, 2, '{', 'x'}, []byte(`{"changed":true}`)} {
		if _, err := DecodeRaw(bad); err == nil {
			t.Fatalf("%q devia ser recusado", bad)
		}
	}
}

func TestFrameWaited(t *testing.T) {
	d := newFakeDesk()
	h := &Host{Env: d.env}
	s := startShare(t, h)
	first := askFrame(t, h, map[string]any{"session": s})
	if first.WaitedMS != 0 {
		t.Fatalf("a primeira não esperou: %d", first.WaitedMS)
	}
	go func() {
		time.Sleep(120 * time.Millisecond)
		d.paint(image.Rect(0, 0, 8, 8), 1)
	}()
	start := time.Now()
	f := askFrame(t, h, map[string]any{"session": s, "have": first.Sum, "wait_ms": 2000})
	took := int(time.Since(start) / time.Millisecond)
	if !f.Changed || f.WaitedMS < 100 || f.WaitedMS > took {
		t.Fatalf("esperou %d ms num pedido de %d ms", f.WaitedMS, took)
	}
	// O campo vai sempre, mesmo a zero: é por ele que quem vê sabe que a máquina o diz.
	b, _ := json.Marshal(Frame{})
	if !bytes.Contains(b, []byte(`"waited_ms":0`)) {
		t.Fatalf("falta waited_ms: %s", b)
	}
}
