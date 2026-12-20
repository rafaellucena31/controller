package agent

import (
	"strings"
	"sync"
)

// logRingLines é quantas linhas do registo ficam em memória.
const logRingLines = 400

// LogRing guarda as últimas linhas de um registo, para as mostrar na
// interface. Serve de destino a um log.Logger (cada Write é uma linha).
type LogRing struct {
	mu    sync.Mutex
	lines []string
}

func (r *LogRing) Write(p []byte) (int, error) {
	line := strings.TrimRight(string(p), "\r\n")
	r.mu.Lock()
	r.lines = append(r.lines, line)
	if n := len(r.lines) - logRingLines; n > 0 {
		r.lines = append([]string(nil), r.lines[n:]...)
	}
	r.mu.Unlock()
	return len(p), nil
}

// Lines devolve as linhas guardadas, da mais antiga para a mais recente. Um
// anel nil não tem linhas.
func (r *LogRing) Lines() []string {
	if r == nil {
		return []string{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string{}, r.lines...)
}
