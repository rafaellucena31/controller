package relay

import (
	"sync"
	"time"
)

// failTable conta os tokens errados por IP e bloqueia um IP que erre demais.
// As salas e a memória externa têm cada uma a sua: um hub com a password
// antiga de um conector não bloqueia as salas do mesmo IP.
type failTable struct {
	max     int
	window  time.Duration
	lockout time.Duration

	mu sync.Mutex
	m  map[string]*failEntry
}

type failEntry struct {
	n           int
	first       time.Time
	lockedUntil time.Time
}

func newFailTable(max int, window, lockout time.Duration) *failTable {
	return &failTable{max: max, window: window, lockout: lockout, m: map[string]*failEntry{}}
}

func (t *failTable) locked(ip string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.m[ip]
	return e != nil && time.Now().Before(e.lockedUntil)
}

// fail regista um token errado e devolve true se o IP ficou bloqueado agora.
func (t *failTable) fail(ip string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if len(t.m) > 4096 {
		for k, e := range t.m {
			if now.Sub(e.first) > t.window && now.After(e.lockedUntil) {
				delete(t.m, k)
			}
		}
	}
	e := t.m[ip]
	if e != nil && now.Before(e.lockedUntil) {
		return false // já bloqueado: uma falha atrasada não apaga o bloqueio
	}
	if e == nil || now.Sub(e.first) > t.window {
		e = &failEntry{first: now}
		t.m[ip] = e
	}
	e.n++
	if e.n >= t.max {
		e.lockedUntil = now.Add(t.lockout)
		e.n, e.first = 0, now
		return true
	}
	return false
}
