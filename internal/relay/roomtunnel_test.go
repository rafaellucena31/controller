package relay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/tunnelwire"
	"github.com/coder/websocket"
)

// logBuf junta o log do relay, para o teste o ler.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// echoRoom põe um eco à escuta na sala de o.
func echoRoom(t *testing.T, o Options) {
	t.Helper()
	l := listen(t, o)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
}

// TestRoomWire: as salas passam pelo túnel. Por fora só há upgrades para
// TunnelPath sem token; nem a sala, nem o papel, nem o token, nem os dados
// aparecem no fio, nem dentro das tramas.
func TestRoomWire(t *testing.T) {
	tr := startTunnel(t, HubConfig{DialWait: 2 * time.Second})
	o := Options{URL: "ws" + strings.TrimPrefix(tr.ts.URL, "http"), Room: "sala-secreta-xyz", Token: testToken}
	echoRoom(t, o)
	c := dialT(t, o)
	msg := bytes.Repeat([]byte("DADOS-DA-SALA-EM-CLARO "), 5000) // várias mensagens
	go c.Write(msg)
	got := make([]byte, len(msg))
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("eco: %v", err)
	}
	c.Close()
	time.Sleep(100 * time.Millisecond)

	in, out := tr.tap.bytes()
	// Cada ligação TCP começa com um upgrade para TunnelPath.
	if n := bytes.Count(in, []byte("GET "+TunnelPath+" HTTP/1.1\r\n")); n < 2 {
		t.Fatalf("%d upgrades para %s", n, TunnelPath)
	}
	for _, s := range []string{"/v1/room", "sala-secreta-xyz", "role=", "listen", "Authorization", testToken, "DADOS-DA-SALA"} {
		if bytes.Contains(in, []byte(s)) || bytes.Contains(out, []byte(s)) {
			t.Errorf("passou em claro no fio: %q", s)
		}
	}
	if tr.upgrades.Load() < 2 {
		t.Fatalf("%d upgrades", tr.upgrades.Load())
	}
}

// TestRoomFramesPerConn: dentro das tramas de cada ligação também não há
// nada em claro (o tap junta as ligações; aqui há uma só, a do dial).
func TestRoomFramesPerConn(t *testing.T) {
	tr := startTunnel(t, HubConfig{DialWait: 2 * time.Second})
	o := Options{URL: "ws" + strings.TrimPrefix(tr.ts.URL, "http"), Room: "sala-secreta-xyz", Token: testToken}
	// A escuta entra por outra porta do mesmo relay, para o tap só ver o dial.
	lo := o
	lo.URL = "ws" + strings.TrimPrefix(httpServer(t, tr.hub), "http")
	echoRoom(t, lo)
	time.Sleep(100 * time.Millisecond)
	c := dialT(t, o)
	c.Write([]byte("DADOS-DA-SALA-EM-CLARO"))
	got := make([]byte, 22)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatal(err)
	}
	c.Close()
	time.Sleep(100 * time.Millisecond)
	in, out := tr.tap.bytes()
	for _, b := range [][]byte{in, out} {
		for _, m := range wsPayloads(t, afterUpgrade(t, b)) {
			for _, s := range []string{"/v1/room", "sala-secreta-xyz", "role", "ROOM", testToken, "DADOS-DA-SALA"} {
				if bytes.Contains(m, []byte(s)) {
					t.Errorf("em claro numa trama: %q", s)
				}
			}
		}
	}
}

// httpServer serve h noutra porta e devolve o endereço.
func httpServer(t *testing.T, h http.Handler) string {
	t.Helper()
	ts := testRelay(false, h)
	t.Cleanup(ts.Close)
	return ts.URL
}

// TestLegacyRooms: o caminho antigo (/v1/room com o token no cabeçalho) só
// com LegacyRooms, e deixa uma linha no log; um cliente antigo e um novo
// encontram-se na mesma sala.
func TestLegacyRooms(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	old := func(o Options) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, o.URL+"/v1/room/"+o.Room+"?role=dial", &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer " + o.Token}}})
	}
	o := startHub(t, nil)
	if _, resp, err := old(o); err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("caminho antigo sem LegacyRooms: %v", err)
	}

	var logs logBuf
	o = startHub(t, func(c *HubConfig) { c.LegacyRooms = true; c.DialWait = 2 * time.Second; c.Log = log.New(&logs, "", 0) })
	echoRoom(t, o) // a escuta, nova, pelo túnel
	time.Sleep(100 * time.Millisecond)
	ws, _, err := old(o)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, b, err := ws.Read(ctx); err != nil || string(b) != readyMsg {
		t.Fatalf("ready: %q %v", b, err)
	}
	ws.Write(ctx, websocket.MessageBinary, []byte("antigo"))
	if _, b, err := ws.Read(ctx); err != nil || string(b) != "antigo" {
		t.Fatalf("eco entre o antigo e o novo: %q %v", b, err)
	}
	if !strings.Contains(logs.String(), "caminho antigo") {
		t.Fatalf("sem aviso no log: %s", logs.String())
	}
}

// TestRoomRefusals: as recusas da sala pelo túnel chegam como erros
// distintos: ninguém à escuta, sala cheia, pedido inválido.
func TestRoomRefusals(t *testing.T) {
	o := startHub(t, func(c *HubConfig) { c.MaxWaiting = 1; c.DialWait = 300 * time.Millisecond })
	ctx := context.Background()
	if _, err := Dial(ctx, o); !errors.Is(err, ErrNoListener) {
		t.Fatalf("sem escuta: %v", err)
	}
	// Sala cheia: uma escuta já espera; a segunda não cabe.
	first := listen(t, o)
	go first.Accept()
	if _, err := Listen(o, nil); !errors.Is(err, ErrRoomFull) {
		t.Fatalf("registo recusado: %v", err)
	}
	lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := connect(lctx, o, roleListen); err == nil || !errors.Is(err, ErrRoomFull) {
		t.Fatalf("sala cheia: %v", err)
	}
	// Pedidos inválidos.
	for _, p := range []string{"/v1/room/" + strings.Repeat("x", 80) + "?role=dial", "/v1/room/sala?role=outro",
		"/v1/room/sala?role=dial&role=listen", "/v1/room/sala?role=dial&x=1", "/v1/rooms/sala?role=dial", "/v1/room/s%61la?role=dial"} {
		sc, raw, err := rawTunnel(ctx, strings.Replace(o.URL, "ws", "http", 1), tunnelKey(testToken), nil)
		if err != nil {
			t.Fatal(err)
		}
		sc.WriteMessage(mustPacket(t, tunnelHead{ID: 1, Method: tunnelRoomMethod, Path: p}, nil))
		raw.SetReadDeadline(time.Now().Add(3 * time.Second))
		m, err := sc.ReadMessage()
		raw.Close()
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if h := tunnelwire.RoomCode(m); h != http.StatusBadRequest {
			t.Fatalf("%s: %+v", p, h)
		}
	}
}

// TestRoomWaitInterrupted: fechar o Listener solta o Accept à espera, e o
// prazo do Dial corta a espera pela escuta (a vida da ligação não depende
// do ctx, mas a espera sim).
func TestRoomWaitInterrupted(t *testing.T) {
	o := startHub(t, func(c *HubConfig) { c.DialWait = 10 * time.Second })
	l := listen(t, o)
	done := make(chan error, 1)
	go func() { _, err := l.Accept(); done <- err }()
	time.Sleep(200 * time.Millisecond)
	l.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Accept sem erro depois de fechar")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("o Accept à espera não soltou")
	}
	o.Room = "outra"
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Dial(ctx, o); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Fatalf("dial com prazo: %v em %s", err, time.Since(start))
	}
}

// TestRoomOldRelay: um relay sem o túnel dá um erro claro (e o cliente nunca
// volta ao caminho antigo, que mostra o token).
func TestRoomOldRelay(t *testing.T) {
	var sawAuth bool
	url := httpServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || strings.Contains(r.URL.Path, "room") {
			sawAuth = true
		}
		http.NotFound(w, r)
	}))
	o := Options{URL: "ws" + strings.TrimPrefix(url, "http"), Room: "sala", Token: testToken}
	if _, err := Dial(context.Background(), o); err == nil || !strings.Contains(err.Error(), "versão antiga") {
		t.Fatalf("relay antigo: %v", err)
	}
	if sawAuth {
		t.Fatal("o cliente tentou o caminho antigo")
	}
}
