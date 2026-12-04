package tunnel

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Proxy é um proxy HTTP local (CONNECT e pedidos HTTP simples) que leva cada
// ligação pelo túnel. Escuta só em 127.0.0.1 e exige utilizador e senha,
// gerados a cada arranque: outros programas da máquina não o podem usar.
type Proxy struct {
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	User string
	Pass string
	Logf func(string, ...any)

	transport *http.Transport
	ln        net.Listener
	srv       *http.Server
}

// NewProxy cria o proxy com credenciais novas.
func NewProxy(dial func(ctx context.Context, network, addr string) (net.Conn, error), logf func(string, ...any)) *Proxy {
	var b [16]byte
	rand.Read(b[:])
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Proxy{Dial: dial, User: "compilot", Pass: hex.EncodeToString(b[:]), Logf: logf}
}

// Listen começa a servir numa porta livre de 127.0.0.1 e devolve o endereço.
func (p *Proxy) Listen(addr string) (string, error) {
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return "", errors.New("o proxy só escuta em 127.0.0.1")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	p.ln = ln
	p.transport = &http.Transport{
		DialContext:           p.Dial,
		Proxy:                 nil,
		ForceAttemptHTTP2:     false,
		DisableCompression:    true,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	}
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 15 * time.Second}
	go p.srv.Serve(ln)
	return ln.Addr().String(), nil
}

// Close para o proxy.
func (p *Proxy) Close() error {
	if p.transport != nil {
		p.transport.CloseIdleConnections()
	}
	if p.srv != nil {
		return p.srv.Close()
	}
	return nil
}

func (p *Proxy) authorized(r *http.Request) bool {
	h := r.Header.Get("Proxy-Authorization")
	const prefix = "Basic "
	if !strings.HasPrefix(h, prefix) {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(h[len(prefix):])
	if err != nil {
		return false
	}
	want := p.User + ":" + p.Pass
	return subtle.ConstantTimeCompare(raw, []byte(want)) == 1
}

var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding"}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.authorized(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="COMPILOT"`)
		http.Error(w, "autenticação do proxy necessária", http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "o proxy só aceita pedidos http:// absolutos e CONNECT", http.StatusBadRequest)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range hopHeaders {
		out.Header.Del(h)
	}
	upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	if upgrade {
		out.Header.Set("Connection", "Upgrade")
		out.Header.Set("Upgrade", r.Header.Get("Upgrade"))
	}
	resp, err := p.transport.RoundTrip(out)
	if err != nil {
		p.Logf("proxy: %s: %v", r.URL.Host, err)
		http.Error(w, "o hub não conseguiu abrir "+r.URL.Host+": "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusSwitchingProtocols {
		p.switchProtocols(w, resp)
		return
	}
	for _, h := range hopHeaders {
		resp.Header.Del(h)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(flushWriter{w}, resp.Body)
}

func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	if _, _, err := net.SplitHostPort(target); err != nil {
		http.Error(w, "destino inválido", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	up, err := p.Dial(ctx, "tcp", target)
	cancel()
	if err != nil {
		p.Logf("proxy: %s: %v", target, err)
		http.Error(w, "o hub não conseguiu abrir "+target+": "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "sem hijack", http.StatusInternalServerError)
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	conn.SetDeadline(time.Time{})
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		conn.Close()
		up.Close()
		return
	}
	pipe(bufferedConn{conn, brw.Reader}, up)
}

func (p *Proxy) switchProtocols(w http.ResponseWriter, resp *http.Response) {
	backend, ok := resp.Body.(io.ReadWriteCloser)
	hj, ok2 := w.(http.Hijacker)
	if !ok || !ok2 {
		http.Error(w, "upgrade não suportado", http.StatusBadGateway)
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	resp.Body = nil
	resp.Write(conn) // linha de estado e cabeçalhos do 101
	pipe(bufferedConn{conn, brw.Reader}, backend)
}

// bufferedConn lê primeiro o que o servidor HTTP já tinha em buffer.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

type flushWriter struct{ w http.ResponseWriter }

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}
