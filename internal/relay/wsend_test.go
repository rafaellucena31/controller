package relay

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

func TestTunnelSilentHandshake(t *testing.T) {
	const handshake = 250 * time.Millisecond
	h := NewHub(HubConfig{Token: testToken, MaxConns: 1, handshake: handshake})
	ts := testRelay(false, h)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, ts.URL+TunnelPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if len(h.sem) != 1 {
		t.Fatal("o upgrade não ocupou a vaga")
	}
	// O cliente não envia nada, nem sequer fecha a ligação ao fim do prazo.
	until := time.Now().Add(handshake + time.Second)
	waitFree(t, h, time.Until(until))
	read, stop := context.WithDeadline(ctx, until)
	defer stop()
	if _, _, err := ws.Read(read); err == nil || read.Err() != nil {
		t.Fatalf("o relay não fechou a ligação a tempo: %v", err)
	}
}

// Uma única ligação em memória permite usar o relógio de synctest nos
// dois lados do upgrade, incluindo nos prazos da ligação por baixo.
type pipeListener struct {
	c        net.Conn
	accepted bool
}

func (l *pipeListener) Addr() net.Addr { return l.c.LocalAddr() }
func (l *pipeListener) Close() error   { return nil }
func (l *pipeListener) Accept() (net.Conn, error) {
	if l.accepted {
		return nil, net.ErrClosed
	}
	l.accepted = true
	return l.c, nil
}

func pipeClient(t *testing.T, h http.Handler) *http.Client {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() {
		client.Close()
		server.Close()
	})
	go HTTPServer(h).Serve(&pipeListener{c: server})
	return &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return client, nil },
	}}
}

func TestTunnelIdleDeadline(t *testing.T) {
	for _, tc := range []struct {
		name string
		send bool
	}{{"primeiro pacote", false}, {"pacote seguinte", true}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubConfig{Token: testToken, MaxConns: 1})
				// Não deixar que um ping do cliente corte a ligação antes do relay.
				sc, raw, err := openTunnel(t.Context(), "http://relay/", pipeClient(t, h), tunnelKey(testToken), 0, 2*tunnelIdle)
				if err != nil {
					t.Fatal(err)
				}
				defer abortConn(raw)
				if tc.send {
					if err := sc.WriteMessage(mustPacket(t, tunnelHead{ID: 1, Method: "GET", Path: "/v1/mem"}, nil)); err != nil {
						t.Fatal(err)
					}
					if _, err := sc.ReadMessage(); err != nil {
						t.Fatal(err)
					}
				}
				if len(h.sem) != 1 {
					t.Fatal("o túnel não ocupou a vaga")
				}
				start := time.Now()
				if err := raw.SetDeadline(start.Add(tunnelIdle + time.Second)); err != nil {
					t.Fatal(err)
				}
				if n, err := raw.Read(make([]byte, 1)); n != 0 || err == nil || time.Since(start) != tunnelIdle {
					t.Fatalf("túnel parado: %d bytes, %v ao fim de %s", n, err, time.Since(start))
				}
				waitFree(t, h, closeGrace+time.Second)
			})
		})
	}
}

func pipeWebSocket(t *testing.T, fn func(*websocket.Conn)) *http.Client {
	t.Helper()
	return pipeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.CloseNow()
		fn(ws)
	}))
}

func hardEcho(t *testing.T) *hardConn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	hc := pipeWebSocket(t, func(ws *websocket.Conn) {
		c := websocket.NetConn(ctx, ws, websocket.MessageBinary)
		io.Copy(c, c)
	})
	client, under := recordDial(ctx, hc)
	ws, _, err := websocket.Dial(ctx, "http://relay/", &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	end := wsEnd{ws: ws, conn: under()}
	return end.hard(websocket.NetConn(ctx, ws, websocket.MessageBinary))
}

func TestHardConnExpiredRead(t *testing.T) {
	c := hardEcho(t)
	if _, err := c.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	// A trama chega inteira pelo pipe. O segundo byte fica no WebSocket.
	var b [1]byte
	if _, err := io.ReadFull(c, b[:]); err != nil || b[0] != 'a' {
		t.Fatalf("primeiro byte: %q, %v", b, err)
	}
	if err := c.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Read(b[:]); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("leitura fora de prazo: %d bytes, %v", n, err)
	}
	if err := c.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, b[:]); err != nil || b[0] != 'b' {
		t.Fatalf("byte guardado: %q, %v", b, err)
	}
}

func TestHardConnExpiredWrite(t *testing.T) {
	c := hardEcho(t)
	if err := c.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Write([]byte("x")); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("escrita fora de prazo: %d bytes, %v", n, err)
	}
	if err := c.SetWriteDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Write([]byte("ok")); n != 2 || err != nil {
		t.Fatalf("escrita depois de retirar o prazo: %d bytes, %v", n, err)
	}
	var b [2]byte
	if _, err := io.ReadFull(c, b[:]); err != nil || string(b[:]) != "ok" {
		t.Fatalf("eco depois de retirar o prazo: %q, %v", b, err)
	}
}

func TestOpenTunnelSilentRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*tunnelHandshake)
		defer cancel()
		hc := pipeWebSocket(t, func(ws *websocket.Conn) {
			if _, msg, err := ws.Read(ctx); err != nil || len(msg) == 0 {
				t.Errorf("início do handshake: %d bytes, %v", len(msg), err)
				return
			}
			// Ler até ao corte, sem responder ao handshake.
			ws.Read(ctx)
		})
		start := time.Now()
		_, _, err := openTunnel(ctx, "http://relay/", hc, tunnelKey(testToken), 0, 0)
		if !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != tunnelHandshake {
			t.Fatalf("handshake sem resposta: %v ao fim de %s", err, time.Since(start))
		}
	})
}

func TestTunnelUpgradeFirstFrame(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	hc := pipeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		key := r.Header.Get("Sec-WebSocket-Key")
		sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		accept := base64.StdEncoding.EncodeToString(sum[:])
		// Uma só escrita no pipe garante que a leitura dos cabeçalhos
		// também recebe a primeira trama binária.
		_, err = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\n"+
			"Upgrade: websocket\r\nSec-WebSocket-Accept: "+accept+"\r\n\r\n\x82\x01a")
		if err != nil {
			t.Error(err)
			return
		}
		// A segunda trama já vem da ligação, depois de esgotado o buffer.
		if _, err := io.WriteString(c, "\x82\x01b"); err != nil {
			t.Error(err)
		}
	}))
	client, _ := recordDial(ctx, hc)
	ws, _, err := websocket.Dial(ctx, "http://relay/", &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	for _, want := range []string{"a", "b"} {
		if typ, msg, err := ws.Read(ctx); err != nil || typ != websocket.MessageBinary || string(msg) != want {
			t.Fatalf("esperava a trama %q depois do 101: %v, %q, %v", want, typ, msg, err)
		}
	}
}
