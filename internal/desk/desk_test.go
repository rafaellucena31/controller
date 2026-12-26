package desk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"app/internal/hub"
	"app/internal/link"
	"app/internal/relay"
	"app/internal/screen"
	"app/internal/secure"
	"fmt"
)

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("não aconteceu: " + what)
}

// O caminho todo, com um hub verdadeiro: a app vê o ecrã de uma máquina pelo
// servidor dela, e o servidor volta sozinho quando a ligação cai.
func TestThroughHub(t *testing.T) {
	defer func(a, b time.Duration) { retryMin, retryMax = a, b }(retryMin, retryMax)
	retryMin, retryMax = 20*time.Millisecond, 20*time.Millisecond
	psk := secure.DeriveKey("password-de-teste")
	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Config{PSK: psk, Store: st})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			go h.ServeConn(c)
		}
	}()

	const inst = "instancia-a-0001"
	var lost atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go Serve(ctx, Config{PSK: psk, Instance: inst, Host: "PC-ALS", HubAddr: ln.Addr().String(), Logf: t.Logf,
		Lost: func() { lost.Add(1) },
		Call: func(_ context.Context, m string, data []byte) ([]byte, error) {
			return json.Marshal(map[string]string{"de": m, "corpo": string(data)})
		}})

	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	sc, err := secure.Client(raw, psk)
	if err != nil {
		t.Fatal(err)
	}
	app := link.New(sc)
	go app.Serve()
	defer app.Close()
	call := func(name, body string) (string, error) {
		b, err := app.Call(ctx, name, []byte(body), nil)
		return string(b), err
	}
	if _, err := call("hub.hello", `{"instance":"`+inst+`"}`); err != nil {
		t.Fatal(err)
	}
	st.SeeMachine(hub.Machine{ID: "maq-als-0001", Name: "ALS", Host: "pc-als", Kind: hub.KindDesktop, Instance: inst})
	offered := func() bool {
		s, _ := call("machine.list", `{}`)
		return strings.Contains(s, `"screen_server":true`)
	}
	until(t, "o servidor oferecer o ecrã", offered)
	out, err := call("screen.start", `{"machine":"maq-als-0001"}`)
	if err != nil || !strings.Contains(out, "screen.start") || !strings.Contains(out, "outro dispositivo") {
		t.Fatalf("%s %v", out, err)
	}

	mu.Lock()
	first := conns[0]
	if first.RemoteAddr().String() == raw.LocalAddr().String() {
		first = conns[1]
	}
	mu.Unlock()
	first.Close()
	until(t, "a sessão acabar com a ligação", func() bool { return lost.Load() == 1 })
	until(t, "o servidor voltar", offered)
}

// helper lança o ajudante dentro do teste, com os pipes verdadeiros.
func helper(call func(context.Context, string, []byte) ([]byte, error), killed *atomic.Int32) func(place) (*proc, error) {
	return func(place) (*proc, error) {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		go func() { RunHelper(inR, outW, call); outW.Close() }()
		return &proc{in: inW, out: outR, kill: func() { killed.Add(1) }}, nil
	}
}

func TestRemote(t *testing.T) {
	var killed, launched atomic.Int32
	var who atomic.Uint32
	who.Store(1)
	hold := make(chan struct{})
	call := func(ctx context.Context, m string, data []byte) ([]byte, error) {
		switch m {
		case "screen.start":
			return []byte(`{"session":"s1"}`), nil
		case "screen.frame":
			select {
			case <-hold:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case "screen.stop":
			return nil, screen.ErrIdle
		}
		return json.Marshal(m)
	}
	run := helper(call, &killed)
	r := &Remote{Logf: t.Logf, idle: time.Minute,
		where: func() (place, error) {
			if who.Load() == 0 {
				return place{}, errors.New("ninguém")
			}
			return place{session: who.Load()}, nil
		},
		launch: func(at place) (*proc, error) { launched.Add(1); return run(at) }}

	// Sem sessão aberta não se lança nada.
	if _, err := r.Call(t.Context(), "screen.frame", []byte(`{"session":"s1"}`)); !errors.Is(err, screen.ErrOver) || launched.Load() != 0 {
		t.Fatalf("%v, lançados %d", err, launched.Load())
	}
	if out, err := r.Call(t.Context(), "screen.start", []byte(`{"viewer":"Tablet"}`)); err != nil || string(out) != `{"session":"s1"}` {
		t.Fatalf("%s %v", out, err)
	}
	// Uma imagem à espera não prende o rato.
	frame := make(chan string, 1)
	go func() {
		b, _ := r.Call(context.Background(), "screen.frame", []byte(`{"session":"s1"}`))
		frame <- string(b)
	}()
	time.Sleep(30 * time.Millisecond)
	if out, err := r.Call(t.Context(), "screen.input", []byte(`{"session":"s1"}`)); err != nil || string(out) != `"screen.input"` {
		t.Fatalf("%s %v", out, err)
	}
	close(hold)
	if got := <-frame; got != `"screen.frame"` {
		t.Fatalf("imagem: %s", got)
	}
	// O erro do ajudante chega tal como é.
	if _, err := r.Call(t.Context(), "screen.stop", []byte(`{"session":"s1"}`)); err == nil || err.Error() != screen.ErrIdle.Error() {
		t.Fatal(err)
	}
	// O mesmo ajudante serve outra vez; noutra sessão do Windows, outro.
	r.Call(t.Context(), "screen.start", []byte(`{}`))
	if launched.Load() != 1 {
		t.Fatalf("lançados: %d", launched.Load())
	}
	who.Store(2)
	r.Call(t.Context(), "screen.start", []byte(`{}`))
	if launched.Load() != 2 || killed.Load() != 1 {
		t.Fatalf("lançados %d, acabados %d", launched.Load(), killed.Load())
	}
	who.Store(0)
	if _, err := r.Call(t.Context(), "screen.start", []byte(`{}`)); err == nil {
		t.Fatal("sem ninguém na máquina")
	}
	// A ligação ao hub caiu.
	r.Close()
	if _, err := r.Call(t.Context(), "screen.frame", []byte(`{}`)); !errors.Is(err, screen.ErrOver) || killed.Load() != 2 {
		t.Fatalf("%v, acabados %d", err, killed.Load())
	}
}

// Um ajudante que morre não deixa ninguém à espera, e o seguinte arranca.
func TestRemoteDies(t *testing.T) {
	var killed atomic.Int32
	r := &Remote{Logf: t.Logf, idle: 200 * time.Millisecond, where: func() (place, error) { return place{session: 1}, nil },
		launch: func(place) (*proc, error) {
			inR, inW := io.Pipe()
			outR, outW := io.Pipe()
			go func() { io.ReadFull(inR, make([]byte, 5)); inR.Close(); outW.Close() }()
			return &proc{in: inW, out: outR, kill: func() { killed.Add(1) }}, nil
		}}
	if _, err := r.Call(t.Context(), "screen.start", []byte(`{}`)); err == nil || err.Error() != errHelper.Error() {
		t.Fatalf("%v", err)
	}
	r.launch = helper(func(context.Context, string, []byte) ([]byte, error) { return []byte(`{}`), nil }, &killed)
	if _, err := r.Call(t.Context(), "screen.start", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	// Ninguém pede mais nada: o ajudante sai.
	until(t, "o ajudante sair", func() bool { return killed.Load() == 2 })
}

// A máquina bloqueia-se e alguém entra, com a sessão do tablet aberta: ela
// continua, no ajudante certo de cada vez, e só o do início de sessão é que
// corre com o SYSTEM.
func TestRemoteFollowsLogin(t *testing.T) {
	var mu sync.Mutex
	at := place{session: 1, login: true} // acabada de reiniciar: ninguém entrou
	var got []string
	n, refuse := 0, 0
	r := &Remote{Logf: t.Logf, idle: time.Minute,
		where: func() (place, error) { mu.Lock(); defer mu.Unlock(); return at, nil }}
	var killed atomic.Int32
	r.launch = func(where place) (*proc, error) {
		n++
		id := string(rune('a' + n - 1))
		return helper(func(_ context.Context, m string, data []byte) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			if m == "screen.start" && refuse > 0 {
				refuse--
				return nil, errors.New("ainda não se deixa copiar")
			}
			got = append(got, id+" "+m+" "+string(data))
			return json.Marshal(map[string]string{"session": id})
		}, &killed)(where)
	}
	last := func() string { mu.Lock(); defer mu.Unlock(); return got[len(got)-1] }
	move := func(to place) { mu.Lock(); at = to; mu.Unlock() }
	ask := func(m, body string) error { _, err := r.Call(t.Context(), m, []byte(body)); return err }

	if err := ask("screen.start", `{"viewer":"Tablet"}`); err != nil {
		t.Fatal(err)
	}
	if err := ask("screen.input", `{"session":"a","events":[]}`); err != nil || last() != `a screen.input {"events":[],"session":"a"}` {
		t.Fatalf("%v %s", err, last())
	}
	// Entrou: à primeira o ambiente de trabalho ainda não se deixa copiar.
	move(place{session: 1})
	mu.Lock()
	refuse = 1
	mu.Unlock()
	if err := ask("screen.frame", `{"session":"a","have":7}`); err != nil || last() != `c screen.frame {"have":7,"session":"c"}` {
		t.Fatalf("%v %s", err, last())
	}
	mu.Lock()
	if s := got[len(got)-2]; s != `c screen.start {"viewer":"Tablet"}` {
		t.Fatalf("o nome de quem vê perdeu-se: %s", s)
	}
	mu.Unlock()
	// Bloqueou-se outra vez.
	move(place{session: 1, login: true})
	// O que se escreveu para o ecrã de antes não chega ao novo; o seguinte sim.
	if err := ask("screen.input", `{"session":"a","n":1}`); err != nil || last() != `d screen.start {"viewer":"Tablet"}` {
		t.Fatalf("%v %s", err, last())
	}
	if err := ask("screen.input", `{"session":"a"}`); err != nil || last() != `d screen.input {"session":"d"}` {
		t.Fatalf("%v %s", err, last())
	}
	// Ao entrar, o Windows fecha a sessão do ecrã de início e o ajudante morre
	// com ela, com um pedido de imagem a meio: quem vê não dá por nada.
	if err := ask("screen.frame", `{"session":"a"}`); err != nil {
		t.Fatal(err)
	}
	r.p.close()
	move(place{session: 2})
	if err := ask("screen.frame", `{"session":"a"}`); err != nil || last() != `e screen.frame {"session":"e"}` {
		t.Fatalf("%v %s", err, last())
	}
	r.p.close()
	if err := ask("screen.input", `{"session":"a"}`); err != nil || last() != `f screen.start {"viewer":"Tablet"}` {
		t.Fatalf("%v %s", err, last())
	}
	// Um id que não é o desta sessão não a apanha.
	if err := ask("screen.input", `{"session":"zz"}`); err != nil || last() != `f screen.input {"session":"zz"}` {
		t.Fatalf("%v %s", err, last())
	}
	// Parada, uma mudança de ecrã já não a reabre.
	if err := ask("screen.stop", `{"session":"a"}`); err != nil || last() != `f screen.stop {"session":"f"}` {
		t.Fatalf("%v %s", err, last())
	}
	move(place{session: 1})
	ask("screen.frame", `{"session":"a"}`)
	if n != 6 {
		t.Fatalf("reabriu: %d ajudantes", n)
	}
	r.Close()
}

// logLines junta o registo para os testes o lerem.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logLines) count(part string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.lines {
		if strings.Contains(s, part) {
			n++
		}
	}
	return n
}

// O hub da rede local não está ao alcance: o ecrã vai pelo relay. Quando o hub
// volta a estar ao alcance, passa para a ligação direta, mas só sem ninguém a
// ver. Um endereço local que atende sem ser o hub também leva ao relay.
func TestDirectFirstThenRelay(t *testing.T) {
	defer func(a, b, c, d, e time.Duration, f func(context.Context, relay.Options) (net.Conn, error)) {
		retryMin, retryMax, directWait, directEvery, directQuiet, dialRelay = a, b, c, d, e, f
	}(retryMin, retryMax, directWait, directEvery, directQuiet, dialRelay)
	retryMin, retryMax = 20*time.Millisecond, 20*time.Millisecond
	directWait, directEvery, directQuiet = 500*time.Millisecond, 20*time.Millisecond, 400*time.Millisecond

	psk := secure.DeriveKey("password-de-teste")
	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Config{PSK: psk, Store: st})
	serve := func(ln net.Listener) {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go h.ServeConn(c)
		}
	}
	// O «relay»: outra porta do mesmo hub.
	far, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer far.Close()
	go serve(far)
	var viaRelay atomic.Int32
	dialRelay = func(ctx context.Context, o relay.Options) (net.Conn, error) {
		viaRelay.Add(1)
		return (&net.Dialer{}).DialContext(ctx, "tcp", far.Addr().String())
	}
	// O endereço da rede local: primeiro atende quem não é o hub.
	near, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := near.Addr().String()
	go func() {
		for {
			c, err := near.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	const inst = "instancia-a-0001"
	var lg logLines
	var lost atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go Serve(ctx, Config{PSK: psk, Instance: inst, Host: "PC-ALS", HubAddr: addr, Logf: lg.printf,
		Relay: func() (relay.Options, error) {
			return relay.Options{URL: "wss://relay.exemplo", Room: "sala", Token: "t"}, nil
		},
		Lost: func() { lost.Add(1) },
		Call: func(_ context.Context, m string, data []byte) ([]byte, error) {
			return json.Marshal(map[string]string{"de": m})
		}})

	raw, err := net.Dial("tcp", far.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	sc, err := secure.Client(raw, psk)
	if err != nil {
		t.Fatal(err)
	}
	app := link.New(sc)
	go app.Serve()
	defer app.Close()
	call := func(name, body string) (string, error) {
		b, err := app.Call(ctx, name, []byte(body), nil)
		return string(b), err
	}
	if _, err := call("hub.hello", `{"instance":"`+inst+`"}`); err != nil {
		t.Fatal(err)
	}
	st.SeeMachine(hub.Machine{ID: "maq-als-0001", Name: "ALS", Host: "pc-als", Kind: hub.KindDesktop, Instance: inst})
	until(t, "o ecrã chegar ao hub pelo relay", func() bool { return lg.count("ligado ao hub pelo relay") == 1 })
	if viaRelay.Load() != 1 || lg.count("em direto") != 0 {
		t.Fatalf("relay %d vezes, registo %v", viaRelay.Load(), lg.lines)
	}

	// Sem hub no endereço local: nada muda.
	near.Close()
	time.Sleep(100 * time.Millisecond)
	if lg.count("ligado ao hub") != 1 || lost.Load() != 0 {
		t.Fatalf("mudou sem razão: %v", lg.lines)
	}

	// O hub aparece na rede local com alguém a ver o ecrã: espera.
	if out, err := call("screen.start", `{"machine":"maq-als-0001"}`); err != nil || !strings.Contains(out, "screen.start") {
		t.Fatalf("%s %v", out, err)
	}
	used := time.Now()
	near2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skip("a porta do teste foi ocupada entretanto: ", err)
	}
	defer near2.Close()
	go serve(near2)
	time.Sleep(150 * time.Millisecond)
	if lg.count("em direto") != 0 || lost.Load() != 0 {
		t.Fatalf("trocou de caminho com alguém a ver (%v depois do pedido): %v", time.Since(used), lg.lines)
	}
	// Sem ninguém a ver há algum tempo: passa para a direta, e o ecrã continua oferecido.
	until(t, "passar para a ligação direta", func() bool { return lg.count("ligado ao hub em direto") == 1 })
	if time.Since(used) < directQuiet {
		t.Fatalf("trocou cedo demais: %v", time.Since(used))
	}
	if lg.count("a passar para a ligação direta") != 1 || lg.count("sem ligação ao hub") != 0 || viaRelay.Load() != 1 {
		t.Fatalf("relay %d vezes, registo %v", viaRelay.Load(), lg.lines)
	}
	until(t, "o ecrã voltar a ser oferecido", func() bool {
		out, err := call("screen.start", `{"machine":"maq-als-0001"}`)
		return err == nil && strings.Contains(out, "screen.start")
	})
	// Em direto já não se procura outro caminho.
	time.Sleep(100 * time.Millisecond)
	if lg.count("ligado ao hub") != 2 {
		t.Fatalf("voltou a ligar sem razão: %v", lg.lines)
	}
}

// Sem relay, o endereço do hub é o único caminho, como sempre foi.
func TestDirectOnly(t *testing.T) {
	defer func(a, b, c time.Duration) { retryMin, retryMax, directWait = a, b, c }(retryMin, retryMax, directWait)
	retryMin, retryMax, directWait = 20*time.Millisecond, 20*time.Millisecond, 300*time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	var lg logLines
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go Serve(ctx, Config{PSK: secure.DeriveKey("x"), Instance: "instancia-a-0001", Host: "PC", HubAddr: addr, Logf: lg.printf,
		Call: func(context.Context, string, []byte) ([]byte, error) { return nil, nil }})
	until(t, "dizer que não chega ao hub", func() bool { return lg.count("sem ligação ao hub") == 1 })
	if lg.count("relay") != 0 {
		t.Fatalf("falou de um relay que não há: %v", lg.lines)
	}
}
