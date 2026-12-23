package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/screen"
)

// O ecrã da máquina do próprio hub (--screen): vê-se sem COMPILOT nenhum, só
// com a opção ligada, e nunca há duas sessões abertas para o mesmo ecrã.
func TestHubScreen(t *testing.T) {
	var mu sync.Mutex
	var sent []screen.Event
	var logged bytes.Buffer
	lg := log.New(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return logged.Write(p)
	}), "", 0)
	host := &screen.Host{Logf: lg.Printf, Env: func() screen.Env {
		return screen.Env{
			Supported: func() bool { return true },
			Capture: func(o screen.Options) (*screen.Shot, error) {
				w, h := screen.Fit(1920, 1080, o.Clean().Side)
				return &screen.Shot{Width: w, Height: h, ScreenW: 1920, ScreenH: 1080, Pix: make([]byte, w*h*4)}, nil
			},
			Send: func(ev []screen.Event) error {
				mu.Lock()
				defer mu.Unlock()
				sent = append(sent, ev...)
				return nil
			},
			Idle: time.Minute, Poll: 5 * time.Millisecond, MaxWait: time.Second,
		}
	}}
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}, Log: lg, Screen: host})
	const a = "instancia-a-0001"
	hn, _ := os.Hostname()
	var own, far screenDesk
	ownDesk := dialMachine(t, h, a, Machine{ID: "maq-propria-1", Name: "PC", Host: strings.ToLower(hn) + ".empresa.pt", Screen: true}, true)
	own.serve(ownDesk)
	farDesk := dialMachine(t, h, a, Machine{ID: "maq-longe-001", Name: "Longe", Host: "outra-maquina", Screen: true}, true)
	far.serve(farDesk)
	tablet := dialMachine(t, h, a, Machine{ID: "maq-tab-0001", Name: "Tablet", Kind: KindMobile}, false)
	plain := dialHub(t, h, "") // a app sem código de instância (um hub sem COMPILOT)

	type caller interface {
		Call(context.Context, string, []byte, func([]byte)) ([]byte, error)
	}
	ask := func(lc caller, method string, req map[string]any, out any) string {
		t.Helper()
		data, _ := json.Marshal(req)
		res, err := lc.Call(t.Context(), method, data, nil)
		if err != nil {
			return err.Error()
		}
		if out != nil {
			if err := json.Unmarshal(res, out); err != nil {
				t.Fatalf("%s: %s", method, res)
			}
		}
		return ""
	}
	start := func(lc caller, machine string) string {
		t.Helper()
		var s struct {
			Session string `json:"session"`
		}
		if e := ask(lc, "screen.start", map[string]any{"machine": machine}, &s); e != "" {
			t.Fatalf("screen.start %s: %s", machine, e)
		}
		return s.Session
	}

	var inf Info
	ask(plain, "hub.info", map[string]any{}, &inf)
	if !slices.Contains(inf.Features, "screen.hub") || !slices.Contains(inf.Features, "screen") {
		t.Fatalf("o hub não anuncia o ecrã dele: %v", inf.Features)
	}

	// Ver e mexer, sem instância e sem COMPILOT.
	id := start(plain, MachineHub)
	if s := host.Status(); !s.Active || s.Viewer != "outro dispositivo" {
		t.Fatalf("quem vê: %+v", s)
	}
	var fr screen.Frame
	if e := ask(plain, "screen.frame", map[string]any{"machine": MachineHub, "session": id, "side": 640}, &fr); e != "" || !fr.Changed || fr.Width != 640 || len(fr.Data) == 0 {
		t.Fatalf("imagem: %+v %s", fr, e)
	}
	if e := ask(plain, "screen.input", map[string]any{"machine": MachineHub, "session": id, "events": []map[string]any{{"type": "text", "text": "segredo-123"}}}, nil); e != "" {
		t.Fatal(e)
	}
	mu.Lock()
	if len(sent) != 1 || sent[0].Text != "segredo-123" {
		t.Fatalf("eventos: %+v", sent)
	}
	mu.Unlock()

	// Outro dispositivo passa a ver: o primeiro sabe porquê, e o nome é o que o
	// hub conhece, não o que o pedido diz.
	var s2 struct {
		Session string `json:"session"`
	}
	if e := ask(tablet.lc, "screen.start", map[string]any{"machine": MachineHub, "viewer": "Mentira"}, &s2); e != "" || host.Status().Viewer != "Tablet" {
		t.Fatalf("o tablet: %q %+v", e, host.Status())
	}
	if e := ask(plain, "screen.frame", map[string]any{"machine": MachineHub, "session": id}, nil); e != screen.ErrOther.Error() {
		t.Fatalf("o primeiro: %q", e)
	}

	// O COMPILOT de outra máquina não mexe com o ecrã do hub.
	start(tablet.lc, "maq-longe-001")
	if !host.Status().Active {
		t.Fatal("o ecrã de outra máquina acabou a sessão do hub")
	}
	// O COMPILOT desta mesma máquina começa a mostrar o ecrã: a do hub acaba.
	own.reply("screen.start", `{"session":"do-compilot"}`)
	if got := start(tablet.lc, "maq-propria-1"); got != "do-compilot" {
		t.Fatalf("sessão do COMPILOT: %q", got)
	}
	if e := ask(tablet.lc, "screen.frame", map[string]any{"machine": MachineHub, "session": s2.Session}, nil); e != screen.ErrOther.Error() || host.Status().Active {
		t.Fatalf("a sessão do hub continuou: %q", e)
	}
	// E ao contrário: a do hub começa e a do COMPILOT é parada, uma só vez.
	stops := func() (n int) {
		for _, c := range own.calls() {
			if strings.HasPrefix(c, "screen.stop ") && strings.Contains(c, `"do-compilot"`) {
				n++
			}
		}
		return n
	}
	start(tablet.lc, MachineHub)
	for until := time.Now().Add(5 * time.Second); stops() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatalf("a sessão do COMPILOT não foi parada: %v", own.calls())
		}
	}
	start(tablet.lc, MachineHub)
	time.Sleep(50 * time.Millisecond)
	if stops() != 1 {
		t.Fatalf("paragens: %d", stops())
	}
	for _, c := range far.calls() {
		if strings.HasPrefix(c, "screen.stop") {
			t.Fatalf("a outra máquina recebeu %s", c)
		}
	}

	mu.Lock()
	text := logged.String()
	mu.Unlock()
	if strings.Contains(text, "segredo") || !strings.Contains(text, "ecrã: «Tablet» começou a ver") {
		t.Fatalf("registo: %s", text)
	}

	// Sem --screen: não anuncia, e recusa os quatro pedidos.
	st2, _ := OpenStore(t.TempDir())
	off := New(Config{PSK: testPSK, Store: st2, Backend: &fakeBackend{}})
	lc := dialHub(t, off, a)
	inf = Info{}
	ask(lc, "hub.info", map[string]any{}, &inf)
	if slices.Contains(inf.Features, "screen.hub") || !slices.Contains(inf.Features, "screen") {
		t.Fatalf("sem --screen: %v", inf.Features)
	}
	for _, m := range []string{"screen.start", "screen.frame", "screen.input", "screen.stop"} {
		if e := ask(lc, m, map[string]any{"machine": MachineHub, "session": "x"}, nil); e != errScreenHub.Error() {
			t.Fatalf("%s sem --screen: %q", m, e)
		}
	}
}

func TestSameHost(t *testing.T) {
	hn, _ := os.Hostname()
	for host, want := range map[string]bool{hn: true, strings.ToUpper(hn): true, strings.ToLower(hn) + ".empresa.pt": true, hn + "x": false, "": false, ".": false} {
		if sameHost(host) != want {
			t.Errorf("sameHost(%q) = %v", host, !want)
		}
	}
}
