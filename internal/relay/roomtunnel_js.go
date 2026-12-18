package relay

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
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
	deadline, _ := ctx.Deadline()
	raw.SetWriteDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	sc, nc, err := finishTunnel(ctx, raw, psk, stop)
	if err == nil && raw.dial != nil {
		raw.dial.confirmed.Store(true)
	}
	return sc, nc, err
}

// BrowserDial dá à página acesso ao fecho síncrono do WebSocket,
// mesmo durante o upgrade, e distingue o envio da primeira mensagem.
type BrowserDial struct {
	socket    atomic.Pointer[browserSocket]
	sent      atomic.Bool
	confirmed atomic.Bool
}

type browserDialKey struct{}

func (d *BrowserDial) Dial(ctx context.Context, url, secret string) (net.Conn, error) {
	c, err := DialGuest(context.WithValue(ctx, browserDialKey{}, d), Options{URL: url}, secret)
	if errors.Is(err, errTunnelTimeout) {
		return nil, context.DeadlineExceeded
	}
	return c, err
}

// Unanswered indica que a chave pode ter sido contabilizada pelo
// relay, mas não chegou uma resposta autenticada.
func (d *BrowserDial) Unanswered() bool { return d.sent.Load() && !d.confirmed.Load() }

func (d *BrowserDial) Close() {
	if c := d.socket.Load(); c != nil {
		c.Close()
	}
}

const browserQueue = 1 << 20
const browserStall = 15 * time.Second

// Em js coder/websocket perde o código do fecho e pode bloquear o callback
// de erro durante Close. Usar diretamente os eventos do browser. Nunca
// esperar dentro de um callback: o próprio browser entrega o evento seguinte.
type browserSocket struct {
	ws       js.Value
	dial     *BrowserDial
	queued   atomic.Int32
	deadline atomic.Pointer[time.Time]
	release  func()
	in       chan []byte
	buf      []byte
	end      error // publicado ao fechar in
	done     chan struct{}
	once     sync.Once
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
	c.dial, _ = ctx.Value(browserDialKey{}).(*BrowserDial)
	opened := make(chan struct{})
	open := js.FuncOf(func(js.Value, []js.Value) any { close(opened); return nil })
	message := js.FuncOf(func(_ js.Value, args []js.Value) any {
		data := args[0].Get("data")
		if !data.InstanceOf(js.Global().Get("ArrayBuffer")) || data.Get("byteLength").Float() > roomFrame {
			c.Close()
			return nil
		}
		size := data.Get("byteLength").Int()
		if size == 0 || c.queued.Add(int32(size)) > browserQueue {
			c.Close()
			return nil
		}
		b := make([]byte, size)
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
		c.release()
		return nil
	})
	c.release = sync.OnceFunc(func() {
		if c.dial != nil {
			c.dial.socket.CompareAndSwap(c, nil)
		}
		ws.Set("onopen", js.Null())
		ws.Set("onmessage", js.Null())
		ws.Set("onclose", js.Null())
		open.Release()
		message.Release()
		closed.Release()
	})
	ws.Set("onopen", open)
	ws.Set("onmessage", message)
	ws.Set("onclose", closed)
	if c.dial != nil {
		c.dial.socket.Store(c)
	}
	select {
	case <-opened:
		return c, nil
	case <-ctx.Done():
		c.Close()
		return nil, ctx.Err()
	case <-c.done:
		return nil, net.ErrClosed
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
	c.queued.Add(-int32(n))
	return n, nil
}

func (c *browserSocket) Write(p []byte) (_ int, err error) {
	defer func() {
		if recover() != nil {
			err = errTunnelNet
		}
	}()
	// send só enfileira. Ceder o ciclo de eventos para o browser
	// escoar a fila e observar mudanças de prazo e de estado.
	var previous float64
	var progress time.Time
	for {
		if c.ws.Get("readyState").Int() != 1 {
			return 0, net.ErrClosed
		}
		if d := c.deadline.Load(); d != nil && !d.IsZero() && !time.Now().Before(*d) {
			return 0, os.ErrDeadlineExceeded
		}
		queued := c.ws.Get("bufferedAmount").Float()
		if queued+float64(len(p)) <= browserQueue {
			break
		}
		// O túnel serializa escritas. Só o escoamento da fila renova
		// este prazo, independente do prazo da abertura e das leituras.
		if progress.IsZero() || queued < previous {
			progress = time.Now()
		} else if time.Since(progress) >= browserStall {
			c.Close()
			return 0, os.ErrDeadlineExceeded
		}
		previous = queued
		select {
		case <-c.done:
			return 0, net.ErrClosed
		case <-time.After(10 * time.Millisecond):
		}
	}
	b := js.Global().Get("Uint8Array").New(len(p))
	js.CopyBytesToJS(b, p)
	c.ws.Call("send", b)
	if c.dial != nil && !c.dial.confirmed.Load() {
		c.dial.sent.Store(true)
	}
	return len(p), nil
}

func (c *browserSocket) Close() error {
	c.once.Do(func() {
		close(c.done)
		c.release()
		c.ws.Call("close", 1000, "")
	})
	return nil
}

func (c *browserSocket) SetWriteDeadline(t time.Time) error { c.deadline.Store(&t); return nil }
func (c *browserSocket) SetReadDeadline(d time.Time) error {
	if !d.IsZero() {
		return errors.ErrUnsupported
	}
	return nil
}
func (c *browserSocket) SetDeadline(d time.Time) error {
	c.SetWriteDeadline(d)
	return c.SetReadDeadline(d)
}
func (c *browserSocket) LocalAddr() net.Addr  { return addr("") }
func (c *browserSocket) RemoteAddr() net.Addr { return addr("") }
