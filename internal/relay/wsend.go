package relay

import (
	"bufio"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// closeGrace é o prazo absoluto do fecho limpo de um WebSocket. O fecho da
// biblioteca espera pela resposta da outra ponta e, a meio de uma trama,
// pode ficar à espera de bytes que nunca chegam: passado o prazo, a
// ligação por baixo é cortada.
const closeGrace = 5 * time.Second

// wsEnd é um WebSocket com a ligação TCP por baixo (por baixo do TLS, se
// houver: o Close do TLS ainda tenta mandar o close_notify, com o seu
// próprio prazo).
type wsEnd struct {
	grace time.Duration
	raw   *hardConn
	ws    *websocket.Conn
	conn  net.Conn // nil: não se conhece (só o WebSocket)
}

// hard aplica os prazos à TCP. Os temporizadores de NetConn podem cancelar
// uma operação nova depois de o prazo antigo ter sido retirado. Sem acesso
// à ligação por baixo não é possível garantir o corte do túnel.
func (e *wsEnd) hard(nc net.Conn) *hardConn {
	e.raw = &hardConn{Conn: nc, under: e.conn, stopped: e.conn == nil}
	return e.raw
}

func (e wsEnd) margin() time.Duration {
	if e.grace > 0 {
		return e.grace
	}
	return closeGrace
}

type hardConn struct {
	net.Conn
	under       net.Conn
	mu          sync.Mutex
	stopped     bool
	read, write time.Time
	writing     bool
	readTimer   *time.Timer
	readGen     uint64
}

func (c *hardConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return net.ErrClosed
	}
	c.cancelReadTimer()
	c.read, c.write = t, t
	if c.writing {
		return c.under.SetDeadline(t)
	}
	return c.under.SetReadDeadline(t)
}

// Mesmo a ler, o TLS ou o WebSocket podem ficar presos numa escrita.
// Se o prazo for terminal, cortar a TCP solta também essa escrita.
func (c *hardConn) limitRead(t time.Time) error {
	return c.setReadDeadline(t, true)
}

func (c *hardConn) SetReadDeadline(t time.Time) error {
	return c.setReadDeadline(t, false)
}

// Com mu tomado. Stop pode já encontrar o temporizador a correr.
func (c *hardConn) cancelReadTimer() {
	c.readGen++
	if c.readTimer != nil {
		c.readTimer.Stop()
		c.readTimer = nil
	}
}

func (c *hardConn) expireRead(gen uint64) {
	c.mu.Lock()
	if gen != c.readGen {
		c.mu.Unlock()
		return
	}
	c.stopped = true
	c.mu.Unlock()
	c.under.Close()
}

func (c *hardConn) setReadDeadline(t time.Time, terminal bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return net.ErrClosed
	}
	c.cancelReadTimer()
	c.read = t
	if terminal && !t.IsZero() {
		gen := c.readGen
		c.readTimer = time.AfterFunc(time.Until(t), func() { c.expireRead(gen) })
	}
	return c.under.SetReadDeadline(t)
}

func (c *hardConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return net.ErrClosed
	}
	c.write = t
	if c.writing {
		return c.under.SetWriteDeadline(t)
	}
	return nil
}

// Verificar também antes de ler: pode já haver dados no buffer do WebSocket.
func (c *hardConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	stopped, d := c.stopped, c.read
	c.mu.Unlock()
	if stopped {
		return 0, net.ErrClosed
	}
	if !d.IsZero() && !time.Now().Before(d) {
		return 0, os.ErrDeadlineExceeded
	}
	n, err := c.Conn.Read(p)
	if err != nil {
		c.mu.Lock()
		expired := c.stopped && c.readTimer != nil
		c.mu.Unlock()
		if expired {
			return n, os.ErrDeadlineExceeded
		}
	}
	return n, err
}

// O canal tem um só escritor. Entre escritas, um prazo da aplicação
// não pode impedir o WebSocket de responder a um ping.
func (c *hardConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return 0, net.ErrClosed
	}
	if !c.write.IsZero() {
		if !time.Now().Before(c.write) {
			c.mu.Unlock()
			return 0, os.ErrDeadlineExceeded
		}
		if err := c.under.SetWriteDeadline(c.write); err != nil {
			c.mu.Unlock()
			return 0, err
		}
	}
	c.writing = true
	c.mu.Unlock()
	n, err := c.Conn.Write(p)
	c.mu.Lock()
	c.writing = false
	if !c.write.IsZero() {
		c.under.SetWriteDeadline(time.Time{})
	}
	c.mu.Unlock()
	return n, err
}

func (c *hardConn) stop() {
	if c != nil {
		c.mu.Lock()
		c.cancelReadTimer()
		c.stopped = true
		c.mu.Unlock()
	}
}

// close faz o fecho limpo (o que já foi escrito chega lá), no máximo
// closeGrace; depois corta.
func (e wsEnd) close(code websocket.StatusCode) {
	if e.conn != nil {
		t := time.AfterFunc(e.margin(), func() { e.conn.Close() })
		defer t.Stop()
	}
	e.ws.Close(code, "")
	e.raw.stop()
}

// closeNow corta já (a ligação por baixo primeiro: um fecho limpo em curso
// solta-se).
func (e wsEnd) closeNow() {
	if e.conn != nil {
		e.conn.Close()
	}
	e.ws.CloseNow()
	e.raw.stop()
}

// hijackRec guarda a ligação que o upgrade do WebSocket toma ao servidor
// HTTP, para o relay a poder cortar.
type hijackRec struct {
	http.ResponseWriter
	tunnel bool
	conn   net.Conn
}

func (h *hijackRec) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := h.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("relay: a resposta não deixa tomar a ligação")
	}
	c, rw, err := hj.Hijack()
	h.conn = c
	if err == nil && h.tunnel {
		rw.Writer.Reset(&tunnelWriterWS{w: c})
	}
	return c, rw, err
}

// beforeUpgrade limita o pedido do upgrade (e a resposta, se for uma
// recusa) a d: o ReadHeaderTimeout do servidor só cobre os cabeçalhos, e
// um corpo por acabar prendia a leitura. O upgrade não tem corpo: um pedido
// com corpo é recusado. O Hijack do upgrade tira estes prazos.
func beforeUpgrade(w http.ResponseWriter, r *http.Request, d time.Duration) bool {
	rc := http.NewResponseController(w)
	dl := time.Now().Add(d)
	rc.SetReadDeadline(dl)
	rc.SetWriteDeadline(dl)
	if r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
		w.Header().Set("Connection", "close")
		http.Error(w, "pedido inválido", http.StatusBadRequest)
		return false
	}
	return true
}

// acceptWS aceita o upgrade do WebSocket, com a ligação TCP por baixo.
func acceptWS(w http.ResponseWriter, r *http.Request) (wsEnd, error) {
	hr := &hijackRec{ResponseWriter: w, tunnel: r.URL.Path == TunnelPath}
	ws, err := websocket.Accept(hr, r, nil)
	if err != nil {
		return wsEnd{}, err
	}
	ws.SetReadLimit(maxFrame)
	c := hr.conn
	if tc, ok := c.(*tls.Conn); ok {
		c = tc.NetConn()
	}
	return wsEnd{ws: ws, conn: c}, nil
}

// A biblioteca também escreve fechos por iniciativa própria (erro de
// protocolo ou eco do código e da razão recebidos). No túnel só deixamos
// sair 1000 sem texto. Qualquer outro fecho falha e a ligação é cortada.
//
// Só se usam escritas de mensagens completas, sem compressão. A biblioteca
// descarrega o buffer no fim de cada trama. O cabeçalho cabe na primeira
// escrita, mas o corpo de uma trama grande pode vir em várias.
type tunnelWriterWS struct {
	w    io.Writer
	left uint64
}

func (w *tunnelWriterWS) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.left == 0 {
		if len(p) < 2 {
			return 0, io.ErrShortWrite
		}
		head := 2
		size := uint64(p[1] & 127)
		switch size {
		case 126:
			if len(p) < 4 {
				return 0, io.ErrShortWrite
			}
			head = 4
			size = uint64(binary.BigEndian.Uint16(p[2:]))
		case 127:
			if len(p) < 10 {
				return 0, io.ErrShortWrite
			}
			head = 10
			size = binary.BigEndian.Uint64(p[2:])
		}
		var mask uint16
		if p[1]&128 != 0 {
			if len(p) < head+4 {
				return 0, io.ErrShortWrite
			}
			mask = binary.BigEndian.Uint16(p[head:])
			head += 4
		}
		if p[0]&15 == 8 && (size != 2 || len(p) != head+2 || binary.BigEndian.Uint16(p[head:])^mask != 1000) {
			return 0, io.ErrClosedPipe
		}
		w.left = uint64(head) + size
	}
	if uint64(len(p)) > w.left {
		return 0, io.ErrShortWrite
	}
	n, err := w.w.Write(p)
	w.left -= uint64(n)
	return n, err
}
