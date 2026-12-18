package relay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rafaellucena31/controller/internal/tunnelwire"
)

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

// Uma trama de texto incompleta leva a biblioteca a tentar fechar com
// 1003. O túnel corta a ligação sem deixar sair esse fecho nem reter a vaga.
func TestTunnelLibraryCloseBounded(t *testing.T) {
	tr := startTunnel(t, HubConfig{grace: 300 * time.Millisecond, handshake: 300 * time.Millisecond})
	client, under := recordDial(context.Background(), &http.Client{Transport: &http.Transport{}})
	ws, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(tr.ts.URL, "http")+TunnelPath,
		&websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if len(tr.hub.sem) != 1 {
		t.Fatalf("%d vagas ocupadas a meio", len(tr.hub.sem))
	}
	if _, err := under().Write(append([]byte{0x81, 0x80 | 100, 1, 2, 3, 4}, make([]byte, 10)...)); err != nil {
		t.Fatal(err)
	}
	waitFree(t, tr.hub, 3*time.Second)
	_, out := tr.tap.bytes()
	if data := afterUpgrade(t, out); len(data) != 0 {
		t.Fatalf("saíram dados após o upgrade: %x", data)
	}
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
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("upgrade com corpo: %v %v", resp, err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, err := br.ReadByte(); err != io.EOF {
		t.Fatalf("a ligação não terminou: %v", err)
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

		ws, err := legacyWS(o, roleDial)
		if err != nil {
			t.Fatal(err)
		}
		lconn := receive(t, lc)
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
		a := &fakeLink{in: make(chan []byte), entered: make(chan struct{})}
		b := &fakeLink{in: make(chan []byte), entered: make(chan struct{})}
		run := func(l *fakeLink, role string) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			wg.Go(func() {
				defer cancel()
				h.meet(ctx, cancel, l, name, name, role, "127.0.0.1", 5*time.Second)
			})
		}
		run(a, roleListen)
		run(b, roleDial)
		receive(t, a.entered)
		receive(t, b.entered)
		if h.waiting(name) != 0 {
			t.Fatal("sala emparelhada ainda no mapa")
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
		if h := tunnelwire.RoomCode(m); h != http.StatusBadRequest {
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
			n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/v1/mem/"))
			w.Write(bytes.Repeat([]byte{7}, n/2))
			w.Write(bytes.Repeat([]byte{7}, n-n/2))
		})
	}})
	sc, raw, err := rawTunnel(context.Background(), tr.ts.URL, tunnelKey(testToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, n := range []int{65535, 65536, 65537} {
		for i, m := range []string{http.MethodPost, http.MethodGet} {
			id := uint64(2*n + i)
			if err := sc.WriteMessage(mustPacket(t, tunnelHead{ID: id, Method: m, Path: fmt.Sprintf("/v1/mem/%d", n)}, nil)); err != nil {
				t.Fatal(err)
			}
			raw.SetReadDeadline(time.Now().Add(5 * time.Second))
			msg, err := sc.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			h, body, err := decodePacket(msg)
			big := m == http.MethodPost && n > 65536
			want := n
			if big {
				want = 0
			}
			if err != nil || h.ID != id || h.Status != 200 || h.Big != big || !bytes.Equal(body, bytes.Repeat([]byte{7}, want)) {
				t.Fatalf("%s %d: %+v, %d bytes, %v", m, n, h, len(body), err)
			}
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

	dc := dialT(t, o)
	lconn := receive(t, lc)
	if lconn == nil {
		t.Fatal("a escuta falhou")
	}
	defer lconn.Close() // nunca lê
	start := time.Now()
	dc.SetWriteDeadline(start.Add(500 * time.Millisecond))
	result := make(chan error, 1)
	go func() {
		chunk := make([]byte, 1<<20)
		for {
			if _, err := dc.Write(chunk); err != nil {
				result <- err
				return
			}
		}
	}()
	var err error
	select {
	case err = <-result:
		if d := time.Since(start); d < 450*time.Millisecond || d > 1500*time.Millisecond {
			t.Fatalf("prazo de 500 ms demorou %s", d)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("escrita presa depois do prazo")
	}
	var ne net.Error
	if !errors.Is(err, os.ErrDeadlineExceeded) || !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("escrita parada: %v", err)
	}
}

// No TLS, depois da trama de fecho WebSocket, bloquear o close_notify
// até o temporizador cortar a TCP.
type stuckListener struct{ net.Listener }
type stuckConn struct {
	net.Conn
	armed        atomic.Bool
	blocked, cut chan struct{}
	once         sync.Once
}

func (l stuckListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &stuckConn{Conn: c, blocked: make(chan struct{}), cut: make(chan struct{})}, nil
}

func (c *stuckConn) Write(b []byte) (int, error) {
	if c.armed.Load() {
		close(c.blocked)
		select {
		case <-c.cut:
			return 0, net.ErrClosed
		case <-time.After(4 * time.Second):
			return 0, os.ErrDeadlineExceeded
		}
	}
	return c.Conn.Write(b)
}

func (c *stuckConn) Close() error {
	c.once.Do(func() { close(c.cut) })
	return c.Conn.Close()
}

func TestWSEndCloseStuckTLS(t *testing.T) {
	under := make(chan *stuckConn, 1)
	done := make(chan time.Duration, 1)
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		end, err := acceptWS(w, r)
		if err != nil {
			return
		}
		c, ok := end.conn.(*stuckConn)
		if !ok {
			t.Errorf("ligação por baixo: %T", end.conn)
			return
		}
		under <- c
		end.grace = 500 * time.Millisecond
		start := time.Now()
		end.close(websocket.StatusNormalClosure)
		done <- time.Since(start)
	}))
	ts.Listener = stuckListener{ts.Listener}
	ts.StartTLS()
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	// Ler a trama de fecho à mão para só depois armar o bloqueio e
	// responder. A próxima escrita do servidor já é a do TLS.
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	req.Header.Set("Sec-WebSocket-Version", "13")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	c := receive(t, under)
	frame := make([]byte, 4)
	if _, err := io.ReadFull(resp.Body, frame); err != nil || !bytes.Equal(frame, []byte{0x88, 2, 3, 232}) {
		t.Fatalf("fecho: %x %v", frame, err)
	}
	c.armed.Store(true)
	if _, err := resp.Body.(io.Writer).Write([]byte{0x88, 130, 0, 0, 0, 0, 3, 232}); err != nil {
		t.Fatal(err)
	}
	receive(t, c.blocked)
	if d := receive(t, done); d < 450*time.Millisecond || d > 2*time.Second {
		t.Fatalf("corte depois de %s", d)
	}
	receive(t, c.cut)
}
