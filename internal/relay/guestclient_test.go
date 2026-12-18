package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"app/internal/tunnelwire"
)

// O tap vê só o convidado. A escuta regista a chave noutra porta do
// mesmo relay. Com HTTP local vemos o que seria visível depois de abrir o TLS.
func TestGuestTunnelWire(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	if tr.hub.page == nil {
		tr.hub.page = testWebPage(t, "sem página compilada")
	}
	const secret = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	const question, answer = "PERGUNTA-DO-CONVIDADO", "RESPOSTA-DO-HUB"
	key := tunnelwire.GuestKey(secret)
	o := Options{URL: httpServer(t, tr.hub), Room: ShareRoom(testShare), Token: testToken, GuestKey: bytes.Clone(key)}
	l := listen(t, o)
	clear(o.GuestKey) // a escuta mantém a sua cópia
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := l.Accept()
		accepted <- c
	}()
	waitGuestRoom(t, tr.hub, o.Room, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tr.ts.URL+"/#"+secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Close = true
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := tr.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /: %d, %v", resp.StatusCode, err)
	}

	g, err := DialGuest(ctx, Options{URL: tr.ts.URL}, secret)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	defer g.Close()
	c := receive(t, accepted)
	if c == nil {
		t.Fatal("a escuta falhou")
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	g.SetDeadline(time.Now().Add(5 * time.Second))
	// Escrever diretamente na sala para testar a proteção do túnel mesmo
	// sem a cifragem adicional do canal interno com o hub.
	send := func(from, to net.Conn, msg string) {
		t.Helper()
		if _, err := io.WriteString(from, msg); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(msg))
		if _, err := io.ReadFull(to, buf); err != nil || string(buf) != msg {
			t.Fatalf("recebi %q, %v", buf, err)
		}
	}
	send(g, c, question)
	send(c, g, answer)
	g.Close()
	if b, err := io.ReadAll(c); err != nil || len(b) != 0 {
		t.Fatalf("fim do convidado: %q, %v", b, err)
	}
	c.Close()
	// A vaga só volta depois de o relay fechar o WebSocket do convidado.
	waitGuestCount(t, tr.hub, 0)
	// As formas sem padding também apanham as codificações com "=".
	checkGuestWire(t, tr, []string{
		testShare, o.Room, secret, question, answer, string(key),
		hex.EncodeToString(key), strings.ToUpper(hex.EncodeToString(key)),
		base64.RawStdEncoding.EncodeToString(key), base64.RawURLEncoding.EncodeToString(key),
	})
}

func checkGuestWire(t *testing.T, tr *tunnelRelay, markers []string) {
	t.Helper()
	in, out := tr.tap.each()
	if len(in) != 2 {
		t.Fatalf("%d ligações, esperava a página e o túnel", len(in))
	}
	for i, req := range in {
		if !bytes.HasPrefix(req, []byte("GET / HTTP/1.1\r\n")) {
			t.Fatalf("pedido %d fora da raiz", i)
		}
	}
	headers, body, ok := bytes.Cut(out[0], []byte("\r\n\r\n"))
	if !ok || !bytes.Equal(body, tr.hub.page.gz) || len(afterUpgrade(t, in[0])) != 0 {
		t.Fatal("resposta diferente da página comum ou pedido adicional")
	}
	if !bytes.HasPrefix(out[1], []byte("HTTP/1.1 101 ")) {
		t.Fatal("sem resposta ao upgrade")
	}

	check := func(where string, data []byte) {
		t.Helper()
		for _, marker := range markers {
			if bytes.Contains(data, []byte(marker)) {
				t.Errorf("%s: %q em claro", where, marker)
			}
		}
	}
	check("pedido da página", in[0])
	check("cabeçalhos da página", headers)
	for direction, wire := range map[string][]byte{"convidado → relay": in[1], "relay → convidado": out[1]} {
		check(direction, wire)
		var data bytes.Buffer
		binary := 0
		complete := visitWSFrames(afterUpgrade(t, wire), func(fin bool, op byte, p []byte) {
			check(direction, p)
			switch op {
			case 8:
				if !fin || !bytes.Equal(p, []byte{0x03, 0xe8}) {
					t.Errorf("%s: fecho diferente de 1000 sem texto: %x", direction, p)
				}
			case 2:
				binary++
			}
			if op < 8 {
				data.Write(p)
			}
		})
		if !complete || binary < 3 { // handshake, dados e fim ou aviso de emparelhamento
			t.Fatalf("%s: captura incompleta (%d tramas binárias)", direction, binary)
		}
		check(direction, data.Bytes())
	}
}

func TestDialGuestDropped(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	l := parkGuestListener(t, tr, ShareRoom(testShare), tunnelwire.GuestKey("link"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	g, err := DialGuest(ctx, Options{URL: tr.ts.URL}, "link")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	g.SetDeadline(time.Now().Add(5 * time.Second))
	guestControl(t, l, 200)
	l.Close() // sem RoomEnd
	if _, err := g.Read(make([]byte, 1)); !errors.Is(err, tunnelwire.ErrDropped) {
		t.Fatalf("queda sem fim autenticado: %v", err)
	}
}

func TestDialGuestRefused(t *testing.T) {
	tr := startTunnel(t, HubConfig{DialWait: 50 * time.Millisecond})
	o := Options{URL: tr.ts.URL, Token: testToken, Room: ShareRoom(testShare)}
	parkGuestListener(t, tr, o.Room, tunnelwire.GuestKey("link"))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	// Mesmo com o token certo nas opções só vale a chave do link.
	if _, err := DialGuest(ctx, o, "errado"); !errors.Is(err, ErrGuestAuth) || errors.Is(err, ErrTunnelAuth) {
		t.Fatalf("recusa do link: %v", err)
	}
	if n := tr.upgrades.Load(); n != 2 {
		t.Fatalf("esperava uma escuta e uma só tentativa, houve %d upgrades", n)
	}
	c, err := Dial(ctx, o)
	if err != nil {
		t.Fatalf("a recusa afetou o token: %v", err)
	}
	c.Close()
}

func TestDialGuestControls(t *testing.T) {
	tr := startTunnel(t, HubConfig{DialWait: 40 * time.Millisecond})
	room := ShareRoom(testShare)
	parkGuestListener(t, tr, room, tunnelwire.GuestKey("link")).Close()
	waitGuestRoom(t, tr.hub, room, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	o := Options{URL: tr.ts.URL}
	t.Run("cheia", func(t *testing.T) {
		for range maxGuestsPerIP {
			leave, ok := tr.hub.guests.enter("127.0.0.1")
			if !ok {
				t.Fatal("faltou uma vaga")
			}
			defer leave()
		}
		if _, err := DialGuest(ctx, o, "link"); !errors.Is(err, ErrRoomFull) {
			t.Fatalf("sem vaga: %v", err)
		}
	})
	// Durante a margem a chave ainda é conhecida, mas não há escuta.
	if _, err := DialGuest(ctx, o, "link"); !errors.Is(err, ErrNoListener) {
		t.Fatalf("sem escuta: %v", err)
	}

}

func TestDialGuestPin(t *testing.T) {
	ts := testRelay(true, NewHub(HubConfig{Token: testToken}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	o := Options{URL: ts.URL, Pin: strings.Repeat("00", 32)}
	if _, err := DialGuest(ctx, o, "link"); !errors.Is(err, errPinMismatch) {
		t.Fatalf("pin errado: %v", err)
	}
	sum := sha256.Sum256(ts.Certificate().Raw)
	o.Pin = hex.EncodeToString(sum[:])
	if _, err := DialGuest(ctx, o, "link"); !errors.Is(err, ErrGuestAuth) {
		t.Fatalf("o pin certo devia chegar ao handshake: %v", err)
	}
}

func TestDialGuestTimeout(t *testing.T) {
	ts := testRelay(false, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	o := Options{URL: ts.URL, openTimeout: 100 * time.Millisecond}
	if _, err := DialGuest(ctx, o, "link"); !errors.Is(err, errTunnelTimeout) || ctx.Err() != nil {
		t.Fatalf("prazo da abertura: %v", err)
	}
}

func TestValidateGuestKey(t *testing.T) {
	o := Options{URL: "wss://relay", Room: ShareRoom(testShare), Token: testToken, GuestKey: tunnelwire.GuestKey("link")}
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // nenhuma validação deve chegar à rede
	if _, err := Dial(ctx, o); !errors.Is(err, errGuestKey) {
		t.Errorf("dial: %v", err)
	}
	if _, err := DialGuest(ctx, o, "link"); !errors.Is(err, errGuestKey) {
		t.Errorf("dial convidado: %v", err)
	}
	for _, n := range []int{0, 31, 33} {
		bad := o
		bad.GuestKey = make([]byte, n)
		if !errors.Is(bad.Validate(), errGuestKey) {
			t.Errorf("aceitou %d bytes", n)
		}
	}
	o.Room = "outra"
	if !errors.Is(o.Validate(), errGuestKey) {
		t.Error("aceitou sala sem cw-")
	}
}

func TestListenRegistered(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	o := Options{URL: tr.ts.URL, Token: testToken, Room: ShareRoom(testShare), GuestKey: tunnelwire.GuestKey("link")}
	l := listen(t, o)
	// Ainda sem Accept: já há chave e sala e o convidado pode entrar.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	g, err := DialGuest(ctx, Options{URL: o.URL}, "link")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}
