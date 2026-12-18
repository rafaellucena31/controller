package relay

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"app/internal/secure"
	"app/internal/tunnelwire"
	"github.com/coder/websocket"
)

func TestGuestTunnelKey(t *testing.T) {
	// HKDF à mão, com o texto do fragmento do link como entrada.
	const secret = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	extract := hmac.New(sha256.New, nil)
	extract.Write([]byte(secret))
	expand := hmac.New(sha256.New, extract.Sum(nil))
	expand.Write([]byte("controller/guest-tunnel/v1\x01"))
	if got := tunnelwire.GuestKey(secret); !bytes.Equal(got, expand.Sum(nil)) || bytes.Equal(got, tunnelwire.Key(secret)) {
		t.Fatalf("chave do túnel do convidado = %x", got)
	}
}

func guestTestTunnel(t *testing.T, tr *tunnelRelay, key []byte) *secure.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sc, raw, err := rawTunnel(ctx, tr.ts.URL, key, http.Header{"Origin": {tr.ts.URL}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { abortConn(raw) })
	sc.SetDeadline(time.Now().Add(5 * time.Second))
	return sc
}

func guestRoomRequest(t *testing.T, tr *tunnelRelay, name, role string, body []byte) *secure.Conn {
	t.Helper()
	sc := guestTestTunnel(t, tr, tunnelKey(testToken))
	head := tunnelHead{ID: 1, Method: tunnelRoomMethod, Path: "/v1/room/" + name + "?role=" + role}
	if err := sc.WriteMessage(mustPacket(t, head, body)); err != nil {
		t.Fatal(err)
	}
	return sc
}

func guestControl(t *testing.T, sc *secure.Conn, want int) {
	t.Helper()
	msg, err := sc.ReadMessage()
	if err != nil || tunnelwire.RoomCode(msg) != want {
		t.Fatalf("controlo %x, %v; esperava %d", msg, err, want)
	}
}

func waitGuestRoom(t *testing.T, h *Hub, room string, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for h.waiting(room) != n {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d à espera, queria %d", room, h.waiting(room), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func parkGuestListener(t *testing.T, tr *tunnelRelay, room string, key []byte) *secure.Conn {
	t.Helper()
	n := tr.hub.waiting(room)
	sc := guestRoomRequest(t, tr, room, roleListen, key)
	guestControl(t, sc, 201)
	waitGuestRoom(t, tr.hub, room, n+1)
	return sc
}

func TestGuestTunnelPair(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	o := Options{URL: tr.ts.URL, Room: ShareRoom(testShare), Token: testToken}
	key := tunnelwire.GuestKey("link")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type result struct {
		c   net.Conn
		err error
	}
	ch := make(chan result, 1)
	o.GuestKey = key
	go func() {
		c, err := connect(ctx, o, roleListen)
		ch <- result{c, err}
	}()
	waitGuestRoom(t, tr.hub, o.Room, 1)
	g := guestTestTunnel(t, tr, key)
	guestControl(t, g, 200) // sem pedido ROOM
	r := receive(t, ch)
	if r.err != nil {
		t.Fatal(r.err)
	}
	defer r.c.Close()
	r.c.SetDeadline(time.Now().Add(5 * time.Second))
	if err := g.WriteMessage(append([]byte{tunnelwire.RoomData}, "olá"...)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("olá"))
	if _, err := io.ReadFull(r.c, buf); err != nil || string(buf) != "olá" {
		t.Fatalf("na escuta: %q, %v", buf, err)
	}
	if _, err := io.WriteString(r.c, "resposta"); err != nil {
		t.Fatal(err)
	}
	if b, err := tunnelwire.ReadRoom(g); err != nil || string(b) != "resposta" {
		t.Fatalf("no convidado: %q, %v", b, err)
	}
	if err := g.WriteMessage(tunnelwire.RoomControl(tunnelwire.RoomEnd)); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(r.c); err != nil || len(b) != 0 {
		t.Fatalf("fim: %q, %v", b, err)
	}
}

func TestGuestTunnelMessageLimit(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	key := tunnelwire.GuestKey("link")
	l := parkGuestListener(t, tr, "cw-a", key)
	g := guestTestTunnel(t, tr, key)
	guestControl(t, g, 200)
	guestControl(t, l, 200)

	msg := make([]byte, roomChunk+1) // tipo e o máximo de dados
	msg[0] = tunnelwire.RoomData
	if err := g.WriteMessage(msg); err != nil {
		t.Fatal(err)
	}
	if got, err := l.ReadMessage(); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("trama no limite: recebidos %d bytes, %v", len(got), err)
	}
	if err := g.WriteMessage(append(msg, 0)); err != nil {
		t.Fatal(err)
	}
	got, err := l.ReadMessage()
	if err != nil || tunnelwire.RoomCode(got) != tunnelwire.RoomDropped {
		t.Fatalf("trama acima do limite: esperava RoomDropped, recebi %d bytes, %v", len(got), err)
	}
}

func TestGuestTunnelGrace(t *testing.T) {
	var seconds atomic.Int64
	tr := startTunnel(t, HubConfig{MaxFails: 2, DialWait: 40 * time.Millisecond, guestNow: func() time.Time { return time.Unix(seconds.Load(), 0) }})
	key := tunnelwire.GuestKey("link")
	reject := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		_, raw, err := openTunnel(ctx, "ws"+strings.TrimPrefix(tr.ts.URL, "http")+"/", Options{}.httpClient(), key, 0, 0)
		if raw != nil {
			abortConn(raw)
		}
		if err != ErrTunnelAuth {
			t.Fatalf("chave não registada: %v", err)
		}
	}
	reject()
	waitFree(t, tr.hub, 2*time.Second)
	_, out := tr.tap.bytes()
	// A única trama do servidor é um fecho 1000 sem texto.
	if frames := afterUpgrade(t, out); !bytes.Equal(frames, []byte{0x88, 2, 0x03, 0xe8}) {
		t.Fatalf("resposta com chave desconhecida: %x", frames)
	}
	room := ShareRoom(testShare)
	first := parkGuestListener(t, tr, room, key)
	second := parkGuestListener(t, tr, room, key)
	first.Close()
	waitGuestRoom(t, tr.hub, room, 1)
	seconds.Store(60) // ainda há uma escuta
	g := guestTestTunnel(t, tr, key)
	guestControl(t, g, 200)
	guestControl(t, second, 200)
	seconds.Store(89)
	guestControl(t, guestTestTunnel(t, tr, key), 404)
	seconds.Store(90) // mesmo com a conversa em curso
	reject()
	if !tr.hub.fails.locked("127.0.0.1") {
		t.Fatal("as duas recusas não bloquearam o IP")
	}
}

// A escuta seguinte encontra logo um convidado. A margem recomeça no
// emparelhamento, mesmo sem a escuta ter passado pela fila.
func TestGuestTunnelRepark(t *testing.T) {
	var seconds atomic.Int64
	tr := startTunnel(t, HubConfig{guestNow: func() time.Time { return time.Unix(seconds.Load(), 0) }})
	key := tunnelwire.GuestKey("link")
	parkGuestListener(t, tr, "cw-a", key).Close()
	waitGuestRoom(t, tr.hub, "cw-a", 0)
	seconds.Store(25)
	g := guestTestTunnel(t, tr, key)
	waitGuestRoom(t, tr.hub, "cw-a", 1)
	l := guestRoomRequest(t, tr, "cw-a", roleListen, key)
	guestControl(t, l, 201)
	guestControl(t, l, 200)
	guestControl(t, g, 200)
	seconds.Store(54)
	if keys, _ := tr.hub.tunnelKeys(); len(keys) != 2 {
		t.Fatal("a margem não recomeçou")
	}
	seconds.Store(55)
	if keys, _ := tr.hub.tunnelKeys(); len(keys) != 1 {
		t.Fatal("a chave ficou depois da margem")
	}
}

func TestGuestTunnelRooms(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	a, b := tunnelwire.GuestKey("a"), tunnelwire.GuestKey("b")
	la := parkGuestListener(t, tr, "cw-a", a)
	lb := parkGuestListener(t, tr, "cw-b", b)
	for _, p := range []struct {
		key      []byte
		listener *secure.Conn
		data     string
	}{{b, lb, "B"}, {a, la, "A"}} {
		g := guestTestTunnel(t, tr, p.key)
		guestControl(t, g, 200)
		guestControl(t, p.listener, 200)
		if err := p.listener.WriteMessage(append([]byte{tunnelwire.RoomData}, p.data...)); err != nil {
			t.Fatal(err)
		}
		if got, err := tunnelwire.ReadRoom(g); err != nil || string(got) != p.data {
			t.Fatalf("sala %s: %q, %v", p.data, got, err)
		}
		if err := p.listener.WriteMessage(tunnelwire.RoomControl(tunnelwire.RoomEnd)); err != nil {
			t.Fatal(err)
		}
		guestControl(t, g, tunnelwire.RoomEnd)
	}
}

func TestGuestTunnelTokenFirst(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	l := parkGuestListener(t, tr, "cw-a", tunnelwire.GuestKey("a"))
	keys, _ := tr.hub.tunnelKeys()
	if len(keys) != 2 || !bytes.Equal(keys[0], tunnelKey(testToken)) {
		t.Fatal("o token não é a primeira das duas chaves")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := tr.client(t, testToken).Caps(ctx); err != nil {
		t.Fatal(err)
	}
	guestControl(t, guestRoomRequest(t, tr, "cw-a", roleDial, nil), 200)
	guestControl(t, l, 200)
}

func TestGuestTunnelRestricted(t *testing.T) {
	for _, head := range []tunnelHead{
		{ID: 1, Method: "GET", Path: "/v1/mem"},
		{ID: 1, Method: tunnelRoomMethod, Path: "/v1/room/cw-b?role=dial"},
		{ID: 1, Method: "OUTRO", Path: "/"},
	} {
		t.Run(head.Method, func(t *testing.T) {
			var hits atomic.Int32
			tr := startTunnel(t, HubConfig{MemWrap: func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); next.ServeHTTP(w, r) })
			}})
			key := tunnelwire.GuestKey("a")
			l := parkGuestListener(t, tr, "cw-a", key)
			parkGuestListener(t, tr, "cw-b", tunnelwire.GuestKey("b"))
			g := guestTestTunnel(t, tr, key)
			if err := g.WriteMessage(mustPacket(t, head, nil)); err != nil {
				t.Fatal(err)
			}
			guestControl(t, l, 200)
			guestControl(t, l, tunnelwire.RoomDropped)
			if hits.Load() != 0 || tr.hub.waiting("cw-b") != 1 {
				t.Fatal("o pedido saiu da sala do convidado")
			}
		})
	}
}

func waitGuestCount(t *testing.T, h *Hub, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.guests.mu.Lock()
		n := h.guests.n
		h.guests.mu.Unlock()
		if n == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ficaram %d convidados, queria %d", n, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGuestTunnelLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
	}{
		{"por IP", 12},
		{"total", 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := startTunnel(t, HubConfig{MaxConns: 1, MaxWaiting: 100, TrustedProxies: []string{"127.0.0.1"}})
			key := tunnelwire.GuestKey("link")
			room := ShareRoom(testShare)
			parkGuestListener(t, tr, room, key).Close()
			waitFree(t, tr.hub, 2*time.Second)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			// Encher até à penúltima vaga. Para o limite total, cada
			// convidado chega de um IP diferente pelo proxy de confiança.
			waiting := tc.limit - 1
			for i := range waiting {
				hdr := http.Header{"Origin": {tr.ts.URL}}
				if tc.name == "total" {
					hdr.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i+1))
				}
				_, raw, err := rawTunnel(ctx, tr.ts.URL, key, hdr)
				if err != nil {
					t.Fatalf("convidado %d: %v", i+1, err)
				}
				t.Cleanup(func() { abortConn(raw) })
				waitGuestRoom(t, tr.hub, room, i+1)
			}
			ws, _, err := websocket.Dial(ctx, tr.ts.URL+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ws.CloseNow()
			if len(tr.hub.sem) != 1 {
				t.Fatal("handshake sem vaga geral")
			}
			tr.hub.guests.mu.Lock()
			initial := tr.hub.guests.n
			tr.hub.guests.mu.Unlock()
			if initial != waiting {
				t.Fatalf("antes do handshake: %d", initial)
			}
			raw := websocket.NetConn(ctx, ws, websocket.MessageBinary)
			if _, err := secure.Client(raw, key); err != nil {
				t.Fatal(err)
			}
			waitFree(t, tr.hub, 2*time.Second)
			// A última vaga foi ocupada só depois do handshake.
			waitGuestRoom(t, tr.hub, room, waiting+1)
			denied := guestTestTunnel(t, tr, key)
			guestControl(t, denied, 429)
			denied.Close()
			waitFree(t, tr.hub, 2*time.Second)
			ws.CloseNow()
			waitGuestRoom(t, tr.hub, room, waiting)
			waitGuestCount(t, tr.hub, initial)
		})
	}
}

func TestGuestTunnelInvalidRoom(t *testing.T) {
	tr := startTunnel(t, HubConfig{DialWait: 50 * time.Millisecond})
	key := tunnelwire.GuestKey("a")
	parkGuestListener(t, tr, "cw-a", key)
	for _, tc := range []struct {
		name, room, role string
		body             []byte
	}{
		{"31", "cw-b", roleListen, tunnelwire.GuestKey("b")[:31]},
		{"33", "cw-b", roleListen, append(tunnelwire.GuestKey("b"), 0)},
		{"dial", "cw-a", roleDial, key},
		{"prefixo", "outra", roleListen, tunnelwire.GuestKey("outra")},
		{"outra chave", "cw-a", roleListen, tunnelwire.GuestKey("b")},
		{"outra sala", "cw-b", roleListen, key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guestControl(t, guestRoomRequest(t, tr, tc.room, tc.role, tc.body), 400)
		})
	}
}

func TestGuestTunnelKeyLimit(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	if maxGuestKeys <= maxGuests {
		t.Fatal("sem margem para as chaves")
	}
	fillGuestKeys(t, tr.hub)
	guestControl(t, guestRoomRequest(t, tr, "cw-extra", roleListen, tunnelwire.GuestKey("extra")), 429)
	parkGuestListener(t, tr, "cw-0", tunnelwire.GuestKey("cw-0"))
}

func joinGuestListener(t *testing.T, h *Hub, ctx context.Context, room string, key guestKey) *peer {
	t.Helper()
	l := &peer{role: roleListen, room: room, key: &key, ctx: ctx}
	if status := h.join(l); status != 200 {
		t.Fatalf("escuta em %s: %d", room, status)
	}
	return l
}

// Encher o registo pelo mesmo join das escutas, sem abrir 80 sockets.
func fillGuestKeys(t *testing.T, h *Hub) {
	t.Helper()
	for i := range maxGuestKeys {
		room := fmt.Sprintf("cw-%d", i)
		joinGuestListener(t, h, t.Context(), room, guestKey(tunnelwire.GuestKey(room)))
	}
}

func TestGuestTunnelDeadListener(t *testing.T) {
	now := time.Unix(0, 0)
	h := NewHub(HubConfig{guestNow: func() time.Time { return now }})
	ctx, cancel := context.WithCancel(t.Context())
	l := joinGuestListener(t, h, ctx, "cw-a", guestKey(tunnelwire.GuestKey("link")))
	cancel()

	// O dial tira a escuta morta da fila antes de ela chamar leave.
	d := &peer{role: roleDial, room: l.room, ctx: t.Context()}
	if status := h.join(d); status != 200 || d.other != nil || h.waiting(l.room) != 1 {
		t.Fatalf("só o dial devia ficar à espera: estado %d, %d na fila", status, h.waiting(l.room))
	}
	h.leave(l)
	h.leave(d)
	now = now.Add(guestKeyGrace - time.Second)
	if keys, _ := h.tunnelKeys(); len(keys) != 2 {
		t.Fatal("a chave desapareceu antes do fim da margem")
	}
	now = now.Add(time.Second)
	if keys, _ := h.tunnelKeys(); len(keys) != 1 {
		t.Fatal("a chave da escuta morta continua a ocupar uma vaga")
	}
	fillGuestKeys(t, h)
}

func TestGuestTunnelReusedKey(t *testing.T) {
	now := time.Unix(0, 0)
	h := NewHub(HubConfig{guestNow: func() time.Time { return now }})
	key := guestKey(tunnelwire.GuestKey("link"))
	l := joinGuestListener(t, h, t.Context(), "cw-a", key)
	h.leave(l)

	// O handshake começa na margem e guarda a sala original da chave.
	keys, rooms := h.tunnelKeys()
	if len(keys) != 2 || !bytes.Equal(keys[1], key[:]) || rooms[1] != l.room {
		t.Fatal("a chave não ficou registada na sala original")
	}
	now = now.Add(guestKeyGrace)
	joinGuestListener(t, h, t.Context(), "cw-b", key)
	old := guestKey(keys[1])
	d := &peer{role: roleDial, room: rooms[1], key: &old, ctx: t.Context()}
	if status := h.join(d); status != 404 {
		t.Fatalf("convidado com a sala antiga da chave: %d, esperava 404", status)
	}
}

func TestGuestTunnelReusedRoom(t *testing.T) {
	var seconds atomic.Int64
	tr := startTunnel(t, HubConfig{guestNow: func() time.Time { return time.Unix(seconds.Load(), 0) }})
	a, b := tunnelwire.GuestKey("a"), tunnelwire.GuestKey("b")
	parkGuestListener(t, tr, "cw-a", a).Close()
	waitGuestRoom(t, tr.hub, "cw-a", 0)
	guestTestTunnel(t, tr, a)
	waitGuestRoom(t, tr.hub, "cw-a", 1)
	seconds.Store(31)
	l := parkGuestListener(t, tr, "cw-a", b)
	guestControl(t, guestTestTunnel(t, tr, b), 200)
	guestControl(t, l, 200)
}

func TestGuestTunnelOrigin(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(ctx, tr.ts.URL+"/", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://outro.exemplo"}}})
	if ws != nil {
		ws.CloseNow()
	}
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("outra origem: %v, %v", resp, err)
	}
	guestTestTunnel(t, tr, tunnelKey(testToken)) // a própria origem passa
	// Um terminador TLS pode entregar ao relay um pedido HTTP com origem HTTPS.
	ws, _, err = websocket.Dial(ctx, tr.ts.URL+"/", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {strings.Replace(tr.ts.URL, "http:", "https:", 1)}}})
	if err != nil {
		t.Fatal(err)
	}
	ws.CloseNow()
}

func TestGuestTunnelTLSOrigin(t *testing.T) {
	ts := httptest.NewTLSServer(NewHub(HubConfig{Token: testToken}))
	defer ts.Close()
	for origin, ok := range map[string]bool{"": true, ts.URL: true, strings.Replace(ts.URL, "https:", "http:", 1): false, "https://127.0.0.1": false} {
		header := http.Header{}
		if origin != "" {
			header.Set("Origin", origin)
		}
		ws, resp, err := websocket.Dial(t.Context(), ts.URL+"/", &websocket.DialOptions{HTTPClient: ts.Client(), HTTPHeader: header})
		if ws != nil {
			ws.CloseNow()
		}
		if (err == nil) != ok || !ok && (resp == nil || resp.StatusCode != 403) {
			t.Errorf("origem %q: %v %v", origin, resp, err)
		}
	}
}

func TestListenerClonesGuestKey(t *testing.T) {
	key := tunnelwire.GuestKey("teste")
	l, err := NewListener(Options{URL: "https://relay.exemplo", Token: testToken, Room: ShareRoom(testShare), GuestKey: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	clear(key)
	if !bytes.Equal(l.o.GuestKey, tunnelwire.GuestKey("teste")) {
		t.Fatal("a escuta conservou a chave do chamador por referência")
	}
}
