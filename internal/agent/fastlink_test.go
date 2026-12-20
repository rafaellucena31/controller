package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"app/internal/hub"
	"app/internal/relay"
)

// closeSpy diz se a ligação foi fechada.
type closeSpy struct {
	net.Conn
	closed atomic.Bool
}

func (c *closeSpy) Close() error { c.closed.Store(true); return c.Conn.Close() }

func spyConn(t *testing.T) *closeSpy {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	return &closeSpy{Conn: a}
}

// As duas rotas em paralelo: quem ganha, em quanto tempo, e o que acontece à
// ligação da rota que perdeu.
func TestDialBoth(t *testing.T) {
	oldTCP, oldRelay := dialTCP, dialRelay
	oldWait, oldHead, oldPrefer := directWait, directHead, directPrefer
	t.Cleanup(func() {
		dialTCP, dialRelay = oldTCP, oldRelay
		directWait, directHead, directPrefer = oldWait, oldHead, oldPrefer
	})
	directWait, directHead, directPrefer = 2*time.Second, 300*time.Millisecond, 900*time.Millisecond
	tg := Target{HubAddr: "hub.invalid:5600", Fallback: true,
		Relay: relay.Options{URL: "wss://relay.invalid", Room: "compilot", Token: "token-de-teste-0123456789"}}

	// after devolve uma ligação (ou um erro) passado d, ou o erro do contexto.
	after := func(d time.Duration, c net.Conn, err error) func(context.Context) (net.Conn, error) {
		return func(ctx context.Context) (net.Conn, error) {
			select {
			case <-time.After(d):
				return c, err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	never := func(ctx context.Context) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }
	refused := errors.New("ligação recusada")
	down := errors.New("relay em baixo")

	cases := []struct {
		name          string
		direct, relay func(*closeSpy) func(context.Context) (net.Conn, error)
		route         string
		errHas        string
		min, max      time.Duration
		relayCalls    int32
		loserClosed   bool // a ligação da outra rota chegou a abrir e tem de ficar fechada
	}{
		{name: "rede local responde logo: o relay nem é tentado",
			direct: func(c *closeSpy) func(context.Context) (net.Conn, error) { return after(10*time.Millisecond, c, nil) },
			relay:  func(c *closeSpy) func(context.Context) (net.Conn, error) { return after(0, c, nil) },
			route:  RouteDirect, max: 250 * time.Millisecond, relayCalls: 0},
		{name: "rede local lenta mas dentro do prazo: ganha ao relay já pronto",
			direct: func(c *closeSpy) func(context.Context) (net.Conn, error) { return after(600*time.Millisecond, c, nil) },
			relay:  func(c *closeSpy) func(context.Context) (net.Conn, error) { return after(20*time.Millisecond, c, nil) },
			route:  RouteDirect, min: 580 * time.Millisecond, max: 850 * time.Millisecond, relayCalls: 1, loserClosed: true},
		{name: "fora de casa: o relay ganha sem esperar o prazo todo da rede local",
			direct: func(*closeSpy) func(context.Context) (net.Conn, error) { return never },
			relay:  func(c *closeSpy) func(context.Context) (net.Conn, error) { return after(20*time.Millisecond, c, nil) },
			route:  RouteRelay, min: 880 * time.Millisecond, max: 1500 * time.Millisecond, relayCalls: 1},
		{name: "relay lento: entra assim que responde, depois do prazo de preferência",
			direct: func(*closeSpy) func(context.Context) (net.Conn, error) { return never },
			relay:  func(c *closeSpy) func(context.Context) (net.Conn, error) { return after(1000*time.Millisecond, c, nil) },
			route:  RouteRelay, min: 1280 * time.Millisecond, max: 1800 * time.Millisecond, relayCalls: 1},
		{name: "rede local recusa logo: o relay arranca sem esperar a vez",
			direct: func(*closeSpy) func(context.Context) (net.Conn, error) {
				return after(10*time.Millisecond, nil, refused)
			},
			relay: func(c *closeSpy) func(context.Context) (net.Conn, error) { return after(20*time.Millisecond, c, nil) },
			route: RouteRelay, max: 250 * time.Millisecond, relayCalls: 1},
		{name: "relay falha e a rede local ainda chega",
			direct: func(c *closeSpy) func(context.Context) (net.Conn, error) { return after(700*time.Millisecond, c, nil) },
			relay:  func(*closeSpy) func(context.Context) (net.Conn, error) { return after(20*time.Millisecond, nil, down) },
			route:  RouteDirect, min: 680 * time.Millisecond, max: 1100 * time.Millisecond, relayCalls: 1},
		{name: "nenhuma das duas",
			direct: func(*closeSpy) func(context.Context) (net.Conn, error) { return never },
			relay:  func(*closeSpy) func(context.Context) (net.Conn, error) { return after(20*time.Millisecond, nil, down) },
			errHas: "nem direto", min: 1950 * time.Millisecond, max: 2800 * time.Millisecond, relayCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dc, rc := spyConn(t), spyConn(t)
			var relayCalls atomic.Int32
			df, rf := tc.direct(dc), tc.relay(rc)
			dialTCP = func(ctx context.Context, addr string) (net.Conn, error) {
				if addr != tg.HubAddr {
					t.Errorf("ligação direta a %q", addr)
				}
				return df(ctx)
			}
			dialRelay = func(ctx context.Context, o relay.Options) (net.Conn, error) {
				relayCalls.Add(1)
				return rf(ctx)
			}
			start := time.Now()
			c, route, err := dialBoth(context.Background(), tg)
			took := time.Since(start)
			if tc.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errHas) || !strings.Contains(err.Error(), down.Error()) {
					t.Fatalf("erro = %v", err)
				}
			} else if err != nil || route != tc.route {
				t.Fatalf("rota = %q, %v", route, err)
			}
			if took < tc.min || took > tc.max {
				t.Fatalf("demorou %s, esperado entre %s e %s", took, tc.min, tc.max)
			}
			if got := relayCalls.Load(); got != tc.relayCalls {
				t.Fatalf("tentativas pelo relay = %d, esperado %d", got, tc.relayCalls)
			}
			var winner, loser *closeSpy
			switch route {
			case RouteDirect:
				winner, loser = dc, rc
			case RouteRelay:
				winner, loser = rc, dc
			}
			if winner != nil {
				if c != net.Conn(winner) {
					t.Fatal("devolveu a ligação da outra rota")
				}
				if winner.closed.Load() {
					t.Fatal("a ligação escolhida foi fechada")
				}
			}
			if tc.loserClosed && !loser.closed.Load() {
				t.Fatal("a ligação da rota que perdeu ficou aberta")
			}
		})
	}

	t.Run("a rota que perdeu fecha mesmo que só abra depois", func(t *testing.T) {
		dc, rc := spyConn(t), spyConn(t)
		// A direta ignora o cancelamento e abre tarde: tem de ser fechada.
		dialTCP = func(context.Context, string) (net.Conn, error) { time.Sleep(1200 * time.Millisecond); return dc, nil }
		dialRelay = func(ctx context.Context, _ relay.Options) (net.Conn, error) { return rc, nil }
		c, route, err := dialBoth(context.Background(), tg)
		if err != nil || route != RouteRelay || c != net.Conn(rc) {
			t.Fatalf("rota = %q, %v", route, err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for !dc.closed.Load() && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if !dc.closed.Load() || rc.closed.Load() {
			t.Fatalf("direta fechada=%v, relay fechado=%v", dc.closed.Load(), rc.closed.Load())
		}
	})

	t.Run("o relay que perdeu fecha mesmo que só abra depois", func(t *testing.T) {
		dc, rc := spyConn(t), spyConn(t)
		// A direta ganha aos 500 ms, com o relay já a ser aberto; o relay
		// ignora o cancelamento e abre tarde: tem de ser fechado.
		dialTCP = func(context.Context, string) (net.Conn, error) { time.Sleep(500 * time.Millisecond); return dc, nil }
		dialRelay = func(context.Context, relay.Options) (net.Conn, error) {
			time.Sleep(900 * time.Millisecond)
			return rc, nil
		}
		c, route, err := dialBoth(context.Background(), tg)
		if err != nil || route != RouteDirect || c != net.Conn(dc) {
			t.Fatalf("rota = %q, %v", route, err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for !rc.closed.Load() && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if !rc.closed.Load() || dc.closed.Load() {
			t.Fatalf("relay fechado=%v, direta fechada=%v", rc.closed.Load(), dc.closed.Load())
		}
	})

	t.Run("relay mal configurado: nem se tenta", func(t *testing.T) {
		var relayCalls atomic.Int32
		dialTCP = func(context.Context, string) (net.Conn, error) { return nil, refused }
		dialRelay = func(context.Context, relay.Options) (net.Conn, error) {
			relayCalls.Add(1)
			return nil, down
		}
		bad := tg
		bad.Relay = relay.Options{URL: "wss://relay.invalid"} // sem sala nem token
		_, _, err := dialBoth(context.Background(), bad)
		if err == nil || !strings.Contains(err.Error(), "nem direto") || strings.Contains(err.Error(), down.Error()) {
			t.Fatalf("erro = %v", err)
		}
		if relayCalls.Load() != 0 {
			t.Fatal("tentou o relay com a configuração inválida")
		}
	})

	t.Run("quem pediu desiste: não se vai ao relay", func(t *testing.T) {
		var relayCalls atomic.Int32
		dialTCP = func(ctx context.Context, _ string) (net.Conn, error) { return never(ctx) }
		dialRelay = func(ctx context.Context, _ relay.Options) (net.Conn, error) {
			relayCalls.Add(1)
			return never(ctx)
		}
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(30*time.Millisecond, cancel) // antes de o relay arrancar
		start := time.Now()
		_, _, err := dialBoth(ctx, tg)
		if !errors.Is(err, context.Canceled) || time.Since(start) > 250*time.Millisecond {
			t.Fatalf("erro = %v ao fim de %s", err, time.Since(start))
		}
		if relayCalls.Load() != 0 {
			t.Fatal("foi ao relay depois de desistir")
		}
	})
}

// stallProxy fica entre o agent e o hub e pode deixar de passar dados sem
// fechar nada: é o que se vê quando o aparelho muda de rede.
type stallProxy struct {
	ln      net.Listener
	stalled atomic.Bool
	mu      sync.Mutex
	conns   []net.Conn
}

func newStallProxy(t *testing.T, target string) *stallProxy {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &stallProxy{ln: ln}
	t.Cleanup(func() {
		ln.Close()
		p.mu.Lock()
		for _, c := range p.conns {
			c.Close()
		}
		p.mu.Unlock()
	})
	pipe := func(dst, src net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 && !p.stalled.Load() {
				dst.Write(buf[:n])
			}
			if err != nil {
				dst.Close()
				return
			}
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, u)
			p.mu.Unlock()
			go pipe(u, c)
			go pipe(c, u)
		}
	}()
	return p
}

type linkFixture struct {
	s  *Server
	u  *ui
	ln net.Listener
}

// startLinked arranca um hub e um agent ligado a ele através de proxy(addr do hub).
func startLinked(t *testing.T, proxy func(hubAddr string) string) linkFixture {
	t.Helper()
	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Config{PSK: testPSK, Store: st, Backend: echoBackend{}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go h.Serve(ln)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ring := &LogRing{}
	s := &Server{Target: Target{HubAddr: proxy(ln.Addr().String()), PSK: testPSK}, Ring: ring, Log: log.New(ring, "", 0)}
	addr, token, err := s.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ws, _, err := websocket.Dial(ctx, "ws://"+addr+"/ui?token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	u := &ui{t: t, ws: ws}
	if _, f := u.do("link.connect", nil); f.Error != "" {
		t.Fatal(f.Error)
	}
	return linkFixture{s: s, u: u, ln: ln}
}

// Uma ligação que fecha é notada na hora, sem esperar pelo ping, e a primeira
// tentativa de voltar é quase imediata.
func TestReconnectIsPrompt(t *testing.T) {
	oldDelays, oldPing := retryDelays, pingEvery
	retryDelays, pingEvery = []time.Duration{50 * time.Millisecond, time.Hour}, time.Hour
	t.Cleanup(func() { retryDelays, pingEvery = oldDelays, oldPing })

	var px *cutProxy
	f := startLinked(t, func(hubAddr string) string {
		px = newCutProxy(t, hubAddr)
		return px.ln.Addr().String()
	})
	start := time.Now()
	px.cut()
	px.restore()
	f.u.waitStatus("a queda", func(s Status) bool { return !s.Connected })
	f.u.waitStatus("religado", func(s Status) bool { return s.Connected && !s.Reconnecting })
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("demorou %s a voltar", took)
	}
	if _, r := f.u.do("project.list", nil); r.Error != "" {
		t.Fatalf("depois de religar: %s", r.Error)
	}

	// «Desligar» fecha a ligação de propósito: não conta como queda.
	if _, r := f.u.do("link.disconnect", nil); r.Error != "" {
		t.Fatal(r.Error)
	}
	time.Sleep(300 * time.Millisecond)
	if got := f.s.status(); got.Connected || got.Reconnecting {
		t.Fatalf("desligar à mão não devia religar: %+v", got)
	}
	_, r := f.u.do("link.log", nil)
	var lg struct {
		Lines []string `json:"lines"`
	}
	json.Unmarshal(r.Result, &lg)
	all := strings.Join(lg.Lines, "\n")
	for _, want := range []string{"ligação ao hub caiu", "restabelecida", "desligado do hub"} {
		if !strings.Contains(all, want) {
			t.Fatalf("o registo não tem %q:\n%s", want, all)
		}
	}
	if n := strings.Count(all, "ligação ao hub caiu"); n != 1 {
		t.Fatalf("o registo conta %d quedas, houve uma:\n%s", n, all)
	}
}

// link.check: a interface desconfia da ligação e não espera pelo ping seguinte.
func TestLinkCheck(t *testing.T) {
	oldDelays, oldPing, oldCheck := retryDelays, pingEvery, checkWait
	retryDelays, pingEvery, checkWait = []time.Duration{time.Hour}, time.Hour, 300*time.Millisecond
	t.Cleanup(func() { retryDelays, pingEvery, checkWait = oldDelays, oldPing, oldCheck })

	var px *stallProxy
	f := startLinked(t, func(hubAddr string) string {
		px = newStallProxy(t, hubAddr)
		return px.ln.Addr().String()
	})
	status := func(what string) Status {
		t.Helper()
		_, r := f.u.do("link.check", nil)
		if r.Error != "" {
			t.Fatalf("%s: %s", what, r.Error)
		}
		var st Status
		json.Unmarshal(r.Result, &st)
		return st
	}
	// Com a ligação boa, o ping passa e nada muda.
	if st := status("ligação boa"); !st.Connected || st.Reconnecting {
		t.Fatalf("ligação boa: %+v", st)
	}

	// A rede deixa de passar dados sem fechar nada: só o check dá por isso.
	px.stalled.Store(true)
	start := time.Now()
	st := status("ligação morta")
	if st.Connected || !st.Reconnecting {
		t.Fatalf("ligação morta: %+v", st)
	}
	if took := time.Since(start); took < 250*time.Millisecond || took > 2*time.Second {
		t.Fatalf("o check demorou %s (prazo de 300 ms)", took)
	}

	// A rede volta. A tentativa seguinte seria daqui a uma hora: o check antecipa-a.
	px.stalled.Store(false)
	time.Sleep(100 * time.Millisecond)
	if got := f.s.status(); got.Connected {
		t.Fatal("religou sem ninguém pedir")
	}
	status("antecipa a tentativa")
	f.u.waitStatus("religado", func(s Status) bool { return s.Connected && !s.Reconnecting })
	if _, r := f.u.do("project.list", nil); r.Error != "" {
		t.Fatalf("depois de religar: %s", r.Error)
	}

	// Sem ligação e sem tentativas (o utilizador desligou), o check não liga nada.
	if _, r := f.u.do("link.disconnect", nil); r.Error != "" {
		t.Fatal(r.Error)
	}
	if st := status("desligado"); st.Connected || st.Reconnecting {
		t.Fatalf("desligado: %+v", st)
	}
}

func TestLogRing(t *testing.T) {
	var none *LogRing
	if got := none.Lines(); got == nil || len(got) != 0 {
		t.Fatalf("anel nil: %#v", got)
	}
	r := &LogRing{}
	lg := log.New(io.MultiWriter(io.Discard, r), "", 0)
	for i := 1; i <= logRingLines+25; i++ {
		lg.Printf("linha %d", i)
	}
	got := r.Lines()
	if len(got) != logRingLines {
		t.Fatalf("ficaram %d linhas, o limite é %d", len(got), logRingLines)
	}
	if got[0] != "linha 26" || got[len(got)-1] != fmt.Sprintf("linha %d", logRingLines+25) {
		t.Fatalf("primeira=%q última=%q", got[0], got[len(got)-1])
	}
	got[0] = "alterada por quem leu"
	if r.Lines()[0] != "linha 26" {
		t.Fatal("Lines devolveu a lista interna")
	}
}

// Os tempos verdadeiros de voltar a ligar: a primeira tentativa é quase
// imediata, as esperas só crescem e nunca passam de meio minuto.
func TestRetryDelays(t *testing.T) {
	if len(retryDelays) < 3 || retryDelays[0] > time.Second {
		t.Fatalf("a primeira tentativa demora %v", retryDelays)
	}
	for i := 1; i < len(retryDelays); i++ {
		if retryDelays[i] < retryDelays[i-1] {
			t.Fatalf("as esperas não crescem: %v", retryDelays)
		}
	}
	if last := retryDelays[len(retryDelays)-1]; last > 30*time.Second {
		t.Fatalf("a espera mais longa é %s", last)
	}
	if checkWait > 5*time.Second || pingEvery > 20*time.Second {
		t.Fatalf("checkWait=%s pingEvery=%s", checkWait, pingEvery)
	}
}
