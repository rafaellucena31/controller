package relay

import (
	"bufio"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// closeGrace é o prazo absoluto do fecho limpo de um WebSocket. O fecho da
// biblioteca espera pela resposta da outra ponta e, a meio de uma trama,
// pode ficar à espera de bytes que nunca chegam: passado o prazo, a
// ligação por baixo é cortada. (Variável para os testes.)
var closeGrace = 5 * time.Second

// wsEnd é um WebSocket com a ligação TCP por baixo (por baixo do TLS, se
// houver: o Close do TLS ainda tenta mandar o close_notify, com o seu
// próprio prazo).
type wsEnd struct {
	ws   *websocket.Conn
	conn net.Conn // nil: não se conhece (só o WebSocket)
}

// hard devolve nc (o WebSocket como net.Conn) com cada prazo também na
// ligação por baixo, closeGrace mais tarde. A biblioteca do WebSocket faz
// sozinha alguns fechos (uma mensagem do tipo errado, por exemplo) que
// esperam por bytes sem prazo nenhum; o prazo por baixo solta-os.
func (e wsEnd) hard(nc net.Conn) net.Conn {
	if e.conn == nil {
		return nc
	}
	return &hardConn{Conn: nc, under: e.conn}
}

type hardConn struct {
	net.Conn
	under net.Conn
}

func later(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.Add(closeGrace)
}

func (c *hardConn) SetDeadline(t time.Time) error {
	c.under.SetDeadline(later(t))
	return c.Conn.SetDeadline(t)
}

func (c *hardConn) SetReadDeadline(t time.Time) error {
	c.under.SetReadDeadline(later(t))
	return c.Conn.SetReadDeadline(t)
}

func (c *hardConn) SetWriteDeadline(t time.Time) error {
	c.under.SetWriteDeadline(later(t))
	return c.Conn.SetWriteDeadline(t)
}

// close faz o fecho limpo (o que já foi escrito chega lá), no máximo
// closeGrace; depois corta.
func (e wsEnd) close(code websocket.StatusCode) {
	if e.conn != nil {
		t := time.AfterFunc(closeGrace, func() { e.conn.Close() })
		defer t.Stop()
	}
	e.ws.Close(code, "")
}

// closeNow corta já (a ligação por baixo primeiro: um fecho limpo em curso
// solta-se).
func (e wsEnd) closeNow() {
	if e.conn != nil {
		e.conn.Close()
	}
	e.ws.CloseNow()
}

// hijackRec guarda a ligação que o upgrade do WebSocket toma ao servidor
// HTTP, para o relay a poder cortar.
type hijackRec struct {
	http.ResponseWriter
	conn net.Conn
}

func (h *hijackRec) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := h.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("relay: a resposta não deixa tomar a ligação")
	}
	c, rw, err := hj.Hijack()
	h.conn = c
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
	hr := &hijackRec{ResponseWriter: w}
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
