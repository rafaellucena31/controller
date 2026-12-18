package relay

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Observar as chamadas ao adaptador real: se algum prazo lá chegar,
// o temporizador antigo pode disparar mesmo depois da retirada.
type watchDeadlines struct {
	net.Conn
	mu          sync.Mutex
	armed       bool
	read, write time.Time
}

func (w *watchDeadlines) SetDeadline(d time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.armed = w.armed || !d.IsZero()
	w.read, w.write = d, d
	return w.Conn.SetDeadline(d)
}

func (w *watchDeadlines) SetReadDeadline(d time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.read = d
	w.armed = w.armed || !d.IsZero()
	return w.Conn.SetReadDeadline(d)
}

func (w *watchDeadlines) SetWriteDeadline(d time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.write = d
	w.armed = w.armed || !d.IsZero()
	return w.Conn.SetWriteDeadline(d)
}

func TestWebSocketDeadlineRenewal(t *testing.T) {
	ts, _ := fakeTunnelServer(t, func(_ *websocket.Conn, c net.Conn) { io.Copy(c, c) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, under := recordDial(ctx, ts.Client())
	ws, _, err := websocket.Dial(ctx, ts.URL, &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	nc := &watchDeadlines{Conn: websocket.NetConn(ctx, ws, websocket.MessageBinary)}
	end := wsEnd{ws: ws, conn: under()}
	c := end.hard(nc)
	for _, renew := range []bool{false, true} {
		var d time.Time
		if renew {
			d = time.Now().Add(3 * time.Second)
		}
		expire := func(set func(time.Time) error) {
			expiry := time.Now().Add(5 * time.Millisecond)
			if err := set(expiry); err != nil {
				t.Fatal(err)
			}
			<-time.After(time.Until(expiry))
			if err := set(d); err != nil {
				t.Fatal(err)
			}
		}
		expire(c.SetWriteDeadline)
		if _, err := c.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		expire(c.SetReadDeadline)
		var b [1]byte
		if _, err := io.ReadFull(c, b[:]); err != nil || b[0] != 'x' {
			t.Fatalf("eco: %q, %v", b, err)
		}
	}
	c.SetDeadline(time.Now().Add(-time.Second))
	for _, op := range []func([]byte) (int, error){c.Write, c.Read} {
		if n, err := op([]byte("x")); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("prazo passado: %d, %v", n, err)
		}
	}
	if nc.armed {
		t.Error("o prazo armou um temporizador do NetConn")
	}
	unknown := wsEnd{ws: ws}
	if err := unknown.hard(nc).SetDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("sem TCP: %v", err)
	}
}

func TestRecordDialCancel(t *testing.T) {
	open, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	client, _ := recordDial(open, &http.Client{Transport: tr})
	// O pedido tem um contexto independente, como o da abertura de TCP
	// que net/http pode conservar depois de cancelar o pedido.
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://localhost/", nil)
	done := make(chan error, 1)
	go func() { _, err := client.Do(req); done <- err }()
	receive(t, started)
	cancel()
	if err := receive(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("a abertura continuou: %v", err)
	}
}

// ProxyFromEnvironment guarda o ambiente na primeira chamada.
func TestTunnelProxy(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if os.Getenv("TEST_RELAY_PROXY") != "1" {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTunnelProxy$")
		cmd.Env = append(os.Environ(), "TEST_RELAY_PROXY=1",
			"HTTPS_PROXY=http://nome:segredo@proxy.invalid:8080", "NO_PROXY=direct.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	ts := testRelay(true, NewHub(HubConfig{Token: testToken, DialWait: time.Millisecond}))
	defer ts.Close()
	sum := sha256.Sum256(ts.Certificate().Raw)
	o := Options{URL: "wss://relay.invalid", Room: "sala", Token: testToken, Pin: hex.EncodeToString(sum[:])}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	var calls atomic.Int32
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		calls.Add(1)
		if addr != "direct.invalid:443" {
			return nil, errors.New("ligação inesperada")
		}
		return (&net.Dialer{}).DialContext(ctx, network, ts.Listener.Addr().String())
	}
	http.DefaultTransport = tr
	m, err := MemClientFor(o.URL, o.Pin, o.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer m.retire()
	const want = "o túnel do relay não passa por proxies: tira o proxy deste endereço (NO_PROXY)"
	// A memória e a sala partilham a porta. Nenhuma tentativa a põe em espera.
	for range 2 {
		if _, err := Dial(ctx, o); err == nil || err.Error() != "relay: "+want {
			t.Fatalf("sala: %v", err)
		}
		if _, err := m.Caps(ctx); err == nil || err.Error() != "relay https://relay.invalid: "+want {
			t.Fatalf("memória: %v", err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("houve uma tentativa de ligação")
	}
	o.URL = "wss://direct.invalid"
	if _, err := Dial(ctx, o); !errors.Is(err, ErrNoListener) || calls.Load() != 1 {
		t.Fatalf("NO_PROXY: %v, %d ligações", err, calls.Load())
	}
}

func TestTunnelEarlyLog(t *testing.T) {
	var logs logBuf
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	const marker = "TEXTO-ANTES-DO-PEDIDO"
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	// No Transport normal reter o pedido até o leitor ver o texto e
	// fechar a ligação. No transporte do túnel não há leitor antecipado.
	closed := make(chan struct{})
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
		select {
		case <-closed:
		case <-ctx.Done():
		}
	}})
	go func() { io.Copy(io.Discard, b); close(closed) }()
	go io.WriteString(b, marker+"\r\n")
	tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return a, nil }}
	_, _, err := openTunnel(ctx, "http://localhost/", &http.Client{Transport: tr}, tunnelKey(testToken), 0, 0)
	receive(t, closed)
	if err == nil || ctx.Err() != nil || strings.Contains(logs.String(), marker) {
		t.Fatalf("resposta antecipada: %v, log %q", tunnelErr(err), logs.String())
	}
}

type watchListener struct{ net.Listener }

func (l watchListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &watchDeadlines{Conn: c}, nil
}

// O mesmo túnel de memória e a mesma sala continuam a servir depois
// do prazo HTTP. Verificar a reutilização pelo número de upgrades.
func TestRelayAfterHijack(t *testing.T) {
	store, err := OpenMem(MemConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := NewHub(HubConfig{Token: testToken, Mem: store})
	var upgrades atomic.Int32
	ts := httptest.NewUnstartedServer(h)
	ts.Config = HTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrades.Add(1)
		h.ServeHTTP(w, r)
	}))
	ts.Listener = watchListener{ts.Listener}
	s := ts.Config
	var taken atomic.Int32
	s.ConnState = func(c net.Conn, state http.ConnState) {
		if state != http.StateHijacked {
			return
		}
		w := c.(*watchDeadlines)
		w.mu.Lock()
		defer w.mu.Unlock()
		if !w.armed || !w.read.IsZero() || !w.write.IsZero() {
			t.Errorf("prazos no Hijack: armado=%v leitura=%v escrita=%v", w.armed, w.read, w.write)
		}
		taken.Add(1)
	}
	s.ReadTimeout /= 100
	s.WriteTimeout /= 100
	s.IdleTimeout /= 100
	ts.Start()
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), s.IdleTimeout+10*time.Second)
	defer cancel()
	m, err := MemClientFor(ts.URL, "", testToken)
	if err != nil {
		t.Fatal(err)
	}
	defer m.retire()
	if _, err := m.Caps(ctx); err != nil {
		t.Fatal(err)
	}
	o := Options{URL: ts.URL, Room: "tempo", Token: testToken}
	l := listen(t, o)
	defer l.Close()
	lc := make(chan net.Conn, 1)
	go func() { c, _ := l.Accept(); lc <- c }()
	a := dialT(t, o)
	defer a.Close()
	b := receive(t, lc)
	if b == nil {
		t.Fatal("a escuta falhou")
	}
	defer b.Close()
	<-time.After(s.IdleTimeout + 100*time.Millisecond)
	if _, err := m.Caps(ctx); err != nil {
		t.Fatal(err)
	}
	if n := taken.Load(); n != 3 {
		t.Fatalf("%d ligações tomadas, queria 3", n)
	}
	if n := upgrades.Load(); n != 3 {
		t.Fatalf("%d upgrades, queria 3", n)
	}
	a.SetDeadline(time.Now().Add(2 * time.Second))
	b.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := a.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	var data [1]byte
	if _, err := io.ReadFull(b, data[:]); err != nil || data[0] != 'x' {
		t.Fatalf("sala: %q, %v", data, err)
	}
}

func TestRelayHTTPTimeouts(t *testing.T) {
	h := NewHub(HubConfig{Token: testToken})
	ts := httptest.NewUnstartedServer(h)
	s := HTTPServer(h)
	if s.ReadHeaderTimeout != 10*time.Second || s.ReadTimeout != 30*time.Second || s.WriteTimeout != 30*time.Second || s.IdleTimeout != 30*time.Second {
		t.Errorf("prazos HTTP: %s, %s, %s, %s", s.ReadHeaderTimeout, s.ReadTimeout, s.WriteTimeout, s.IdleTimeout)
	}
	s.ReadTimeout /= 100
	s.WriteTimeout /= 100
	s.IdleTimeout /= 100
	ts.Config = s
	ts.Start()
	defer ts.Close()
	for _, tc := range []struct{ name, req string }{
		{"OPTIONS", "OPTIONS * HTTP/1.1\r\nContent-Length: 10\r\n"},
		{"Expect", "POST / HTTP/1.1\r\nExpect: outro\r\nContent-Length: 10\r\n"},
		{"inatividade", "GET /healthz HTTP/1.1\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(2 * time.Second))
			if _, err := io.WriteString(c, tc.req+"Host: localhost\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(c)
			if err != nil {
				t.Fatalf("não chegou o EOF: %v", err)
			}
			if tc.name == "inatividade" && !strings.HasSuffix(string(b), "ok\n") {
				t.Fatalf("resposta: %q", b)
			}
		})
	}
}

func TestTunnelUpgradeTokens(t *testing.T) {
	ts := testRelay(false, NewHub(HubConfig{Token: testToken}))
	defer ts.Close()
	for _, upgrade := range []string{"Upgrade: h2c\r\nUpgrade: WeBsOcKeT", "Upgrade: h2c,  wEbSoCkEt \t, outro", "Upgrade: \tWEBSOCKET  "} {
		c, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(2 * time.Second))
		fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: keep-alive\r\nConnection: outro, UpGrAdE \r\n%s\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", upgrade)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		c.Close()
		if err != nil || resp.StatusCode != 101 {
			t.Errorf("%q: %v, %v", upgrade, resp, err)
		}
	}
}
