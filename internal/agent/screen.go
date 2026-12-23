package agent

import (
	"context"
	"errors"

	"app/internal/screen"
)

// O ecrã desta máquina visto noutro dispositivo do mesmo utilizador (a app do
// tablet): o hub passa-nos os pedidos screen.* e é aqui que se decide se se
// aceitam (só com a opção ligada nas Definições). A sessão é do screen.Host.
// Não há aviso no ecrã da máquina, nem é precisa a janela do COMPILOT aberta:
// a opção fica na máquina. A interface pode saber da partilha (screen.status)
// e acabá-la (screen.end).

var (
	errNoScreen     = errors.New("esta máquina não deixa ver o ecrã a partir de outros dispositivos (Definições do COMPILOT dessa máquina)")
	errScreenLinked = errors.New("a máquina perdeu a ligação ao hub: a sessão do ecrã acabou")
)

// screenEnv são as chamadas ao sistema e os prazos; os testes trocam-nos.
var screenEnv = screen.DefaultEnv

// screenHost é quem guarda a sessão do ecrã (criado na primeira vez).
func (s *Server) screenHost() *screen.Host {
	s.screenOnce.Do(func() {
		s.screens = &screen.Host{
			Env:      func() screen.Env { return screenEnv() },
			Logf:     func(f string, a ...any) { s.Log.Printf(f, a...) },
			OnChange: func(st screen.Status) { s.broadcast(event("screen.status", st)) },
		}
	})
	return s.screens
}

// screenCall responde aos pedidos screen.* que o hub traz de outro dispositivo.
func (s *Server) screenCall(ctx context.Context, method string, data []byte) ([]byte, error) {
	s.mu.Lock()
	allowed := s.Machine != nil && s.Machine.Screen
	s.mu.Unlock()
	if !allowed {
		return nil, errNoScreen
	}
	return s.screenHost().Call(ctx, method, data)
}
