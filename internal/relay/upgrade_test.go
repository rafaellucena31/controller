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
)

func TestUpgradeHost(t *testing.T) {
	for _, tc := range []struct{ url, addr, sni, host string }{
		{"https://bücher.example:8443", "xn--bcher-kva.example:8443", "xn--bcher-kva.example", "xn--bcher-kva.example:8443"},
		{"https://xn--bcher-kva.example", "xn--bcher-kva.example:443", "xn--bcher-kva.example", "xn--bcher-kva.example"},
		{"https://[2001:db8::1]", "[2001:db8::1]:443", "", "[2001:db8::1]"},
		{"https://[::1]:8443", "[::1]:8443", "", "[::1]:8443"},
		{"https://127.0.0.1", "127.0.0.1:443", "", "127.0.0.1"},
	} {
		t.Run(tc.url, func(t *testing.T) {
			ts := testRelay(true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Host != tc.host || r.TLS.ServerName != tc.sni {
					t.Errorf("Host %q, SNI %q", r.Host, r.TLS.ServerName)
				}
				w.WriteHeader(http.StatusForbidden)
			}))
			defer ts.Close()
			sum := sha256.Sum256(ts.Certificate().Raw)
			tr := pinnedTransport(hex.EncodeToString(sum[:]))
			tr.Proxy = nil
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr != tc.addr {
					t.Errorf("TCP %q, queria %q", addr, tc.addr)
				}
				return (&net.Dialer{}).DialContext(ctx, network, ts.Listener.Addr().String())
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, _, err := openTunnel(ctx, tc.url, &http.Client{Transport: tr}, tunnelKey(testToken), 0, 0)
			var se *tunnelStatusError
			if !errors.As(err, &se) || se.status != http.StatusForbidden {
				t.Fatalf("upgrade: %v", err)
			}
		})
	}
}

type responseConn struct {
	net.Conn
	r io.Reader
}

func (c responseConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func TestUpgradeResponse(t *testing.T) {
	const interim = "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 103 Early Hints\r\nX-Test: a\r\n\r\n"
	const upgrade = "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"
	const refused = "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n"
	req, _ := http.NewRequest("GET", "https://relay/", nil)
	for _, tc := range []struct {
		name, wire  string
		limit, want int
	}{
		{"upgrade", interim + upgrade, 0, 101},
		{"recusa", interim + refused, 0, 403},
		{"abaixo de 100", "HTTP/1.1 099 Outro\r\n\r\n" + upgrade, 0, 99},
		{"limite", upgrade, len(upgrade), 101},
		{"excesso", upgrade, len(upgrade) - 1, 0},
		{"soma", interim + upgrade, len(interim + upgrade), 101},
		{"excesso na soma", interim + upgrade, len(interim+upgrade) - 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := tunnelTransport{&http.Transport{MaxResponseHeaderBytes: int64(tc.limit)}}
			resp, _, err := tr.response(responseConn{r: strings.NewReader(tc.wire)}, req)
			if tc.want == 0 {
				if err == nil {
					t.Fatal("cabeçalhos em excesso aceites")
				}
			} else if err != nil || resp.StatusCode != tc.want {
				t.Fatalf("resposta: %v, %v", resp, err)
			}
		})
	}
}

type signalRead struct {
	net.Conn
	reading chan struct{}
}

func (c signalRead) Read(p []byte) (int, error) {
	select {
	case c.reading <- struct{}{}:
	default:
	}
	return c.Conn.Read(p)
}

// A outra ponta consome o ClientHello ou o GET e nunca responde.
func TestUpgradeCancel(t *testing.T) {
	for _, scheme := range []string{"https", "http"} {
		t.Run(scheme, func(t *testing.T) {
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			reading := make(chan struct{}, 1)
			tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
				return signalRead{a, reading}, nil
			}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client, _ := recordDial(ctx, &http.Client{Transport: tr})
			req, _ := http.NewRequestWithContext(ctx, "GET", scheme+"://relay.invalid/", nil)
			done := make(chan error, 1)
			go func() { _, err := client.Do(req); done <- err }()
			closed := make(chan int64, 1)
			go func() { n, _ := io.Copy(io.Discard, b); closed <- n }()
			receive(t, reading)
			cancel()
			if err := receive(t, done); err == nil {
				t.Fatal("o pedido não falhou")
			}
			if receive(t, closed) == 0 {
				t.Fatal("a ligação fechou antes do pedido")
			}
		})
	}
}
