package relay

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// authGate coordena as tentativas com a chave de um relay (o endereço do
// túnel, o pin e a chave), partilhadas por todos os clientes deste
// processo: a memória e as salas (listeners e dials). Cada tentativa
// recusada conta no limitador do relay, que bloqueia o IP ao fim de
// algumas. Por isso:
//   - enquanto a chave não foi aceite, só há uma tentativa de cada vez: as
//     outras esperam pelo resultado dela;
//   - depois de uma recusa, ninguém tenta antes de passar a espera
//     (authBackoff, a dobrar a cada recusa seguida, até 30 min);
//   - depois de a chave ser aceite, as tentativas correm em paralelo;
//   - cada recusa abre uma geração nova: o resultado de uma tentativa que
//     começou antes dela (um sucesso atrasado, outra recusa da mesma vaga)
//     já não mexe no estado.
type authGate struct {
	refs      int // sob gatesMu, inclui quem ainda espera pela vez
	mu        sync.Mutex
	fails     int
	until     time.Time
	confirmed bool          // a chave foi aceite (desde a última recusa)
	trying    bool          // há uma tentativa por confirmar em curso
	wake      chan struct{} // fechado quando essa tentativa acaba
	gen       uint64        // sobe a cada recusa
}

// Os resultados de uma tentativa, para a função devolvida por begin.
const (
	gateOK      = iota // a chave foi aceite
	gateRefused        // o relay recusou a chave
	gateOther          // outra coisa (rede, prazo): não diz nada sobre a chave
)

// gateWaitError: o relay recusou a chave há pouco; falta d para se poder
// tentar outra vez. É um ErrTunnelAuth.
type gateWaitError struct{ d time.Duration }

func (e *gateWaitError) Error() string {
	return fmt.Sprintf("%v (nova tentativa daqui a %s)", ErrTunnelAuth, e.d.Round(time.Second))
}

func (e *gateWaitError) Unwrap() error { return ErrTunnelAuth }

var (
	gatesMu sync.Mutex
	gates   = map[[sha256.Size]byte]*authGate{}
	// authBackoff é a primeira espera depois de uma recusa (em ns).
	authBackoff atomic.Int64
)

func init() { authBackoff.Store(int64(30 * time.Second)) }

const maxGates = 256

var errGateFull = errors.New("relay: demasiadas chaves em uso ou recusadas há pouco")

// gateFor reserva a porta até release, incluindo a espera e as tentativas
// em paralelo. Sem lugar, recusa localmente a chave nova: nunca abre uma
// segunda porta que contorne uma espera.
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
		if len(gates) >= maxGates {
			for key, old := range gates {
				// Sem referências ninguém altera a porta. Guardar também
				// a progressão das recusas por mais uma espera máxima.
				if old.refs == 0 && (old.fails == 0 || time.Since(old.until) >= 30*time.Minute) {
					delete(gates, key)
					break
				}
			}
			if len(gates) >= maxGates {
				return nil
			}
		}
		g = &authGate{}
		gates[k] = g
	}
	g.refs++
	return g
}

func (g *authGate) release() {
	gatesMu.Lock()
	g.refs--
	gatesMu.Unlock()
}

func beginGate(ctx context.Context, u, pin string, psk []byte) (func(int), error) {
	g := gateFor(u, pin, psk)
	if g == nil {
		return nil, errGateFull
	}
	end, err := g.begin(ctx)
	if err != nil {
		g.release()
		return nil, err
	}
	return func(r int) { end(r); g.release() }, nil
}

// begin pede a vez de tentar; end diz o resultado (uma vez). Depois de uma
// recusa dá *gateWaitError; à espera da vez, desiste pelo ctx.
func (g *authGate) begin(ctx context.Context) (end func(result int), err error) {
	for {
		g.mu.Lock()
		if err := ctx.Err(); err != nil {
			g.mu.Unlock()
			return nil, err
		}
		if w := time.Until(g.until); w > 0 {
			g.mu.Unlock()
			return nil, &gateWaitError{w}
		}
		gen := g.gen
		if g.confirmed {
			g.mu.Unlock()
			return func(r int) { g.end(r, false, gen) }, nil
		}
		if !g.trying {
			g.trying = true
			g.wake = make(chan struct{})
			g.mu.Unlock()
			return func(r int) { g.end(r, true, gen) }, nil
		}
		wake := g.wake
		g.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (g *authGate) end(r int, owner bool, gen uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case gen != g.gen:
		// Começou antes da última recusa: já não diz nada sobre a chave.
	case r == gateOK:
		g.fails, g.until, g.confirmed = 0, time.Time{}, true
	case r == gateRefused:
		g.fails++
		g.gen++
		d := time.Duration(authBackoff.Load()) << min(g.fails-1, 10)
		g.until = time.Now().Add(min(d, 30*time.Minute))
		g.confirmed = false
	}
	if owner {
		g.trying = false
		close(g.wake)
	}
}
