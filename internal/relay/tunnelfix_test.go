package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/rafaellucena31/controller/internal/memshare"
	"github.com/rafaellucena31/controller/internal/secure"
)

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("a espera não terminou")
		var zero T
		return zero
	}
}

// TestAuthGateBegin: enquanto a chave não foi aceite, só há uma tentativa
// de cada vez (as outras esperam pelo resultado); depois de aceite,
// correm em paralelo; depois de uma recusa, ninguém tenta antes da espera.
func TestAuthGateBegin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &authGate{}
		ctx := context.Background()
		end1, err := g.begin(ctx)
		if err != nil {
			t.Fatal(err)
		}

		got := make(chan func(int), 5)
		for range 5 {
			go func() {
				end, err := g.begin(ctx)
				if err != nil {
					t.Error(err)
				}
				got <- end
			}()
		}
		synctest.Wait()
		if len(got) != 0 {
			t.Fatal("outra tentativa começou antes de a primeira acabar")
		}
		end1(gateOther) // nada se sabe da chave: a vez passa a um dos outros
		var second func(int)
		select {
		case second = <-got:
		case <-time.After(2 * time.Second):
			t.Fatal("ninguém ficou com a vez")
		}
		synctest.Wait()
		if len(got) != 0 {
			t.Fatal("duas tentativas por confirmar ao mesmo tempo")
		}
		second(gateOK) // a chave foi aceite: os restantes seguem todos
		for range 4 {
			select {
			case end := <-got:
				end(gateOK)
			case <-time.After(2 * time.Second):
				t.Fatal("depois de aceite, as tentativas não seguiram")
			}
		}
		if end, err := g.begin(ctx); err != nil {
			t.Fatal(err)
		} else {
			end(gateRefused)
		}
		_, err = g.begin(ctx)
		var we *gateWaitError
		if !errors.As(err, &we) || !errors.Is(err, ErrTunnelAuth) || we.d <= 0 {
			t.Fatalf("depois da recusa: %v", err)
		}

		// Quem espera pela vez desiste pelo seu ctx.
		h := &authGate{}
		endH, _ := h.begin(ctx)
		defer endH(gateOther)
		cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if _, err := h.begin(cctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("à espera da vez: %v", err)
		}
	})
}

// TestRoomFirstWave: vários listeners e a memória a arrancar ao mesmo
// tempo com um token errado fazem uma só tentativa no relay (cada uma
// contava no limitador dele).
func TestRoomFirstWave(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	bad := Options{URL: "ws" + strings.TrimPrefix(tr.ts.URL, "http"), Room: "sala", Token: "outro-token-qualquer-com-tamanho"}
	var wg sync.WaitGroup
	var auth atomic.Int32
	for range 6 {
		wg.Go(func() {
			if _, err := connect(context.Background(), bad, roleListen); errors.Is(err, ErrTunnelAuth) {
				auth.Add(1)
			}
		})
	}
	wg.Go(func() {
		if _, err := tr.client(t, bad.Token).Caps(context.Background()); errors.Is(err, ErrTunnelAuth) {
			auth.Add(1)
		}
	})
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	receive(t, done)
	if n := tr.upgrades.Load(); n != 1 || auth.Load() != 7 {
		t.Fatalf("%d upgrades (quero 1), %d de 7 com o token recusado", n, auth.Load())
	}
}

// flipConn estraga o último byte de cada escrita (a resposta ao handshake).
type flipConn struct{ net.Conn }

func (c flipConn) Write(p []byte) (int, error) {
	q := bytes.Clone(p)
	q[len(q)-1] ^= 1
	return c.Conn.Write(q)
}

// TestBadHandshakeNoWait: uma resposta ao handshake estragada (sem o
// fecho antes da resposta) não é «token recusado» e não põe ninguém à
// espera: a tentativa seguinte vai ao relay.
func TestBadHandshakeNoWait(t *testing.T) {
	ts, n := fakeTunnelServer(t, func(ws *websocket.Conn, raw net.Conn) {
		secure.Server(flipConn{raw}, tunnelKey(testToken))
	})
	o := Options{URL: "ws" + strings.TrimPrefix(ts.URL, "http"), Room: "sala", Token: testToken}
	for i := range 2 {
		_, err := connect(context.Background(), o, roleListen)
		if !errors.Is(err, errTunnelBadHandshake) || errors.Is(err, ErrTunnelAuth) {
			t.Fatalf("sala, %dª vez: %v", i+1, err)
		}
	}
	mc, err := MemClientFor(ts.URL, "", testToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mc.Caps(context.Background()); !errors.Is(err, errTunnelBadHandshake) || errors.Is(err, ErrTunnelAuth) {
		t.Fatalf("memória: %v", err)
	}
	if n.Load() != 3 {
		t.Fatalf("%d tentativas no relay; quero 3", n.Load())
	}
}

// TestMemClientRetire: um token novo para o mesmo relay, a meio da
// abertura de um túnel com o antigo, não fica à espera dela e cancela-a:
// quem esperava por ela recebe logo «a configuração mudou», e o cliente
// antigo não volta a ligar.
func TestMemClientRetire(t *testing.T) {
	started := make(chan struct{})
	closed := make(chan error, 1)
	ts, n := fakeTunnelServer(t, func(ws *websocket.Conn, raw net.Conn) {
		raw.SetReadDeadline(time.Now().Add(4 * time.Second))
		var b [1]byte
		if _, err := io.ReadFull(raw, b[:]); err != nil {
			closed <- err
			return
		}
		close(started)
		_, err := io.Copy(io.Discard, raw)
		closed <- err
	})
	old, err := MemClientFor(ts.URL, "", testToken)
	if err != nil {
		t.Fatal(err)
	}
	res := make(chan error, 1)
	go func() {
		_, err := old.Caps(context.Background())
		res <- err
	}()
	receive(t, started)
	start := time.Now()
	if _, err := MemClientFor(ts.URL, "", "outro-token-qualquer-com-tamanho"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("o token novo esperou pela abertura antiga (%s)", d)
	}
	select {
	case err := <-res: // antes de o relay responder: a abertura foi cancelada
		if !errors.Is(err, errClientRetired) {
			t.Fatalf("pedido no cliente retirado: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a abertura antiga não foi cancelada")
	}
	var ne net.Error
	if err := receive(t, closed); errors.As(err, &ne) && ne.Timeout() {
		t.Fatal(err)
	}
	old.mu.Lock()
	tun := old.tun
	old.mu.Unlock()
	if tun != nil {
		t.Fatal("o túnel antigo ficou instalado")
	}

	if _, err := old.Caps(context.Background()); !errors.Is(err, errClientRetired) || n.Load() != 1 {
		t.Fatalf("depois: %v, %d ligações ao relay (quero 1: o retirado não volta a ligar)", err, n.Load())
	}
}

// Se o handshake acabou antes da retirada, mas a publicação só ocorre
// depois, também esse túnel é fechado.
func TestMemClientRetireAfterHandshake(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	c := tr.client(t, testToken)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	d := &memDialWait{done: make(chan struct{}), cancel: cancel}
	c.dialing = d
	tun, err := c.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.retire()
	go c.finishDial(d, tun, nil)
	receive(t, d.done)
	if d.err != errClientRetired || d.t != nil || c.tun != nil {
		t.Fatalf("publicação após retirada: %+v", d)
	}
	receive(t, tun.done)
	waitFree(t, tr.hub, 4*time.Second)
}

// TestMemTunSlots: com o escritor parado, só memTunQueue pedidos montam o
// pacote; os outros esperam antes de o montar. Quando o túnel cai, as
// vagas e os pacotes da fila são largados.
func TestMemTunSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		queue := make(chan memTunWrite, memTunQueue)
		tun, _ := pipeTunQ(t, queue, true) // o outro lado nunca lê: a 1.ª escrita fica presa
		var mounted atomic.Int32
		tun.encode = func(h tunnelHead, b []byte) ([]byte, error) { mounted.Add(1); return encodePacket(h, b) }
		const n = 3 * memTunQueue
		var wg sync.WaitGroup
		for range n {
			tun.acquire()
			wg.Go(func() {
				tun.roundTrip(context.Background(), tunnelHead{Method: http.MethodPost, Path: "/x"}, make([]byte, 64<<10))
			})
		}
		synctest.Wait()
		if mounted.Load() != memTunQueue {
			t.Fatalf("%d codificações", mounted.Load())
		}
		if len(tun.slots) != memTunQueue || len(queue) != memTunQueue-1 {
			t.Fatalf("%d vagas, %d na fila", len(tun.slots), len(queue))
		}
		tun.fail(errors.New("caiu"))
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("os pedidos não acabaram")
		}
		synctest.Wait()
		if len(tun.slots) != 0 || len(queue) != 0 {
			t.Fatalf("ficaram %d vagas e %d pacotes", len(tun.slots), len(queue))
		}
	})
}

// fakeLink é uma ponta de sala falsa: lê de in (fechado: EOF), guarda o
// que lhe escrevem, e ready espera por gate (se houver).
type fakeLink struct {
	in        chan []byte
	gate      chan struct{}
	entered   chan struct{}
	failReady bool
	failAt    int
	closed    atomic.Bool
	done      chan struct{}
	mu        sync.Mutex
	got       [][]byte
	dropped   atomic.Bool // fechada com «a outra caiu»
}

func (l *fakeLink) read(ctx context.Context) ([]byte, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case b, ok := <-l.in:
		if !ok {
			return nil, io.EOF
		}
		return b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *fakeLink) write(_ context.Context, b []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed.Load() || len(l.got)+1 == l.failAt {
		return net.ErrClosed
	}
	l.got = append(l.got, b)
	return nil
}

func (l *fakeLink) ready(ctx context.Context) error {
	if l.entered != nil {
		close(l.entered)
	}
	if l.gate != nil {
		select {
		case <-l.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if l.failReady {
		return net.ErrClosed
	}
	return nil
}

func (l *fakeLink) refuse(context.Context, bool) {}
func (l *fakeLink) ping(context.Context) error   { return nil }
func (l *fakeLink) close() {
	if l.closed.CompareAndSwap(false, true) && l.done != nil {
		close(l.done)
	}
}
func (l *fakeLink) drop()     { l.dropped.Store(true); l.close() }
func (l *fakeLink) closeNow() { l.close() }

func (l *fakeLink) received() [][]byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.got
}

// waiting conta as pontas à espera na sala.
func (h *Hub) waiting(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.rooms[name]; r != nil {
		return len(r.listeners) + len(r.dialers)
	}
	return 0
}

// TestPumpKeepsQueue: uma ponta que escreve e sai logo depois do
// emparelhamento, enquanto o aviso à outra ainda não acabou, não perde o
// que escreveu: segue quando a outra fica pronta.
func TestPumpKeepsQueue(t *testing.T) {
	for _, test := range []struct {
		name      string
		failAt    int
		failReady bool
		want      int
	}{
		{"normal", 0, false, 2}, {"erro na segunda escrita", 2, false, 1}, {"falha do aviso", 0, true, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := NewHub(HubConfig{Token: testToken})
			a := &fakeLink{done: make(chan struct{}), in: make(chan []byte, 2), entered: make(chan struct{})}
			b := &fakeLink{done: make(chan struct{}), in: make(chan []byte), entered: make(chan struct{}), gate: make(chan struct{}), failAt: test.failAt, failReady: test.failReady}
			var wg sync.WaitGroup
			run := func(l *fakeLink, role string) context.Context {
				ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
				wg.Go(func() {
					defer cancel()
					h.meet(ctx, cancel, l, "sala", "sala x", role, "127.0.0.1", 5*time.Second)
				})
				return ctx
			}
			eof := run(a, roleListen)
			run(b, roleDial)
			receive(t, a.entered)
			receive(t, b.entered)
			a.in <- []byte("últimas ")
			a.in <- []byte("palavras")
			close(a.in)
			receive(t, eof.Done()) // readLoop já fechou a fila antes de b ficar pronta
			if eof.Err() != context.Canceled {
				t.Fatal("a origem não chegou ao fim")
			}
			close(b.gate)
			done := make(chan struct{})
			go func() { wg.Wait(); close(done) }()
			receive(t, done)
			got := b.received()
			if len(got) != test.want || (len(got) > 0 && string(got[0]) != "últimas ") || (len(got) > 1 && string(got[1]) != "palavras") {
				t.Fatalf("b recebeu %q", got)
			}
			if !b.closed.Load() || b.dropped.Load() != (test.want != 2) || (test.failReady && !a.dropped.Load()) {
				t.Fatalf("fecho de b=%v, quedas a=%v b=%v", b.closed.Load(), a.dropped.Load(), b.dropped.Load())
			}
		})
	}
}

// TestTunnelBudgetReadsOnly: só as respostas de leitura (GET, HEAD) contam
// no orçamento; a de um pedido que muda o estado (aqui, com o orçamento
// esgotado) sai na mesma, para o hub saber o que aconteceu.
func TestTunnelBudgetReadsOnly(t *testing.T) {
	tr := startTunnel(t, HubConfig{TunnelMemory: 1 << 20, budgetWait: 100 * time.Millisecond,
		MemWrap: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/mem" {
					next.ServeHTTP(w, r)
					return
				}
				w.Write([]byte("feito: " + r.Method))
			})
		}})
	if !tr.hub.tunBudget.tryTake(1 << 20) {
		t.Fatal("orçamento")
	}
	defer tr.hub.tunBudget.give(1 << 20)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c := tr.client(t, testToken)
	id, read := memshare.NewID(), memshare.NewToken()
	if err := c.Register(ctx, testToken, id, read, memshare.NewToken()); err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(filepath.Join(tr.hub.cfg.Mem.cfg.Dir, id, memStateFile))
	if err != nil || !bytes.Contains(state, []byte(memshare.TokenHash(read))) {
		t.Fatalf("registo não persistiu: %v", err)
	}
	for _, c := range []struct {
		method string
		status int
	}{{http.MethodPost, http.StatusOK}, {http.MethodPut, http.StatusOK}, {http.MethodDelete, http.StatusOK},
		{http.MethodGet, http.StatusServiceUnavailable}, {http.MethodHead, http.StatusServiceUnavailable}} {
		sc, raw, err := rawTunnel(ctx, tr.ts.URL, tunnelKey(testToken), nil)
		if err != nil {
			t.Fatal(err)
		}
		// O primeiro pacote de um túnel não espera pelo orçamento.
		if err := sc.WriteMessage(mustPacket(t, tunnelHead{ID: 1, Method: c.method, Path: "/v1/mem/x"}, nil)); err != nil {
			t.Fatal(err)
		}
		raw.SetReadDeadline(time.Now().Add(5 * time.Second))
		m, err := sc.ReadMessage()
		if err != nil {
			t.Fatalf("%s: %v", c.method, err)
		}
		h, body, _ := decodePacket(m)
		if h.Status != c.status || (c.status == http.StatusOK && string(body) != "feito: "+c.method) {
			t.Fatalf("%s: %d %q", c.method, h.Status, body)
		}
		raw.Close()
	}
}

// TestTunnelBudgetRoomOpens: com o orçamento da memória esgotado, as salas
// abrem e passam dados na mesma (não contam nele).
func TestTunnelBudgetRoomOpens(t *testing.T) {
	tr := startTunnel(t, HubConfig{TunnelMemory: 1 << 20, budgetWait: 100 * time.Millisecond, DialWait: 3 * time.Second})
	if !tr.hub.tunBudget.tryTake(1 << 20) {
		t.Fatal("orçamento")
	}
	defer tr.hub.tunBudget.give(1 << 20)
	o := Options{URL: "ws" + strings.TrimPrefix(tr.ts.URL, "http"), Room: "cheia", Token: testToken}
	echoRoom(t, o)

	c := dialT(t, o)
	msg := bytes.Repeat([]byte("eco "), 50<<10) // 200 KiB
	go c.Write(msg)
	got := make([]byte, len(msg))
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("eco com o orçamento esgotado: %v", err)
	}
}

// TestTunnelMaxAndBig: o relay respeita o Max do pedido: um corpo maior
// não é guardado (a escrita falha logo) e a resposta vem marcada Big, sem
// corpo; o cliente dá ErrTooLarge.
func TestTunnelMaxAndBig(t *testing.T) {
	var wrote atomic.Int64
	tr := startTunnel(t, HubConfig{MemWrap: func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(memshare.HeaderMem, "1")
			chunk := make([]byte, 100)
			for range 6000 { // 600 KB, mais do que o maior manifesto
				if _, err := w.Write(chunk); err != nil {
					return
				}
				wrote.Add(100)
			}
		})
	}})
	sc, raw, err := rawTunnel(context.Background(), tr.ts.URL, tunnelKey(testToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := sc.WriteMessage(mustPacket(t, tunnelHead{ID: 1, Method: http.MethodGet, Path: "/v1/mem/x", Max: 1000}, nil)); err != nil {
		t.Fatal(err)
	}
	raw.SetReadDeadline(time.Now().Add(5 * time.Second))
	m, err := sc.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	h, body, _ := decodePacket(m)
	if !h.Big || len(body) != 0 || wrote.Load() != 1000 {
		t.Fatalf("Max 1000: Big=%v, %d bytes de corpo, %d escritos", h.Big, len(body), wrote.Load())
	}

	wrote.Store(0)
	c := tr.client(t, testToken)
	id, tok := memshare.NewID(), memshare.NewToken()
	if _, _, _, err := c.Manifest(context.Background(), id, tok, ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("manifesto grande: %v", err)
	}
	if wrote.Load() > memshare.MaxManifest {
		t.Fatalf("o relay guardou %d bytes (o máximo do manifesto é %d)", wrote.Load(), memshare.MaxManifest)
	}
}

// TestRoomBigLegacyMessage: uma mensagem antiga grande (até maxFrame) chega
// a uma ponta nova em mensagens que ela aceita (roomChunk).
func TestRoomBigLegacyMessage(t *testing.T) {
	o := startHub(t, func(c *HubConfig) { c.LegacyRooms = true; c.DialWait = 5 * time.Second })
	o.Room = "grande"
	l := listen(t, o)
	lc := make(chan net.Conn, 1)
	go func() { c, _ := l.Accept(); lc <- c }()

	ws, err := legacyWS(o, roleDial)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	lconn := receive(t, lc)
	if lconn == nil {
		t.Fatal("a escuta falhou")
	}
	defer lconn.Close()
	msg := bytes.Repeat([]byte("0123456789"), 50<<10) // 500 KiB numa só mensagem
	if err := ws.Write(context.Background(), websocket.MessageBinary, msg); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(msg))
	lconn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(lconn, got); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("mensagem grande: %v", err)
	}
}

// TestTunnelURLSchemes: sem TLS só para a própria máquina, e nunca com pin.
func TestTunnelURLSchemes(t *testing.T) {
	for _, c := range []struct {
		url, pin string
		ok       bool
	}{
		{"wss://relay.exemplo", "", true},
		{"https://relay.exemplo", "", true},
		{"ws://127.0.0.1:8080", "", true},
		{"ws://localhost:8080", "", true},
		{"ws://[::1]:8080", "", true},
		{"http://127.0.0.1", "", true},
		{"ws://relay.exemplo", "", false},
		{"http://192.168.1.10:8080", "", false},
		{"ws://127.0.0.1:8080", strings.Repeat("ab", 32), false},
	} {
		_, err := Options{URL: c.url, Pin: c.pin}.tunnelURL()
		if (err == nil) != c.ok {
			t.Errorf("%s (pin %v): %v", c.url, c.pin != "", err)
		}
	}
}

// TestTunnelDeliverFailConcurrent: a entrega e o fecho ao mesmo tempo, a
// competir com a saída do pedido da espera: o pedido acaba sempre, com a
// resposta certa ou com um erro (nunca preso, nunca com outra resposta).
func TestTunnelDeliverFailConcurrent(t *testing.T) {
	for range 300 {
		tun, _ := pipeTunQ(t, make(chan memTunWrite), false)
		tun.acquire()
		res := make(chan error, 1)
		go func() {
			rh, body, err := tun.roundTrip(t.Context(), tunnelHead{Method: http.MethodPost, Path: "/v1/mem/x/commit"}, nil)
			if err == nil && (rh.Status != 200 || string(body) != "ok") {
				err = fmt.Errorf("resposta trocada: %+v %q", rh, body)
			}
			res <- err
		}()
		w := receive(t, tun.queue)
		<-tun.slots
		h, _, _ := decodePacket(w.pkt)
		failure := errors.New("fechou")
		delivered := make(chan bool, 1)
		start := make(chan struct{})
		go func() { <-start; delivered <- tun.deliver(tunnelHead{ID: h.ID, Status: 200}, []byte("ok")) }()
		go func() { <-start; tun.fail(failure) }()
		close(start)
		var want error
		if !receive(t, delivered) {
			want = failure
		}
		if err := receive(t, res); err != want {
			t.Fatalf("resultado %v, quero %v", err, want)
		}
	}
}

// TestWSEndCloseStuck: o fecho limpo com uma trama da outra ponta a meio
// (que nunca acaba) não fica preso: passado closeGrace, a ligação é
// cortada.
func TestWSEndCloseStuck(t *testing.T) {
	sent := make(chan struct{})
	took := make(chan time.Duration, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		end, err := acceptWS(w, r)
		if err != nil {
			return
		}
		select {
		case <-sent:
		case <-time.After(3 * time.Second):
			return
		}
		end.grace = 300 * time.Millisecond
		start := time.Now()
		end.close(websocket.StatusNormalClosure)
		took <- time.Since(start)
	}))
	defer ts.Close()
	client, under := recordDial(context.Background(), &http.Client{Transport: &http.Transport{}})
	ws, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(ts.URL, "http"), &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	// Por baixo do WebSocket: o início de uma trama binária de 100 bytes
	// (com a máscara do cliente), só com 10.
	if _, err := under().Write(append([]byte{0x82, 0x80 | 100, 1, 2, 3, 4}, make([]byte, 10)...)); err != nil {
		t.Fatal(err)
	}
	close(sent)
	select {
	case d := <-took:
		if d > 2*time.Second {
			t.Fatalf("o fecho demorou %s", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("o fecho ficou preso")
	}
}
