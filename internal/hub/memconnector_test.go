package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"app/internal/memory"
)

const sourcesAB = "c1/als/gel, c2/dois/empresa"

func connectorArgs(name, version string) map[string]any {
	return map[string]any{"name": name, "description": "d", "type": "project", "body": "novo", "version": version}
}

func connectorProposals(t *testing.T, f *memFixture, count int) []memory.Proposal {
	t.Helper()
	ps, err := f.mem.Proposals(memInstA, memory.Pending)
	if err != nil || len(ps) != count {
		t.Fatalf("propostas: %+v %v", ps, err)
	}
	for _, p := range ps {
		if !slices.Contains(p.Flags, memory.FlagConnector) || p.Origin.Sources == "" {
			t.Fatalf("sem proveniência: %+v", p)
		}
	}
	return ps
}

func TestConnectorReviewTools(t *testing.T) {
	for _, scope := range []string{"projeto", "empresa"} {
		t.Run(scope, func(t *testing.T) {
			f := newMemFixture(t)
			m := f.session(t, roleMain)
			lc := dialHub(t, f.h, memInstA)
			sc := memory.ProjectScope(f.gel.ID)
			if scope == "empresa" {
				sc = memory.Company()
			}
			markForTest(t, f.h, "s-gel", sourceA, sourceB)
			var version string
			for _, action := range []string{"create", "update", "delete"} {
				tool := "memory_write"
				if action == "delete" {
					tool = "memory_delete"
				}
				a := connectorArgs("nota", version)
				a["scope"] = scope
				a["body"] = action
				text, bad := callMem(t, m, tool, a)
				if bad || !strings.Contains(text, "this conversation read external memory") || !strings.Contains(text, "Por rever") {
					t.Fatal(text)
				}
				var ps []memory.Proposal
				if err := call(t, lc, "memory.review.list", map[string]string{"status": "pending"}, &ps, nil); err != nil || len(ps) != 1 {
					t.Fatalf("lista: %+v %v", ps, err)
				}
				p := ps[0]
				if p.Scope != sc || p.Action != action || p.Base != version || p.Origin.Sources != sourcesAB || p.Origin.Session != "s-gel" || !slices.Equal(p.Flags, []string{"connector"}) || !strings.Contains(text, p.ID) {
					t.Fatalf("%s: %+v", action, p)
				}
				var batch struct {
					Accepted int
					Failed   map[string]string
				}
				if err := call(t, lc, "memory.review.acceptAll", nil, &batch, nil); err != nil || batch.Accepted != 0 || len(batch.Failed) != 0 {
					t.Fatalf("lote: %+v %v", batch, err)
				}
				cur, err := f.mem.Read(memInstA, sc, "nota")
				if version == "" && !errors.Is(err, memory.ErrNotFound) || version != "" && (err != nil || cur.Version != version) {
					t.Fatalf("alterada sem aprovação: %+v %v", cur, err)
				}
				var done memory.Proposal
				if err := call(t, lc, "memory.review.accept", map[string]string{"id": p.ID}, &done, nil); err != nil || done.Status != memory.Accepted || done.Origin != p.Origin {
					t.Fatalf("aceitar: %+v %v", done, err)
				}
				for _, filter := range []map[string]any{{"project": sc.Project, "name": "nota"}, {"since": time.Now().Add(-time.Hour)}} {
					var j []memory.Entry
					if err := call(t, lc, "memory.journal", filter, &j, nil); err != nil || len(j) == 0 || j[0].Action != action || j[0].Origin != p.Origin || !slices.Equal(j[0].Flags, []string{"connector"}) {
						t.Fatalf("diário: %+v %v", j, err)
					}
				}
				version = done.Result
				if action == "delete" {
					if _, err := f.mem.Read(memInstA, sc, "nota"); !errors.Is(err, memory.ErrNotFound) {
						t.Fatalf("não apagou: %v", err)
					}
				} else if out, bad := callMem(t, m, "memory_read", a); bad || version == "" || !strings.Contains(out, "external memory sources: "+sourcesAB) || !strings.HasSuffix(strings.TrimSpace(out), action) {
					t.Fatal(out)
				}
			}
		})
	}
}

func TestConnectorReviewUnmarked(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	sc := memory.ProjectScope(f.gel.ID)
	var version string
	for _, body := range []string{"criar", "alterar"} {
		a := connectorArgs("direta", version)
		a["body"] = body
		text, bad := callMem(t, m, "memory_write", a)
		n, err := f.mem.Read(memInstA, sc, "direta")
		if bad || err != nil || n.Body != body || text != "saved in the project memory: direta (version "+n.Version+")" {
			t.Fatalf("%s: %+v %v", text, n, err)
		}
		version = n.Version
	}
	if text, bad := callMem(t, m, "memory_delete", connectorArgs("direta", version)); bad || text != "deleted (the user can restore it from the memory panel)" {
		t.Fatal(text)
	}
	entries, err := f.h.memJournal(memInstA, []byte("{}"))
	if err != nil || strings.Contains(string(entries), "sources") || strings.Contains(string(entries), "flags") {
		t.Fatalf("%s %v", entries, err)
	}
	a := connectorArgs("geral", "")
	a["scope"] = "empresa"
	text, bad := callMem(t, m, "memory_write", a)
	ps, err := f.mem.Proposals(memInstA, memory.Pending)
	if bad || err != nil || len(ps) != 1 || ps[0].Origin.Sources != "" || len(ps[0].Flags) > 0 || text != fmt.Sprintf("proposed for the company memory (proposal %s): it only takes effect after the user approves it in \"Por rever\". Tell the user.", ps[0].ID) {
		t.Fatalf("%s: %+v %v", text, ps, err)
	}
}

func TestConnectorReviewUnknown(t *testing.T) {
	f := newMemFixture(t)
	if err := f.mem.MarkConnectorUnknown(memInstA, "s-gel"); err != nil {
		t.Fatal(err)
	}
	m := f.session(t, roleMain)
	for i, want := range []string{"fonte desconhecida", "c1/als/gel, fonte desconhecida"} {
		if i == 1 {
			markForTest(t, f.h, "s-gel", sourceA)
		}
		if text, bad := callMem(t, m, "memory_write", connectorArgs("incerta", "")); bad {
			t.Fatal(text)
		}
		ps := connectorProposals(t, f, i+1)
		if !slices.ContainsFunc(ps, func(p memory.Proposal) bool { return p.Origin.Sources == want }) {
			t.Fatalf("%+v", ps)
		}
	}
}

func TestConnectorReviewRemoteGuest(t *testing.T) {
	f := newMemFixture(t)
	f.h.cfg.Backend = fakeCLI(t)
	defer f.h.StopRemote()
	lv, err := f.h.startLive(nil, "", "", f.gel, "s-gel", "teste", RemoteConf{})
	if err != nil {
		t.Fatal(err)
	}
	m := lv.tools.mem
	m.taint(guestMark{by: "Ana"}, "")
	ctx := m.pin(context.Background())
	m.endTurn()
	markForTest(t, f.h, "s-gel", sourceA)
	raw, _ := json.Marshal(connectorArgs("convidado", ""))
	if text, bad := m.call(ctx, "memory_write", raw); bad {
		t.Fatal(text)
	}
	if text, bad := callMem(t, m, "memory_write", connectorArgs("dono", "")); bad {
		t.Fatal(text)
	}
	for _, p := range connectorProposals(t, f, 2) {
		guest := p.Note.Name == "convidado"
		if slices.Contains(p.Flags, memory.FlagGuest) != guest || (p.Origin.By == "Ana") != guest || p.Origin.Sources != "c1/als/gel" {
			t.Fatalf("%+v", p)
		}
	}
	for _, role := range []string{memRole(ChatRequest{Memory: MemoryRead}, ""), roleAgent} {
		m.setRole(role)
		if text, bad := callMem(t, m, "memory_write", connectorArgs("proibida", "")); !bad || !strings.Contains(text, "read-only") {
			t.Fatal(text)
		}
	}
	connectorProposals(t, f, 2)
}

func TestConnectorReviewTrash(t *testing.T) {
	f := newMemFixture(t)
	lc := dialHub(t, f.h, memInstA)
	sc := memory.ProjectScope(f.gel.ID)
	m := f.session(t, roleMain)
	markForTest(t, f.h, "s-gel", sourceA)
	if text, bad := callMem(t, m, "memory_write", connectorArgs("nota", "")); bad {
		t.Fatal(text)
	}
	saved, err := f.mem.Accept(memInstA, connectorProposals(t, f, 1)[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	markForTest(t, f.h, "s-gel", sourceB)
	if text, bad := callMem(t, m, "memory_delete", connectorArgs("nota", saved.Result)); bad {
		t.Fatal(text)
	}
	if _, err := f.mem.Accept(memInstA, connectorProposals(t, f, 1)[0].ID); err != nil {
		t.Fatal(err)
	}
	var trash []memory.Entry
	if err := call(t, lc, "memory.trash", nil, &trash, nil); err != nil || len(trash) != 1 || trash[0].PrevSources != "c1/als/gel" || trash[0].Origin.Sources != sourcesAB {
		t.Fatalf("%+v %v", trash, err)
	}
	if err := call(t, lc, "memory.restore", map[string]string{"id": trash[0].ID, "name": "recuperada"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	j, err := f.mem.Journal(memInstA, memory.Filter{Scope: &sc, Name: "recuperada"})
	if err != nil || len(j) != 1 || j[0].Origin != (memory.Origin{Author: "user", Sources: "c1/als/gel"}) || j[0].Action != memory.ActRestore {
		t.Fatalf("%+v %v", j, err)
	}
}

func TestConnectorReviewCodex(t *testing.T) {
	f := newSchedFixture(t)
	rec := filepath.Join(t.TempDir(), "codex.json")
	t.Setenv(envFakeCodex, rec)
	f.h.cfg.Codex = &CodexCLI{Bin: os.Args[0]}
	if err := f.h.ensureMCP(); err != nil {
		t.Fatal(err)
	}
	defer f.h.mcp.ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.h.chat(ctx, nil, memInstA, ChatRequest{Project: f.gel.ID, Engine: EngineCodex, Prompt: "ESPERA"}, func([]byte) error { return nil })
		done <- err
	}()
	// O Codex falso espera pelo cancelamento. Usar o servidor que recebeu.
	var got struct{ MemToken string }
	for got.MemToken == "" {
		select {
		case err := <-done:
			t.Fatalf("o Codex terminou antes da chamada: %v", err)
		case <-time.After(10 * time.Millisecond):
			b, _ := os.ReadFile(rec)
			json.Unmarshal(b, &got)
		}
	}
	s := f.h.mcp.lookup(got.MemToken)
	if s == nil || s.mem == nil {
		t.Fatal("sem memória do Codex")
	}
	id, _, _ := s.mem.state()
	markForTest(t, f.h, id, sourceA)
	text, bad := callMem(t, s.mem, "memory_write", connectorArgs("codex", ""))
	cancel()
	<-done
	if bad {
		t.Fatal(text)
	}
	p := connectorProposals(t, f.memFixture, 1)[0]
	if p.Origin.Author != "codex" || p.Origin.Session != id || p.Origin.Sources != "c1/als/gel" {
		t.Fatalf("%+v", p)
	}
}

func TestConnectorReviewForkRestart(t *testing.T) {
	f := newSchedFixture(t).memFixture
	markForTest(t, f.h, "s-gel", sourceA)
	f.h.cfg.Backend = backendFunc(func(Turn) TurnResult {
		if text, bad := callMem(t, forkMemory(f.h), "memory_write", connectorArgs("primeiro", "")); bad {
			t.Error(text)
		}
		return TurnResult{SessionID: "filha"}
	})
	if err := sendFork(f); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(f.st.dir)
	if err != nil {
		t.Fatal(err)
	}
	mem, err := memory.Open(f.mem.Root())
	if err != nil {
		t.Fatal(err)
	}
	h := New(Config{Store: st, Memory: mem})
	m := h.newMemSession(f.gel, "filha", EngineClaude, roleMain, nil)
	if text, bad := callMem(t, m, "memory_write", connectorArgs("seguinte", "")); bad {
		t.Fatal(text)
	}
	ps, err := mem.Proposals(memInstA, memory.Pending)
	if err != nil || len(ps) != 2 {
		t.Fatalf("%+v %v", ps, err)
	}
	for _, p := range ps {
		if p.Origin.Sources != "c1/als/gel" || !slices.Contains(p.Flags, memory.FlagConnector) {
			t.Fatalf("%+v", p)
		}
		if _, err := mem.Accept(memInstA, p.ID); err != nil {
			t.Fatal(err)
		}
	}
	j, err := mem.Journal(memInstA, memory.Filter{Session: "filha"})
	if err != nil || len(j) != 2 {
		t.Fatalf("alias: %+v %v", j, err)
	}
}

func TestConnectorReviewExtraction(t *testing.T) {
	f := newSchedFixture(t)
	markForTest(t, f.h, "s-gel", sourceA)
	f.h.cfg.Backend = backendFunc(func(Turn) TurnResult {
		return TurnResult{Text: `{"summary":"novo","candidates":[{"name":"sql","description":"d","type":"project","body":"b","quote":"uma frase longa para citar","confidence":"high"}]}`}
	})
	job := extractJob{Inst: memInstA, Project: f.gel, Session: Session{ID: "s-gel"}, Msgs: []Message{{Role: "user", Text: "uma frase longa para citar"}}, To: 1}
	if err := f.h.readChunk(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	p := connectorProposals(t, f.memFixture, 1)[0]
	if !slices.Equal(p.Flags, []string{"connector"}) || p.Origin.Sources != "c1/als/gel" || p.Origin.Author != AuthorExtract {
		t.Fatalf("%+v", p)
	}
	if st, ok, err := f.mem.SessionState(memInstA, "s-gel"); err != nil || !ok || st.Summary != "novo" {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), "sql"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("gravou: %v", err)
	}
}

func TestConnectorReviewCorrection(t *testing.T) {
	for _, action := range []string{"update", "delete", "none"} {
		t.Run(action, func(t *testing.T) {
			f := newSchedFixture(t)
			sc := memory.ProjectScope(f.gel.ID)
			req := map[string]any{"project": f.gel.ID, "name": "docs", "instruction": "corrige"}
			origin := memory.Origin{Author: "claude", Session: "s-gel"}
			if action == "delete" {
				req["session"] = "s-gel"
				origin = memUser
			}
			n, err := f.mem.Create(memInstA, sc, memory.Note{Name: "docs", Type: "project", Description: "d", Body: "antiga"}, origin)
			if err != nil {
				t.Fatal(err)
			}
			markForTest(t, f.h, "s-gel", sourceA)
			f.h.cfg.Backend = backendFunc(func(Turn) TurnResult {
				// O lock não pode ficar tomado durante a chamada ao modelo.
				markForTest(t, f.h, "s-gel", sourceB)
				return TurnResult{Text: fmt.Sprintf(`{"action":%q,"description":"d","body":"corrigida","reason":"motivo"}`, action)}
			})
			lc := dialHub(t, f.h, memInstA)
			var c Correction
			if err := call(t, lc, "memory.correct", req, &c, nil); err != nil || c.Action != "none" {
				t.Fatalf("%+v %v", c, err)
			}
			if cur, err := f.mem.Read(memInstA, sc, "docs"); err != nil || cur != n {
				t.Fatalf("%+v %v", cur, err)
			}
			if action == "none" {
				connectorProposals(t, f.memFixture, 0)
				return
			}
			p := connectorProposals(t, f.memFixture, 1)[0]
			if c.Proposal != p.ID || p.Action != action || p.Note.Name != "docs" || p.Base != n.Version || p.Origin.Session != "s-gel" || p.Origin.Sources != sourcesAB || p.Reason != "motivo" || action == "update" && p.Note.Body != "corrigida" {
				t.Fatalf("%+v %+v", c, p)
			}
		})
	}
}

func TestConnectorReviewMixedBatch(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	a := connectorArgs("empresa", "")
	a["scope"] = "empresa"
	if text, bad := callMem(t, m, "memory_write", a); bad {
		t.Fatal(text)
	}
	sc := memory.ProjectScope(f.gel.ID)
	n, err := f.mem.Create(memInstA, sc, memory.Note{Name: "nota", Description: "d", Type: "project", Body: "antigo"}, memUser)
	if err != nil {
		t.Fatal(err)
	}
	markForTest(t, f.h, "s-gel", sourceB)
	if text, bad := callMem(t, m, "memory_write", connectorArgs("nota", n.Version)); bad {
		t.Fatal(text)
	}
	acc, fail, err := f.mem.AcceptAll(memInstA)
	if err != nil || len(acc) != 1 || acc[0].Note.Name != "empresa" || len(fail) != 0 {
		t.Fatalf("%+v %v %v", acc, fail, err)
	}
	p := connectorProposals(t, f, 1)[0]
	n.Body = "mudou entretanto"
	if _, err := f.mem.Update(memInstA, sc, n, n.Version, memUser); err != nil {
		t.Fatal(err)
	}
	if _, err := f.mem.Accept(memInstA, p.ID); !errors.Is(err, memory.ErrConflict) {
		t.Fatalf("conflito: %v", err)
	}
	connectorProposals(t, f, 1)
}

func TestConnectorReviewSourceText(t *testing.T) {
	mark := memory.ConnectorMark{Unknown: true}
	for i := range 11 {
		mark.Sources = append(mark.Sources, memory.ConnectorSource{ID: fmt.Sprint(i), Alias: "a,b", Project: "p/q"})
	}
	parts := strings.Split(mark.SourceText(), ", ")
	if len(parts) != 11 || parts[0] != "0/a%2Cb/p%2Fq" || parts[9] != "9/a%2Cb/p%2Fq" || parts[10] != "fonte desconhecida" {
		t.Fatalf("%q", parts)
	}
}
