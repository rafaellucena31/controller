package hub

import (
	"encoding/json"
	"testing"
)

func TestMemoryLinks(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	const idA, idB = "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002"
	a, b := dialHub(t, h, idA), dialHub(t, h, idB)

	var gel, quote, alheio Project
	call(t, a, "project.create", map[string]string{"name": "GelCore"}, &gel, nil)
	call(t, b, "project.create", map[string]string{"name": "Alheio"}, &alheio, nil)
	// Criar já ligado a outro projeto da mesma instância.
	if err := call(t, a, "project.create", map[string]any{"name": "QUOTE", "memory_from": []string{gel.ID, gel.ID}}, &quote, nil); err != nil {
		t.Fatal(err)
	}
	if len(quote.MemoryFrom) != 1 || quote.MemoryFrom[0] != gel.ID {
		t.Fatalf("%+v", quote.MemoryFrom)
	}
	// Um projeto de outra instância é recusado e o projeto não fica criado.
	if err := call(t, a, "project.create", map[string]any{"name": "Mau", "memory_from": []string{alheio.ID}}, nil, nil); err == nil {
		t.Fatal("ligou a outra instância")
	}
	var list []Project
	call(t, a, "project.list", nil, &list, nil)
	if len(list) != 2 {
		t.Fatalf("%d projetos", len(list))
	}
	if err := call(t, a, "project.setMemory", map[string]any{"project": quote.ID, "memory_from": []string{alheio.ID}}, nil, nil); err == nil {
		t.Fatal("setMemory ligou a outra instância")
	}
	if err := call(t, b, "project.setMemory", map[string]any{"project": quote.ID, "memory_from": []string{}}, nil, nil); err == nil {
		t.Fatal("outra instância mexeu no projeto")
	}
	// O próprio projeto é ignorado.
	var r struct {
		MemoryFrom []string `json:"memory_from"`
	}
	call(t, a, "project.setMemory", map[string]any{"project": gel.ID, "memory_from": []string{gel.ID, quote.ID}}, &r, nil)
	if len(r.MemoryFrom) != 1 || r.MemoryFrom[0] != quote.ID {
		t.Fatalf("%+v", r)
	}

	// Conversa: segue o projeto até ter a sua lista; [] é diferente de null.
	var res TurnResult
	call(t, a, "chat.send", ChatRequest{Project: quote.ID, Prompt: "ola"}, &res, nil)
	sess, p, ok := st.SessionIn(res.SessionID, idA)
	if !ok {
		t.Fatal("sessão não encontrada")
	}
	if got := st.MemoryLinks(&sess, p); len(got) != 1 || got[0] != gel.ID {
		t.Fatalf("segue o projeto: %v", got)
	}
	var sr struct {
		MemoryFrom *[]string `json:"memory_from"`
		Effective  []string  `json:"effective"`
	}
	if err := call(t, a, "session.setMemory", map[string]any{"session": res.SessionID, "memory_from": []string{}}, &sr, nil); err != nil {
		t.Fatal(err)
	}
	if sr.MemoryFrom == nil || len(*sr.MemoryFrom) != 0 || len(sr.Effective) != 0 {
		t.Fatalf("lista vazia: %+v", sr)
	}
	// [] sobrevive a reabrir o índice.
	st2, _ := OpenStore(st.dir)
	sess2, p2, _ := st2.SessionIn(res.SessionID, idA)
	if sess2.MemoryFrom == nil || len(*sess2.MemoryFrom) != 0 || len(st2.MemoryLinks(&sess2, p2)) != 0 {
		t.Fatalf("[] não sobreviveu: %+v", sess2.MemoryFrom)
	}
	raw, _ := json.Marshal(map[string]any{"session": res.SessionID, "memory_from": nil})
	var back struct {
		Effective []string `json:"effective"`
	}
	if err := call(t, a, "session.setMemory", json.RawMessage(raw), &back, nil); err != nil {
		t.Fatal(err)
	}
	if len(back.Effective) != 1 {
		t.Fatalf("null não voltou ao projeto: %+v", back)
	}
	// Outra instância não vê nem mexe na conversa.
	if _, _, ok := st.SessionIn(res.SessionID, idB); ok {
		t.Fatal("SessionIn de outra instância")
	}
	if err := call(t, b, "session.setMemory", map[string]any{"session": res.SessionID, "memory_from": []string{}}, nil, nil); err == nil {
		t.Fatal("outra instância mexeu na conversa")
	}
	// Um projeto ligado que é apagado deixa de contar.
	call(t, a, "project.delete", map[string]string{"project": gel.ID}, nil, nil)
	if got := st.MemoryLinks(nil, p); len(got) != 0 {
		t.Fatalf("ligação a projeto apagado: %v", got)
	}
}
