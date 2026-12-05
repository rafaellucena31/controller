package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	a, b := dialHub(t, h, "instancia-a-0001"), dialHub(t, h, "instancia-b-0002")

	var p1, p2, alheio Project
	call(t, a, "project.create", map[string]string{"name": "Origem"}, &p1, nil)
	call(t, a, "project.create", map[string]string{"name": "Destino"}, &p2, nil)
	call(t, b, "project.create", map[string]string{"name": "Alheio"}, &alheio, nil)
	var r TurnResult
	if err := call(t, a, "chat.send", ChatRequest{Project: p1.ID, Prompt: "olá"}, &r, nil); err != nil {
		t.Fatal(err)
	}

	// O registo do Claude Code está na pasta do projeto de origem, com o cwd dela,
	// e tem uma pasta auxiliar (subagentes).
	root := filepath.Join(home, ".claude", "projects")
	from := filepath.Join(root, encodeDir(p1.Dir))
	os.MkdirAll(filepath.Join(from, r.SessionID, "subagents"), 0o700)
	os.WriteFile(filepath.Join(from, r.SessionID, "subagents", "a.jsonl"), []byte("{}\n"), 0o600)
	line := func(typ, text string) string {
		b, _ := json.Marshal(map[string]any{"type": typ, "sessionId": r.SessionID, "cwd": p1.Dir, "message": map[string]any{"role": typ, "content": text}})
		return string(b) + "\n"
	}
	os.WriteFile(filepath.Join(from, r.SessionID+".jsonl"), []byte(line("user", "olá")+line("assistant", "eco: olá")), 0o600)

	// Não vai para um projeto de outra instância, nem outra instância a move.
	if err := call(t, a, "session.move", map[string]string{"session": r.SessionID, "project": alheio.ID}, nil, nil); err == nil {
		t.Fatal("mover para um projeto alheio devia falhar")
	}
	if err := call(t, b, "session.move", map[string]string{"session": r.SessionID, "project": alheio.ID}, nil, nil); err == nil {
		t.Fatal("outra instância não pode mover a conversa")
	}

	var out map[string]string
	if err := call(t, a, "session.move", map[string]string{"session": r.SessionID, "project": p2.ID}, &out, nil); err != nil {
		t.Fatal(err)
	}
	if out["project"] != p2.ID {
		t.Fatalf("resposta: %v", out)
	}
	if s, _ := st.Session(r.SessionID); s.Project != p2.ID {
		t.Fatalf("no índice continua em %s", s.Project)
	}
	var ss []Session
	call(t, a, "session.list", map[string]string{"project": p1.ID}, &ss, nil)
	if len(ss) != 0 {
		t.Fatalf("a origem ainda lista %d conversa(s)", len(ss))
	}

	// O registo mudou de pasta, com o mesmo id e o cwd do projeto novo.
	to := filepath.Join(root, encodeDir(p2.Dir))
	if _, err := os.Stat(filepath.Join(from, r.SessionID+".jsonl")); err == nil {
		t.Fatal("o registo devia ter saído da pasta antiga")
	}
	b2, err := os.ReadFile(filepath.Join(to, r.SessionID+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b2), strings.ReplaceAll(p1.Dir, `\`, `\\`)) || !strings.Contains(string(b2), r.SessionID) {
		t.Fatalf("registo movido: %s", b2)
	}
	if _, err := os.Stat(filepath.Join(to, r.SessionID, "subagents", "a.jsonl")); err != nil {
		t.Fatal("a pasta auxiliar devia ir junto")
	}
	var hist []Message
	if err := call(t, a, "session.history", map[string]string{"session": r.SessionID}, &hist, nil); err != nil || len(hist) != 2 {
		t.Fatalf("histórico depois de mover: %+v %v", hist, err)
	}

	// E continua no projeto novo.
	var r2 TurnResult
	if err := call(t, a, "chat.send", ChatRequest{Project: p2.ID, Session: r.SessionID, Prompt: "outra"}, &r2, nil); err != nil {
		t.Fatal(err)
	}
}

func TestMoveSessionBusyOrRemote(t *testing.T) {
	h, lc, st, s := liveHub(t)
	var p2 Project
	call(t, lc, "project.create", map[string]string{"name": "Outro"}, &p2, nil)

	h.mu.Lock()
	h.running[s.ID] = runningTurn{cancel: func() {}, instance: "", project: s.Project}
	h.mu.Unlock()
	err := call(t, lc, "session.move", map[string]string{"session": s.ID, "project": p2.ID}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "em curso") {
		t.Fatalf("com um pedido a correr devia recusar: %v", err)
	}
	h.mu.Lock()
	delete(h.running, s.ID)
	h.mu.Unlock()

	if err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	err = call(t, lc, "session.move", map[string]string{"session": s.ID, "project": p2.ID}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "controlo remoto") {
		t.Fatalf("com o controlo remoto ligado devia recusar: %v", err)
	}
	if x, _ := st.Session(s.ID); x.Project == p2.ID {
		t.Fatal("não devia ter mudado")
	}
}

func TestRenameProject(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	a, b := dialHub(t, h, "instancia-a-0001"), dialHub(t, h, "instancia-b-0002")
	var p, q Project
	call(t, a, "project.create", map[string]string{"name": "Antigo"}, &p, nil)
	call(t, a, "project.create", map[string]string{"name": "Outro"}, &q, nil)

	var out map[string]string
	if err := call(t, a, "project.rename", map[string]string{"project": p.ID, "name": "  Novo   nome "}, &out, nil); err != nil {
		t.Fatal(err)
	}
	if out["name"] != "Novo nome" {
		t.Fatalf("nome: %q", out["name"])
	}
	if x, _ := st.Project(p.ID, "instancia-a-0001"); x.Name != "Novo nome" || x.Dir != p.Dir {
		t.Fatalf("índice: %+v", x)
	}
	if err := call(t, a, "project.rename", map[string]string{"project": p.ID, "name": "outro"}, nil, nil); err == nil {
		t.Fatal("um nome repetido (sem olhar a maiúsculas) devia ser recusado")
	}
	if err := call(t, a, "project.rename", map[string]string{"project": p.ID, "name": "  "}, nil, nil); err == nil {
		t.Fatal("um nome vazio devia ser recusado")
	}
	if err := call(t, b, "project.rename", map[string]string{"project": p.ID, "name": "X"}, nil, nil); err == nil {
		t.Fatal("outra instância não pode renomear")
	}
	// Mudar só as maiúsculas do próprio nome é permitido.
	if err := call(t, a, "project.rename", map[string]string{"project": p.ID, "name": "NOVO NOME"}, &out, nil); err != nil || out["name"] != "NOVO NOME" {
		t.Fatalf("maiúsculas: %v %v", out, err)
	}
}
