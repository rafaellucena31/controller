package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"app/internal/hub"
	"app/internal/link"
	"app/internal/relay"
	"app/internal/secure"
	"app/internal/tunnelwire"
)

func TestAgentGuestDoor(t *testing.T) {
	secret := strings.Repeat("aZ0-_", 8) + "abc"
	for _, path := range []string{"", "/"} {
		door, got, err := guestDoor("https://relay:8443" + path + "#" + secret)
		if err != nil || door != "wss://relay:8443" || got != secret {
			t.Errorf("porta %q, segredo %q, erro %v", door, got, err)
		}
	}
	for _, bad := range []string{
		"https://relay/outra#" + secret, "https://relay/?x=1#" + secret,
		"http://relay/#" + secret, "https:///#" + secret, "https://eu@relay/#" + secret,
		"https://relay/?#" + secret, "https://relay/#" + secret[:42], "https://relay/#" + secret + "0",
		"https://relay/#" + secret[:42] + "+", "https://relay/#%61" + secret[1:], "https://%xx/#" + secret,
	} {
		if _, _, err := guestDoor(bad); err == nil || !strings.Contains(err.Error(), "/#<segredo>") || strings.Contains(err.Error(), secret) {
			t.Errorf("recusa de %q: %v", bad, err)
		}
	}
}

func TestAgentGuestOldLink(t *testing.T) {
	secret := strings.Repeat("b", 43)
	old := "https://relay/s/" + strings.Repeat("a", 32) + "#" + secret
	err := runGuest(old, relay.Options{}, "password", "teste", "olá", "", false, time.Second)
	if err == nil || !strings.Contains(err.Error(), "os links antigos com /s/ já não abrem") ||
		!strings.Contains(err.Error(), "https://<relay>/#<segredo>") || strings.Contains(err.Error(), secret) {
		t.Fatalf("recusa do link antigo: %v", err)
	}
}

func TestAgentGuestPin(t *testing.T) {
	for configured, want := range map[string]string{"": "pin", "https://relay/": "pin", "wss://RELAY:443": "pin", "https://relay:8443": "", "wss://outro": ""} {
		o := guestOptions("wss://relay", relay.Options{URL: configured, Pin: "pin", Token: "token"})
		if o.URL != "wss://relay" || o.Pin != want || o.Token != "" {
			t.Errorf("configuração %s: %+v", configured, o)
		}
	}
}

func TestAgentGuestWatchError(t *testing.T) {
	const token, password = "token-de-teste", "password-do-link"
	secret := strings.Repeat("a", 43)
	ts := httptest.NewTLSServer(relay.NewHub(relay.HubConfig{Token: token, DialWait: 2 * time.Second}))
	defer ts.Close()
	sum := sha256.Sum256(ts.Certificate().Raw)
	opts := relay.Options{URL: ts.URL, Pin: hex.EncodeToString(sum[:]), Token: token, Room: relay.ShareRoom(strings.Repeat("b", 32))}
	listen := opts
	listen.GuestKey = tunnelwire.GuestKey(secret)
	ln, err := relay.Listen(listen, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	key := secure.DeriveShareKey(password, secret)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		sc, err := secure.Server(c, key)
		if err != nil {
			return
		}
		h := link.New(sc)
		h.Handle("guest.hello", func(context.Context, []byte, func([]byte) error) ([]byte, error) {
			return []byte(`{"engine":"teste","level":"full"}`), nil
		})
		h.Handle("guest.watch", func(ctx context.Context, _ []byte, stream func([]byte) error) ([]byte, error) {
			if err := stream([]byte(`{"type":"cowork_error","error":"histórico indisponível"}`)); err != nil {
				return nil, err
			}
			// Só o evento pode desbloquear o convidado antes do prazo.
			<-ctx.Done()
			return nil, ctx.Err()
		})
		h.Serve()
	}()
	err = runGuest(ts.URL+"/#"+secret, opts, password, "agent", "teste", "", false, 5*time.Second)
	if err == nil || err.Error() != "guest.watch: histórico indisponível" {
		t.Fatalf("esperava o erro do histórico, recebi %v", err)
	}
}

type guestBackend struct{ modes chan string }

func (b guestBackend) Run(ctx context.Context, turn hub.Turn, emit func([]byte)) (hub.TurnResult, error) {
	b.modes <- turn.PermissionMode
	return hub.TurnResult{SessionID: turn.SessionID, Text: turn.Prompt}, nil
}

func TestAgentGuestTunnel(t *testing.T) {
	// Duas entradas do mesmo relay para contar só as tentativas do convidado.
	const token, password = "token-de-teste", "password-do-link"
	r := relay.NewHub(relay.HubConfig{Token: token, DialWait: time.Second})
	local := httptest.NewServer(r)
	defer local.Close()
	var attempts atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		attempts.Add(1)
		if req.RequestURI != "/" {
			t.Errorf("upgrade em %q", req.RequestURI)
		}
		r.ServeHTTP(w, req)
	}))
	defer ts.Close()
	sum := sha256.Sum256(ts.Certificate().Raw)
	opts := relay.Options{URL: ts.URL, Pin: hex.EncodeToString(sum[:])}

	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject("teste", "", "instancia")
	if err != nil {
		t.Fatal(err)
	}
	s, err := st.AddSession(hub.NewSessionID(), p.ID, "conversa")
	if err != nil {
		t.Fatal(err)
	}
	psk := make([]byte, 32)
	be := guestBackend{make(chan string, 2)}
	h := hub.New(hub.Config{Store: st, Backend: be, PSK: psk, ShareURL: ts.URL,
		ShareListen: func(ctx context.Context, id, secret string) (net.Listener, error) {
			l, err := relay.Listen(relay.Options{URL: local.URL, Token: token, Room: relay.ShareRoom(id), GuestKey: tunnelwire.GuestKey(secret)}, nil)
			if err == nil {
				t.Cleanup(func() { l.Close() })
			}
			return l, err
		}})
	a, b := net.Pipe()
	go h.ServeConn(b)
	sc, err := secure.Client(a, psk)
	if err != nil {
		t.Fatal(err)
	}
	owner := link.New(sc)
	defer owner.Close()
	scopes := make(chan string, 2)
	owner.Handle("tool.list", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		var req hub.ToolCall
		json.Unmarshal(data, &req)
		scopes <- req.Scope
		return []byte("[]"), nil
	})
	go owner.Serve()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	call := func(method string, args map[string]string) []byte {
		t.Helper()
		data, _ := json.Marshal(args)
		out, err := owner.Call(ctx, method, data, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	call("hub.hello", map[string]string{"instance": "instancia"})
	var share hub.ShareInfo
	out := call("cowork.create", map[string]string{"session": s.ID, "level": hub.ShareFull, "password": password, "scope": "escrita", "read_scope": "leitura"})
	if err := json.Unmarshal(out, &share); err != nil {
		t.Fatal(err)
	}
	run := func(url, pw, mode string) error {
		t.Helper()
		attempts.Store(0)
		err := runGuest(url, opts, pw, "agent", "teste "+mode, mode, false, 5*time.Second)
		if n := attempts.Load(); n != 1 {
			t.Fatalf("%d tentativas: %v", n, err)
		}
		return err
	}
	for _, mode := range []string{"readonly", "plan"} {
		if err := run(share.URL, password, mode); err != nil {
			t.Fatal(err)
		}
		if len(scopes) != 1 || <-scopes != "leitura" || len(be.modes) != 1 || (<-be.modes == "plan") != (mode == "plan") {
			t.Fatalf("permissões erradas para %s", mode)
		}
	}
	if err := run(share.URL, "errada", "plan"); err == nil || !strings.Contains(err.Error(), "password errada") {
		t.Fatalf("password errada: %v", err)
	}
	if err := run(ts.URL+"/#"+strings.Repeat("x", 43), password, "plan"); !errors.Is(err, relay.ErrGuestAuth) {
		t.Fatalf("chave desconhecida: %v", err)
	}
	call("cowork.revoke", map[string]string{"id": share.ID})
	if err := run(share.URL, password, "plan"); !errors.Is(err, relay.ErrNoListener) {
		t.Fatalf("revogado, ainda na margem: %v", err)
	}
}

func TestGuestHandshakeError(t *testing.T) {
	for err, want := range map[error]string{context.DeadlineExceeded: "a tempo", tunnelwire.ErrDropped: "caiu", secure.ErrRejected: "link indisponível ou password errada"} {
		if got := guestHandshakeError(t.Context(), err); !strings.Contains(got.Error(), want) {
			t.Errorf("%v: %v", err, got)
		}
	}
}

func TestGuestOpeningTimeout(t *testing.T) {
	old := guestOpenTimeout
	if old != 30*time.Second {
		t.Fatalf("prazo de abertura: %v", old)
	}
	defer func() { guestOpenTimeout = old }()
	guestOpenTimeout = 250 * time.Millisecond
	// Reter o upgrade até o cliente desistir.
	arrived := make(chan struct{})
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	}))
	defer ts.Close()
	sum := sha256.Sum256(ts.Certificate().Raw)
	start := time.Now()
	err := runGuest(ts.URL+"/#"+strings.Repeat("x", 43), relay.Options{Pin: hex.EncodeToString(sum[:])}, "teste", "agent", "", "", false, 4*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) >= 3*time.Second {
		t.Fatalf("prazo da abertura: %v após %v", err, time.Since(start))
	}
	select {
	case <-arrived:
	default:
		t.Fatal("não chegou ao relay")
	}
}
