package relay

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"syscall/js"
	"time"

	"app/internal/secure"
)

// O browser trata do TLS e envia a origem da página no upgrade.
func (Options) httpClient() *http.Client { return nil }

func openTunnel(ctx context.Context, u string, _ *http.Client, psk []byte, _, _ time.Duration) (*secure.Conn, net.Conn, error) {
	raw, err := dialBrowser(ctx, u)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, tunnelHandshake)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	return finishTunnel(ctx, raw, psk, stop)
}

// Em js coder/websocket perde o código do fecho e pode bloquear o callback
// de erro durante Close. Usar diretamente os eventos do browser. Nunca
// esperar dentro de um callback: o próprio browser entrega o evento seguinte.
type browserSocket struct {
	ws   js.Value
	in   chan []byte
	buf  []byte
	end  error // publicado ao fechar in
	done chan struct{}
	once sync.Once
}

func dialBrowser(ctx context.Context, u string) (_ *browserSocket, err error) {
	defer func() {
		if recover() != nil {
			err = errTunnelNet
		}
	}()
	ws := js.Global().Get("WebSocket").New(u)
	ws.Set("binaryType", "arraybuffer")
	c := &browserSocket{ws: ws, in: make(chan []byte, 256), done: make(chan struct{}), end: net.ErrClosed}
	opened := make(chan struct{})
	open := js.FuncOf(func(js.Value, []js.Value) any { close(opened); return nil })
	message := js.FuncOf(func(_ js.Value, args []js.Value) any {
		data := args[0].Get("data")
		if data.Type() != js.TypeObject || data.Get("byteLength").Int() > maxFrame {
			c.Close()
			return nil
		}
		b := make([]byte, data.Get("byteLength").Int())
		js.CopyBytesToGo(b, js.Global().Get("Uint8Array").New(data))
		select {
		case c.in <- b:
		default:
			c.Close()
		}
		return nil
	})
	var closed js.Func
	closed = js.FuncOf(func(_ js.Value, args []js.Value) any {
		if code := args[0].Get("code").Int(); code == 1000 || code == 1001 {
			c.end = io.EOF
		}
		close(c.in)
		open.Release()
		message.Release()
		closed.Release()
		return nil
	})
	ws.Set("onopen", open)
	ws.Set("onmessage", message)
	ws.Set("onclose", closed)
	select {
	case <-opened:
		return c, nil
	case <-ctx.Done():
		c.Close()
		return nil, ctx.Err()
	case <-c.in:
		return nil, errTunnelNet // fecho antes do upgrade
	}
}

func (c *browserSocket) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		select {
		case b, ok := <-c.in:
			if !ok {
				return 0, c.end
			}
			c.buf = b
		case <-c.done:
			return 0, net.ErrClosed
		}
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *browserSocket) Write(p []byte) (_ int, err error) {
	defer func() {
		if recover() != nil {
			err = errTunnelNet
		}
	}()
	if c.ws.Get("readyState").Int() != 1 {
		return 0, net.ErrClosed
	}
	b := js.Global().Get("Uint8Array").New(len(p))
	js.CopyBytesToJS(b, p)
	c.ws.Call("send", b)
	return len(p), nil
}

func (c *browserSocket) Close() error {
	c.once.Do(func() {
		close(c.done)
		c.ws.Call("close", 1000, "")
	})
	return nil
}

// send só enfileira. O contexto limita o handshake; depois os prazos das
// leituras e escritas são verificados por tunnelwire.Conn.
func (c *browserSocket) SetWriteDeadline(time.Time) error { return nil }
func (c *browserSocket) SetReadDeadline(d time.Time) error {
	if !d.IsZero() {
		return errors.ErrUnsupported
	}
	return nil
}
func (c *browserSocket) SetDeadline(d time.Time) error { return c.SetReadDeadline(d) }
func (c *browserSocket) LocalAddr() net.Addr           { return addr("") }
func (c *browserSocket) RemoteAddr() net.Addr          { return addr("") }
