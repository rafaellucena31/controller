package orchestrator

import (
	"context"
	"errors"
	"testing"

	"app/internal/hub"
	"app/internal/tools"
)

func TestMemViewOrchestrator(t *testing.T) {
	stop := errors.New("fim do pedido de teste")
	m := New(Env{
		Grant: func(*tools.Set) (string, func()) { return "teste", func() {} },
		Chat: func(_ context.Context, req hub.ChatRequest, _ func([]byte)) (hub.TurnResult, error) {
			if !req.Orchestrator || req.Memory != hub.MemoryRead {
				t.Errorf("pedido sem restrições: %+v", req)
			}
			return hub.TurnResult{}, stop
		},
	})
	if _, err := m.create(t.Context(), t.TempDir(), "p", "", "descrever", "", "", ExecClaude, nil); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if _, err := m.chat(t.Context(), &Plan{Project: "p"}, &tools.Set{}, "sessao", "pedido", "executor"); !errors.Is(err, stop) {
		t.Fatal(err)
	}
}
