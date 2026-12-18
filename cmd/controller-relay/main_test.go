package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"

	"app/internal/relay"
)

func TestAcmePolicy(t *testing.T) {
	lookups := 0
	lookup := func(_ context.Context, name string) ([]string, error) {
		lookups++
		if name == "feed.exemplo.com" || name == "api.exemplo.com" {
			return []string{"203.0.113.10"}, nil
		}
		return nil, errors.New("no such host")
	}
	p, err := acmePolicy(" 203-0-113-10.sslip.io, *.Exemplo.com ", lookup)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, name := range []string{"203-0-113-10.sslip.io", "feed.exemplo.com", "FEED.exemplo.com.", "api.exemplo.com"} {
		if err := p(ctx, name); err != nil {
			t.Errorf("%s: recusado: %v", name, err)
		}
	}
	// Sem DNS, o domínio em si, dois níveis, e nomes de outros domínios.
	for _, name := range []string{"inventado.exemplo.com", "exemplo.com", "a.feed.exemplo.com", "feed.exemplo.com.evil.org", "xexemplo.com", "outro.sslip.io"} {
		if err := p(ctx, name); err == nil {
			t.Errorf("%s: aceite", name)
		}
	}
	// O nome exato não consulta o DNS; cada subdomínio aceite consulta uma vez.
	lookups = 0
	p(ctx, "203-0-113-10.sslip.io")
	p(ctx, "feed.exemplo.com")
	p(ctx, "api.exemplo.com")
	if lookups != 0 {
		t.Errorf("consultas de DNS repetidas: %d", lookups)
	}
}

func TestAcmePolicyLimit(t *testing.T) {
	p, err := acmePolicy("*.exemplo.com", func(context.Context, string) ([]string, error) { return []string{"203.0.113.10"}, nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < maxWildcardNames; i++ {
		if err := p(ctx, fmt.Sprintf("n%d.exemplo.com", i)); err != nil {
			t.Fatalf("nome %d recusado: %v", i, err)
		}
	}
	if err := p(ctx, "mais-um.exemplo.com"); err == nil {
		t.Error("aceitou acima do limite")
	}
	if err := p(ctx, "n0.exemplo.com"); err != nil {
		t.Errorf("nome já aceite recusado: %v", err)
	}
}

func TestAcmePolicyInvalid(t *testing.T) {
	for _, spec := range []string{"", " , ", "*", "*.com", "*.", "feed.*.com", "*.*.exemplo.com", "*.exemplo.com.*"} {
		if _, err := acmePolicy(spec, nil); err == nil {
			t.Errorf("%q: aceite", spec)
		}
	}
}

func TestOldRoutesHTTP(t *testing.T) {
	// O próprio main escolhe o porto e os valores por omissão das opções.
	if os.Getenv("TEST_RELAY_CHILD") == "1" {
		flag.CommandLine = flag.NewFlagSet("controller-relay", flag.ExitOnError)
		os.Args = []string{"controller-relay", "--listen=127.0.0.1:0", "--tls=off"}
		main()
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOldRoutesHTTP$")
	cmd.Env = append(os.Environ(), "TEST_RELAY_CHILD=1", relay.EnvToken+"=token-de-teste-do-relay-com-32-caracteres")
	logs, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cmd.Wait() }()
	scanner := bufio.NewScanner(logs)
	var addr string
	for scanner.Scan() {
		if _, tail, ok := strings.Cut(scanner.Text(), " a escutar em "); ok {
			addr, _, _ = strings.Cut(tail, " ")
			break
		}
	}
	if addr == "" {
		t.Fatal("o relay não arrancou", scanner.Err())
	}
	request := func(path string) []byte {
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", path, addr); err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(c)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	const id = "0123456789abcdef0123456789abcdef"
	// Repetir se o cabeçalho Date puder ter mudado entre pedidos.
	for range 3 {
		start := time.Now().Unix()
		want := request("/desconhecida")
		a, b := request("/s/"+id), request("/v1/guest/"+id)
		if time.Now().Unix() != start {
			continue
		}
		if !bytes.HasPrefix(want, []byte("HTTP/1.1 404 ")) || !bytes.Equal(a, want) || !bytes.Equal(b, want) {
			t.Fatalf("respostas diferentes: %q, %q, referência %q", a, b, want)
		}
		return
	}
	t.Fatal("não conseguiu comparar respostas no mesmo segundo")
}

// A porta de --acme-listen só completa o handshake do desafio do Let's
// Encrypt; um cliente normal (browser, hub, sem ALPN) é recusado sem que se
// peça certificado nenhum, e a porta não serve nada.
func TestACMEOnlyPort(t *testing.T) {
	cert, _, err := selfSigned(t.TempDir(), "relay.test")
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	var mu sync.Mutex
	cfg := acmeOnlyConfig(func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		mu.Lock()
		asked = append(asked, h.ServerName)
		mu.Unlock()
		return &cert, nil
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveACMEOnly(ln, cfg)
	dialVersion := func(maxVersion uint16, protos ...string) (*tls.Conn, error) {
		d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second},
			Config: &tls.Config{InsecureSkipVerify: true, ServerName: "relay.test", NextProtos: protos,
				MinVersion: tls.VersionTLS10, MaxVersion: maxVersion}}
		c, err := d.Dial("tcp", ln.Addr().String())
		if err != nil {
			return nil, err
		}
		return c.(*tls.Conn), nil
	}
	dial := func(protos ...string) (*tls.Conn, error) { return dialVersion(tls.VersionTLS13, protos...) }
	// Abaixo do TLS 1.2 nem o desafio passa.
	if c, err := dialVersion(tls.VersionTLS11, acme.ALPNProto); err == nil {
		c.Close()
		t.Fatal("aceitou TLS 1.1")
	}
	c, err := dial(acme.ALPNProto)
	if err != nil {
		t.Fatalf("desafio recusado: %v", err)
	}
	if got := c.ConnectionState().NegotiatedProtocol; got != acme.ALPNProto {
		t.Fatalf("protocolo %q", got)
	}
	// Depois do handshake o relay fecha: não há mais nada nesta porta.
	c.SetDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(make([]byte, 1))
	var timeout net.Error
	if n != 0 || err == nil || (errors.As(err, &timeout) && timeout.Timeout()) {
		t.Fatalf("a porta não fechou depois do handshake: %d %v", n, err)
	}
	c.Close()
	for _, protos := range [][]string{nil, {"h2", "http/1.1"}, {"http/1.1"}, {acme.ALPNProto, "h2"}, {"h2", acme.ALPNProto}} {
		if c, err := dial(protos...); err == nil {
			c.Close()
			t.Fatalf("cliente normal aceite (%v)", protos)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 1 || asked[0] != "relay.test" {
		t.Fatalf("certificados pedidos: %v", asked)
	}
}
