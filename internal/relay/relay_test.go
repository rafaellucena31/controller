package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testToken = "token-de-teste-com-tamanho-suficiente"

func testRelay(tls bool, h http.Handler) *httptest.Server {
	ts := httptest.NewUnstartedServer(h)
	ts.Config = HTTPServer(h)
	if tls {
		ts.StartTLS()
	} else {
		ts.Start()
	}
	return ts
}

func startHub(t *testing.T, mod func(*HubConfig)) Options {
	t.Helper()
	cfg := HubConfig{Token: testToken, DialWait: 500 * time.Millisecond}
	if mod != nil {
		mod(&cfg)
	}
	ts := testRelay(false, NewHub(cfg))
	t.Cleanup(ts.Close)
	return Options{URL: "ws" + strings.TrimPrefix(ts.URL, "http"), Room: "sala", Token: testToken}
}

func listen(t *testing.T, o Options) *Listener {
	t.Helper()
	l, err := Listen(o, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func dialT(t *testing.T, o Options) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestPairAndEcho(t *testing.T) {
	o := startHub(t, nil)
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

	// Várias sessões seguidas e em paralelo na mesma sala.
	done := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func(i int) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			c, err := Dial(ctx, o)
			if err != nil {
				done <- err
				return
			}
			defer c.Close()
			msg := bytes.Repeat([]byte{byte('a' + i)}, 200_000) // maior que um bloco
			go c.Write(msg)
			got := make([]byte, len(msg))
			c.SetReadDeadline(time.Now().Add(10 * time.Second))
			if _, err := io.ReadFull(c, got); err != nil {
				done <- err
				return
			}
			if !bytes.Equal(got, msg) {
				done <- errors.New("eco diferente do enviado")
				return
			}
			done <- nil
		}(i)
	}
	for i := 0; i < 4; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestCloseReachesPeer(t *testing.T) {
	o := startHub(t, nil)
	l := listen(t, o)
	acc := make(chan net.Conn, 1)
	go func() {
		if c, err := l.Accept(); err == nil {
			acc <- c
		}
	}()
	c := dialT(t, o)
	srv := <-acc
	defer srv.Close()
	c.Close()
	srv.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := srv.Read(make([]byte, 1)); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a outra ponta devia ver o fecho, obteve %v", err)
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatalf("a outra ponta não viu o fecho a tempo: %v", err)
	}
}

func TestReadDeadline(t *testing.T) {
	o := startHub(t, nil)
	l := listen(t, o)
	go l.Accept()
	c := dialT(t, o)
	c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	_, err := c.Read(make([]byte, 1))
	if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
		t.Fatalf("esperava timeout, obteve %v", err)
	}
}

func TestNoListener(t *testing.T) {
	o := startHub(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Dial(ctx, o); !errors.Is(err, ErrNoListener) {
		t.Fatalf("esperava ErrNoListener, obteve %v", err)
	}
}

func TestWrongToken(t *testing.T) {
	o := startHub(t, nil)
	o.Token = "outro-token-qualquer-errado-123"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Dial(ctx, o)
	if err == nil || !strings.Contains(err.Error(), "token recusado") {
		t.Fatalf("esperava token recusado, obteve %v", err)
	}
}

func TestRoomsAreSeparate(t *testing.T) {
	o := startHub(t, nil)
	l := listen(t, o)
	go l.Accept()
	time.Sleep(100 * time.Millisecond)
	other := o
	other.Room = "outra"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Dial(ctx, other); !errors.Is(err, ErrNoListener) {
		t.Fatalf("salas diferentes não se deviam emparelhar: %v", err)
	}
}

func TestListenerReconnects(t *testing.T) {
	// O listener arranca antes de o relay existir e liga-se quando ele aparece.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	o := Options{URL: "ws://" + addr, Room: "sala", Token: testToken}
	l, err := NewListener(o, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	acc := make(chan net.Conn, 1)
	go func() {
		if c, err := l.Accept(); err == nil {
			acc <- c
		}
	}()
	time.Sleep(300 * time.Millisecond)

	ln2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("porta já não está livre: %v", err)
	}
	ts := httptest.NewUnstartedServer(NewHub(HubConfig{Token: testToken, DialWait: 5 * time.Second}))
	ts.Config = HTTPServer(ts.Config.Handler)
	ts.Listener.Close()
	ts.Listener = ln2
	ts.Start()
	defer ts.Close()

	c := dialT(t, o)
	select {
	case srv := <-acc:
		srv.Close()
	case <-time.After(10 * time.Second):
		t.Fatal("o listener não se religou")
	}
	c.Close()
}

func TestPinnedSelfSigned(t *testing.T) {
	ts := testRelay(true, NewHub(HubConfig{Token: testToken, DialWait: 500 * time.Millisecond}))
	defer ts.Close()
	sum := sha256.Sum256(ts.Certificate().Raw)
	o := Options{URL: "wss" + strings.TrimPrefix(ts.URL, "https"), Room: "sala", Token: testToken}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Dial(ctx, o); err == nil || errors.Is(err, ErrNoListener) {
		t.Fatalf("sem pin, um certificado autoassinado devia ser recusado: %v", err)
	}
	o.Pin = strings.Repeat("00", 32)
	if _, err := Dial(ctx, o); err == nil || errors.Is(err, ErrNoListener) {
		t.Fatalf("um pin errado devia ser recusado: %v", err)
	}
	o.Pin = hex.EncodeToString(sum[:])
	if _, err := Dial(ctx, o); !errors.Is(err, ErrNoListener) {
		t.Fatalf("com o pin certo a ligação devia chegar ao relay: %v", err)
	}
}

func TestValidate(t *testing.T) {
	ok := Options{URL: "wss://203.0.113.10:443", Room: "admin", Token: "x"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Options{
		{URL: "203.0.113.10", Room: "admin", Token: "x"},
		{URL: "tcp://host", Room: "admin", Token: "x"},
		{URL: "wss://host", Room: "com espaço", Token: "x"},
		{URL: "wss://host", Room: "a/b", Token: "x"},
		{URL: "wss://host", Room: "admin"},
		{URL: "wss://host", Room: "admin", Token: "x", Pin: "abc"},
	} {
		if bad.Validate() == nil {
			t.Errorf("devia ser inválido: %+v", bad)
		}
	}
}

// Quem chama cancela o seu ctx mal o Dial devolve (é o que o defer cancel()
// faz): a ligação já emparelhada não pode cair por isso.
func TestDialSurvivesCallerCancel(t *testing.T) {
	o := startHub(t, nil)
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
	for i := 0; i < 40; i++ {
		var c net.Conn
		var err error
		for try := 0; try < 100; try++ { // o listener volta a estacionar entre sessões
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			c, err = Dial(ctx, o)
			cancel()
			if err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("ligação %d: %v", i, err)
		}
		c.SetDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 3)
		if _, err := c.Write([]byte("ola")); err != nil {
			t.Fatalf("ligação %d: escrita: %v", i, err)
		}
		if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ola" {
			t.Fatalf("ligação %d: eco %q, %v", i, buf, err)
		}
		c.Close()
	}
}
