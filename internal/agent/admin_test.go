package agent

import (
	"context"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/relay"
)

const adminToken = "token-de-teste-com-tamanho-suficiente"

func dialAdmin(o relay.Options) (net.Conn, error) {
	var c net.Conn
	var err error
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		c, err = relay.Dial(ctx, o)
		cancel()
		if err == nil {
			return c, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, err
}

func TestAdminBridge(t *testing.T) {
	ts := httptest.NewUnstartedServer(relay.NewHub(relay.HubConfig{Token: adminToken, DialWait: 300 * time.Millisecond}))
	ts.Config = relay.HTTPServer(ts.Config.Handler)
	ts.Start()
	defer ts.Close()
	o := relay.Options{URL: "ws" + strings.TrimPrefix(ts.URL, "http"), Room: "admin", Token: adminToken}

	// O "controller local": devolve o que recebe.
	local, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	go func() {
		for {
			c, err := local.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &Server{AdminRelay: o, AdminTarget: local.Addr().String()}
	if _, _, err := s.Listen(ctx); err != nil {
		t.Fatal(err)
	}

	// Desligado por omissão: ninguém à escuta na sala.
	if st := s.adminStatus(); st.Active || !st.Available {
		t.Fatalf("estado inicial %+v", st)
	}
	c0, cancel0 := context.WithTimeout(context.Background(), 3*time.Second)
	if c, err := relay.Dial(c0, o); err == nil {
		c.Close()
		t.Fatal("com o modo administração desligado, a sala devia estar vazia")
	}
	cancel0()

	if err := s.adminStart(5); err != nil {
		t.Fatal(err)
	}
	if st := s.adminStatus(); !st.Active || st.Until == "" {
		t.Fatalf("depois de ligar: %+v", st)
	}
	for i := 0; i < 2; i++ { // duas ligações seguidas: a ponte volta a esperar
		c, err := dialAdmin(o)
		if err != nil {
			t.Fatalf("ligação %d: %v", i, err)
		}
		c.SetDeadline(time.Now().Add(5 * time.Second))
		c.Write([]byte("ola"))
		buf := make([]byte, 3)
		if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ola" {
			t.Fatalf("eco %d: %q %v", i, buf, err)
		}
		c.Close()
	}

	// Desligar fecha as ligações abertas e esvazia a sala.
	open, err := dialAdmin(o)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	open.Write([]byte("x"))
	open.SetDeadline(time.Now().Add(5 * time.Second))
	io.ReadFull(open, make([]byte, 1))
	if !s.adminStopIf(nil) {
		t.Fatal("adminStopIf devia ter desligado")
	}
	if _, err := open.Read(make([]byte, 1)); err == nil {
		t.Fatal("a ligação aberta devia ter sido fechada")
	}
	time.Sleep(300 * time.Millisecond)
	c1, cancel1 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel1()
	if c, err := relay.Dial(c1, o); err == nil {
		c.Close()
		t.Fatal("depois de desligar, a sala devia estar vazia")
	}

	// Sem controller local, não liga.
	s.AdminTarget = "127.0.0.1:1"
	if err := s.adminStart(5); err == nil {
		s.adminStopIf(nil)
		t.Fatal("devia falhar sem controller local")
	}
}
