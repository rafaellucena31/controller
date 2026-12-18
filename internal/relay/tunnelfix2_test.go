package relay

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rafaellucena31/controller/internal/tunnelwire"
)

// shortGrace põe closeGrace curto durante o teste.
func shortGrace(t *testing.T, d time.Duration) {
	old := closeGrace
	closeGrace = d
	t.Cleanup(func() { closeGrace = old })
}

// waitFree espera que o relay liberte todas as vagas de ligação.
func waitFree(t *testing.T, h *Hub, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for len(h.sem) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("o relay ficou com %d vagas ocupadas", len(h.sem))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestTunnelLibraryCloseBounded: uma mensagem de texto (o tipo errado) a
// meio do handshake faz a biblioteca fechar sozinha, à espera do resto de
// uma trama que nunca chega; o prazo na ligação por baixo solta-a e a vaga
// do relay volta.
func TestTunnelLibraryCloseBounded(t *testing.T) {
	shortGrace(t, 300*time.Millisecond)
	tr := startTunnel(t, HubConfig{handshake: 300 * time.Millisecond})
	client, under := recordDial(&http.Client{Transport: &http.Transport{}})
	ws, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(tr.ts.URL, "http")+TunnelPath,
		&websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	// Uma trama de texto de 100 bytes (com a máscara do cliente), só com 10.
	if _, err := under().Write(append([]byte{0x81, 0x80 | 100, 1, 2, 3, 4}, make([]byte, 10)...)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if len(tr.hub.sem) != 1 {
		t.Fatalf("%d vagas ocupadas a meio", len(tr.hub.sem))
	}
	waitFree(t, tr.hub, 3*time.Second)
}

// TestTunnelUpgradeWithBody: um upgrade com corpo (que nunca acaba) é
// recusado logo, sem prender o relay.
func TestTunnelUpgradeWithBody(t *testing.T) {
	tr := startTunnel(t, HubConfig{handshake: 300 * time.Millisecond})
	c, err := net.Dial("tcp", strings.TrimPrefix(tr.ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nContent-Length: 100\r\n\r\n0123456789", TunnelPath)
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("upgrade com corpo: %v %v", resp, err)
	}
	waitFree(t, tr.hub, 3*time.Second)
}

// TestRoomPeerDroppedPropagates: a ponta que cai (sem o fecho limpo) depois
// de mandar dados: a outra recebe os dados e depois «a ligação à sala
// caiu», não um fim normal. Com o fecho limpo, o fim é io.EOF.
func TestRoomPeerDroppedPropagates(t *testing.T) {
	o := startHub(t, func(c *HubConfig) { c.LegacyRooms = true; c.DialWait = 5 * time.Second })
	for _, clean := range []bool{false, true} {
		o.Room = fmt.Sprintf("queda-%v", clean)
		l := listen(t, o)
		lc := make(chan net.Conn, 1)
		go func() { c, _ := l.Accept(); lc <- c }()
		time.Sleep(150 * time.Millisecond)
		ws, err := legacyWS(o, roleDial)
		if err != nil {
			t.Fatal(err)
		}
		lconn := <-lc
		if lconn == nil {
			t.Fatal("a escuta falhou")
		}
		if err := ws.Write(context.Background(), websocket.MessageBinary, []byte("antes da queda")); err != nil {
			t.Fatal(err)
		}
		if clean {
			ws.Close(websocket.StatusNormalClosure, "")
		} else {
			ws.CloseNow() // sem a trama de fecho
		}
		lconn.SetReadDeadline(time.Now().Add(10 * time.Second))
		got, err := io.ReadAll(lconn)
		if string(got) != "antes da queda" {
			t.Fatalf("limpo=%v: recebido %q (%v)", clean, got, err)
		}
		if clean && err != nil {
			t.Fatalf("fecho limpo: %v", err)
		}
		if !clean && !errors.Is(err, tunnelwire.ErrDropped) {
			t.Fatalf("queda: %v", err)
		}
		lconn.Close()
	}
}

// TestRoomsMapCleared: as salas emparelhadas e terminadas não ficam no
// mapa do relay.
func TestRoomsMapCleared(t *testing.T) {
	h := NewHub(HubConfig{Token: testToken, DialWait: 5 * time.Second})
	var wg sync.WaitGroup
	for i := range 30 {
		name := fmt.Sprintf("sala-%d", i)
		a := &fakeLink{in: make(chan []byte)}
		b := &fakeLink{in: make(chan []byte)}
		run := func(l *fakeLink, role string) {
			ctx, cancel := context.WithCancel(context.Background())
			wg.Go(func() {
				defer cancel()
				h.meet(ctx, cancel, l, name, name, role, "127.0.0.1", 5*time.Second)
			})
		}
		run(a, roleListen)
		for h.waiting(name) == 0 {
			time.Sleep(time.Millisecond)
		}
		run(b, roleDial)
		for h.waiting(name) != 0 { // emparelhou: a sala já saiu do mapa
			time.Sleep(time.Millisecond)
		}
		close(a.in)
		close(b.in)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("as salas não acabaram")
	}
	h.mu.Lock()
	n := len(h.rooms)
	h.mu.Unlock()
	if n != 0 {
		t.Fatalf("ficaram %d salas no mapa", n)
	}
}

// TestAuthGateGenerations: depois de uma recusa, o sucesso atrasado de uma
// tentativa que começou antes dela não tira a espera, e uma segunda recusa
// da mesma vaga não a dobra.
func TestAuthGateGenerations(t *testing.T) {
	g := &authGate{}
	ctx := context.Background()
	first, _ := g.begin(ctx)
	first(gateOK) // a chave foi aceite: as seguintes correm em paralelo
	var ends []func(int)
	for range 3 {
		e, err := g.begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ends = append(ends, e)
	}
	ends[0](gateRefused)
	ends[1](gateRefused) // a mesma vaga
	ends[2](gateOK)      // atrasado
	if _, err := g.begin(ctx); !errors.Is(err, ErrTunnelAuth) {
		t.Fatalf("o sucesso atrasado tirou a espera: %v", err)
	}
	g.mu.Lock()
	fails := g.fails
	g.mu.Unlock()
	if fails != 1 {
		t.Fatalf("%d recusas contadas para uma vaga; quero 1", fails)
	}
	// A desistência ganha à vez.
	h := &authGate{}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := h.begin(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("ctx cancelado: %v", err)
	}
}

// TestRoomROOMStrict: o pacote ROOM só com o caminho relativo e a consulta
// role; tudo o resto dá 400.
func TestRoomROOMStrict(t *testing.T) {
	o := startHub(t, nil)
	ok := "/v1/room/sala?role=dial"
	for _, c := range []struct {
		name string
		head tunnelHead
		body []byte
	}{
		{"corpo", tunnelHead{Path: ok}, []byte("x")},
		{"status", tunnelHead{Path: ok, Status: 200}, nil},
		{"cabeçalho", tunnelHead{Path: ok, Header: map[string]string{"a": "b"}}, nil},
		{"max", tunnelHead{Path: ok, Max: 10}, nil},
		{"big", tunnelHead{Path: ok, Big: true}, nil},
		{"absoluto", tunnelHead{Path: "https://outro/v1/room/sala?role=dial"}, nil},
		{"consulta a mais", tunnelHead{Path: ok + "&x=1"}, nil},
		{"consulta estragada", tunnelHead{Path: "/v1/room/sala?role=dial;x"}, nil},
		{"sem papel", tunnelHead{Path: "/v1/room/sala"}, nil},
		{"fragmento", tunnelHead{Path: ok + "#f"}, nil},
	} {
		sc, raw, err := rawTunnel(context.Background(), strings.Replace(o.URL, "ws", "http", 1), tunnelKey(testToken), nil)
		if err != nil {
			t.Fatal(err)
		}
		c.head.ID, c.head.Method = 1, tunnelRoomMethod
		if err := sc.WriteMessage(mustPacket(t, c.head, c.body)); err != nil {
			t.Fatal(err)
		}
		raw.SetReadDeadline(time.Now().Add(3 * time.Second))
		m, err := sc.ReadMessage()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if h, _, _ := decodePacket(m); h.Status != http.StatusBadRequest {
			t.Fatalf("%s: %+v", c.name, h)
		}
		raw.Close()
	}
}

// TestTunnelSmallAnswerLimit: a resposta de um pedido que muda o estado
// fica fora do orçamento, mas com um limite pequeno.
func TestTunnelSmallAnswerLimit(t *testing.T) {
	tr := startTunnel(t, HubConfig{MemWrap: func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write(make([]byte, tunnelSmallAnswer+1))
		})
	}})
	sc, raw, err := rawTunnel(context.Background(), tr.ts.URL, tunnelKey(testToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for i, m := range []string{http.MethodPost, http.MethodGet} {
		if err := sc.WriteMessage(mustPacket(t, tunnelHead{ID: uint64(i + 1), Method: m, Path: "/v1/mem/x"}, nil)); err != nil {
			t.Fatal(err)
		}
		raw.SetReadDeadline(time.Now().Add(5 * time.Second))
		msg, err := sc.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		h, body, _ := decodePacket(msg)
		if want := m == http.MethodPost; h.Big != want || (want && len(body) != 0) {
			t.Fatalf("%s: Big=%v, %d bytes", m, h.Big, len(body))
		}
	}
}

// TestRoomWriteDeadline: uma escrita de uma sala que passa o prazo (a outra
// ponta não lê) dá o erro do prazo, não «ligação fechada».
func TestRoomWriteDeadline(t *testing.T) {
	o := startHub(t, func(c *HubConfig) { c.DialWait = 5 * time.Second })
	l := listen(t, o)
	lc := make(chan net.Conn, 1)
	go func() { c, _ := l.Accept(); lc <- c }()
	time.Sleep(150 * time.Millisecond)
	dc := dialT(t, o)
	lconn := <-lc
	if lconn == nil {
		t.Fatal("a escuta falhou")
	}
	defer lconn.Close() // nunca lê
	dc.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
	chunk := make([]byte, 1<<20)
	start := time.Now()
	var err error
	for time.Since(start) < 20*time.Second {
		if _, err = dc.Write(chunk); err != nil {
			break
		}
	}
	var ne net.Error
	if !errors.Is(err, os.ErrDeadlineExceeded) || !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("escrita parada: %v", err)
	}
}

// TestWSEndCloseStuckTLS: o mesmo que TestWSEndCloseStuck, com o TLS do
// relay: a ligação cortada é a TCP por baixo do TLS.
func TestWSEndCloseStuckTLS(t *testing.T) {
	shortGrace(t, 300*time.Millisecond)
	took := make(chan time.Duration, 1)
	var under net.Conn
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		end, err := acceptWS(w, r)
		if err != nil {
			return
		}
		under = end.conn
		time.Sleep(200 * time.Millisecond)
		start := time.Now()
		end.close(websocket.StatusNormalClosure)
		took <- time.Since(start)
	}))
	defer ts.Close()
	cfg := ts.Client().Transport.(*http.Transport).TLSClientConfig
	var tc *tls.Conn
	tr := &http.Transport{DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := tls.Dial(network, addr, cfg)
		tc = c
		return c, err
	}}
	ws, _, err := websocket.Dial(context.Background(), "wss"+strings.TrimPrefix(ts.URL, "https"), &websocket.DialOptions{HTTPClient: &http.Client{Transport: tr}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, err := tc.Write(append([]byte{0x82, 0x80 | 100, 1, 2, 3, 4}, make([]byte, 10)...)); err != nil {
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
	if _, isTLS := under.(*tls.Conn); isTLS || under == nil {
		t.Fatalf("a ligação a cortar é %T; quero a TCP por baixo do TLS", under)
	}
}
