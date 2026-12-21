package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/hub"
	"app/internal/screen"

	"github.com/coder/websocket"
)

// fakeScreen faz de ecrã e de rato/teclado da máquina.
type fakeScreen struct {
	mu      sync.Mutex
	color   byte
	asked   []screen.Options
	sent    [][]screen.Event
	capErr  error
	sendErr error
	off     bool
}

func (f *fakeScreen) install(t *testing.T) {
	sup, capt, send := screenSupported, screenCapture, screenSend
	idle, poll, maxWait := screenIdle, screenPoll, screenMaxWait
	t.Cleanup(func() {
		screenSupported, screenCapture, screenSend = sup, capt, send
		screenIdle, screenPoll, screenMaxWait = idle, poll, maxWait
	})
	screenPoll = 5 * time.Millisecond
	screenSupported = func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return !f.off
	}
	screenCapture = func(o screen.Options) (*screen.Shot, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.asked = append(f.asked, o)
		if f.capErr != nil {
			return nil, f.capErr
		}
		w, h := screen.Fit(1920, 1080, o.Clean().Side)
		// Riscas, para a qualidade do JPEG se notar no tamanho.
		pix := make([]byte, w*h*4)
		for i := 0; i < w*h; i++ {
			pix[i*4], pix[i*4+1], pix[i*4+2], pix[i*4+3] = f.color, byte(i*37), byte(i%w*5), 255
		}
		return &screen.Shot{Width: w, Height: h, ScreenW: 1920, ScreenH: 1080, Pix: pix}, nil
	}
	screenSend = func(ev []screen.Event) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.sendErr != nil {
			return f.sendErr
		}
		f.sent = append(f.sent, ev)
		return nil
	}
}

func (f *fakeScreen) paint(c byte) {
	f.mu.Lock()
	f.color = c
	f.mu.Unlock()
}

// waitGoodbyes regista uma espera para o fim do teste: o hub grava a hora a
// que cada máquina se desligou, e a pasta do teste só pode ser apagada depois
// disso. Chama-se logo a seguir a abrir a pasta, para correr depois de tudo o
// resto se fechar. Acaba quando todas se despediram, ou quando as horas
// param de mudar (uma máquina que já estava desligada não se despede outra vez).
func waitGoodbyes(t *testing.T, st *hub.Store, instances ...string) {
	t.Cleanup(func() {
		began := time.Now()
		last, still := "", time.Now()
		for time.Since(began) < 5*time.Second {
			late, now := 0, ""
			for _, inst := range instances {
				for _, m := range st.Machines(inst, false) {
					if m.Seen.Before(began) {
						late++
					}
					now += m.ID + m.Seen.String()
				}
			}
			if now != last {
				last, still = now, time.Now()
			}
			if late == 0 || time.Since(still) > 500*time.Millisecond {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}

type screenRig struct {
	t        *testing.T
	fake     *fakeScreen
	pc       *Server
	pcUI     *ui
	phone    *ui
	other    *ui // outro dispositivo da mesma instância
	stranger *ui // um dispositivo de outra instância
}

const screenPC = "maq-als-0001"

func newScreenRig(t *testing.T) *screenRig {
	t.Helper()
	fake := &fakeScreen{}
	fake.install(t)
	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	waitGoodbyes(t, st, "instancia-a-0001", "instancia-b-0002")
	h := hub.New(hub.Config{PSK: testPSK, Store: st, Backend: echoBackend{}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go h.Serve(ln)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	dev := func(inst string, m *hub.Machine) (*Server, *ui) {
		s := &Server{Target: Target{HubAddr: ln.Addr().String(), PSK: testPSK, Instance: inst}, Machine: m}
		u := openUI(t, ctx, s)
		u.ws.SetReadLimit(8 << 20) // uma imagem do ecrã passa do limite por omissão
		return s, u
	}
	const inst = "instancia-a-0001"
	r := &screenRig{t: t, fake: fake}
	r.pc, r.pcUI = dev(inst, nil)
	_, r.phone = dev(inst, &hub.Machine{ID: "maq-tel-0001", Name: "Tablet", Kind: hub.KindMobile})
	_, r.other = dev(inst, &hub.Machine{ID: "maq-tel-0002", Name: "Telemóvel", Kind: hub.KindMobile})
	_, r.stranger = dev("instancia-b-0002", &hub.Machine{ID: "maq-tel-0003", Name: "Estranho", Kind: hub.KindMobile})
	r.machine(true)
	return r
}

// machine é a interface do PC a dizer quem a máquina é (as Definições).
func (r *screenRig) machine(screen bool) {
	r.t.Helper()
	if _, f := r.pcUI.do("ui.machine", map[string]any{"id": screenPC, "name": "ALS", "share": "read", "screen": screen}); f.Error != "" {
		r.t.Fatal(f.Error)
	}
}

func (r *screenRig) ask(u *ui, method string, req map[string]any, out any) string {
	r.t.Helper()
	if req == nil {
		req = map[string]any{}
	}
	if _, has := req["machine"]; !has {
		req["machine"] = screenPC
	}
	_, f := u.do(method, req)
	if f.Error == "" && out != nil {
		if err := json.Unmarshal(f.Result, out); err != nil {
			r.t.Fatalf("%s: %s", method, f.Result)
		}
	}
	return f.Error
}

func (r *screenRig) start(u *ui) string {
	r.t.Helper()
	var res struct {
		Session string `json:"session"`
		W       int    `json:"screen_w"`
		H       int    `json:"screen_h"`
	}
	if e := r.ask(u, "screen.start", nil, &res); e != "" {
		r.t.Fatalf("screen.start: %s", e)
	}
	if len(res.Session) != 16 || res.W != 1920 || res.H != 1080 {
		r.t.Fatalf("screen.start: %+v", res)
	}
	return res.Session
}

// status espera pelo aviso que o PC mostra (o evento screen.status).
func (r *screenRig) status(active bool, viewer string) {
	r.t.Helper()
	for {
		o := r.pcUI.read()
		if o.Event != "screen.status" {
			continue
		}
		var st ScreenStatus
		json.Unmarshal(o.Data, &st)
		if st.Active != active || st.Viewer != viewer || st.Since.IsZero() == active {
			r.t.Fatalf("aviso: %s, queria ativo=%v de %q", o.Data, active, viewer)
		}
		return
	}
}

func (r *screenRig) now() ScreenStatus {
	r.t.Helper()
	_, f := r.pcUI.do("screen.status", nil)
	var st ScreenStatus
	if f.Error != "" || json.Unmarshal(f.Result, &st) != nil {
		r.t.Fatalf("screen.status: %s %s", f.Error, f.Result)
	}
	return st
}

// Do tablet ao PC: ver o ecrã, mexer o rato e escrever, e o aviso no PC.
func TestScreenEndToEnd(t *testing.T) {
	r := newScreenRig(t)
	if st := r.now(); st.Active {
		t.Fatalf("ninguém está a ver: %+v", st)
	}
	id := r.start(r.phone)
	r.status(true, "Tablet")
	if st := r.now(); !st.Active || st.Viewer != "Tablet" {
		t.Fatalf("estado no PC: %+v", st)
	}

	// A primeira imagem vem sempre; do tamanho e com a qualidade pedidos.
	var fr ScreenFrame
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id, "side": 640, "quality": 70}, &fr); e != "" {
		t.Fatal(e)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(fr.Data))
	if err != nil || !fr.Changed || fr.Width != 640 || fr.Height != 360 || cfg.Width != 640 || cfg.Height != 360 || fr.ScreenW != 1920 || fr.ScreenH != 1080 {
		t.Fatalf("imagem: %+v (%v)", cfg, err)
	}
	r.fake.mu.Lock()
	last := r.fake.asked[len(r.fake.asked)-1]
	r.fake.mu.Unlock()
	if last != (screen.Options{Side: 640, Quality: 70}) {
		t.Fatalf("pedido à captura: %+v", last)
	}
	// Mais qualidade pesa mais: a qualidade pedida chega ao JPEG.
	var fine ScreenFrame
	r.fake.paint(1)
	r.ask(r.phone, "screen.frame", map[string]any{"session": id, "side": 640, "quality": 90}, &fine)
	r.fake.paint(0)
	var again ScreenFrame
	r.ask(r.phone, "screen.frame", map[string]any{"session": id, "side": 640, "quality": 20}, &again)
	if again.Sum != fr.Sum || fine.Sum == fr.Sum || len(again.Data) == 0 {
		t.Fatalf("somas: %d %d %d", fr.Sum, fine.Sum, again.Sum)
	}
	if len(fine.Data) <= len(fr.Data) || len(fr.Data) <= len(again.Data) {
		t.Fatalf("tamanhos com qualidade 90, 70 e 20: %d, %d e %d bytes", len(fine.Data), len(fr.Data), len(again.Data))
	}
	// Sem qualidade pedida vale a de omissão (60), não a pior.
	var plain ScreenFrame
	r.ask(r.phone, "screen.frame", map[string]any{"session": id, "side": 640}, &plain)
	if len(plain.Data) <= len(again.Data) || len(plain.Data) >= len(fr.Data) {
		t.Fatalf("qualidade de omissão: %d bytes, entre %d e %d", len(plain.Data), len(again.Data), len(fr.Data))
	}
	// Quem pede desistiu (a ligação dele caiu): a espera pela mudança acaba logo.
	sh, shErr := r.pc.screenOf(id)
	if shErr != nil {
		t.Fatal(shErr)
	}
	gone, giveUp := context.WithCancel(context.Background())
	giveUp()
	asked := time.Now()
	if _, err := r.pc.screenFrame(gone, sh, &plain.Sum, screen.Options{Side: 640}, 2*time.Second); err != context.Canceled || time.Since(asked) > time.Second {
		t.Fatalf("pedido abandonado: %v ao fim de %v", err, time.Since(asked))
	}
	if fr.Width != 640 || fr.Height != 360 || fine.ScreenW != 1920 || fine.ScreenH != 1080 {
		t.Fatalf("medidas: %dx%d de %dx%d", fr.Width, fr.Height, fine.ScreenW, fine.ScreenH)
	}

	// O ecrã não mudou: sem espera responde logo, sem imagem.
	var same ScreenFrame
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id, "side": 640, "have": fr.Sum}, &same); e != "" || same.Changed || len(same.Data) != 0 || same.Sum != fr.Sum {
		t.Fatalf("sem mudança: %+v %s", same, e)
	}
	// Com espera: responde quando o ecrã muda, não no fim da espera.
	go func() {
		time.Sleep(60 * time.Millisecond)
		r.fake.paint(200)
	}()
	began := time.Now()
	var next ScreenFrame
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id, "side": 640, "have": fr.Sum, "wait_ms": 1900}, &next); e != "" {
		t.Fatal(e)
	}
	if took := time.Since(began); !next.Changed || next.Sum == fr.Sum || len(next.Data) == 0 || took < 50*time.Millisecond || took > 1500*time.Millisecond {
		t.Fatalf("à espera da mudança: mudou=%v em %v", next.Changed, took)
	}
	// E espera mesmo, se nada mudar; nunca mais do que o máximo da máquina.
	screenMaxWait = 150 * time.Millisecond
	began = time.Now()
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id, "side": 640, "have": next.Sum, "wait_ms": 60000}, &same); e != "" || same.Changed {
		t.Fatalf("espera sem mudança: %+v %s", same, e)
	}
	if took := time.Since(began); took < 140*time.Millisecond || took > 2*time.Second {
		t.Fatalf("esperou %v", took)
	}

	// O rato e o teclado chegam à máquina tal como foram pedidos.
	events := []screen.Event{{Type: "click", X: 0.25, Y: 0.75, Button: "right"}, {Type: "text", Text: "olá"}, {Type: "key", Key: "v", Mods: []string{"ctrl"}}}
	var sent struct {
		Sent int `json:"sent"`
	}
	if e := r.ask(r.phone, "screen.input", map[string]any{"session": id, "events": events}, &sent); e != "" || sent.Sent != 3 {
		t.Fatalf("screen.input: %+v %s", sent, e)
	}
	r.fake.mu.Lock()
	got := r.fake.sent
	r.fake.mu.Unlock()
	if len(got) != 1 || len(got[0]) != 3 || got[0][0].Type != "click" || got[0][0].X != 0.25 || got[0][0].Y != 0.75 || got[0][0].Button != "right" || got[0][1].Text != "olá" || got[0][2].Key != "v" || got[0][2].Mods[0] != "ctrl" {
		t.Fatalf("eventos na máquina: %+v", got)
	}
	// O que a máquina recusar volta como erro.
	r.fake.mu.Lock()
	r.fake.sendErr = screen.ErrUnsupported
	r.fake.mu.Unlock()
	if e := r.ask(r.phone, "screen.input", map[string]any{"session": id, "events": events}, nil); e != screen.ErrUnsupported.Error() {
		t.Fatalf("erro do rato: %q", e)
	}
	r.fake.mu.Lock()
	r.fake.sendErr = nil
	r.fake.mu.Unlock()

	// Sem a sessão certa nada passa: nem imagens, nem rato, nem parar.
	for _, m := range []string{"screen.frame", "screen.input"} {
		for _, sess := range []any{"", "0000000000000000", nil} {
			if e := r.ask(r.phone, m, map[string]any{"session": sess, "events": events}, nil); e != errScreenOver.Error() {
				t.Fatalf("%s com a sessão %v: %q", m, sess, e)
			}
		}
	}
	var stopped struct {
		Stopped bool `json:"stopped"`
	}
	for _, sess := range []string{"", "0000000000000000"} {
		if e := r.ask(r.phone, "screen.stop", map[string]any{"session": sess}, &stopped); e != "" || stopped.Stopped {
			t.Fatalf("parar a sessão %q: %+v %s", sess, stopped, e)
		}
	}
	if len(r.fake.sent) != 1 || !r.now().Active {
		t.Fatal("um pedido sem sessão mexeu na máquina")
	}

	// Parar no tablet tira o aviso do PC.
	if e := r.ask(r.phone, "screen.stop", map[string]any{"session": id}, &stopped); e != "" || !stopped.Stopped {
		t.Fatalf("screen.stop: %+v %s", stopped, e)
	}
	r.status(false, "")
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id}, nil); e != errScreenOver.Error() {
		t.Fatalf("depois de parar: %q", e)
	}
	if e := r.ask(r.phone, "screen.input", map[string]any{"session": id, "events": events}, nil); e != errScreenOver.Error() || len(r.fake.sent) != 1 {
		t.Fatalf("rato depois de parar: %q", e)
	}
}

// Quem manda é a máquina: desligado nas Definições não há ecrã para ninguém,
// e o «Parar» do aviso acaba a sessão.
func TestScreenTheMachineDecides(t *testing.T) {
	r := newScreenRig(t)
	// Um dispositivo de outra instância nem sabe que a máquina existe.
	if e := r.ask(r.stranger, "screen.start", nil, nil); e != "máquina desconhecida" {
		t.Fatalf("outra instância: %q", e)
	}
	if e := r.ask(r.phone, "screen.start", map[string]any{"machine": "maq-nao-existe"}, nil); e != "máquina desconhecida" {
		t.Fatalf("máquina inventada: %q", e)
	}
	// Um tablet não tem ecrã para mostrar, nem a própria máquina a si mesma.
	if e := r.ask(r.phone, "screen.start", map[string]any{"machine": "maq-tel-0002"}, nil); e != "máquina desconhecida" {
		t.Fatalf("ecrã de um telemóvel: %q", e)
	}
	if e := r.ask(r.pcUI, "screen.start", nil, nil); !strings.Contains(e, "deste dispositivo") {
		t.Fatalf("o próprio ecrã: %q", e)
	}
	if r.now().Active {
		t.Fatal("um pedido recusado abriu uma sessão")
	}

	id := r.start(r.phone)
	r.status(true, "Tablet")
	// «Parar» no PC: o tablet fica a saber porquê, e um pedido à espera sai logo.
	var fr ScreenFrame
	r.ask(r.phone, "screen.frame", map[string]any{"session": id}, &fr)
	done := make(chan string, 1)
	go func() {
		done <- r.ask(r.phone, "screen.frame", map[string]any{"session": id, "have": fr.Sum, "wait_ms": 2000}, nil)
	}()
	time.Sleep(50 * time.Millisecond)
	began := time.Now()
	if _, f := r.pcUI.do("screen.end", nil); f.Error != "" || strings.Contains(string(f.Result), `"active":true`) {
		t.Fatalf("screen.end: %s %s", f.Error, f.Result)
	}
	select {
	case e := <-done:
		if e != errScreenEnded.Error() || time.Since(began) > time.Second {
			t.Fatalf("pedido à espera: %q em %v", e, time.Since(began))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("o pedido à espera não saiu")
	}
	if e := r.ask(r.phone, "screen.input", map[string]any{"session": id, "events": []screen.Event{{Type: "move"}}}, nil); e != errScreenEnded.Error() || len(r.fake.sent) != 0 {
		t.Fatalf("rato depois do «Parar»: %q", e)
	}
	if st := r.now(); st.Active {
		t.Fatalf("depois do «Parar»: %+v", st)
	}
	// «Parar» sem sessão não faz mal.
	if _, f := r.pcUI.do("screen.end", nil); f.Error != "" {
		t.Fatal(f.Error)
	}

	// Outro dispositivo passa a ver: o primeiro deixa de ver (uma sessão de cada vez).
	first := r.start(r.phone)
	second := r.start(r.other)
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": first}, nil); e != errScreenOther.Error() {
		t.Fatalf("o primeiro: %q", e)
	}
	if e := r.ask(r.other, "screen.frame", map[string]any{"session": second}, &fr); e != "" || !fr.Changed {
		t.Fatalf("o segundo: %q", e)
	}
	if st := r.now(); !st.Active || st.Viewer != "Telemóvel" {
		t.Fatalf("quem vê: %+v", st)
	}
	// Parar a sessão antiga não acaba a nova.
	r.ask(r.phone, "screen.stop", map[string]any{"session": first}, nil)
	if !r.now().Active {
		t.Fatal("a sessão antiga parou a nova")
	}

	// Desligado nas Definições: acaba já, e o hub deixa de passar pedidos.
	r.machine(false)
	if st := r.now(); st.Active {
		t.Fatalf("desligado nas Definições: %+v", st)
	}
	if e := r.ask(r.other, "screen.frame", map[string]any{"session": second}, nil); !strings.Contains(e, "não deixa ver o ecrã") {
		t.Fatalf("depois de desligado: %q", e)
	}
	if e := r.ask(r.other, "screen.start", nil, nil); !strings.Contains(e, "Definições do COMPILOT dela") {
		t.Fatalf("começar com a opção desligada: %q", e)
	}
	// Mesmo que o hub deixasse passar, a máquina recusa.
	for _, m := range []string{"screen.start", "screen.frame", "screen.input", "screen.stop"} {
		if _, err := r.pc.screenCall(context.Background(), m, []byte(`{"session":"`+second+`","viewer":"X"}`)); err != errNoScreen {
			t.Fatalf("%s direto na máquina: %v", m, err)
		}
	}
	if r.now().Active || len(r.fake.sent) != 0 {
		t.Fatal("a máquina aceitou com a opção desligada")
	}
	// Ligar outra vez não ressuscita a sessão antiga.
	r.machine(true)
	if e := r.ask(r.other, "screen.frame", map[string]any{"session": second}, nil); e != errScreenEnded.Error() {
		t.Fatalf("sessão antiga depois de religar: %q", e)
	}
}

// A sessão acaba sozinha quando quem vê se cala, e quando a máquina perde o hub.
func TestScreenEndsByItself(t *testing.T) {
	r := newScreenRig(t)
	screenIdle = 300 * time.Millisecond
	id := r.start(r.phone)
	r.status(true, "Tablet")
	// Enquanto pede imagens, continua.
	for i := 0; i < 6; i++ {
		time.Sleep(100 * time.Millisecond)
		if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id}, nil); e != "" {
			t.Fatalf("a meio (%d): %s", i, e)
		}
	}
	r.status(false, "")
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id}, nil); e != errScreenIdle.Error() {
		t.Fatalf("depois de calado: %q", e)
	}

	// A máquina perde a ligação ao hub: o aviso sai.
	screenIdle = time.Minute
	r.start(r.phone)
	r.status(true, "Tablet")
	r.pc.mu.Lock()
	lc := r.pc.lc
	r.pc.mu.Unlock()
	lc.Close()
	r.status(false, "")
	// Volta a ligar-se (a limpeza do teste espera pela despedida de todas).
	if _, f := r.pcUI.do("link.connect", nil); f.Error != "" {
		t.Fatal(f.Error)
	}
}

// Sem ecrã para copiar não se abre sessão, e os pedidos mal formados falham.
func TestScreenErrors(t *testing.T) {
	r := newScreenRig(t)
	r.fake.mu.Lock()
	r.fake.capErr = screen.ErrUnsupported
	r.fake.mu.Unlock()
	if e := r.ask(r.phone, "screen.start", nil, nil); e != screen.ErrUnsupported.Error() || r.now().Active {
		t.Fatalf("sem captura: %q", e)
	}
	r.fake.mu.Lock()
	r.fake.capErr = nil
	r.fake.mu.Unlock()
	id := r.start(r.phone)
	// A captura falha a meio: o erro chega a quem vê.
	r.fake.mu.Lock()
	r.fake.capErr = screen.ErrUnsupported
	r.fake.mu.Unlock()
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id}, nil); e != screen.ErrUnsupported.Error() {
		t.Fatalf("captura a meio: %q", e)
	}
	r.fake.mu.Lock()
	r.fake.capErr = nil
	r.fake.off = true
	r.fake.mu.Unlock()
	// Um sistema sem suporte (macOS e Linux, por agora).
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id}, nil); e != screen.ErrUnsupported.Error() {
		t.Fatalf("sem suporte: %q", e)
	}
	r.fake.mu.Lock()
	r.fake.off = false
	r.fake.mu.Unlock()
	if _, err := r.pc.screenCall(context.Background(), "screen.start", []byte(`{`)); err == nil || err.Error() != "pedido mal formado" {
		t.Fatalf("mal formado: %v", err)
	}
	if _, err := r.pc.screenCall(context.Background(), "screen.apagar", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "desconhecido") {
		t.Fatalf("método inventado: %v", err)
	}
	// Sem nome de quem vê, o aviso diz «outro dispositivo».
	if _, err := r.pc.screenCall(context.Background(), "screen.start", []byte(`{}`)); err != nil || r.now().Viewer != "outro dispositivo" {
		t.Fatalf("sem nome: %v %+v", err, r.now())
	}
}

// Com o COMPILOT, a partilha vive do aviso: sem interface ligada acaba e não
// recomeça. Um agent sem interface (--machine-screen) não depende dela.
func TestScreenNeedsTheWarning(t *testing.T) {
	r := newScreenRig(t)
	id := r.start(r.phone)
	r.status(true, "Tablet")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// windows espera até a máquina ter n janelas da interface ligadas.
	windows := func(n int) {
		t.Helper()
		for until := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			r.pc.mu.Lock()
			got := len(r.pc.subs)
			r.pc.mu.Unlock()
			if got == n {
				time.Sleep(50 * time.Millisecond) // o que a saída de uma janela desencadeia
				return
			}
			if time.Now().After(until) {
				t.Fatalf("janelas da interface: %d, queria %d", got, n)
			}
		}
	}
	// Com duas janelas, fechar uma não acaba a partilha: a outra mostra o aviso.
	second, _, err := websocket.Dial(ctx, r.pcUI.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	windows(2)
	second.CloseNow()
	windows(1)
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id}, nil); e != "" {
		t.Fatalf("com uma janela ainda aberta: %q", e)
	}
	r.pcUI.ws.CloseNow()
	deadline := time.Now().Add(5 * time.Second)
	for {
		e := r.ask(r.phone, "screen.frame", map[string]any{"session": id}, nil)
		if e == errScreenNoUI.Error() {
			break
		}
		if e != "" || time.Now().After(deadline) {
			t.Fatalf("sem interface: %q", e)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e := r.ask(r.phone, "screen.start", nil, nil); e != errScreenNoUI.Error() {
		t.Fatalf("começar sem interface: %q", e)
	}
	// A sessão acabou mesmo na máquina (não ficou só à espera de se calar).
	r.pc.mu.Lock()
	share, over, why := r.pc.share, r.pc.shareOver, r.pc.shareWhy
	r.pc.mu.Unlock()
	if share != nil || over != id || why != errScreenNoUI {
		t.Fatalf("sessão depois de a interface sair: %v, acabada %q por %v", share, over, why)
	}
	// A razão é só para quem via: outro número de sessão não a fica a saber.
	if _, err := r.pc.screenOf("inventada"); err != errScreenOver {
		t.Fatalf("sessão inventada: %v", err)
	}
	if _, err := r.pc.screenOf(""); err != errScreenOver {
		t.Fatalf("sem sessão: %v", err)
	}
	if e := r.ask(r.phone, "screen.input", map[string]any{"session": id, "events": []screen.Event{{Type: "move"}}}, nil); e != errScreenNoUI.Error() || len(r.fake.sent) != 0 {
		t.Fatalf("rato sem interface: %q", e)
	}

	// A opção dada no arranque (sem interface que a tenha escolhido).
	r.pc.mu.Lock()
	r.pc.screenUI = false
	r.pc.mu.Unlock()
	id = r.start(r.phone)
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id}, nil); e != "" {
		t.Fatalf("agent sem interface: %q", e)
	}
	// E uma interface que apareça e se vá embora não lhe acaba a sessão.
	third, _, err := websocket.Dial(ctx, r.pcUI.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	windows(1)
	third.CloseNow()
	windows(0)
	if e := r.ask(r.phone, "screen.frame", map[string]any{"session": id}, nil); e != "" {
		t.Fatalf("agent sem interface, depois de uma passar: %q", e)
	}
}
