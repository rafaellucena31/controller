package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/secure"
	"app/internal/tunnelwire"
	"github.com/coder/websocket"
)

func TestTunnelRoot(t *testing.T) {
	h := NewHub(HubConfig{Token: testToken})
	h.page = nil // relay compilado sem a página
	for _, path := range []string{"/", "/v1/ws", "/desconhecido"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		h.ServeHTTP(w, r)
		want := httptest.NewRecorder()
		http.NotFound(want, r)
		if w.Code != want.Code || w.Body.String() != want.Body.String() || w.Header().Get("Content-Type") != want.Header().Get("Content-Type") {
			t.Fatalf("%s: %+v", path, w)
		}
	}
	u, err := Options{URL: "https://relay.exemplo/"}.tunnelURL()
	if err != nil || u != "wss://relay.exemplo/" || TunnelPath != "/" {
		t.Fatalf("URL %s: %v", u, err)
	}
}

// A resposta só sai depois de chegar um ping posterior ao prazo da
// primeira escrita, incluindo a margem da TCP.
func TestMemTunnelPingAfterWrite(t *testing.T) {
	const wto, grace = 150 * time.Millisecond, 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		late := make(chan struct{}, 1)
		var after time.Time
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{OnPingReceived: func(context.Context, []byte) bool {
			if !after.IsZero() && time.Now().After(after) {
				select {
				case late <- struct{}{}:
				default:
				}
			}
			return true
		}})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		raw := websocket.NetConn(ctx, ws, websocket.MessageBinary)
		sc, err := secure.Server(raw, tunnelKey(testToken))
		if err != nil {
			return
		}
		for i := range 2 {
			m, err := sc.ReadMessage()
			if err != nil {
				return
			}
			h, _, _ := decodePacket(m)
			if i == 0 {
				after = time.Now().Add(wto + grace)
				go func() {
					select {
					case <-ctx.Done():
					case <-late:
						sc.WriteMessage(mustHead(tunnelHead{ID: h.ID, Status: 200}))
					}
				}()
			} else {
				sc.WriteMessage(mustHead(tunnelHead{ID: h.ID, Status: 200}))
			}
		}
		ws.Close(websocket.StatusNormalClosure, "")
	}))
	defer ts.Close()
	c, err := MemClientFor(ts.URL, "", testToken)
	if err != nil {
		t.Fatal(err)
	}
	c.wto, c.grace, c.pingEvery = wto, grace, 40*time.Millisecond
	defer c.retire()
	tun, err := c.tunnel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if i == 1 && !tun.acquire() {
			t.Fatal("o túnel caiu")
		}
		got, _, err := tun.roundTrip(ctx, tunnelHead{Method: "GET", Path: "/v1/mem"}, nil)
		if err != nil || got.Status != 200 {
			t.Fatalf("pedido %d: %+v %v", i, got, err)
		}
	}
}

// A chamada a Done acontece no select de espera pela primeira tentativa.
type waitingContext struct {
	context.Context
	waiting chan struct{}
}

func (c waitingContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestAuthGateLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	begin := func(key string) func(int) {
		end, err := beginGate(ctx, key, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		return end
	}
	key := fmt.Sprintf("%s-%p", t.Name(), t)
	begin(key)(gateOK)
	a, b := begin(key), begin(key)
	first := begin(key + "nova")
	wait := waitingContext{ctx, make(chan struct{}, 1)}
	result := make(chan error, 1)
	go func() { _, err := beginGate(wait, key+"nova", "", nil); result <- err }()
	receive(t, wait.waiting)
	// Duas referências à chave confirmada, e duas à nova (a tentativa
	// inicial e quem espera por ela). Somar a referência desta consulta.
	for _, k := range []string{key, key + "nova"} {
		g := gateFor(k, "", nil)
		gatesMu.Lock()
		n := g.refs
		gatesMu.Unlock()
		g.release()
		if n != 3 {
			t.Fatalf("%d referências durante a tentativa", n)
		}
	}
	var held []*authGate
	defer func() {
		for _, g := range held {
			g.release()
		}
	}()
	for i := range maxGates + 1 {
		g := gateFor(fmt.Sprintf("%s-%d", key, i), "", nil)
		if g == nil {
			break
		}
		held = append(held, g)
	}
	gatesMu.Lock()
	n := len(gates)
	gatesMu.Unlock()
	if n != maxGates || len(held) >= maxGates {
		t.Fatalf("%d portas, %d novas", n, len(held))
	}
	if _, err := beginGate(ctx, key+"extra", "", nil); err != errGateFull {
		t.Fatalf("limite: %v", err)
	}
	a(gateRefused)
	b(gateOK)
	first(gateRefused)
	if err := receive(t, result); !errors.Is(err, ErrTunnelAuth) {
		t.Fatalf("à espera da vez: %v", err)
	}
	for _, k := range []string{key, key + "nova"} {
		if _, err := beginGate(ctx, k, "", nil); !errors.Is(err, ErrTunnelAuth) {
			t.Fatalf("recusa perdida: %v", err)
		}
		g := gateFor(k, "", nil)
		g.mu.Lock()
		g.until = time.Now().Add(-time.Second)
		g.mu.Unlock()
		g.release()
	}
	if gateFor(key+"outra", "", nil) != nil {
		t.Fatal("perdeu o histórico de recusas")
	}
	g := gateFor(key, "", nil)
	gatesMu.Lock()
	refs := g.refs
	gatesMu.Unlock()
	g.release()
	if refs != 1 {
		t.Fatalf("ficaram %d referências", refs-1)
	}
}

func TestTunnelInvalidUpgradeCanceled(t *testing.T) {
	sent := make(chan struct{})
	closed := make(chan error, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(4 * time.Second))
		fmt.Fprint(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: errado\r\n\r\n")
		close(sent)
		_, err = c.Read(make([]byte, 1))
		closed <- err
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 350*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := openTunnel(ctx, ts.URL, ts.Client(), tunnelKey(testToken), 0, 0)
	receive(t, sent)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("101 inválido: %v em %s", err, time.Since(start))
	}
	if err := receive(t, closed); err != io.EOF {
		t.Fatalf("ligação não cortada: %v", err)
	}
}

func TestTunnelRefusalLog(t *testing.T) {
	var logs logBuf
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	const marker = "TEXTO-EXTERNO"
	closed := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		fmt.Fprint(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n"+marker)
		io.Copy(io.Discard, c)
		close(closed)
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	_, _, err := openTunnel(ctx, ts.URL, ts.Client(), tunnelKey(testToken), 0, 0)
	receive(t, closed)
	var se *tunnelStatusError
	if !errors.As(err, &se) || se.status != 403 || strings.Contains(logs.String(), marker) {
		t.Fatalf("%v, log %q", err, logs.String())
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	read, write time.Time
}

func (r *deadlineRecorder) SetReadDeadline(d time.Time) error  { r.read = d; return nil }
func (r *deadlineRecorder) SetWriteDeadline(d time.Time) error { r.write = d; return nil }

func TestTunnelDeadlines(t *testing.T) {
	h := NewHub(HubConfig{LegacyRooms: true, Token: testToken})
	for _, path := range []string{"/", "/desconhecida", "/v1/room/x", "/healthz"} {
		w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		h.ServeHTTP(w, req)
		if !w.read.After(time.Now()) || !w.write.After(time.Now()) {
			t.Fatalf("sem prazo em %s", path)
		}
	}
}

type timedConn struct {
	net.Conn
	d time.Time
}

func (c *timedConn) SetDeadline(d time.Time) error     { c.d = d; return nil }
func (c *timedConn) SetReadDeadline(d time.Time) error { c.d = d; return nil }

func TestTunnelStopDeadlines(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	c := tr.client(t, testToken)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for _, cut := range []bool{false, true} {
		_, raw, err := openTunnel(ctx, c.ws, c.hc, c.psk, 200*time.Millisecond, 0)
		if err != nil {
			t.Fatal(err)
		}
		raw.SetDeadline(time.Now().Add(time.Hour))
		if cut {
			abortConn(raw)
		} else {
			raw.Close()
		}
		if raw.SetDeadline(time.Now().Add(time.Hour)) != net.ErrClosed {
			t.Fatalf("voltou a armar temporizadores depois do fecho (corte=%v)", cut)
		}
	}
}

func TestHardConnStop(t *testing.T) {
	nc, tcp := &timedConn{}, &timedConn{}
	e := wsEnd{conn: tcp, grace: time.Second}
	raw := e.hard(nc)
	d := time.Now().Add(time.Hour)
	raw.SetDeadline(d)
	if !tcp.d.Equal(d) || !nc.d.IsZero() {
		t.Fatal("prazos do túnel")
	}
	raw.stop()
	if raw.SetDeadline(d) != net.ErrClosed || !nc.d.IsZero() || tcp.d.IsZero() {
		t.Fatal("temporizadores depois do corte")
	}
}

// Fechos espontâneos da biblioteca, com e sem máscara.
func TestTunnelOuterClose(t *testing.T) {
	for _, masked := range []bool{false, true} {
		for _, code := range []int{1000, 1001, 1003, 4000} {
			frame := []byte{0x88, 2, byte(code >> 8), byte(code)}
			if masked {
				frame = []byte{0x88, 130, 1, 2, 3, 4, frame[2] ^ 1, frame[3] ^ 2}
			}
			var out bytes.Buffer
			w := tunnelWriterWS{w: &out}
			_, err := w.Write(frame)
			if (err == nil) != (code == 1000) || (out.Len() > 0) != (code == 1000) {
				t.Fatalf("fecho %d: %x %v", code, out.Bytes(), err)
			}
		}
	}
}

// O servidor lê a primeira mensagem inteira e corta a TCP sem enviar uma
// trama de fecho. A tentativa seguinte tem de voltar a chegar ao servidor.
func TestHandshakeDropNoWait(t *testing.T) {
	for _, client := range []string{"memória", roleDial, roleListen} {
		t.Run(client, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ts, attempts := fakeTunnelServer(t, func(ws *websocket.Conn, _ net.Conn) {
				if typ, msg, err := ws.Read(ctx); err != nil || typ != websocket.MessageBinary || len(msg) == 0 {
					t.Errorf("primeira mensagem do handshake: tipo %v, %d bytes, %v", typ, len(msg), err)
				}
				ws.CloseNow()
			})
			o := Options{URL: ts.URL, Room: "sala", Token: testToken}
			for i := 1; i <= 2; i++ {
				var err error
				switch client {
				case "memória":
					mc, e := MemClientFor(o.URL, "", o.Token)
					if e != nil {
						t.Fatal(e)
					}
					_, err = mc.Caps(ctx)
				case roleDial:
					_, err = Dial(ctx, o)
				case roleListen:
					// Accept repete a ligação e esconde o erro de cada tentativa.
					_, err = connect(ctx, o, roleListen)
				}
				if errors.Is(err, ErrTunnelAuth) || !errors.Is(err, errTunnelDropped) {
					t.Errorf("tentativa %d: %v", i, err)
				}
			}
			if n := attempts.Load(); n != 2 {
				t.Fatalf("tentativas no servidor: %d, esperava 2", n)
			}
		})
	}
}

// Confirmar a recusa no fio sem passar pela conversão de NetConn.
func TestTunnelAuthClose(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, tr.ts.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if err := ws.Write(ctx, websocket.MessageBinary, []byte{0, 1, 1}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("recusa: %v", err)
	}
}

// Uma ponta nova fala diretamente o protocolo da sala. Nem o relay nem
// o destino podem tomar o fecho do WebSocket por um fim autenticado.
func TestRoomAuthenticatedEnd(t *testing.T) {
	o := startHub(t, func(c *HubConfig) { c.LegacyRooms = true; c.DialWait = 4 * time.Second })
	for _, src := range []string{roleListen, roleDial} {
		dst := roleListen
		if src == roleListen {
			dst = roleDial
		}
		for _, test := range []struct {
			name   string
			code   websocket.StatusCode
			msg    []byte
			legacy bool
		}{
			{"normal", 0, tunnelwire.RoomControl(tunnelwire.RoomEnd), false},
			{"inválida", 0, []byte{0, 0, 0, 1}, false},
			{"1000", 1000, nil, false}, {"1001", 1001, nil, false}, {"outro", 4001, nil, false},
			{"destino antigo", 1000, nil, true},
		} {
			t.Run(src+"/"+test.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				ws, _, err := websocket.Dial(ctx, o.URL+TunnelPath, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer ws.CloseNow()
				raw := websocket.NetConn(ctx, ws, websocket.MessageBinary)
				sc, err := secure.Client(raw, tunnelKey(o.Token))
				if err != nil {
					t.Fatal(err)
				}
				if err := sc.WriteMessage(mustPacket(t, tunnelHead{ID: 1, Method: tunnelRoomMethod, Path: "/v1/room/" + o.Room + "?role=" + src}, nil)); err != nil {
					t.Fatal(err)
				}
				if src == roleListen {
					guestControl(t, sc, 201)
				}
				var c net.Conn
				if test.legacy {
					w, err := legacyWS(o, dst)
					if err != nil {
						t.Fatal(err)
					}
					defer w.CloseNow()
					c = websocket.NetConn(ctx, w, websocket.MessageBinary)
				} else {
					c, err = connect(ctx, o, dst)
					if err != nil {
						t.Fatal(err)
					}
					defer c.Close()
				}
				m, err := sc.ReadMessage()
				if err != nil || tunnelwire.RoomCode(m) != 200 {
					t.Fatalf("aviso: %x %v", m, err)
				}
				if err := sc.WriteMessage([]byte{tunnelwire.RoomData, 42}); err != nil {
					t.Fatal(err)
				}
				if test.msg != nil {
					if err := sc.WriteMessage(test.msg); err != nil {
						t.Fatal(err)
					}
				} else {
					go ws.Close(test.code, "")
				}
				c.SetReadDeadline(time.Now().Add(3 * time.Second))
				got, err := io.ReadAll(c)
				if !bytes.Equal(got, []byte{42}) {
					t.Fatalf("dados: %x %v", got, err)
				}
				switch {
				case test.legacy:
					if websocket.CloseStatus(err) != statusPeerDropped {
						t.Fatalf("destino antigo: %v", err)
					}
				case test.name == "normal":
					if err != nil {
						t.Fatal(err)
					}
				case !errors.Is(err, tunnelwire.ErrDropped):
					t.Fatalf("queda: %v", err)
				}
			})
		}
	}
}

// O corte só avança depois de Close decidir se envia o RoomEnd.
type slowCut struct {
	net.Conn
	entered, release chan struct{}
}

func (c slowCut) Close() error {
	close(c.entered)
	<-c.release
	return c.Conn.Close()
}

func TestRoomCloseAfterExpiredWrite(t *testing.T) {
	o := startHub(t, func(c *HubConfig) { c.DialWait = 5 * time.Second })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	u, _ := o.tunnelURL()
	sc, raw, err := openTunnel(ctx, u, o.httpClient(), tunnelKey(o.Token), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer abortConn(raw)
	r := raw.(*tunRaw)
	cut := slowCut{r.end.conn, make(chan struct{}), make(chan struct{})}
	r.end.conn = cut
	release := sync.OnceFunc(func() { close(cut.release) })
	defer release()
	raw.SetDeadline(time.Now().Add(5 * time.Second))
	if err := sc.WriteMessage(mustPacket(t, tunnelHead{ID: 1, Method: tunnelRoomMethod, Path: "/v1/room/" + o.Room + "?role=listen"}, nil)); err != nil {
		t.Fatal(err)
	}
	guestControl(t, sc, 201)
	b := dialT(t, o)
	if m, err := sc.ReadMessage(); err != nil || tunnelwire.RoomCode(m) != 200 {
		t.Fatalf("emparelhamento: %x %v", m, err)
	}
	a := tunnelwire.NewConn(sc, raw, nil)
	if err := a.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := a.Write([]byte("x")); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("escrita fora de prazo: %d bytes, %v", n, err)
	}
	receive(t, cut.entered)
	if err := a.CloseWait(ctx); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("fecho depois do erro: %v", err)
	}
	release()
	b.SetReadDeadline(time.Now().Add(3 * time.Second))
	if n, err := b.Read(make([]byte, 1)); n != 0 || !errors.Is(err, tunnelwire.ErrDropped) {
		t.Fatalf("leitura depois do corte: %d bytes, %v", n, err)
	}
}

func TestRoomTransportEOF(t *testing.T) {
	for _, code := range []websocket.StatusCode{1000, 1001, 4001} {
		ts, _ := fakeTunnelServer(t, func(ws *websocket.Conn, raw net.Conn) {
			raw.SetDeadline(time.Now().Add(3 * time.Second))
			sc, err := secure.Server(raw, tunnelKey(testToken))
			if err != nil {
				return
			}
			if _, err := sc.ReadMessage(); err != nil {
				return
			}
			sc.WriteMessage(tunnelwire.RoomControl(200))
			ws.Close(code, "")
		})
		c := dialT(t, Options{URL: ts.URL, Token: testToken, Room: "sala"})
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := io.ReadAll(c); !errors.Is(err, tunnelwire.ErrDropped) {
			t.Fatalf("fecho %d: %v", code, err)
		}
		c.Close()
	}
}
