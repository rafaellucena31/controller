package relay

import (
	"bufio"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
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

// hard devolve nc (o WebSocket como net.Conn) com cada prazo também na
// ligação por baixo, closeGrace mais tarde. A biblioteca do WebSocket faz
// sozinha alguns fechos (uma mensagem do tipo errado, por exemplo) que
// esperam por bytes sem prazo nenhum; o prazo por baixo solta-os.
func (e *wsEnd) hard(nc net.Conn) *hardConn {
	e.raw = &hardConn{Conn: nc, under: e.conn, grace: e.margin()}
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
	under   net.Conn
	grace   time.Duration
	mu      sync.Mutex
	stopped bool
}

func (c *hardConn) later(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.Add(c.grace)
}

func (c *hardConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return net.ErrClosed
	}
	if c.under != nil {
		c.under.SetDeadline(c.later(t))
	}
	return c.Conn.SetDeadline(t)
}

func (c *hardConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return net.ErrClosed
	}
	if c.under != nil {
		c.under.SetReadDeadline(c.later(t))
	}
	return c.Conn.SetReadDeadline(t)
}

func (c *hardConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return net.ErrClosed
	}
	if c.under != nil {
		c.under.SetWriteDeadline(c.later(t))
	}
	return c.Conn.SetWriteDeadline(t)
}

// stop só depois do corte: até lá os prazos ainda podem soltar o fecho.
// Impede que uma escrita concorrente volte a armar os temporizadores.
func (c *hardConn) stop() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.stopped {
		c.stopped = true
		c.Conn.SetDeadline(time.Time{})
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

// Do lado do cliente, o corpo do 101 é a ligação já acima do TLS.
type tunnelTransport struct{ http.RoundTripper }
type tunnelBody struct {
	io.ReadCloser
	*tunnelWriterWS
}

func (tr tunnelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := tr.RoundTripper.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusSwitchingProtocols {
		if rw, ok := resp.Body.(io.ReadWriteCloser); ok {
			resp.Body = &tunnelBody{rw, &tunnelWriterWS{w: rw}}
		}
	}
	return resp, err
}
