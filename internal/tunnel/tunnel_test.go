package tunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/secure"
)

var testPSK = secure.DeriveKey("password-de-teste-do-tunel-1")

// startTunnel liga um Client a um Serve por um canal cifrado em memória, como
// o hub faz: espreita a primeira mensagem e só serve o túnel se for Magic.
func startTunnel(t *testing.T, p Policy) *Client {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var wg sync.WaitGroup
	c := &Client{DialHub: func(context.Context) (MsgConn, error) {
		a, b := net.Pipe()
		srvc := make(chan *secure.Conn, 1)
		go func() {
			sc, err := secure.Server(b, testPSK)
			if err != nil {
				srvc <- nil
				return
			}
			srvc <- sc
		}()
		cc, err := secure.Client(a, testPSK)
		if err != nil {
			return nil, err
		}
		sc := <-srvc
		wg.Add(1)
		go func() {
			defer wg.Done()
			first, err := sc.ReadMessage()
			if err != nil || string(first) != string(Magic) {
				sc.Close()
				return
			}
			Serve(ctx, sc, p, t.Logf)
		}()
		return cc, nil
	}}
	t.Cleanup(func() { c.Close() })
	return c
}

func localPolicy() Policy {
	p := DefaultPolicy()
	p.AllowLocal = true // os servidores de teste estão em 127.0.0.1
	return p
}

func TestProxyHTTPSAndHTTP(t *testing.T) {
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "seguro %s", r.URL.Path)
	}))
	defer tlsSrv.Close()
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("a senha do proxy chegou ao site")
		}
		fmt.Fprintf(w, "simples %s", r.URL.Path)
	}))
	defer plain.Close()

	c := startTunnel(t, localPolicy())
	px := NewProxy(c.DialContext, t.Logf)
	addr, err := px.Listen("")
	if err != nil {
		t.Fatal(err)
	}
	defer px.Close()

	get := func(target string, user *url.Userinfo) (int, string, error) {
		pu := &url.URL{Scheme: "http", Host: addr, User: user}
		hc := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
			Proxy:           http.ProxyURL(pu),
			TLSClientConfig: &tls.Config{RootCAs: tlsSrv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		}}
		resp, err := hc.Get(target)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), nil
	}
	creds := url.UserPassword(px.User, px.Pass)

	// HTTPS por CONNECT: o TLS é entre o cliente e o site, o túnel só leva bytes.
	for i := 0; i < 3; i++ {
		code, body, err := get(tlsSrv.URL+"/a", creds)
		if err != nil || code != 200 || body != "seguro /a" {
			t.Fatalf("https: %v %d %q", err, code, body)
		}
	}
	code, body, err := get(plain.URL+"/b", creds)
	if err != nil || code != 200 || body != "simples /b" {
		t.Fatalf("http: %v %d %q", err, code, body)
	}
	if code, _, _ := get(plain.URL+"/c", nil); code != http.StatusProxyAuthRequired {
		t.Fatalf("sem senha: %d", code)
	}
	if code, _, _ := get(plain.URL+"/c", url.UserPassword(px.User, "errada")); code != http.StatusProxyAuthRequired {
		t.Fatalf("senha errada: %d", code)
	}
}

func TestDefaultPolicyRefusesLocal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("o túnel chegou a um servidor local")
	}))
	defer srv.Close()
	c := startTunnel(t, DefaultPolicy())
	u, _ := url.Parse(srv.URL)
	if _, err := c.DialContext(context.Background(), "tcp", u.Host); !errors.Is(err, ErrRefused) {
		t.Fatalf("127.0.0.1 devia ser recusado: %v", err)
	}
	// Um nome que resolve para a rede local também é recusado.
	p := DefaultPolicy()
	p.Resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.168.68.1")}, nil
	}
	if _, err := p.target(context.Background(), "router.exemplo:80"); err == nil || !strings.Contains(err.Error(), "rede local") {
		t.Fatalf("nome para rede local: %v", err)
	}
	if _, err := p.target(context.Background(), "smtp.exemplo.com:25"); err == nil {
		t.Fatal("a porta 25 devia estar bloqueada")
	}
	// Com um IP público e um privado, liga-se ao público, já verificado.
	p.Resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("93.184.215.14")}, nil
	}
	if got, err := p.target(context.Background(), "site.exemplo:443"); err != nil || got != "93.184.215.14:443" {
		t.Fatalf("escolha do IP: %q %v", got, err)
	}
}

func TestPublicAddr(t *testing.T) {
	for s, want := range map[string]bool{
		"1.1.1.1": true, "142.251.154.119": true, "2a00:1450:4003:80e::200e": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.68.1": false, "169.254.1.1": false,
		"100.90.1.1": false, "0.0.0.0": false, "255.255.255.255": false, "224.0.0.1": false,
		"::1": false, "fe80::1": false, "fd00::1": false, "::ffff:192.168.1.1": false, "64:ff9b::a00:1": false,
	} {
		if got := PublicAddr(netip.MustParseAddr(s)); got != want {
			t.Errorf("PublicAddr(%s) = %v", s, got)
		}
	}
}

// Se o hub cair, a próxima ligação abre uma sessão nova.
func TestReconnect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer srv.Close()
	c := startTunnel(t, localPolicy())
	u, _ := url.Parse(srv.URL)
	conn, err := c.DialContext(context.Background(), "tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	c.mu.Lock()
	c.sess.Close() // simula a queda
	c.mu.Unlock()
	conn, err = c.DialContext(context.Background(), "tcp", u.Host)
	if err != nil {
		t.Fatalf("depois da queda: %v", err)
	}
	conn.Close()
}

func TestCheck(t *testing.T) {
	c := startTunnel(t, localPolicy())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Check(ctx); err != nil {
		t.Fatalf("hub com túnel: %v", err)
	}

	// Um hub sem --tunnel lê Magic e fecha a ligação.
	closed := &Client{DialHub: func(context.Context) (MsgConn, error) {
		a, b := net.Pipe()
		go func() {
			sc, err := secure.Server(b, testPSK)
			if err != nil {
				return
			}
			sc.ReadMessage()
			sc.Close()
		}()
		return secure.Client(a, testPSK)
	}}
	defer closed.Close()
	if err := closed.Check(ctx); err == nil || !strings.Contains(err.Error(), "--tunnel") {
		t.Fatalf("hub sem túnel: %v", err)
	}
}
