package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"testing"
	"time"
)

// screenDesk põe uma máquina a responder aos pedidos screen.* e guarda o que
// lhe chegou.
type screenDesk struct {
	mu   sync.Mutex
	got  []string // "método corpo"
	fail error
	hold chan struct{}     // se existir, a resposta espera por ele
	says map[string]string // método -> resposta (omissão: {"de": método})
}

func (s *screenDesk) reply(method, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.says = map[string]string{method: body}
}

func (s *screenDesk) serve(d *desk) {
	for _, m := range []string{"screen.start", "screen.frame", "screen.input", "screen.stop"} {
		d.lc.Handle(m, func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			s.mu.Lock()
			s.got = append(s.got, m+" "+string(data))
			fail, hold, body := s.fail, s.hold, s.says[m]
			s.mu.Unlock()
			if hold != nil {
				select {
				case <-hold:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if fail != nil {
				return nil, fail
			}
			if body != "" {
				return []byte(body), nil
			}
			return []byte(`{"de":"` + m + `"}`), nil
		})
	}
}

func (s *screenDesk) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.got...)
}

// O hub só passa os pedidos do ecrã a uma máquina da instância de quem pede,
// ligada e que o permita; junta-lhes o nome de quem vê e não regista o que
// se escreve.
func TestScreenRouting(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	var logged bytes.Buffer
	var lmu sync.Mutex
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}, Log: log.New(writerFunc(func(p []byte) (int, error) {
		lmu.Lock()
		defer lmu.Unlock()
		return logged.Write(p)
	}), "", 0)})
	const a, b = "instancia-a-0001", "instancia-b-0002"
	var als, ws, closed screenDesk
	alsDesk := dialMachine(t, h, a, Machine{ID: "maq-als-0001", Name: "ALS", Share: ShareRead, Screen: true}, true)
	als.serve(alsDesk)
	wsDesk := dialMachine(t, h, b, Machine{ID: "maq-ws-00001", Name: "WS", Visible: true, Screen: true}, true)
	ws.serve(wsDesk)
	closedDesk := dialMachine(t, h, a, Machine{ID: "maq-fechada-1", Name: "Fechada"}, true)
	closed.serve(closedDesk)
	tablet := dialMachine(t, h, a, Machine{ID: "maq-tab-0001", Name: "Tablet", Kind: KindMobile, Screen: true}, false)
	plain := dialHub(t, h, a)   // um cliente que não disse que máquina é
	silent := dialHub(t, h, "") // um que nem se apresentou

	ask := func(lc interface {
		Call(context.Context, string, []byte, func([]byte)) ([]byte, error)
	}, method string, req map[string]any) (string, string) {
		t.Helper()
		data, _ := json.Marshal(req)
		res, err := lc.Call(t.Context(), method, data, nil)
		if err != nil {
			return "", err.Error()
		}
		return string(res), ""
	}

	// O pedido chega à máquina sem o campo "machine" e com quem está a ver.
	res, e := ask(tablet.lc, "screen.input", map[string]any{"machine": "maq-als-0001", "session": "s1", "events": []map[string]any{{"type": "text", "text": "segredo-123"}}, "viewer": "Mentira"})
	if e != "" || res != `{"de":"screen.input"}` {
		t.Fatalf("screen.input: %q %q", res, e)
	}
	got := als.calls()
	if len(got) != 1 || !strings.HasPrefix(got[0], "screen.input ") {
		t.Fatalf("na máquina: %v", got)
	}
	var fwd map[string]any
	json.Unmarshal([]byte(strings.TrimPrefix(got[0], "screen.input ")), &fwd)
	if _, has := fwd["machine"]; has || fwd["viewer"] != "Tablet" || fwd["session"] != "s1" || len(fwd) != 3 {
		t.Fatalf("pedido passado: %v", fwd)
	}
	if ev := fwd["events"].([]any)[0].(map[string]any); ev["text"] != "segredo-123" {
		t.Fatalf("eventos passados: %v", fwd["events"])
	}
	// Os quatro pedidos passam, cada um com o seu nome.
	for _, m := range []string{"screen.start", "screen.frame", "screen.stop"} {
		if res, e := ask(tablet.lc, m, map[string]any{"machine": "maq-als-0001"}); e != "" || res != `{"de":"`+m+`"}` {
			t.Fatalf("%s: %q %q", m, res, e)
		}
	}
	// Quem não disse que máquina é vê na mesma, como «outro dispositivo».
	if _, e := ask(plain, "screen.start", map[string]any{"machine": "maq-als-0001"}); e != "" {
		t.Fatal(e)
	}
	got = als.calls()
	if len(got) != 5 || !strings.Contains(got[4], `"viewer":"outro dispositivo"`) {
		t.Fatalf("sem máquina: %v", got)
	}

	// O registo diz quem começou e quem parou; nunca o que se escreveu.
	lmu.Lock()
	text := logged.String()
	lmu.Unlock()
	if !strings.Contains(text, "«Tablet» começou a ver o ecrã de «ALS»") || !strings.Contains(text, "«Tablet» deixou de ver o ecrã de «ALS»") {
		t.Fatalf("registo: %s", text)
	}
	if strings.Contains(text, "segredo") || strings.Count(text, "ecrã:") != 3 {
		t.Fatalf("registo a mais: %s", text)
	}

	// Recusas, sem nada chegar a máquina nenhuma.
	for name, c := range map[string]struct {
		lc      *desk
		machine string
		want    string
	}{
		"outra instância":        {tablet, "maq-ws-00001", "máquina desconhecida"},
		"máquina inventada":      {tablet, "maq-nao-existe", "máquina desconhecida"},
		"sem máquina":            {tablet, "", "máquina desconhecida"},
		"um telemóvel":           {alsDesk, "maq-tab-0001", "máquina desconhecida"},
		"o próprio ecrã":         {alsDesk, "maq-als-0001", "deste dispositivo"},
		"a opção desligada":      {tablet, "maq-fechada-1", "não deixa ver o ecrã"},
		"de outra instância, cá": {wsDesk, "maq-als-0001", "máquina desconhecida"},
	} {
		for _, m := range []string{"screen.start", "screen.frame", "screen.input", "screen.stop"} {
			if _, e := ask(c.lc.lc, m, map[string]any{"machine": c.machine}); !strings.Contains(e, c.want) {
				t.Errorf("%s (%s): %q, queria %q", name, m, e, c.want)
			}
		}
	}
	if _, e := ask(silent, "screen.start", map[string]any{"machine": "maq-als-0001"}); !strings.Contains(e, "apresentar") {
		t.Errorf("sem se apresentar: %q", e)
	}
	if _, e := ask(tablet.lc, "screen.start", nil); e == "" {
		t.Error("pedido vazio aceite")
	}
	if n := len(als.calls()) + len(ws.calls()) + len(closed.calls()); n != 5 {
		t.Fatalf("pedidos recusados chegaram a máquinas: %d", n)
	}
	// Um tablet nunca fica com a opção, mesmo que a peça.
	if m, _ := st.Machine("maq-tab-0001", a); m.Screen {
		t.Error("o tablet ficou com o ecrã ligado")
	}

	// O erro da máquina chega a quem pediu, e uma sessão recusada não vai para o registo.
	als.mu.Lock()
	als.fail = errors.New("a sessão do ecrã acabou")
	als.mu.Unlock()
	if _, e := ask(tablet.lc, "screen.start", map[string]any{"machine": "maq-als-0001"}); e != "a sessão do ecrã acabou" {
		t.Fatalf("erro da máquina: %q", e)
	}
	lmu.Lock()
	if n := strings.Count(logged.String(), "começou a ver"); n != 2 {
		t.Errorf("sessões começadas no registo: %d", n)
	}
	lmu.Unlock()
	als.mu.Lock()
	als.fail = nil
	als.mu.Unlock()

	// A máquina desliga a opção com a ligação aberta: o hub deixa de passar.
	if err := call(t, alsDesk.lc, "hub.hello", map[string]any{"instance": a, "machine": Machine{ID: "maq-als-0001", Name: "ALS", Share: ShareRead}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, e := ask(tablet.lc, "screen.frame", map[string]any{"machine": "maq-als-0001"}); !strings.Contains(e, "não deixa ver o ecrã") {
		t.Fatalf("depois de desligar a opção: %q", e)
	}
	call(t, alsDesk.lc, "hub.hello", map[string]any{"instance": a, "machine": Machine{ID: "maq-als-0001", Name: "ALS", Share: ShareRead, Screen: true}}, nil, nil)

	// Uma máquina que não responde não prende quem pede para sempre.
	old := screenWait
	screenWait = 150 * time.Millisecond
	defer func() { screenWait = old }()
	als.mu.Lock()
	als.hold = make(chan struct{})
	als.mu.Unlock()
	began := time.Now()
	if _, e := ask(tablet.lc, "screen.frame", map[string]any{"machine": "maq-als-0001"}); e == "" || time.Since(began) > 3*time.Second {
		t.Fatalf("máquina calada: %q em %v", e, time.Since(began))
	}
	als.mu.Lock()
	close(als.hold)
	als.hold = nil
	als.mu.Unlock()

	// Offline: a máquina existe, mas não está ligada.
	alsDesk.lc.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, e := ask(tablet.lc, "screen.start", map[string]any{"machine": "maq-als-0001"})
		if strings.Contains(e, "offline") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("máquina desligada: %q", e)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// O hub diz que sabe mostrar ecrãs, e a opção vem na lista das máquinas.
func TestScreenFeatureAndList(t *testing.T) {
	found := false
	for _, f := range hubFeatures {
		found = found || f == "screen"
	}
	if !found {
		t.Fatal(`falta "screen" nas capacidades do hub`)
	}
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	const a = "instancia-a-0001"
	dialMachine(t, h, a, Machine{ID: "maq-als-0001", Name: "ALS", Screen: true}, true)
	dialMachine(t, h, a, Machine{ID: "maq-ws-00001", Name: "WS"}, true)
	tablet := dialMachine(t, h, a, Machine{ID: "maq-tab-0001", Name: "Tablet", Kind: KindMobile}, false)
	var list []Machine
	if err := call(t, tablet.lc, "machine.list", nil, &list, nil); err != nil {
		t.Fatal(err)
	}
	screens := map[string]bool{}
	for _, m := range list {
		screens[m.Name] = m.Screen
	}
	if len(list) != 3 || !screens["ALS"] || screens["WS"] || screens["Tablet"] {
		t.Fatalf("lista: %+v", list)
	}
}

// Um convidado de coworking não chega ao ecrã de máquina nenhuma.
func TestScreenNotForGuests(t *testing.T) {
	r := newCoworkRig(t, &fakeBackend{})
	owner := r.owner(t.TempDir())
	s := r.session(owner)
	inf := r.create(owner, s.ID, "full")
	guest, _ := r.enter(inf, "Convidado")
	for _, m := range []string{"screen.start", "screen.frame", "screen.input", "screen.stop"} {
		_, err := guest.Call(t.Context(), m, []byte(`{"machine":"maq-als-0001"}`), nil)
		if err == nil || !strings.Contains(err.Error(), "desconhecido") {
			t.Errorf("%s de um convidado: %v", m, err)
		}
	}
}
