package relay

import (
	"crypto/sha256"
	"sync"
	"sync/atomic"
	"time"
)

// authGate guarda as recusas da chave de um relay (o endereço do túnel, o
// pin e a chave), partilhadas por todos os clientes deste processo: a
// memória e as salas (listeners e dials). Cada tentativa recusada conta no
// limitador do relay, que bloqueia o IP ao fim de algumas: depois de uma
// recusa, ninguém volta a tentar antes de passar a espera (authBackoff, a
// dobrar a cada recusa seguida, até 30 min).
type authGate struct {
	mu    sync.Mutex
	fails int
	until time.Time
}

var (
	gatesMu sync.Mutex
	gates   = map[[sha256.Size]byte]*authGate{}
	// authBackoff é a primeira espera depois de uma recusa (em ns).
	authBackoff atomic.Int64
)

func init() { authBackoff.Store(int64(30 * time.Second)) }

// gateFor dá a porta de um relay. A chave do mapa é um hash: a chave do
// túnel não fica guardada noutra forma.
func gateFor(u, pin string, psk []byte) *authGate {
	h := sha256.New()
	for _, p := range [][]byte{[]byte(u), []byte(normalizePin(pin)), psk} {
		h.Write(p)
		h.Write([]byte{0})
	}
	var k [sha256.Size]byte
	copy(k[:], h.Sum(nil))
	gatesMu.Lock()
	defer gatesMu.Unlock()
	g := gates[k]
	if g == nil {
		g = &authGate{}
		gates[k] = g
	}
	return g
}

// wait diz quanto falta para se poder tentar outra vez (0: já se pode).
func (g *authGate) wait() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return max(time.Until(g.until), 0)
}

func (g *authGate) fail() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fails++
	d := time.Duration(authBackoff.Load()) << min(g.fails-1, 10)
	g.until = time.Now().Add(min(d, 30*time.Minute))
}

func (g *authGate) ok() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fails, g.until = 0, time.Time{}
}
