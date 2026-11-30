package agent

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/rafaellucena31/controller/internal/relay"
)

// Modo administração: enquanto estiver ligado, o agent espera no relay (numa
// sala própria) e copia os bytes de cada ligação para o controller-server
// local. O canal cifrado do controller continua ponta a ponta entre o cliente
// e o servidor: a ponte não conhece a password nem vê o conteúdo.
//
// Nunca liga sozinho: só com "admin.start", e desliga ao fim do prazo.

const (
	adminDefaultMinutes = 30
	adminMaxMinutes     = 240
)

// AdminStatus é o estado do modo administração.
type AdminStatus struct {
	Available bool   `json:"available"` // há relay e destino configurados
	Active    bool   `json:"active"`
	Until     string `json:"until,omitempty"` // RFC 3339
	Room      string `json:"room,omitempty"`
	Target    string `json:"target,omitempty"`
}

type adminBridge struct {
	ln    *relay.Listener
	until time.Time
	timer *time.Timer

	mu    sync.Mutex
	conns map[net.Conn]struct{}
	done  bool
}

func (b *adminBridge) track(c net.Conn) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return false
	}
	b.conns[c] = struct{}{}
	return true
}

func (b *adminBridge) untrack(c net.Conn) {
	b.mu.Lock()
	delete(b.conns, c)
	b.mu.Unlock()
}

func (b *adminBridge) close() {
	b.timer.Stop()
	b.ln.Close()
	b.mu.Lock()
	b.done = true
	for c := range b.conns {
		c.Close()
	}
	b.conns = map[net.Conn]struct{}{}
	b.mu.Unlock()
}

func (s *Server) adminStatus() AdminStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := AdminStatus{
		Available: s.AdminRelay.Enabled() && s.AdminTarget != "",
		Room:      s.AdminRelay.Room,
		Target:    s.AdminTarget,
	}
	if s.admin != nil {
		st.Active = true
		st.Until = s.admin.until.Format(time.RFC3339)
	}
	return st
}

func (s *Server) adminEvent() uiOut {
	return event("admin.status", s.adminStatus())
}

// adminStart liga a ponte durante minutes minutos; se já estiver ligada,
// renova o prazo.
func (s *Server) adminStart(minutes int) error {
	if !s.AdminRelay.Enabled() {
		return errors.New("o modo administração precisa do relay configurado")
	}
	if s.AdminTarget == "" {
		return errors.New("sem endereço do controller local")
	}
	if minutes <= 0 {
		minutes = adminDefaultMinutes
	}
	minutes = min(minutes, adminMaxMinutes)
	d := time.Duration(minutes) * time.Minute

	s.mu.Lock()
	if b := s.admin; b != nil {
		b.until = time.Now().Add(d)
		b.timer.Reset(d)
		s.mu.Unlock()
		s.broadcast(s.adminEvent())
		return nil
	}
	s.mu.Unlock()

	// Falha já, com uma mensagem clara, se o controller local não estiver a correr.
	probe, err := net.DialTimeout("tcp", s.AdminTarget, 3*time.Second)
	if err != nil {
		return fmt.Errorf("o controller local (%s) não responde: %w", s.AdminTarget, err)
	}
	probe.Close()

	ln, err := relay.Listen(s.AdminRelay, s.Log.Printf)
	if err != nil {
		return err
	}
	b := &adminBridge{ln: ln, until: time.Now().Add(d), conns: map[net.Conn]struct{}{}}
	b.timer = time.AfterFunc(d, func() {
		if s.adminStopIf(b) {
			s.Log.Printf("modo administração: prazo esgotado, desligado")
		}
	})
	s.mu.Lock()
	if s.admin != nil { // outro pedido ligou entretanto
		s.mu.Unlock()
		b.close()
		return nil
	}
	s.admin = b
	s.mu.Unlock()

	s.Log.Printf("modo administração ligado por %d min (sala %s -> %s)", minutes, s.AdminRelay.Room, s.AdminTarget)
	go s.adminAccept(b)
	s.broadcast(s.adminEvent())
	return nil
}

// adminStopIf desliga a ponte b (ou a que estiver ativa, se b for nil).
func (s *Server) adminStopIf(b *adminBridge) bool {
	s.mu.Lock()
	cur := s.admin
	if cur == nil || (b != nil && cur != b) {
		s.mu.Unlock()
		return false
	}
	s.admin = nil
	s.mu.Unlock()
	cur.close()
	s.broadcast(s.adminEvent())
	return true
}

func (s *Server) adminAccept(b *adminBridge) {
	for {
		c, err := b.ln.Accept()
		if err != nil {
			return
		}
		go s.adminPipe(b, c)
	}
}

func (s *Server) adminPipe(b *adminBridge, remote net.Conn) {
	defer remote.Close()
	local, err := net.DialTimeout("tcp", s.AdminTarget, 5*time.Second)
	if err != nil {
		s.Log.Printf("modo administração: controller local não responde: %v", err)
		return
	}
	defer local.Close()
	if !b.track(remote) || !b.track(local) {
		return
	}
	defer b.untrack(remote)
	defer b.untrack(local)

	s.Log.Printf("modo administração: ligação aberta")
	done := make(chan struct{}, 2)
	go func() { io.Copy(local, remote); done <- struct{}{} }()
	go func() { io.Copy(remote, local); done <- struct{}{} }()
	<-done
	remote.Close()
	local.Close()
	<-done
	s.Log.Printf("modo administração: ligação fechada")
}
