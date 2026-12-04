// Package tunnel leva ligações TCP do agent até ao hub, que as abre para a
// internet. É o que deixa o browser do COMPILOT navegar numa rede pública
// como se estivesse na rede do hub: na rede local só se vê a ligação ao
// relay, os nomes resolvem-se no hub e o TLS dos sites continua de ponta a
// ponta (o hub só vê o destino e bytes cifrados).
//
// Uma ligação de túnel é uma ligação normal ao hub (mesmo relay, mesma
// password, mesmo canal cifrado) cuja primeira mensagem é Magic. Por cima do
// canal corre o yamux, com uma stream por ligação TCP. Cada stream começa com
// uma linha JSON {"addr":"host:porta"} e o hub responde {"ok":true} ou
// {"error":"..."}; depois disso são só bytes.
package tunnel

import (
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/hashicorp/yamux"
)

// Magic é a primeira mensagem de uma ligação de túnel.
var Magic = []byte("\x00compilot-tunnel/1")

// MsgConn é o canal cifrado (secure.Conn): mensagens delimitadas.
type MsgConn interface {
	ReadMessage() ([]byte, error)
	WriteMessage([]byte) error
	Close() error
}

// streamConn mostra um canal de mensagens como um fluxo de bytes, que é o que
// o yamux espera.
type streamConn struct {
	c   MsgConn
	buf []byte
}

func (s *streamConn) Read(p []byte) (int, error) {
	for len(s.buf) == 0 {
		m, err := s.c.ReadMessage()
		if err != nil {
			return 0, err
		}
		s.buf = m
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}

func (s *streamConn) Write(p []byte) (int, error) {
	if err := s.c.WriteMessage(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *streamConn) Close() error { return s.c.Close() }

func muxConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.AcceptBacklog = 512
	// O relay acrescenta latência: uma janela maior deixa uma stream encher a
	// ligação sem esperar por cada confirmação.
	cfg.MaxStreamWindowSize = 4 << 20
	cfg.KeepAliveInterval = 20 * time.Second
	cfg.ConnectionWriteTimeout = 30 * time.Second
	cfg.StreamOpenTimeout = 30 * time.Second
	cfg.LogOutput = io.Discard
	return cfg
}

type openReq struct {
	Addr string `json:"addr"`
}

type openResp struct {
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
}

const maxHeader = 1 << 10

// readLine lê uma linha byte a byte, para não consumir os bytes que vêm a
// seguir (já são da ligação).
func readLine(r io.Reader) ([]byte, error) {
	var line []byte
	b := make([]byte, 1)
	for len(line) < maxHeader {
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		if b[0] == '\n' {
			return line, nil
		}
		line = append(line, b[0])
	}
	return nil, errors.New("cabeçalho do túnel grande demais")
}

func writeJSONLine(w io.Writer, v any) error {
	b, _ := json.Marshal(v)
	_, err := w.Write(append(b, '\n'))
	return err
}

// pipe copia nos dois sentidos e fecha as duas pontas quando um acaba.
func pipe(a, b io.ReadWriteCloser) (up, down int64) {
	done := make(chan int64, 1)
	go func() {
		n, _ := io.Copy(b, a)
		b.Close()
		a.Close()
		done <- n
	}()
	down, _ = io.Copy(a, b)
	a.Close()
	b.Close()
	up = <-done
	return up, down
}
