package agent

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/rafaellucena31/controller/internal/hub"
)

// cutProxy fica entre o agent e o hub: cut() corta as ligações abertas e
// recusa as novas até restore().
type cutProxy struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	down   bool
	conns  []net.Conn
}

func newCutProxy(t *testing.T, target string) *cutProxy {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &cutProxy{ln: ln, target: target}
	t.Cleanup(func() { ln.Close(); p.cut() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			down := p.down
			p.mu.Unlock()
			if down {
				c.Close()
				continue
			}
			u, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, u)
			p.mu.Unlock()
			go func() { io.Copy(u, c); u.Close() }()
			go func() { io.Copy(c, u); c.Close() }()
		}
	}()
	return p
}

func (p *cutProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = true
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

func (p *cutProxy) restore() {
	p.mu.Lock()
	p.down = false
	p.mu.Unlock()
}

// waitStatus lê eventos até um link.status que satisfaça ok.
func (u *ui) waitStatus(what string, ok func(Status) bool) Status {
	u.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		o := u.read()
		if o.Event != "link.status" {
			continue
		}
		var st Status
		json.Unmarshal(o.Data, &st)
		if ok(st) {
			return st
		}
	}
	u.t.Fatalf("não chegou o estado: %s", what)
	return Status{}
}

func TestReconnectAfterDrop(t *testing.T) {
	oldDelays, oldPing := retryDelays, pingEvery
	retryDelays, pingEvery = []time.Duration{50 * time.Millisecond, 100 * time.Millisecond}, 150*time.Millisecond
	t.Cleanup(func() { retryDelays, pingEvery = oldDelays, oldPing })

	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Config{PSK: testPSK, Store: st, Backend: echoBackend{}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go h.Serve(ln)
	px := newCutProxy(t, ln.Addr().String())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &Server{Target: Target{HubAddr: px.ln.Addr().String(), PSK: testPSK}}
	addr, token, err := s.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ws, _, err := websocket.Dial(ctx, "ws://"+addr+"/ui?token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	u := &ui{t: t, ws: ws}

	if _, f := u.do("link.connect", nil); f.Error != "" {
		t.Fatal(f.Error)
	}

	// 1. A rede cai: o agent dá conta, tenta de novo e, quando volta, religa sozinho.
	px.cut()
	u.waitStatus("a religar", func(s Status) bool { return !s.Connected && s.Reconnecting })
	st2 := u.waitStatus("uma tentativa falhada", func(s Status) bool { return s.Reconnecting && s.Attempts >= 1 })
	if st2.LastError == "" {
		t.Fatal("o estado devia dizer porque falhou")
	}
	px.restore()
	u.waitStatus("religado", func(s Status) bool { return s.Connected && !s.Reconnecting })
	if _, f := u.do("project.list", nil); f.Error != "" {
		t.Fatalf("depois de religar: %s", f.Error)
	}

	// 2. Cai outra vez e o utilizador desliga: as tentativas param.
	px.cut()
	u.waitStatus("a religar", func(s Status) bool { return s.Reconnecting })
	if _, f := u.do("link.disconnect", nil); f.Error != "" {
		t.Fatal(f.Error)
	}
	px.restore()
	time.Sleep(500 * time.Millisecond) // várias esperas de retryDelays
	if got := s.status(); got.Connected || got.Reconnecting {
		t.Fatalf("depois de desligar não devia religar: %+v", got)
	}

	// 3. Um «Desligar» normal (sem queda) também não religa.
	if _, f := u.do("link.connect", nil); f.Error != "" {
		t.Fatal(f.Error)
	}
	if _, f := u.do("link.disconnect", nil); f.Error != "" {
		t.Fatal(f.Error)
	}
	time.Sleep(500 * time.Millisecond)
	if got := s.status(); got.Connected || got.Reconnecting {
		t.Fatalf("desligar à mão não devia religar: %+v", got)
	}
}

// Ao abrir, a interface pede a ligação com keep: se a rede ainda não estiver
// pronta, o agent fica a tentar, e «Desligar» acaba com as tentativas.
func TestConnectKeepsTrying(t *testing.T) {
	oldDelays := retryDelays
	retryDelays = []time.Duration{50 * time.Millisecond, 100 * time.Millisecond}
	t.Cleanup(func() { retryDelays = oldDelays })

	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Config{PSK: testPSK, Store: st, Backend: echoBackend{}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go h.Serve(ln)
	px := newCutProxy(t, ln.Addr().String())
	px.cut()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &Server{Target: Target{HubAddr: px.ln.Addr().String(), PSK: testPSK}}
	addr, token, err := s.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ws, _, err := websocket.Dial(ctx, "ws://"+addr+"/ui?token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	u := &ui{t: t, ws: ws}

	// Sem keep (o botão «Ligar»), o erro aparece e não fica nada a tentar.
	if _, f := u.do("link.connect", nil); f.Error == "" {
		t.Fatal("sem rede devia falhar")
	}
	if got := s.status(); got.Reconnecting {
		t.Fatalf("sem keep não devia ficar a tentar: %+v", got)
	}

	keep := map[string]any{"keep": true}
	if _, f := u.do("link.connect", keep); f.Error != "" {
		t.Fatalf("com keep não devia dar erro: %s", f.Error)
	}
	if got := s.status(); !got.Reconnecting || got.LastError == "" {
		t.Fatalf("com keep devia ficar a tentar: %+v", got)
	}
	if _, f := u.do("link.disconnect", nil); f.Error != "" {
		t.Fatal(f.Error)
	}
	if got := s.status(); got.Reconnecting {
		t.Fatalf("«Desligar» devia parar as tentativas: %+v", got)
	}

	if _, f := u.do("link.connect", keep); f.Error != "" {
		t.Fatal(f.Error)
	}
	px.restore()
	deadline := time.Now().Add(10 * time.Second)
	for !s.status().Connected {
		if time.Now().After(deadline) {
			t.Fatalf("a rede voltou e não ligou: %+v", s.status())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
