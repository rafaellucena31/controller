//go:build !js

package relay

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"app/internal/secure"
	"github.com/coder/websocket"
	"golang.org/x/net/idna"
)

// O Transport de net/http começa a ler antes do primeiro pedido e pode
// escrever no log global os bytes que chegarem nessa altura. Para o túnel
// há um único pedido, sem reutilização: só lemos depois de o escrever.
type tunnelTransport struct {
	tr *http.Transport
}

// recordDial guarda a TCP para a poder cortar durante
// o upgrade e, depois, durante a vida do túnel.
func recordDial(open context.Context, hc *http.Client) (*http.Client, func() net.Conn) {
	client := *hc
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if client.Transport == nil {
		client.Transport = http.DefaultTransport
	}
	tr, ok := client.Transport.(*http.Transport)
	if !ok {
		// Não abrir túneis por transportes que não nos dão a TCP.
		client.Transport = tunnelTransport{}
		return &client, func() net.Conn { return nil }
	}
	tr = tr.Clone()
	dial := tr.DialContext
	if dial == nil {
		dial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	var mu sync.Mutex
	var last net.Conn
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(open, cancel)
		defer stop()
		if err := open.Err(); err != nil {
			return nil, err
		}
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		last = c
		mu.Unlock()
		if err := open.Err(); err != nil {
			c.Close()
			return nil, err
		}
		return c, nil
	}
	client.Transport = tunnelTransport{tr}
	return &client, func() net.Conn {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

// O mesmo nome serve para a TCP, o TLS e o cabeçalho Host. Os literais
// IPv6 (incluindo os que têm zona) já vêm entre parênteses retos no URL.
func upgradeTarget(req *http.Request) (*http.Request, string, error) {
	host, port := req.URL.Hostname(), req.URL.Port()
	if _, err := netip.ParseAddr(host); err != nil {
		host, err = idna.Lookup.ToASCII(host)
		if err != nil {
			return nil, "", errTunnelNet
		}
		req = req.Clone(req.Context())
		req.URL.Host = host
		if port != "" {
			req.URL.Host = net.JoinHostPort(host, port)
		}
		req.Host = req.URL.Host
	}
	if port == "" {
		port = "80"
		if req.URL.Scheme == "https" {
			port = "443"
		}
	}
	return req, net.JoinHostPort(host, port), nil
}

func (t tunnelTransport) tls(ctx context.Context, c net.Conn, host string) (net.Conn, error) {
	cfg := t.tr.TLSClientConfig.Clone()
	if cfg == nil {
		cfg = &tls.Config{}
	}
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	cfg.NextProtos = []string{"http/1.1"}
	if d := t.tr.TLSHandshakeTimeout; d > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	tc := tls.Client(c, cfg)
	return tc, tc.HandshakeContext(ctx)
}

// O limite cobre também as respostas provisórias. Depois do 101 ficam
// disponíveis os bytes da primeira trama que vieram com os cabeçalhos.
func (t tunnelTransport) response(c net.Conn, req *http.Request) (*http.Response, io.Reader, error) {
	max := t.tr.MaxResponseHeaderBytes
	if max <= 0 {
		max = 10 << 20 // o valor por omissão de net/http
	}
	br := bufio.NewReader(io.LimitReader(c, max))
	for {
		resp, err := http.ReadResponse(br, req)
		if err != nil {
			return nil, nil, err
		}
		if resp.StatusCode < 100 || resp.StatusCode == http.StatusSwitchingProtocols || resp.StatusCode >= 200 {
			return resp, io.MultiReader(io.LimitReader(br, int64(br.Buffered())), c), nil
		}
	}
}

type tunnelBody struct {
	io.Reader
	*tunnelWriterWS
	io.Closer
}

func (t tunnelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.tr == nil {
		return nil, errTunnelNet
	}
	req, addr, err := upgradeTarget(req)
	if err != nil {
		return nil, err
	}
	if t.tr.Proxy != nil {
		if p, err := t.tr.Proxy(req); p != nil || err != nil {
			return nil, errTunnelProxy
		}
	}
	ctx := req.Context()
	tcp, err := t.tr.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	upgraded := false
	defer func() {
		if !upgraded {
			tcp.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { tcp.Close() })
	defer stop()
	c := tcp
	if req.URL.Scheme == "https" {
		if c, err = t.tls(ctx, c, req.URL.Hostname()); err != nil {
			return nil, err
		}
	}
	if d := t.tr.ResponseHeaderTimeout; d > 0 {
		if err := tcp.SetDeadline(time.Now().Add(d)); err != nil {
			return nil, err
		}
	}
	if err := req.Write(c); err != nil {
		return nil, err
	}
	resp, r, err := t.response(c, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		resp.Body = http.NoBody
		return resp, nil
	}
	if err := tcp.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	resp.Body = &tunnelBody{r, &tunnelWriterWS{w: c}, c}
	upgraded = true
	return resp, nil
}

func (o Options) httpClient() *http.Client {
	tr := pinnedTransport(o.Pin)
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: tr}
}

// openTunnel abre um túnel: o upgrade para u (com hc: o pin; nunca segue
// redirecionamentos) e o canal secure com psk. O ctx limita só a abertura,
// e o handshake dura no máximo tunnelHandshake. raw é a ligação por baixo
// (fechá-la fecha tudo); a vida dela não depende do ctx.
func openTunnel(ctx context.Context, u string, hc *http.Client, psk []byte, grace, every time.Duration) (*secure.Conn, net.Conn, error) {
	client, under := recordDial(ctx, hc)
	// Dial ainda pode ler o corpo de um 101 inválido depois de o HTTP
	// largar a ligação. O corte cobre também essa leitura.
	stopDial := context.AfterFunc(ctx, func() {
		if c := under(); c != nil {
			c.Close()
		}
	})
	ws, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		stopDial()
		if c := under(); c != nil {
			c.Close()
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, nil, &tunnelStatusError{resp.StatusCode}
		}
		return nil, nil, err
	}
	life, cancel := context.WithCancel(context.Background())
	end := wsEnd{ws: ws, conn: under(), grace: grace}
	nc := end.hard(websocket.NetConn(life, ws, websocket.MessageBinary))
	raw := &tunRaw{Conn: nc, end: end, cancel: cancel}
	ws.SetReadLimit(maxFrame) // depois do NetConn, que o tira
	go pinger(life, ws, raw.abort, every)
	dl := time.Now().Add(tunnelHandshake)
	if d, ok := ctx.Deadline(); ok && d.Before(dl) {
		dl = d
	}
	raw.SetWriteDeadline(dl)
	nc.limitRead(dl)
	stop := context.AfterFunc(ctx, raw.abort)
	if !stopDial() {
		stop()
		raw.abort()
		return nil, nil, ctx.Err()
	}
	return finishTunnel(ctx, raw, psk, stop)
}
