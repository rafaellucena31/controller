package tunnelwire

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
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

	msgs      chan []byte   // as mensagens lidas, uma de cada vez
	rdone     chan struct{} // fechado quando a leitura acaba (rerr diz porquê)
	rerr      error
	quit      chan struct{} // fechado por Close
	endDone   chan struct{} // o envio do RoomEnd terminou ou foi abandonado
	endErr    error
	once      sync.Once
	abortOnce sync.Once

	rmu sync.Mutex
	buf []byte
	rdl deadline

	wmu  sync.Mutex
	werr error
	// dmu serializa a instalação do prazo sem esperar pela escrita.
	dmu              sync.Mutex
	wdl              time.Time
	writing, expired bool
}

// NewConn cria a ligação de uma sala sobre sc; raw é a ligação por baixo do
// canal (fechá-la fecha tudo). name é o endereço que a Conn diz ter.
func NewConn(sc *secure.Conn, raw net.Conn, name net.Addr) *Conn {
	c := &Conn{sc: sc, raw: raw, name: name, msgs: make(chan []byte),
		rdone: make(chan struct{}), quit: make(chan struct{}), endDone: make(chan struct{}), rdl: makeDeadline()}
	go c.reader()
	return c
}

// ReadRoom só dá EOF perante um fim normal autenticado. Mesmo um fecho
// WebSocket 1000 entre dois registos pode esconder a perda do resto.
func ReadRoom(sc *secure.Conn) ([]byte, error) {
	m, err := sc.ReadMessage()
	if err == nil {
		if len(m) > 1 && m[0] == RoomData {
			return m[1:], nil
		}
		if RoomCode(m) == RoomEnd {
			return nil, io.EOF
		}
	}
	return nil, ErrDropped
}

func (c *Conn) reader() {
	defer close(c.rdone)
	for {
		m, err := ReadRoom(c.sc)
		if err != nil {
			c.rerr = err
			return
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
		if err := c.write(p[:k]); err != nil {
			c.werr = err
			c.abort()
			return n, err
		}
		n += k
		p = p[k:]
	}
	return n, nil
}

func (c *Conn) past() bool {
	return !c.wdl.IsZero() && !time.Now().Before(c.wdl)
}

func (c *Conn) write(p []byte) error {
	c.dmu.Lock()
	if c.past() {
		c.dmu.Unlock()
		return os.ErrDeadlineExceeded
	}
	c.writing, c.expired = true, false
	c.dmu.Unlock()
	err := c.sc.WriteMessageV([]byte{RoomData}, p)
	c.dmu.Lock()
	defer c.dmu.Unlock()
	c.writing = false
	if err != nil {
		if c.expired || c.past() {
			return os.ErrDeadlineExceeded
		}
		return clean(err)
	}
	return nil
}

// abort regista o corte antes de devolver o erro. Close já não envia
// o fim normal, mesmo que o transporte ainda esteja a fechar.
func (c *Conn) abort() {
	c.abortOnce.Do(func() {
		if a, ok := c.raw.(interface{ Abort() }); ok {
			a.Abort()
		} else {
			go c.raw.Close()
		}
	})
}

// Close não espera pela rede. Se houver uma escrita presa, corta-a:
// ainda não se sabe se a mensagem chegou inteira.
func (c *Conn) Close() error {
	c.once.Do(func() {
		close(c.quit)
		c.rdl.set(time.Time{})
		if !c.wmu.TryLock() {
			c.abort()
			c.endErr = net.ErrClosed
			close(c.endDone)
			return
		}
		defer c.wmu.Unlock()
		if c.werr != nil {
			c.endErr = c.werr
			close(c.endDone)
			return
		}
		go func() {
			c.dmu.Lock()
			err := c.raw.SetWriteDeadline(time.Now().Add(5 * time.Second))
			c.dmu.Unlock()
			if err == nil {
				err = c.sc.WriteMessage(RoomControl(RoomEnd))
			}
			if err != nil {
				c.abort()
				c.endErr = clean(err)
				close(c.endDone)
				return
			}
			close(c.endDone)
			c.raw.Close()
		}()
	})
	return nil
}

// CloseWait espera pelo envio do fim autenticado, mesmo depois de Close.
// Não espera pela resposta ao fecho do WebSocket. O resultado já
// publicado prevalece sobre o cancelamento da espera.
func (c *Conn) CloseWait(ctx context.Context) error {
	c.Close()
	if isClosed(c.endDone) {
		return c.endErr
	}
	select {
	case <-c.endDone:
		return c.endErr
	case <-ctx.Done():
		if isClosed(c.endDone) {
			return c.endErr
		}
		c.abort()
		return ctx.Err()
	}
}

func (c *Conn) LocalAddr() net.Addr  { return c.name }
func (c *Conn) RemoteAddr() net.Addr { return c.name }

func (c *Conn) SetDeadline(t time.Time) error {
	c.rdl.set(t)
	return c.SetWriteDeadline(t)
}
func (c *Conn) SetReadDeadline(t time.Time) error { c.rdl.set(t); return nil }
func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.dmu.Lock()
	defer c.dmu.Unlock()
	if isClosed(c.quit) {
		return net.ErrClosed
	}
	// A biblioteca pode sinalizar a expiração como cancelamento. Guardá-la
	// antes de renovar ou retirar o prazo da escrita que ainda decorre.
	err := c.raw.SetWriteDeadline(t)
	if c.writing && c.past() {
		c.expired = true
	}
	if err != nil {
		return err
	}
	c.wdl = t
	if c.writing && c.past() {
		c.expired = true
	}
	return nil
}

// ErrDropped: a ligação à sala caiu (o texto de quem está no caminho, como
// a razão de um fecho, não passa para os erros).
var ErrDropped = errors.New("a ligação à sala caiu")

// clean reduz os erros de escrita a categorias sem texto externo.
func clean(err error) error {
	var ne net.Error
	switch {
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
