package relay

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/memshare"
)

// tapListener guarda tudo o que passa no fio, nos dois sentidos.
type tapListener struct {
	net.Listener
	mu      sync.Mutex
	in, out bytes.Buffer // do cliente para o relay, e ao contrário
	conns   []net.Conn
	taps    []*tapConn
	changed chan struct{}
}

func (l *tapListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := &tapConn{Conn: c, l: l}
	l.mu.Lock()
	l.conns = append(l.conns, c)
	l.taps = append(l.taps, tc)
	l.mu.Unlock()
	return tc, nil
}

// each dá o que passou em cada ligação, em separado.
func (l *tapListener) each() (in, out [][]byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.taps {
		in = append(in, bytes.Clone(c.in.Bytes()))
		out = append(out, bytes.Clone(c.out.Bytes()))
	}
	return in, out
}

// cut corta todas as ligações aceites (como uma rede que cai).
func (l *tapListener) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		c.Close()
	}
	l.conns = nil
}

func (l *tapListener) bytes() (in, out []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Clone(l.in.Bytes()), bytes.Clone(l.out.Bytes())
}

type tapConn struct {
	net.Conn
	l           *tapListener
	beforeWrite func()       // uma só vez, com a ligação parada antes de escrever
	in, out     bytes.Buffer // só desta ligação (com o mutex do tapListener)
}

func (l *tapListener) notify() {
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

func (c *tapConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.l.mu.Lock()
	c.l.in.Write(p[:n])
	c.in.Write(p[:n])
	c.l.mu.Unlock()
	c.l.notify()
	return n, err
}

func (c *tapConn) Write(p []byte) (int, error) {
	c.l.mu.Lock()
	before := c.beforeWrite
	c.beforeWrite = nil
	c.l.mu.Unlock()
	if before != nil {
		before()
	}
	n, err := c.Conn.Write(p)
	c.l.mu.Lock()
	c.l.out.Write(p[:n])
	c.out.Write(p[:n])
	c.l.mu.Unlock()
	c.l.notify()
	return n, err
}

type shortWriteConn struct{ net.Conn }

func (shortWriteConn) Write([]byte) (int, error) { return 1, net.ErrClosed }

func TestTapPartialWrite(t *testing.T) {
	l := &tapListener{}
	c := &tapConn{Conn: shortWriteConn{}, l: l}
	n, err := c.Write([]byte("abc"))
	if n != 1 || err != net.ErrClosed || c.out.String() != "a" || l.out.String() != "a" {
		t.Fatalf("escrita parcial: %d %v, %q na ligação, %q no total", n, err, c.out.String(), l.out.String())
	}
}

// tunnelRelay é um relay com memória, a contar os upgrades do túnel.
type tunnelRelay struct {
	hub      *Hub
	ts       *httptest.Server
	tap      *tapListener
	upgrades atomic.Int32
}

func startTunnel(t *testing.T, cfg HubConfig) *tunnelRelay {
	t.Helper()
	if cfg.Token == "" {
		cfg.Token = testToken
	}
	if cfg.Mem == nil {
		s, err := OpenMem(MemConfig{Dir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		cfg.Mem = s
	}
	hub := NewHub(cfg)
	tr := &tunnelRelay{hub: hub}
	tr.ts = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == TunnelPath {
			tr.upgrades.Add(1)
		}
		hub.ServeHTTP(w, r)
	}))
	tr.tap = &tapListener{Listener: tr.ts.Listener, changed: make(chan struct{}, 1)}
	tr.ts.Listener = tr.tap
	tr.ts.Config = HTTPServer(tr.ts.Config.Handler)
	tr.ts.Start()
	t.Cleanup(tr.ts.Close)
	return tr
}

func (tr *tunnelRelay) client(t *testing.T, token string) *MemClient {
	t.Helper()
	c, err := MemClientFor(tr.ts.URL, "", token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestTunnelWire: por fora só se vê o upgrade para o caminho fixo, sem
// token; nada do pedido (método, caminho, id, tokens, corpo) passa em claro.
func TestTunnelWire(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	c := tr.client(t, testToken)
	ctx := context.Background()
	id, read, write := memshare.NewID(), memshare.NewToken(), memshare.NewToken()
	marker := []byte("CONTEUDO-EM-CLARO-DO-BLOB")
	blob := bytes.Repeat(marker, 4000) // ~100 KB: vários registos e várias mensagens WS
	if err := c.Register(ctx, testToken, id, read, write); err != nil {
		t.Fatal(err)
	}
	if err := c.Upload(ctx, id, write, blob); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Commit(ctx, id, write, 1, append(blobOf(7, 64), marker...), []string{memshare.BlobName(blob)}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := c.Manifest(ctx, id, read, ""); err != nil {
		t.Fatal(err)
	}
	if b, err := c.Blob(ctx, id, read, memshare.BlobName(blob)); err != nil || !bytes.Equal(b, blob) {
		t.Fatalf("blob: %v", err)
	}
	if n := tr.upgrades.Load(); n != 1 {
		t.Fatalf("%d upgrades; quero um túnel para tudo", n)
	}

	in, out := tr.tap.bytes()
	req, _, ok := bytes.Cut(in, []byte("\r\n\r\n"))
	if !ok || !bytes.HasPrefix(req, []byte("GET "+TunnelPath+" HTTP/1.1\r\n")) {
		t.Fatalf("o upgrade não é para %s:\n%s", TunnelPath, req)
	}
	resp, _, _ := bytes.Cut(out, []byte("\r\n\r\n"))
	if !bytes.HasPrefix(resp, []byte("HTTP/1.1 101 ")) {
		t.Fatalf("resposta ao upgrade:\n%s", resp)
	}
	for _, secret := range [][]byte{
		[]byte(id), []byte(hex.EncodeToString(read)), []byte(hex.EncodeToString(write)), read, write,
		[]byte(testToken), []byte("/v1/mem"), []byte("Authorization"), []byte("Bearer"), []byte("commit"),
		[]byte("manifest"), []byte("POST"), []byte(memshare.HeaderMem), []byte(memshare.BlobName(blob)),
		[]byte("ETag"), marker,
	} {
		if bytes.Contains(in, secret) || bytes.Contains(out, secret) {
			t.Errorf("passou em claro no fio: %q", secret)
		}
	}
}

// TestTunnelWrongToken: outro token não passa do handshake, e conta no
// limitador do IP, que depois recusa o upgrade (também a quem tem o token).
func TestTunnelWrongToken(t *testing.T) {
	tr := startTunnel(t, HubConfig{MaxFails: 2})
	ctx := context.Background()
	bad := tr.client(t, "outro-token-qualquer-com-tamanho")
	// Vários pedidos ao mesmo tempo partilham uma só abertura, e depois da
	// recusa o cliente espera antes de tentar outra vez.
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := bad.Caps(ctx); !errors.Is(err, ErrTunnelAuth) {
				t.Errorf("token errado: %v", err)
			}
		})
	}
	wg.Wait()
	if _, err := bad.Caps(ctx); !errors.Is(err, ErrTunnelAuth) {
		t.Fatalf("na espera: %v", err)
	}
	if n := tr.upgrades.Load(); n != 1 {
		t.Fatalf("%d upgrades com o token recusado; quero 1", n)
	}
	// Sem a espera, cada tentativa conta no limitador do relay.
	old := authBackoff.Load()
	authBackoff.Store(0)
	defer authBackoff.Store(old)
	g := gateFor(bad.ws, bad.pin, bad.psk)
	defer g.release()
	g.mu.Lock()
	g.until = time.Time{} // a espera já passou
	g.mu.Unlock()
	if _, err := bad.Caps(ctx); !errors.Is(err, ErrTunnelAuth) {
		t.Fatalf("token errado, 2ª vez: %v", err)
	}
	_, err := bad.Caps(ctx)
	if err == nil || errors.Is(err, ErrTunnelAuth) || !strings.Contains(err.Error(), "demasiadas") {
		t.Fatalf("depois do bloqueio: %v", err)
	}
	if _, err := tr.client(t, testToken).Caps(ctx); err == nil || !strings.Contains(err.Error(), "demasiadas") {
		t.Fatalf("o IP bloqueado passou com o token certo: %v", err)
	}
}

// TestTunnelUpgradeErrors: um servidor que não é o relay (sem túnel, um
// proxy, um redirecionamento) nunca passa por um relay com memória.
func TestTunnelUpgradeErrors(t *testing.T) {
	ctx := context.Background()
	plain := func(h http.HandlerFunc) *MemClient {
		ts := httptest.NewServer(h)
		t.Cleanup(ts.Close)
		c, err := MemClientFor(ts.URL, "", testToken)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := plain(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	if _, err := c.Caps(ctx); !errors.Is(err, ErrNoMem) {
		t.Fatalf("sem túnel: %v", err)
	}
	if err := c.Revoke(ctx, memshare.NewID(), memshare.NewToken()); !errors.Is(err, ErrForeign) {
		t.Fatalf("sem túnel, revogar: %v", err)
	}
	c = plain(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(memshare.HeaderMem, "1")
		memshare.WriteError(w, memshare.CodeBadToken) // um proxy a imitar o relay, no upgrade
	})
	var pe *memshare.Error
	if err := c.Revoke(ctx, memshare.NewID(), memshare.NewToken()); !errors.Is(err, ErrForeign) || errors.As(err, &pe) {
		t.Fatalf("erro do protocolo no upgrade: %v", err)
	}
	c = plain(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://outro.exemplo"+TunnelPath+"?segredo", http.StatusFound)
	})
	if _, err := c.Caps(ctx); !errors.Is(err, ErrRedirect) || strings.Contains(err.Error(), "segredo") {
		t.Fatalf("redirecionamento no upgrade: %v", err)
	}
}

// TestTunnelParallel: vários pedidos ao mesmo tempo no mesmo túnel, cada
// resposta ao seu pedido.
func TestTunnelParallel(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	c := tr.client(t, testToken)
	ctx := context.Background()
	id, read, write := memshare.NewID(), memshare.NewToken(), memshare.NewToken()
	if err := c.Register(ctx, testToken, id, read, write); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	names := make([]string, 24)
	for i := range names {
		b := blobOf(byte(i), 1000+i*977)
		names[i] = memshare.BlobName(b)
		wg.Go(func() {
			if err := c.Upload(ctx, id, write, b); err != nil {
				errs <- err
			}
			if _, err := c.State(ctx, id, write); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if _, err := c.Commit(ctx, id, write, 1, blobOf(99, 50), names); err != nil {
		t.Fatalf("commit com os %d envios: %v", len(names), err)
	}
	for i, n := range names {
		b, err := c.Blob(ctx, id, read, n)
		if err != nil || !bytes.Equal(b, blobOf(byte(i), 1000+i*977)) {
			t.Fatalf("blob %d: %v", i, err)
		}
	}
	if n := tr.upgrades.Load(); n != 1 {
		t.Fatalf("%d upgrades", n)
	}
}

// TestTunnelReopen: um túnel cortado falha os pedidos no ar; o seguinte
// abre outro. Um pedido que desiste não fecha o túnel dos outros.
func TestTunnelReopen(t *testing.T) {
	var cut atomic.Bool
	release := make(chan struct{})
	tr := startTunnel(t, HubConfig{MemWrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/revoke") && cut.Swap(false):
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			case strings.HasSuffix(r.URL.Path, "/state"):
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}
			next.ServeHTTP(w, r)
		})
	}})
	defer close(release)
	c := tr.client(t, testToken)
	ctx := context.Background()
	if _, err := c.Caps(ctx); err != nil {
		t.Fatal(err)
	}
	cut.Store(true)
	if err := c.Revoke(ctx, memshare.NewID(), memshare.NewToken()); err == nil || errors.Is(err, ErrForeign) {
		t.Fatalf("resposta perdida: %v", err)
	}
	if _, err := c.Caps(ctx); err != nil {
		t.Fatalf("depois do corte: %v", err)
	}
	if n := tr.upgrades.Load(); n != 2 {
		t.Fatalf("%d upgrades; quero 2", n)
	}

	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := c.State(short, memshare.NewID(), memshare.NewToken()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("pedido lento: %v", err)
	}
	if _, err := c.Caps(ctx); err != nil || tr.upgrades.Load() != 2 {
		t.Fatalf("o prazo de um pedido fechou o túnel: %v, %d upgrades", err, tr.upgrades.Load())
	}
}

// TestTunnelIdle: o cliente fecha o túnel parado e abre outro no pedido
// seguinte.
func TestTunnelIdle(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	c := tr.client(t, testToken)
	c.idle = 100 * time.Millisecond
	ctx := context.Background()
	if _, err := c.Caps(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.tun.done:
	case <-time.After(5 * time.Second):
		t.Fatal("o túnel parado não fechou")
	}
	if err := c.tun.closedErr(); !errors.Is(err, errTunnelIdle) {
		t.Fatalf("fechou por outro motivo: %v", err)
	}
	if _, err := c.Caps(ctx); err != nil {
		t.Fatal(err)
	}
	if n := tr.upgrades.Load(); n != 2 {
		t.Fatalf("%d upgrades; quero 2", n)
	}
}

// TestTunnelInner: o relay só aceita pacotes de pedido bem formados; os
// cabeçalhos que conta vêm do upgrade (IP, X-Forwarded-For), nunca do pacote.
func TestTunnelInner(t *testing.T) {
	type seen struct {
		addr, xff, other string
	}
	got := make(chan seen, 4)
	tr := startTunnel(t, HubConfig{MemWrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got <- seen{r.RemoteAddr, r.Header.Get("X-Forwarded-For"), r.Header.Get("X-Outro")}
			next.ServeHTTP(w, r)
		})
	}})
	c := tr.client(t, testToken)
	ctx := context.Background()
	rt := func(h tunnelHead) (tunnelHead, []byte, error) {
		tun, err := c.tunnel(ctx) // cada pedido conta-se no túnel
		if err != nil {
			t.Fatal(err)
		}
		return tun.roundTrip(ctx, h, nil)
	}
	rh, _, err := rt(tunnelHead{Method: "GET", Path: "/v1/mem",
		Header: map[string]string{"X-Forwarded-For": "1.2.3.4", "X-Outro": "x"}})
	if err != nil || rh.Status != 200 {
		t.Fatalf("capacidades: %+v %v", rh, err)
	}
	if s := <-got; !strings.HasPrefix(s.addr, "127.0.0.1:") || s.xff != "" || s.other != "" {
		t.Fatalf("o pedido de dentro: %+v", s)
	}
	for _, p := range []string{"/v1/mem?x=1", "v1/mem", "/v1/m%65m", "/healthz", TunnelPath} {
		rh, _, err := rt(tunnelHead{Method: "GET", Path: p})
		if err != nil || rh.Status != 404 || rh.Header[memshare.HeaderMem] != "" {
			t.Fatalf("%s: %+v %v", p, rh, err)
		}
	}
	if n := len(got); n != 2 { // só "/healthz" e TunnelPath chegam ao tratamento (e dão 404)
		t.Fatalf("%d pedidos chegaram ao tratamento", n)
	}
	if tun := c.tun; tun.inflight != 0 {
		t.Fatalf("inflight %d depois dos pedidos", tun.inflight)
	}
	// Um pacote estragado, ou com a forma de uma resposta, fecha o túnel.
	for _, bad := range [][]byte{{1, 2}, mustPacket(t, tunnelHead{ID: 1, Method: "GET", Path: "/v1/mem", Status: 200}, nil)} {
		tun, err := c.dial(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := tun.sc.WriteMessage(bad); err != nil {
			t.Fatal(err)
		}
		select {
		case <-tun.done:
		case <-time.After(5 * time.Second):
			t.Fatalf("o relay não fechou o túnel com o pacote %x", bad[:min(len(bad), 8)])
		}
	}
}

func mustPacket(t *testing.T, h tunnelHead, body []byte) []byte {
	t.Helper()
	p, err := encodePacket(h, body)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTunnelPacket(t *testing.T) {
	h := tunnelHead{ID: 7, Method: "POST", Path: "/v1/mem/x/commit", Header: map[string]string{"Authorization": "Bearer y"}}
	p := mustPacket(t, h, []byte("corpo"))
	g, body, err := decodePacket(p)
	if err != nil || g.ID != 7 || g.Path != h.Path || g.Header["Authorization"] != "Bearer y" || string(body) != "corpo" {
		t.Fatalf("ida e volta: %+v %q %v", g, body, err)
	}
	long := make([]byte, 4)
	binary.BigEndian.PutUint32(long, 100)
	huge := make([]byte, 4)
	binary.BigEndian.PutUint32(huge, tunnelMaxHead+1)
	withHead := func(head string) []byte {
		b := make([]byte, 4)
		binary.BigEndian.PutUint32(b, uint32(len(head)))
		return append(b, head...)
	}
	for _, bad := range [][]byte{
		nil, {0, 0, 0}, append(long, `{"id":1}`...), append(huge, make([]byte, tunnelMaxHead+1)...),
		withHead(`{"id":1,"z":2}`), withHead(`{"id":1} {"id":2}`), withHead(`{"id":1}]`), withHead(`{"id":1} x`), withHead(`[1]`), withHead(``),
	} {
		if _, _, err := decodePacket(bad); err == nil {
			t.Errorf("pacote aceite: %q", bad)
		}
	}
	if _, err := encodePacket(tunnelHead{Path: strings.Repeat("x", tunnelMaxHead)}, nil); err == nil {
		t.Fatal("cabeçalho grande aceite")
	}
}

// TestTunnelKey: a chave do túnel depende do token e não é o token.
func TestTunnelKey(t *testing.T) {
	a, b := tunnelKey(testToken), tunnelKey(testToken+"x")
	if len(a) != 32 || bytes.Equal(a, b) || bytes.Contains([]byte(testToken), a) || !bytes.Equal(a, tunnelKey(testToken)) {
		t.Fatal("chave do túnel")
	}
	if _, err := MemClientFor("https://relay.exemplo", "", ""); err == nil {
		t.Fatal("cliente sem token")
	}
	x, _ := MemClientFor("https://relay.exemplo", "", "um")
	y, _ := MemClientFor("https://relay.exemplo", "", "outro")
	if x == y {
		t.Fatal("o mesmo cliente para tokens diferentes")
	}
}
