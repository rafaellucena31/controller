package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func writeConfig(t *testing.T, path string, c map[string]string) {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// reaches espera até a sala ter alguém à escuta que devolve o que recebe.
func reaches(t *testing.T, o Options) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		c, err := Dial(ctx, o)
		cancel()
		if err == nil {
			defer c.Close()
			c.SetDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 4)
			if _, err := c.Write([]byte("ping")); err != nil {
				t.Fatalf("sala %q: %v", o.Room, err)
			}
			if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
				t.Fatalf("sala %q: eco %q, %v", o.Room, buf, err)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("sala %q: ninguém à escuta: %v", o.Room, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// empty espera até a sala deixar de ter alguém à escuta.
func empty(t *testing.T, o Options) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		c, err := Dial(ctx, o)
		cancel()
		if errors.Is(err, ErrNoListener) {
			return
		}
		if err == nil {
			c.Close()
		}
		if time.Now().After(deadline) {
			t.Fatalf("sala %q: ainda há alguém à escuta (%v)", o.Room, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestFollow(t *testing.T) {
	o := startHub(t, nil)
	path := filepath.Join(t.TempDir(), "relay.json")
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		Follow(ctx, path, "omissao", 20*time.Millisecond, t.Logf, func(l net.Listener) {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() { io.Copy(c, c); c.Close() }()
			}
		})
	}()
	t.Cleanup(func() { cancel(); <-stopped })
	in := func(room string) Options { r := o; r.Room = room; return r }

	// Sem ficheiro não há ligação; o servidor fica à espera.
	empty(t, in("omissao"))

	// O ficheiro aparece, sem sala: vale a sala por omissão.
	writeConfig(t, path, map[string]string{"url": o.URL, "token": o.Token})
	reaches(t, in("omissao"))

	// A configuração muda: larga a sala antiga e passa para a nova.
	writeConfig(t, path, map[string]string{"url": o.URL, "token": o.Token, "room": "outra"})
	reaches(t, in("outra"))
	empty(t, in("omissao"))

	// Um ficheiro a meio de ser escrito, ou inválido, não desliga nada.
	for _, bad := range []string{`{"url": "ws`, ``, `{"url":"` + o.URL + `","room":"outra"}`} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		reaches(t, in("outra"))
	}

	// Sem endereço, o relay fica desligado.
	writeConfig(t, path, map[string]string{"url": ""})
	empty(t, in("outra"))

	// Volta a ligar, e desliga quando o ficheiro é apagado.
	writeConfig(t, path, map[string]string{"url": o.URL, "token": o.Token, "room": "outra"})
	reaches(t, in("outra"))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	empty(t, in("outra"))

	// O mesmo conteúdo outra vez, depois de apagado, volta a ligar.
	writeConfig(t, path, map[string]string{"url": o.URL, "token": o.Token, "room": "outra"})
	reaches(t, in("outra"))
}

func TestFollowCredentials(t *testing.T) {
	for field, value := range map[string]string{"pin": strings.Repeat("cd", 32), "token": "outro-token"} {
		t.Run(field, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "relay.json")
			cfg := map[string]string{"url": "wss://localhost", "pin": strings.Repeat("ab", 32), "token": testToken}
			writeConfig(t, path, cfg)
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				listeners := make(chan *Listener, 2)
				go Follow(ctx, path, "sala", time.Second, nil, func(l net.Listener) {
					listeners <- l.(*Listener)
				})
				old := receive(t, listeners)
				cfg[field] = value
				writeConfig(t, path, cfg)
				next := receive(t, listeners)
				if old.ctx.Err() == nil || next.ctx.Err() != nil {
					t.Fatal("a escuta anterior devia estar fechada e a nova ativa")
				}
				if next.o.Pin != cfg["pin"] || next.o.Token != cfg["token"] {
					t.Fatalf("a nova escuta não aplicou a mudança de %s", field)
				}
			})
		})
	}
}

func TestFollowKeepsOpenSessions(t *testing.T) {
	o := startHub(t, nil)
	path := filepath.Join(t.TempDir(), "relay.json")
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		Follow(ctx, path, "a", 20*time.Millisecond, t.Logf, func(l net.Listener) {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() { io.Copy(c, c); c.Close() }()
			}
		})
	}()
	t.Cleanup(func() { cancel(); <-stopped })

	writeConfig(t, path, map[string]string{"url": o.URL, "token": o.Token, "room": "a"})
	a := o
	a.Room = "a"
	var c net.Conn
	deadline := time.Now().Add(5 * time.Second)
	for c == nil {
		dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, err := Dial(dctx, a)
		dcancel()
		if err == nil {
			c = conn
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	defer c.Close()

	// Mudar de sala não corta a sessão que já estava aberta.
	writeConfig(t, path, map[string]string{"url": o.URL, "token": o.Token, "room": "b"})
	b := o
	b.Room = "b"
	reaches(t, b)
	c.SetDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 3)
	if _, err := c.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("a sessão antiga caiu: %v", err)
	}
}

func TestParseFile(t *testing.T) {
	ok := `{"url":"wss://relay.exemplo","room":"sala","token":"segredo"}`
	o, err := parseFile([]byte("\xef\xbb\xbf"+ok), "omissao")
	if err != nil || !reflect.DeepEqual(o, Options{URL: "wss://relay.exemplo", Room: "sala", Token: "segredo"}) {
		t.Fatalf("com BOM: %+v, %v", o, err)
	}
	if o, err := parseFile([]byte(`{"url":" wss://relay.exemplo ","token":"segredo"}`), "omissao"); err != nil || o.Room != "omissao" || o.URL != "wss://relay.exemplo" {
		t.Errorf("sala por omissão: %+v, %v", o, err)
	}
	for _, off := range []string{`{}`, `{"url":""}`, `{"token":"segredo","room":"sala"}`} {
		if o, err := parseFile([]byte(off), "omissao"); err != nil || o.Enabled() {
			t.Errorf("%s: %+v, %v", off, o, err)
		}
	}
	for _, bad := range []string{``, `{`, `[]`, `{"url":"wss://relay.exemplo"}`, `{"url":"relay.exemplo","token":"x"}`, `{"url":"wss://relay.exemplo","token":"x","room":"a b"}`} {
		if _, err := parseFile([]byte(bad), "omissao"); err == nil {
			t.Errorf("%q: aceite", bad)
		}
	}
}
