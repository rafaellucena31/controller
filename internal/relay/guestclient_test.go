package relay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/tunnelwire"
)

func TestDialGuestPair(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	o := Options{URL: tr.ts.URL, Room: ShareRoom(testShare), Token: testToken, GuestKey: tunnelwire.GuestKey("link")}
	l := listen(t, o)
	clear(o.GuestKey) // a escuta mantém a sua cópia
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := l.Accept()
		accepted <- c
	}()
	waitGuestRoom(t, tr.hub, o.Room, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	g, err := DialGuest(ctx, Options{URL: o.URL}, "link")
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
	for _, pair := range [][2]net.Conn{{g, c}, {c, g}} {
		if _, err := io.WriteString(pair[0], "olá"); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len("olá"))
		if _, err := io.ReadFull(pair[1], buf); err != nil || string(buf) != "olá" {
			t.Fatalf("recebi %q, %v", buf, err)
		}
	}
	g.Close()
	if b, err := io.ReadAll(c); err != nil || len(b) != 0 {
		t.Fatalf("fim do convidado: %q, %v", b, err)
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
		if _, err := DialGuest(ctx, o, "link"); err == nil || !strings.Contains(err.Error(), "sala cheia") {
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
