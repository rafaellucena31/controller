package relay

import (
	"crypto/sha256"
	"net/http"
	"time"
)

const (
	guestKeyGrace = 30 * time.Second
	maxGuestKeys  = maxGuests + 16 // margem para links ainda dentro dos 30 s
)

type guestKey [sha256.Size]byte

// O registo e as filas das salas mudam juntos, sob h.mu. Uma conversa
// emparelhada já não conta como escuta, mesmo que dure horas.
type guestRegistration struct {
	room      string
	listeners int
	until     time.Time
}

func (h *Hub) expireGuestKeys() {
	now := h.cfg.guestNow()
	for key, reg := range h.guestKeys {
		if reg.listeners == 0 && !now.Before(reg.until) {
			delete(h.guestKeys, key)
		}
	}
}

// tunnelKeys dá a ServerAny as chaves por ordem e a sala de cada uma.
// Só a primeira (token) permite escolher a sala ou pedir memória.
func (h *Hub) tunnelKeys() ([][]byte, []string) {
	token := tunnelKey(h.cfg.Token)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.expireGuestKeys()
	keys := make([][]byte, 1, 1+len(h.guestKeys))
	rooms := make([]string, 1, cap(keys))
	keys[0] = token
	for key, reg := range h.guestKeys {
		keys = append(keys, key[:])
		rooms = append(rooms, reg.room)
	}
	return keys, rooms
}

// admitKey é chamado por join depois de confirmar que há lugar na sala.
func (h *Hub) admitKey(p *peer) int {
	h.expireGuestKeys()
	reg := h.guestKeys[*p.key]
	if p.role == roleDial {
		// O handshake pode ter demorado mais do que o resto da margem.
		if reg == nil || reg.room != p.room {
			return http.StatusNotFound
		}
		return http.StatusOK
	}
	if reg == nil {
		for _, other := range h.guestKeys {
			if other.room == p.room {
				return http.StatusBadRequest
			}
		}
		if len(h.guestKeys) >= maxGuestKeys {
			return http.StatusTooManyRequests
		}
		reg = &guestRegistration{room: p.room}
		h.guestKeys[*p.key] = reg
	} else if reg.room != p.room {
		return http.StatusBadRequest
	}
	reg.listeners++
	return http.StatusOK
}

func (h *Hub) unparkKey(p *peer) {
	if p.role == roleListen && p.key != nil {
		reg := h.guestKeys[*p.key]
		reg.listeners--
		if reg.listeners == 0 {
			reg.until = h.cfg.guestNow().Add(guestKeyGrace)
		}
	}
}

// Um convidado à espera não pode apanhar uma escuta de outro link se
// a sala for reutilizada depois de expirar a chave.
func compatible(dial, listener *peer) bool {
	return dial.key == nil || listener.key != nil && *dial.key == *listener.key
}
