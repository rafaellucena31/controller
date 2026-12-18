package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"app/internal/memory"
)

var sourceA = memory.ConnectorSource{ID: "c1", Alias: "als", Project: "gel"}
var sourceB = memory.ConnectorSource{ID: "c2", Alias: "dois", Project: "empresa"}

func markForTest(t *testing.T, h *Hub, session string, sources ...memory.ConnectorSource) {
	t.Helper()
	if err := h.markConnector(memInstA, session, sources); err != nil {
		t.Fatal(err)
	}
}

func checkMark(t *testing.T, mem *memory.Store, id string, sources ...memory.ConnectorSource) {
	t.Helper()
	m := mem.ConnectorMark(memInstA, id)
	if m.Unknown || !slices.Equal(m.Sources, sources) || m.Marked() != (len(sources) > 0) {
		t.Errorf("%s: %+v, queria %v", id, m, sources)
	}
}

func TestConnectorMarkHub(t *testing.T) {
	f := newMemFixture(t)
	markForTest(t, f.h, "s-gel", sourceA)
	mem, err := memory.Open(f.mem.Root())
	if err != nil {
		t.Fatal(err)
	}
	checkMark(t, mem, "s-gel", sourceA)
	if err := os.Remove(filepath.Join(mem.Root(), "tmp")); err != nil {
		t.Fatal(err)
	}
	if err := f.h.markConnector(memInstA, "s-gel", []memory.ConnectorSource{sourceB}); err == nil {
		t.Fatal("autorizou a leitura sem gravar")
	}
	checkMark(t, mem, "s-gel", sourceA)
}

// Barreira: o segundo utilizador já chegou ao mesmo lock.
func waitConversationLock(t *testing.T, h *Hub, done <-chan error) {
	t.Helper()
	for {
		h.mu.Lock()
		l := h.conversations[conversationKey{memInstA, "s-gel"}]
		waiting := l != nil && l.users == 2
		h.mu.Unlock()
		if waiting {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("não esperou pelo fim da gravação: %v", err)
		default:
			runtime.Gosched()
		}
	}
}

func TestConnectorMarkLock(t *testing.T) {
	f := newMemFixture(t)
	h := f.h
	done := make(chan error, 1)
	stop := errors.New("fim da gravação")
	err := h.withConnectorMark(memInstA, "s-gel", func(m memory.ConnectorMark) error {
		if m.Marked() {
			t.Fatal("já marcada")
		}
		// Outra conversa ou outra instância não espera pela gravação.
		markForTest(t, h, "s-quote", sourceA)
		if err := h.markConnector(memInstB, "s-gel", []memory.ConnectorSource{sourceA}); err != nil {
			t.Fatal(err)
		}
		go func() { done <- h.markConnector(memInstA, "s-gel", []memory.ConnectorSource{sourceB}) }()
		waitConversationLock(t, h, done)
		checkMark(t, f.mem, "s-gel")
		return stop
	})
	if err != stop {
		t.Fatalf("erro da gravação: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := h.withConnectorMark(memInstA, "s-gel", func(m memory.ConnectorMark) error {
		if !slices.Equal(m.Sources, []memory.ConnectorSource{sourceB}) {
			t.Errorf("não viu a marca: %+v", m)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func changeDuringExtraction(f *schedFixture, op string) error {
	var err error
	switch op {
	case "apagar conversa", "falha depois de apagar":
		_, err = f.h.sessionDelete(memInstA, []byte(`{"session":"s-gel"}`))
	case "apagar projeto":
		data, _ := json.Marshal(map[string]string{"project": f.gel.ID})
		_, err = f.h.projectDelete(memInstA, data)
	case "mover":
		data, _ := json.Marshal(map[string]string{"session": "s-gel", "project": f.quote.ID})
		_, err = f.h.sessionMove(memInstA, data)
	case "nova fonte":
		err = f.h.markConnector(memInstA, "s-gel", []memory.ConnectorSource{sourceB})
	}
	return err
}

func TestConnectorMarkChangesWait(t *testing.T) {
	for _, op := range []string{"apagar conversa", "apagar projeto", "mover"} {
		t.Run(op, func(t *testing.T) {
			f := newSchedFixture(t)
			markForTest(t, f.h, "s-gel", sourceA)
			done := make(chan error, 1)
			err := f.h.withConnectorMark(memInstA, "s-gel", func(memory.ConnectorMark) error {
				go func() { done <- changeDuringExtraction(f, op) }()
				waitConversationLock(t, f.h, done)
				if !f.h.sameProject(memInstA, "s-gel", f.gel.ID) {
					t.Error("alterou o índice durante a gravação")
				}
				checkMark(t, f.mem, "s-gel", sourceA)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

type forkBackend func(Turn) (TurnResult, error)

func (b forkBackend) Run(_ context.Context, turn Turn, _ func([]byte)) (TurnResult, error) {
	return b(turn)
}

func sendFork(f *memFixture) error {
	_, err := f.h.chat(context.Background(), nil, memInstA, ChatRequest{Project: f.gel.ID, Session: "s-gel", Prompt: "continua", Fork: true}, func([]byte) error { return nil })
	return err
}

func forkMemory(h *Hub) *memSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.running["s-gel"].run.mem.Load()
}

func TestConnectorMarkFork(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		inherit, read, fail, modelError bool
	}{
		{name: "sem marca"},
		{name: "herda", inherit: true},
		{name: "lê durante o fork", read: true},
		{name: "falha antes de indexar", inherit: true, read: true, fail: true},
		{name: "erro do modelo indexado", inherit: true, read: true, modelError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSchedFixture(t).memFixture
			var want []memory.ConnectorSource
			if tc.inherit {
				markForTest(t, f.h, "s-gel", sourceA)
				want = append(want, sourceA)
			}
			var provisional string
			failure := errors.New("falha do turno")
			f.h.cfg.Backend = forkBackend(func(tn Turn) (TurnResult, error) {
				provisional, _, _ = forkMemory(f.h).state()
				if !tn.Fork || !strings.HasPrefix(provisional, "fork-") {
					t.Errorf("provisório: %q", provisional)
				}
				checkMark(t, f.mem, provisional, want...)
				if tc.read {
					if err := f.h.markConnector(memInstA, provisional, []memory.ConnectorSource{sourceB}); err != nil {
						return TurnResult{}, err
					}
				}
				if tc.fail {
					return TurnResult{}, failure
				}
				return TurnResult{SessionID: "filha", IsError: tc.modelError}, nil
			})
			err := sendFork(f)
			if (tc.fail && !errors.Is(err, failure)) || (!tc.fail && err != nil) {
				t.Fatalf("turno: %v", err)
			}
			checkMark(t, f.mem, provisional)
			checkMark(t, f.mem, "s-gel", want...)
			if _, ok := f.st.Session("filha"); ok == tc.fail {
				t.Fatalf("índice: %v", ok)
			}
			if tc.fail {
				checkMark(t, f.mem, "filha")
				return
			}
			if tc.read {
				want = append(want, sourceB)
			}
			if _, err := f.h.sessionDelete(memInstA, []byte(`{"session":"s-gel"}`)); err != nil {
				t.Fatal(err)
			}
			checkMark(t, f.mem, "s-gel")
			checkMark(t, f.mem, "filha", want...)
		})
	}
}

// Simula uma chamada recebida pelo MCP que só termina depois do modelo.
// A conversa não pode estar no índice quando a memória fecha a admissão.
func finishPending(t *testing.T, f *memFixture, m *memSession, real string) {
	t.Helper()
	for {
		_, _, closed := m.state()
		if closed {
			break
		}
		runtime.Gosched()
	}
	if _, ok := f.st.Session(real); ok {
		t.Error("indexou antes do fecho da memória")
	}
	if _, bad := m.call(context.Background(), "memory_list", nil); !bad {
		t.Error("admitiu chamada nova")
	}
	id, _, _ := m.state()
	markForTest(t, f.h, id, sourceB)
}

func TestConnectorMarkPendingFork(t *testing.T) {
	f := newSchedFixture(t).memFixture
	admitted := make(chan *memSession, 1)
	var ctx context.Context
	f.h.cfg.Backend = backendFunc(func(tn Turn) TurnResult {
		m := forkMemory(f.h)
		ctx = m.pin(context.Background())
		admitted <- m
		return TurnResult{SessionID: "filha"}
	})
	done := make(chan error, 1)
	go func() { done <- sendFork(f) }()
	var m *memSession
	select {
	case m = <-admitted:
	case err := <-done:
		t.Fatalf("turno: %v", err)
	}
	finishPending(t, f, m, "filha")
	if text, bad := m.call(ctx, "memory_list", nil); bad {
		t.Errorf("recusou chamada já admitida: %s", text)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	checkMark(t, f.mem, "filha", sourceB)
}

func TestConnectorMarkFallback(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		f := newSchedFixture(t).memFixture
		markForTest(t, f.h, "s-gel", sourceA)
		key, _ := memory.InstanceKey(memInstA)
		path := filepath.Join(f.mem.Root(), "instances", key, "connector", "filha")
		// Um diretório no lugar do ficheiro impede a gravação completa.
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		f.h.cfg.Backend = forkBackend(func(tn Turn) (TurnResult, error) {
			if blocked {
				if err := os.Remove(filepath.Join(f.mem.Root(), "tmp")); err != nil {
					return TurnResult{}, err
				}
			}
			return TurnResult{SessionID: "filha"}, nil
		})
		err := sendFork(f)
		_, indexed := f.st.Session("filha")
		if (err != nil) != blocked || indexed == blocked {
			t.Fatalf("sem recurso=%v, índice=%v, erro=%v", blocked, indexed, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if !blocked {
			mem, err := memory.Open(f.mem.Root())
			if err != nil || !mem.ConnectorMark(memInstA, "filha").Unknown {
				t.Fatalf("sem indicador durável: %v", err)
			}
		}
	}
}

func TestConnectorMarkRestart(t *testing.T) {
	f := newMemFixture(t)
	markForTest(t, f.h, "s-gel", sourceA)
	markForTest(t, f.h, "fork-com-indice", sourceB)
	markForTest(t, f.h, "fork-so-alias", sourceA)
	markForTest(t, f.h, "fork-interrompido", sourceA)
	markForTest(t, f.h, "apagada", sourceA)
	for id, real := range map[string]string{"fork-com-indice": "s-gel", "fork-so-alias": "s-quote"} {
		if err := f.mem.AliasSession(memInstA, id, real); err != nil {
			t.Fatal(err)
		}
	}
	// Queda depois de gravar a marca definitiva e antes de TouchSession.
	markForTest(t, f.h, "fork-queda", sourceA)
	if err := f.h.finishFork(memInstA, "fork-queda", "sem-indice"); err != nil {
		t.Fatal(err)
	}
	checkMark(t, f.mem, "sem-indice", sourceA)
	if err := f.h.markConnector("sem-projetos", "s-gel", []memory.ConnectorSource{sourceB}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		st, err := OpenStore(f.st.dir)
		if err != nil {
			t.Fatal(err)
		}
		mem, err := memory.Open(f.mem.Root())
		if err != nil {
			t.Fatal(err)
		}
		New(Config{Store: st, Memory: mem})
		checkMark(t, mem, "s-gel", sourceA, sourceB)
		checkMark(t, mem, "s-quote", sourceA)
		for _, id := range []string{"fork-com-indice", "fork-so-alias", "fork-interrompido", "apagada", "fork-queda", "sem-indice"} {
			checkMark(t, mem, id)
		}
		if mem.ConnectorMark("sem-projetos", "s-gel").Marked() {
			t.Fatal("marca de instância sem projetos")
		}
	}
}

func TestConnectorMarkRestartRetry(t *testing.T) {
	f := newMemFixture(t)
	markForTest(t, f.h, "fork-pendente", sourceA)
	if err := f.mem.AliasSession(memInstA, "fork-pendente", "s-gel"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.mem.Root(), "tmp")); err != nil {
		t.Fatal(err)
	}
	New(Config{Store: f.st, Memory: f.mem})
	if !f.mem.ConnectorMark(memInstA, "s-gel").Unknown {
		t.Fatal("a recuperação falhou e a conversa ficou desprotegida")
	}
	checkMark(t, f.mem, "fork-pendente", sourceA)
	checkMark(t, f.mem, "s-quote")
	mem, err := memory.Open(f.mem.Root())
	if err != nil {
		t.Fatal(err)
	}
	New(Config{Store: f.st, Memory: mem})
	checkMark(t, mem, "s-gel", sourceA)
	checkMark(t, mem, "fork-pendente")
}

func TestConnectorMarkCodex(t *testing.T) {
	f := newSchedFixture(t).memFixture
	h := f.h
	rec := filepath.Join(t.TempDir(), "codex.json")
	t.Setenv(envFakeCodex, rec)
	h.cfg.Codex = &CodexCLI{Bin: os.Args[0]}
	// A primeira emissão tem de chegar ao teste antes do processo arrancar.
	h.mcpOnce.Do(func() { h.mcp, h.mcpErr = newMCPServer(t.Logf) })
	if h.mcpErr != nil {
		t.Fatal(h.mcpErr)
	}
	defer h.mcp.ln.Close()
	h.mcp.mu.Lock()
	var id string
	var ctx context.Context
	admitted := make(chan *memSession, 1)
	done := make(chan error, 1)
	go func() {
		_, err := h.chat(context.Background(), nil, memInstA, ChatRequest{Project: f.gel.ID, Engine: EngineCodex, Prompt: "ola"}, func(ev []byte) error {
			if id == "" {
				var first struct {
					Session string `json:"session_id"`
				}
				json.Unmarshal(ev, &first)
				id = first.Session
				h.mcp.mu.Unlock()
			} else if ctx == nil {
				// Com o CLI a emitir, a sessão que ele recebeu ainda está registada.
				var got struct{ MemToken string }
				b, _ := os.ReadFile(rec)
				json.Unmarshal(b, &got)
				if s := h.mcp.lookup(got.MemToken); s != nil && s.mem != nil {
					ctx = s.mem.pin(context.Background())
					admitted <- s.mem
				}
			}
			return nil
		})
		done <- err
	}()
	var m *memSession
	select {
	case m = <-admitted:
	case err := <-done:
		t.Fatalf("sem memória do Codex: %v", err)
	}
	if session, _, _ := m.state(); session != id || id == "" || strings.HasPrefix(id, "fork-") {
		t.Errorf("memória %q, evento %q", session, id)
	}
	finishPending(t, f, m, id)
	if text, bad := m.call(ctx, "memory_list", nil); bad {
		t.Errorf("%s", text)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s, ok := f.st.Session(id); !ok || s.Engine != EngineCodex || s.Thread == id {
		t.Fatalf("índice: %+v", s)
	}
	checkMark(t, f.mem, id, sourceB)
	// Retomar usa o mesmo id, mesmo que o modelo devolva um erro.
	if _, err := h.chat(context.Background(), nil, memInstA, ChatRequest{Project: f.gel.ID, Session: id, Prompt: "FALHA"}, func([]byte) error { return nil }); err == nil {
		t.Fatal("o Codex de teste devia ter falhado")
	}
	checkMark(t, f.mem, id, sourceB)
	if _, err := h.chat(context.Background(), nil, memInstA, ChatRequest{Project: f.gel.ID, Session: id, Prompt: "fork", Fork: true}, nil); err == nil {
		t.Fatal("o Codex não permite forks")
	}
	data, _ := json.Marshal(map[string]string{"session": id})
	if _, err := h.sessionDelete(memInstA, data); err != nil {
		t.Fatal(err)
	}
	checkMark(t, f.mem, id)
}

func TestConnectorMarkExtraction(t *testing.T) {
	for _, op := range []string{"apagar conversa", "apagar projeto", "mover", "nova fonte", "falha depois de apagar"} {
		t.Run(op, func(t *testing.T) {
			f := newSchedFixture(t)
			markForTest(t, f.h, "s-gel", sourceA)
			markForTest(t, f.h, "s-quote", sourceB)
			if err := f.st.TouchSession("outra", f.gel.ID, "x"); err != nil {
				t.Fatal(err)
			}
			markForTest(t, f.h, "outra", sourceA)
			writeTranscript(t, f.home, f.gel.Dir, "s-gel", "uma frase longa para citar", "ok", "ola", "sim")
			f.h.extract.run = f.h.readChunk
			called := false
			f.h.cfg.Backend = backendFunc(func(tn Turn) TurnResult {
				called = true
				if err := changeDuringExtraction(f, op); err != nil {
					t.Errorf("operação: %v", err)
				}
				if op == "falha depois de apagar" {
					return TurnResult{Text: "inválido"}
				}
				return TurnResult{Text: `{"summary":"novo","candidates":[{"name":"sql","description":"d","type":"project","body":"b","quote":"uma frase longa para citar","confidence":"high"}]}`}
			})
			f.tick()
			if !called {
				t.Fatal("não extraiu")
			}
			if _, ok, err := f.mem.SessionState(memInstA, "s-gel"); err != nil || ok {
				t.Fatalf("ressuscitou o cursor: %v", err)
			}
			if j, err := f.mem.Journal(memInstA, memory.Filter{Session: "s-gel"}); err != nil || len(j) != 0 {
				t.Fatalf("gravou depois: %+v %v", j, err)
			}
			if ps, err := f.mem.Proposals(memInstA, memory.Pending); err != nil || len(ps) != 0 {
				t.Fatalf("propôs depois: %+v %v", ps, err)
			}
			checkMark(t, f.mem, "s-quote", sourceB)
			if op == "nova fonte" {
				checkMark(t, f.mem, "s-gel", sourceA, sourceB)
			} else if op == "mover" {
				checkMark(t, f.mem, "s-gel", sourceA)
			} else {
				checkMark(t, f.mem, "s-gel")
			}
			if op == "apagar projeto" {
				checkMark(t, f.mem, "outra")
			} else {
				checkMark(t, f.mem, "outra", sourceA)
			}
		})
	}
}
