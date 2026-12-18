package server

import (
	"context"
	"errors"
	"log"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/client"
	"github.com/rafaellucena31/controller/internal/relay"
	"github.com/rafaellucena31/controller/internal/secure"
)

func startRelayed(t *testing.T, mod func(*Config)) relay.Options {
	t.Helper()
	const token = "token-de-teste-com-tamanho-suficiente"
	ts := httptest.NewUnstartedServer(relay.NewHub(relay.HubConfig{Token: token, DialWait: 2 * time.Second}))
	ts.Config = relay.HTTPServer(ts.Config.Handler)
	ts.Start()
	t.Cleanup(ts.Close)
	o := relay.Options{URL: "ws" + strings.TrimPrefix(ts.URL, "http"), Room: "admin", Token: token}

	cfg := Config{
		Addr: "127.0.0.1:0", PSK: testPSK, FailDelay: -1, MaxFails: 3,
		Log: log.New(os.Stderr, "[server] ", log.Ltime),
	}
	if mod != nil {
		mod(&cfg)
	}
	s := New(cfg)
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	rl, err := relay.Listen(o, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	go s.ServeRelay(rl)
	t.Cleanup(s.Close)
	return o
}

func dialRelay(t *testing.T, o relay.Options, psk []byte) (*client.Session, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := relay.Dial(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	return client.NewSession(c, psk, 5*time.Second)
}

func TestExecOverRelay(t *testing.T) {
	o := startRelayed(t, nil)
	// Sessões seguidas: o servidor tem de voltar a estacionar no relay entre elas.
	for i := 0; i < 3; i++ {
		sess, err := dialRelay(t, o, testPSK)
		if err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 2; j++ {
			r, err := sess.Exec("echo ola-relay", "", 30*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(string(r.Stdout)); got != "ola-relay" || r.ExitCode != 0 {
				t.Fatalf("stdout=%q exit=%d err=%s", got, r.ExitCode, r.Error)
			}
		}
		inf, err := sess.Info()
		if err != nil || inf.Version == "" {
			t.Fatalf("info: %v", err)
		}
		sess.Close()
	}
}

func TestRelayWrongPasswordLocksRelayPath(t *testing.T) {
	o := startRelayed(t, nil)
	bad := secure.DeriveKey("password-errada-456")
	for i := 0; i < 3; i++ {
		if _, err := dialRelay(t, o, bad); !errors.Is(err, secure.ErrAuth) && !errors.Is(err, secure.ErrRejected) {
			t.Fatalf("tentativa %d: esperava falha de autenticação, obteve %v", i, err)
		}
	}
	// Depois de MaxFails, até a password certa é recusada pelo caminho do relay.
	if _, err := dialRelay(t, o, testPSK); err == nil {
		t.Fatal("o caminho do relay devia estar bloqueado")
	}
}
