package relay

import (
	"bufio"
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

// wsEnd é um WebSocket com a ligação por baixo (a TCP, ou a TLS do relay).
type wsEnd struct {
	ws   *websocket.Conn
	conn net.Conn // nil: não se conhece (só o WebSocket)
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

// acceptWS aceita o upgrade do WebSocket, com a ligação por baixo.
func acceptWS(w http.ResponseWriter, r *http.Request) (wsEnd, error) {
	hr := &hijackRec{ResponseWriter: w}
	ws, err := websocket.Accept(hr, r, nil)
	if err != nil {
		return wsEnd{}, err
	}
	ws.SetReadLimit(maxFrame)
	return wsEnd{ws: ws, conn: hr.conn}, nil
}
