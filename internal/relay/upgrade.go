package relay

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"golang.org/x/net/proxy"
)

// O Transport de net/http começa a ler antes do primeiro pedido e pode
// escrever no log global os bytes que chegarem nessa altura. Para o túnel
// há um único pedido, sem reutilização: só lemos depois de o escrever.
type tunnelTransport struct {
	tr *http.Transport
}

// recordDial guarda a TCP (mesmo com proxy) para a poder cortar durante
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

func upgradeAddr(u *url.URL) string {
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

func (t tunnelTransport) tls(ctx context.Context, c net.Conn, host string, cfg *tls.Config) (net.Conn, error) {
	cfg = cfg.Clone()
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

// A ligação ao proxy já está registada para o corte.
type proxyConn struct{ net.Conn }

func (c proxyConn) Dial(string, string) (net.Conn, error) { return c.Conn, nil }

func (t tunnelTransport) viaProxy(ctx context.Context, c net.Conn, p *url.URL, req *http.Request) (net.Conn, error) {
	switch p.Scheme {
	case "socks5", "socks5h":
		d, err := proxy.FromURL(p, proxyConn{c})
		if err != nil {
			return nil, err
		}
		dialer, ok := d.(proxy.ContextDialer)
		if !ok {
			return nil, errTunnelNet
		}
		return dialer.DialContext(ctx, "tcp", upgradeAddr(req.URL))
	case "https":
		var err error
		// O pin é do relay. O certificado do proxy segue a validação normal.
		c, err = t.tls(ctx, c, p.Hostname(), nil)
		if err != nil {
			return nil, err
		}
	case "http":
	default:
		return nil, errTunnelNet
	}
	h := make(http.Header)
	if p.User != nil {
		pw, _ := p.User.Password()
		h.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(p.User.Username()+":"+pw)))
	}
	if req.URL.Scheme == "http" {
		for k, v := range h {
			req.Header[k] = v
		}
		return c, nil
	}
	addr := upgradeAddr(req.URL)
	connect := &http.Request{Method: "CONNECT", URL: &url.URL{Opaque: addr}, Host: addr, Header: h}
	if err := connect.Write(c); err != nil {
		return nil, err
	}
	resp, _, err := t.response(c, connect)
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, errTunnelNet
	}
	return c, nil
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
		if resp.StatusCode == http.StatusSwitchingProtocols || resp.StatusCode >= 200 {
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
	var p *url.URL
	if t.tr.Proxy != nil {
		var err error
		if p, err = t.tr.Proxy(req); err != nil {
			return nil, err
		}
	}
	target := req.URL
	if p != nil {
		target = p
	}
	ctx := req.Context()
	tcp, err := t.tr.DialContext(ctx, "tcp", upgradeAddr(target))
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
	if p != nil {
		req = req.Clone(ctx)
		if c, err = t.viaProxy(ctx, c, p, req); err != nil {
			return nil, err
		}
	}
	if req.URL.Scheme == "https" {
		if c, err = t.tls(ctx, c, req.URL.Hostname(), t.tr.TLSClientConfig); err != nil {
			return nil, err
		}
	}
	if d := t.tr.ResponseHeaderTimeout; d > 0 {
		if err := tcp.SetDeadline(time.Now().Add(d)); err != nil {
			return nil, err
		}
	}
	if p != nil && (p.Scheme == "http" || p.Scheme == "https") && req.URL.Scheme == "http" {
		err = req.WriteProxy(c)
	} else {
		err = req.Write(c)
	}
	if err != nil {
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
