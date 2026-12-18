package tunnelwire

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rafaellucena31/controller/internal/secure"
)

// Conn é a ligação a uma sala por cima do canal, como net.Conn: os dados
// vão em mensagens do canal (até Chunk cada).
//
// Prazos: o de leitura pode passar e ser prolongado sem estragar nada (uma
// goroutine lê as mensagens inteiras; o prazo só deixa de esperar por elas).
// O de escrita vai para a ligação por baixo; uma escrita que falha, pelo
// prazo ou pela rede, deixa o canal a meio de uma mensagem: a ligação por
// baixo é fechada e todas as escritas seguintes dão o mesmo erro (como no
// TLS). As leituras dão o que já chegou e depois o fim como foi (EOF, se a
// outra ponta fechou primeiro).
type Conn struct {
	sc   *secure.Conn
	raw  net.Conn
	name net.Addr

	msgs  chan []byte   // as mensagens lidas, uma de cada vez
	rdone chan struct{} // fechado quando a leitura acaba (rerr diz porquê)
	rerr  error
	quit  chan struct{} // fechado por Close
	once  sync.Once

	rmu sync.Mutex
	buf []byte
	rdl deadline

	wmu  sync.Mutex
	werr error
	wdl  atomic.Int64 // o prazo de escrita (UnixNano; 0: nenhum)
}

// NewConn cria a ligação de uma sala sobre sc; raw é a ligação por baixo do
// canal (fechá-la fecha tudo). name é o endereço que a Conn diz ter.
func NewConn(sc *secure.Conn, raw net.Conn, name net.Addr) *Conn {
	c := &Conn{sc: sc, raw: raw, name: name, msgs: make(chan []byte),
		rdone: make(chan struct{}), quit: make(chan struct{}), rdl: makeDeadline()}
	go c.reader()
	return c
}

func (c *Conn) reader() {
	defer close(c.rdone)
	for {
		m, err := c.sc.ReadMessage()
		if err != nil {
			c.rerr = clean(err)
			return
		}
		if len(m) == 0 {
			continue
		}
		select {
		case c.msgs <- m:
		case <-c.quit:
			c.rerr = net.ErrClosed
			return
		}
	}
}

func (c *Conn) Read(p []byte) (int, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	select {
	case <-c.rdl.wait(): // um prazo que já passou ganha aos dados à espera (como no TCP)
		return 0, os.ErrDeadlineExceeded
	default:
	}
	if len(c.buf) == 0 {
		select {
		case <-c.quit:
			return 0, net.ErrClosed
		default:
		}
		select {
		case m := <-c.msgs:
			c.buf = m
		case <-c.rdone:
			return 0, c.rerr
		case <-c.quit:
			return 0, net.ErrClosed
		case <-c.rdl.wait():
			return 0, os.ErrDeadlineExceeded
		}
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *Conn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.werr != nil {
		return 0, c.werr
	}
	select {
	case <-c.quit:
		return 0, net.ErrClosed
	default:
	}
	n := 0
	for len(p) > 0 {
		k := min(len(p), Chunk)
		if err := c.sc.WriteMessage(p[:k]); err != nil {
			c.werr = c.writeErr(err)
			// O canal ficou a meio de uma mensagem: corta já (o fecho limpo
			// já não serve). A leitura dá o que já tinha lido e depois o fim.
			if a, ok := c.raw.(interface{ Abort() }); ok {
				go a.Abort()
			} else {
				go c.raw.Close()
			}
			return n, c.werr
		}
		n += k
		p = p[k:]
	}
	return n, nil
}

// writeErr é o erro de uma escrita: o prazo, se já passou (o WebSocket por
// baixo dá-o como um cancelamento), ou a categoria do erro.
func (c *Conn) writeErr(err error) error {
	if d := c.wdl.Load(); d != 0 && time.Now().UnixNano() >= d {
		return os.ErrDeadlineExceeded
	}
	return clean(err)
}

// Close fecha a ligação (o fecho por baixo pode demorar: não espera por ele).
func (c *Conn) Close() error {
	c.once.Do(func() {
		close(c.quit)
		go c.raw.Close()
	})
	return nil
}

func (c *Conn) LocalAddr() net.Addr  { return c.name }
func (c *Conn) RemoteAddr() net.Addr { return c.name }

func (c *Conn) SetDeadline(t time.Time) error {
	c.rdl.set(t)
	return c.SetWriteDeadline(t)
}
func (c *Conn) SetReadDeadline(t time.Time) error { c.rdl.set(t); return nil }
func (c *Conn) SetWriteDeadline(t time.Time) error {
	var d int64
	if !t.IsZero() {
		d = t.UnixNano()
	}
	c.wdl.Store(d)
	return c.raw.SetWriteDeadline(t)
}

// ErrDropped: a ligação à sala caiu (o texto de quem está no caminho, como
// a razão de um fecho, não passa para os erros).
var ErrDropped = errors.New("a ligação à sala caiu")

// clean reduz um erro da ligação a categorias: o fim (io.EOF), o fecho
// (net.ErrClosed), o prazo (os.ErrDeadlineExceeded) e ErrDropped. O fim
// é só o io.EOF exato (o fecho limpo do WebSocket, entre mensagens); um
// EOF embrulhado é a ligação que caiu sem o fecho (um corte, ou um proxy
// que a fechou), e é ErrDropped.
func clean(err error) error {
	var ne net.Error
	switch {
	case err == io.EOF:
		return io.EOF
	case errors.Is(err, net.ErrClosed), errors.Is(err, io.ErrClosedPipe), errors.Is(err, context.Canceled):
		return net.ErrClosed
	case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return os.ErrDeadlineExceeded
	}
	return ErrDropped
}

// deadline é um prazo que se pode mudar a qualquer momento (como o do
// net.Pipe): wait dá um canal que fecha quando o prazo passa.
type deadline struct {
	mu     sync.Mutex
	timer  *time.Timer
	cancel chan struct{}
}

func makeDeadline() deadline { return deadline{cancel: make(chan struct{})} }

func (d *deadline) set(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil && !d.timer.Stop() {
		<-d.cancel // o temporizador já disparou: espera que feche o canal
	}
	d.timer = nil
	closed := isClosed(d.cancel)
	if t.IsZero() {
		if closed {
			d.cancel = make(chan struct{})
		}
		return
	}
	if dur := time.Until(t); dur > 0 {
		if closed {
			d.cancel = make(chan struct{})
		}
		cancel := d.cancel
		d.timer = time.AfterFunc(dur, func() { close(cancel) })
		return
	}
	if !closed {
		close(d.cancel)
	}
}

func (d *deadline) wait() chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cancel
}

func isClosed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}
