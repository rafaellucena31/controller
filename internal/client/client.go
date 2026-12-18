// Package client liga-se a um servidor controller e envia pedidos.
package client

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/rafaellucena31/controller/internal/protocol"
	"github.com/rafaellucena31/controller/internal/secure"
)

// Session é uma ligação autenticada. Os pedidos são síncronos: cada chamada
// espera pela resposta antes de devolver. Não é segura para uso concorrente.
type Session struct {
	raw    net.Conn
	sc     *secure.Conn
	nextID uint64
}

// Dial liga-se a addr e autentica-se com a chave derivada da password.
func Dial(addr string, psk []byte, connectTimeout time.Duration) (*Session, error) {
	d := net.Dialer{Timeout: connectTimeout}
	c, err := d.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	return NewSession(c, psk, connectTimeout)
}

// NewSession autentica-se sobre uma ligação já aberta, por exemplo uma que
// passa por um relay. Fecha c se o handshake falhar.
func NewSession(c net.Conn, psk []byte, connectTimeout time.Duration) (*Session, error) {
	c.SetDeadline(time.Now().Add(connectTimeout))
	sc, err := secure.Client(c, psk)
	if err != nil {
		closeConn(c)
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return &Session{raw: c, sc: sc}, nil
}

// Do envia req e espera pela resposta. wait = 0 espera indefinidamente.
func (s *Session) Do(req protocol.Request, wait time.Duration) (*protocol.Response, error) {
	s.nextID++
	req.ID = s.nextID
	if wait > 0 {
		s.raw.SetDeadline(time.Now().Add(wait))
	} else {
		s.raw.SetDeadline(time.Time{})
	}
	if err := protocol.Send(s.sc, req); err != nil {
		return nil, err
	}
	var resp protocol.Response
	if err := protocol.Recv(s.sc, &resp); err != nil {
		return nil, err
	}
	if resp.ID != req.ID {
		return nil, fmt.Errorf("resposta fora de ordem: id %d, esperado %d", resp.ID, req.ID)
	}
	return &resp, nil
}

// Exec executa command na shell padrão do servidor. timeout = 0 usa o padrão do servidor.
func (s *Session) Exec(command, cwd string, timeout time.Duration) (*protocol.Response, error) {
	return s.Run(protocol.Request{Command: command, Cwd: cwd}, timeout)
}

// Run envia um pedido de execução completo, com Shell e Args se for o caso.
// timeout = 0 usa o padrão do servidor.
func (s *Session) Run(req protocol.Request, timeout time.Duration) (*protocol.Response, error) {
	var wait time.Duration
	if timeout > 0 {
		wait = timeout + 30*time.Second
	}
	req.Type = protocol.TypeExec
	req.TimeoutMs = timeout.Milliseconds()
	return s.Do(req, wait)
}

// PushUpdate envia um executável novo para o servidor se substituir. O servidor
// confirma o SHA-256, valida o binário e reinicia-se. wait cobre a transferência.
func (s *Session) PushUpdate(blob []byte, sha256hex string, wait time.Duration) (*protocol.Response, error) {
	return s.Do(protocol.Request{Type: protocol.TypeUpdate, Blob: blob, Sha256: sha256hex}, wait)
}

// GetFile lê um ficheiro do servidor e devolve o seu conteúdo.
func (s *Session) GetFile(path string, wait time.Duration) (*protocol.Response, error) {
	return s.Do(protocol.Request{Type: protocol.TypeGetFile, Path: path}, wait)
}

// PutFile grava um ficheiro no servidor.
func (s *Session) PutFile(path string, blob []byte, sha256hex string, wait time.Duration) (*protocol.Response, error) {
	return s.Do(protocol.Request{Type: protocol.TypePutFile, Path: path, Blob: blob, Sha256: sha256hex}, wait)
}

// Info pede ao servidor o sistema operativo, a shell e a versão.
func (s *Session) Info() (*protocol.Info, error) {
	resp, err := s.Do(protocol.Request{Type: protocol.TypeInfo}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if resp.Info == nil {
		return nil, fmt.Errorf("servidor não devolveu info: %s", resp.Error)
	}
	return resp.Info, nil
}

// Close fecha a ligação. Numa sala, antes de sair do processo temos
// de dar tempo à escrita do fim autenticado.
func (s *Session) Close() error { return closeConn(s.raw) }

func closeConn(c net.Conn) error {
	if room, ok := c.(interface{ CloseWait(context.Context) error }); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return room.CloseWait(ctx)
	}
	return c.Close()
}
