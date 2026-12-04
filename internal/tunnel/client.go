package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
)

// Client abre ligações TCP através do hub. A ligação de túnel é aberta no
// primeiro pedido e reaberta se cair.
type Client struct {
	// DialHub abre o canal cifrado até ao hub (direto ou pelo relay).
	DialHub func(ctx context.Context) (MsgConn, error)

	mu   sync.Mutex
	sess *yamux.Session
}

func (c *Client) session(ctx context.Context) (*yamux.Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sess != nil && !c.sess.IsClosed() {
		return c.sess, nil
	}
	mc, err := c.DialHub(ctx)
	if err != nil {
		return nil, err
	}
	if err := mc.WriteMessage(Magic); err != nil {
		mc.Close()
		return nil, err
	}
	sess, err := yamux.Client(&streamConn{c: mc}, muxConfig())
	if err != nil {
		mc.Close()
		return nil, err
	}
	c.sess = sess
	return sess, nil
}

// Connected diz se há uma ligação de túnel aberta.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sess != nil && !c.sess.IsClosed()
}

// Close fecha a ligação de túnel (as streams abertas caem).
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sess != nil {
		c.sess.Close()
		c.sess = nil
	}
}

// Check abre a ligação de túnel, se ainda não houver, e confirma que o hub
// responde. Um hub sem --tunnel fecha a ligação logo a seguir a Magic, e é
// aqui que isso se vê.
func (c *Client) Check(ctx context.Context) error {
	sess, err := c.session(ctx)
	if err != nil {
		return fmt.Errorf("sem ligação de túnel ao hub: %w", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := sess.Ping()
		done <- err
	}()
	select {
	case err = <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil {
		sess.Close()
		return errors.New("o hub não aceitou o túnel (está a correr com --tunnel?)")
	}
	return nil
}

// ErrRefused é um destino que o hub recusou (rede local, porta bloqueada...).
var ErrRefused = errors.New("o hub recusou o destino")

// DialContext abre uma ligação a addr (host:porta) através do hub. Tem a
// assinatura de net.Dialer.DialContext, para servir a um http.Transport.
func (c *Client) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, fmt.Errorf("o túnel só leva TCP, não %s", network)
	}
	var s *yamux.Stream
	for attempt := 0; ; attempt++ {
		sess, err := c.session(ctx)
		if err != nil {
			return nil, fmt.Errorf("sem ligação de túnel ao hub: %w", err)
		}
		s, err = sess.OpenStream()
		if err == nil {
			break
		}
		// A sessão morreu (o relay caiu, o hub reiniciou): uma nova tentativa.
		sess.Close()
		if attempt > 0 {
			return nil, err
		}
	}
	if dl, ok := ctx.Deadline(); ok {
		s.SetDeadline(dl)
	} else {
		s.SetDeadline(time.Now().Add(40 * time.Second))
	}
	if err := writeJSONLine(s, openReq{Addr: addr}); err != nil {
		s.Close()
		return nil, err
	}
	line, err := readLine(s)
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("o hub não respondeu ao pedido de ligação: %w", err)
	}
	var resp openResp
	if json.Unmarshal(line, &resp) != nil || !resp.OK {
		s.Close()
		if resp.Error == "" {
			resp.Error = "resposta inválida"
		}
		return nil, fmt.Errorf("%w: %s", ErrRefused, resp.Error)
	}
	s.SetDeadline(time.Time{})
	return s, nil
}
