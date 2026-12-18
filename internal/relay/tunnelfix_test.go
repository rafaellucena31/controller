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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rafaellucena31/controller/internal/memshare"
	"github.com/rafaellucena31/controller/internal/secure"
)

// TestAuthGateBegin: enquanto a chave não foi aceite, só há uma tentativa
// de cada vez (as outras esperam pelo resultado); depois de aceite,
// correm em paralelo; depois de uma recusa, ninguém tenta antes da espera.
func TestAuthGateBegin(t *testing.T) {
	g := &authGate{}
	ctx := context.Background()
	end1, err := g.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var waiting atomic.Int32
	got := make(chan func(int), 5)
	for range 5 {
		go func() {
			waiting.Add(1)
			end, err := g.begin(ctx)
			if err != nil {
				t.Error(err)
			}
			got <- end
		}()
	}
	for waiting.Load() != 5 { // todos a caminho da vez
		time.Sleep(time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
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
	time.Sleep(100 * time.Millisecond)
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
	wg.Wait()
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
// código de recusa do relay) não é «token recusado» e não põe ninguém à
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
	release := make(chan struct{})
	closed := make(chan struct{})
	ts, n := fakeTunnelServer(t, func(ws *websocket.Conn, raw net.Conn) {
		<-release
		if _, err := secure.Server(raw, tunnelKey(testToken)); err != nil {
			return
		}
		raw.SetReadDeadline(time.Now().Add(10 * time.Second))
		io.Copy(io.Discard, raw) // até o cliente fechar
		close(closed)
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
	for n.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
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
	close(release)
	old.mu.Lock()
	tun := old.tun
	old.mu.Unlock()
	if tun != nil {
		t.Fatal("o túnel antigo ficou instalado")
	}
	var _ = closed
	if _, err := old.Caps(context.Background()); !errors.Is(err, errClientRetired) || n.Load() != 1 {
		t.Fatalf("depois: %v, %d ligações ao relay (quero 1: o retirado não volta a ligar)", err, n.Load())
	}
}

// TestMemTunSlots: com o escritor parado, só memTunQueue pedidos montam o
// pacote; os outros esperam antes de o montar. Quando o túnel cai, as
// vagas e os pacotes da fila são largados.
func TestMemTunSlots(t *testing.T) {
	queue := make(chan memTunWrite, memTunQueue)
	tun, _ := pipeTunQ(t, queue, true) // o outro lado nunca lê: a 1.ª escrita fica presa
	const n = 3 * memTunQueue
	var wg sync.WaitGroup
	for range n {
		tun.acquire()
		wg.Go(func() {
			tun.roundTrip(context.Background(), tunnelHead{Method: http.MethodPost, Path: "/x"}, make([]byte, 64<<10))
		})
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(tun.slots) < memTunQueue {
		if time.Now().After(deadline) {
			t.Fatalf("%d vagas ocupadas", len(tun.slots))
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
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
	deadline = time.Now().Add(5 * time.Second)
	for len(tun.slots) != 0 || len(queue) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("ficaram %d vagas e %d pacotes", len(tun.slots), len(queue))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// fakeLink é uma ponta de sala falsa: lê de in (fechado: EOF), guarda o
// que lhe escrevem, e ready espera por gate (se houver).
type fakeLink struct {
	in      chan []byte
	gate    chan struct{}
	mu      sync.Mutex
	got     [][]byte
	dropped atomic.Bool // fechada com «a outra caiu»
}

func (l *fakeLink) read(ctx context.Context) ([]byte, error) {
	select {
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
	l.got = append(l.got, b)
	return nil
}

func (l *fakeLink) ready(ctx context.Context) error {
	if l.gate != nil {
		select {
		case <-l.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (l *fakeLink) refuse(context.Context, bool) {}
func (l *fakeLink) ping(context.Context) error   { return nil }
func (l *fakeLink) close()                       {}
func (l *fakeLink) drop()                        { l.dropped.Store(true) }
func (l *fakeLink) closeNow()                    {}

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
	h := NewHub(HubConfig{Token: testToken, DialWait: 5 * time.Second})
	a := &fakeLink{in: make(chan []byte, 1)}
	b := &fakeLink{in: make(chan []byte), gate: make(chan struct{})}
	run := func(l peerLink, role string) chan struct{} {
		done := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			defer close(done)
			defer cancel()
			h.meet(ctx, cancel, l, "sala", "sala x", role, "127.0.0.1", 5*time.Second)
		}()
		return done
	}
	da := run(a, roleListen)
	for h.waiting("sala") == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	db := run(b, roleDial) // emparelha; o aviso a b fica preso
	time.Sleep(100 * time.Millisecond)
	a.in <- []byte("últimas palavras")
	close(a.in) // a sai
	time.Sleep(200 * time.Millisecond)
	close(b.gate) // só agora b fica pronta
	for _, d := range []chan struct{}{da, db} {
		select {
		case <-d:
		case <-time.After(5 * time.Second):
			t.Fatal("a sala não acabou")
		}
	}
	if got := b.received(); len(got) != 1 || string(got[0]) != "últimas palavras" {
		t.Fatalf("b recebeu %q", got)
	}
	if b.dropped.Load() {
		t.Fatal("a fechou limpo, mas b soube de uma queda")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.rooms) != 0 {
		t.Fatal("a sala ficou no mapa")
	}
}

// TestTunnelBudgetReadsOnly: só as respostas de leitura (GET, HEAD) contam
// no orçamento; a de um pedido que muda o estado (aqui, com o orçamento
// esgotado) sai na mesma, para o hub saber o que aconteceu.
func TestTunnelBudgetReadsOnly(t *testing.T) {
	tr := startTunnel(t, HubConfig{TunnelMemory: 1 << 20, budgetWait: 100 * time.Millisecond,
		MemWrap: func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte("feito: " + r.Method))
			})
		}})
	if !tr.hub.tunBudget.tryTake(1 << 20) {
		t.Fatal("orçamento")
	}
	defer tr.hub.tunBudget.give(1 << 20)
	ctx := context.Background()
	for _, c := range []struct {
		method string
		status int
	}{{http.MethodPost, http.StatusOK}, {http.MethodPut, http.StatusOK}, {http.MethodDelete, http.StatusOK},
		{http.MethodGet, http.StatusServiceUnavailable}} {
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
	time.Sleep(150 * time.Millisecond)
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
	time.Sleep(150 * time.Millisecond)
	ws, err := legacyWS(o, roleDial)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	lconn := <-lc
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
		go func() {
			w := <-tun.queue
			<-tun.slots
			h, _, _ := decodePacket(w.pkt)
			var wg sync.WaitGroup
			wg.Go(func() { tun.deliver(tunnelHead{ID: h.ID, Status: 200}, []byte("ok")) })
			wg.Go(func() { tun.fail(errors.New("fechou")) })
			wg.Wait()
		}()
		tun.acquire()
		res := make(chan error, 1)
		go func() {
			rh, body, err := tun.roundTrip(context.Background(), tunnelHead{Method: http.MethodPost, Path: "/v1/mem/x/commit"}, nil)
			if err == nil && (rh.Status != 200 || string(body) != "ok") {
				res <- fmt.Errorf("resposta trocada: %+v %q", rh, body)
				return
			}
			res <- nil // um erro (o túnel fechou) também é um fim certo
		}()
		select {
		case err := <-res:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("o pedido ficou preso")
		}
	}
}

// TestWSEndCloseStuck: o fecho limpo com uma trama da outra ponta a meio
// (que nunca acaba) não fica preso: passado closeGrace, a ligação é
// cortada.
func TestWSEndCloseStuck(t *testing.T) {
	old := closeGrace
	closeGrace = 300 * time.Millisecond
	defer func() { closeGrace = old }()
	took := make(chan time.Duration, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		end, err := acceptWS(w, r)
		if err != nil {
			return
		}
		time.Sleep(200 * time.Millisecond) // a trama a meio já chegou
		start := time.Now()
		end.close(websocket.StatusNormalClosure)
		took <- time.Since(start)
	}))
	defer ts.Close()
	client, under := recordDial(&http.Client{Transport: &http.Transport{}})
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
	select {
	case d := <-took:
		if d > 2*time.Second {
			t.Fatalf("o fecho demorou %s", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("o fecho ficou preso")
	}
}
