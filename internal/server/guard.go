package server

import (
	"sync"
	"time"
)

// guard bloqueia temporariamente IPs com demasiadas falhas de autenticação.
type guard struct {
	mu       sync.Mutex
	m        map[string]*guardEntry
	maxFails int
	window   time.Duration
	lockout  time.Duration
	now      func() time.Time
}

type guardEntry struct {
	fails       int
	first       time.Time
	lockedUntil time.Time
}

func newGuard(maxFails int, window, lockout time.Duration) *guard {
	return &guard{m: map[string]*guardEntry{}, maxFails: maxFails, window: window, lockout: lockout, now: time.Now}
}

// locked diz se ip está bloqueado e até quando.
func (g *guard) locked(ip string) (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	e := g.m[ip]
	if e == nil {
		return time.Time{}, false
	}
	return e.lockedUntil, g.now().Before(e.lockedUntil)
}

// fail regista uma falha e devolve true se ip ficou bloqueado agora.
func (g *guard) fail(ip string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.gc(now)
	e := g.m[ip]
	if e == nil || now.Sub(e.first) > g.window {
		e = &guardEntry{first: now}
		g.m[ip] = e
	}
	e.fails++
	if e.fails >= g.maxFails {
		e.lockedUntil = now.Add(g.lockout)
		e.fails = 0
		e.first = now
		return true
	}
	return false
}

// success limpa o histórico de falhas de ip.
func (g *guard) success(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.m, ip)
}

// gc remove entradas antigas para a tabela não crescer sem limite.
func (g *guard) gc(now time.Time) {
	if len(g.m) < 1024 {
		return
	}
	for ip, e := range g.m {
		if now.Sub(e.first) > g.window && now.After(e.lockedUntil) {
			delete(g.m, ip)
		}
	}
}
