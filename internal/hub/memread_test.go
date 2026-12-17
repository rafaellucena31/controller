package hub

import (
	"context"
	"strings"
	"testing"

	"github.com/rafaellucena31/controller/internal/memory"
)

func TestParseExtraction(t *testing.T) {
	ex, err := parseExtraction("Aqui vai:\n```json\n" + `{"summary": "  falámos da .119  ",
 "candidates": [
  {"scope": "projeto", "name": "docs-119", "description": "onde está a documentação\nda .119", "type": "Reference", "body": "Em C:\\docs.", "quote": "está em C:\\docs", "confidence": "HIGH", "reason": "útil"},
  {"scope": "company", "action": "update", "name": "vpn", "description": "` + strings.Repeat("v", 200) + `", "type": "project", "body": "x", "base": "abc", "confidence": "talvez"}
 ]}` + "\n```")
	if err != nil {
		t.Fatal(err)
	}
	if ex.Summary != "falámos da .119" || len(ex.Candidates) != 2 {
		t.Fatalf("%+v", ex)
	}
	a, b := ex.Candidates[0], ex.Candidates[1]
	if a.Scope != "project" || a.Action != memory.ActCreate || a.Type != "reference" || a.Confidence != "high" || a.Description != "onde está a documentação da .119" {
		t.Fatalf("a: %+v", a)
	}
	if b.Scope != "company" || b.Action != memory.ActUpdate || b.Confidence != "low" || len([]rune(b.Description)) != memory.MaxDescription {
		t.Fatalf("b: %+v", b)
	}
	// Sem nada que guardar.
	if ex, err := parseExtraction(`{"summary": "nada", "candidates": []}`); err != nil || len(ex.Candidates) != 0 {
		t.Fatalf("%+v %v", ex, err)
	}
	// Resumo longo: cortado.
	if ex, _ := parseExtraction(`{"summary": "` + strings.Repeat("é", 3000) + `"}`); len(ex.Summary) > extractSummary {
		t.Fatalf("resumo com %d bytes", len(ex.Summary))
	}
	// Erros: o cursor não avança.
	for _, bad := range []string{
		"não sei",
		`{"summary": "x", "candidates": [`,
		`{"candidates": [{"name": "Nome Mau", "description": "d", "type": "project", "body": "b"}]}`,
		`{"candidates": [{"name": "n", "description": "d", "type": "outro", "body": "b"}]}`,
		`{"candidates": [{"scope": "ligado", "name": "n", "description": "d", "type": "project", "body": "b"}]}`,
		`{"candidates": [{"action": "delete", "name": "n", "description": "d", "type": "project", "body": "b"}]}`,
	} {
		if _, err := parseExtraction(bad); err == nil {
			t.Errorf("aceitou %q", bad)
		}
	}
}

func TestReadChunk(t *testing.T) {
	f := newSchedFixture(t)
	f.h.extract.run = f.h.readChunk
	sc := memory.ProjectScope(f.gel.ID)
	old, _ := f.mem.Create(memInstA, sc, memory.Note{Name: "build", Description: "como se faz o build", Type: "project", Body: "msbuild"}, memUser)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "onde fica a documentação?", "Fica em C:\\\\docs\\\\gel.", "e o build passou a ser com o script novo", "Certo.")

	var turns []Turn
	answer := `{"summary": "Falou-se da documentação e do build.", "candidates": [
	 {"name": "docs-gel", "description": "onde está a documentação do GEL", "type": "reference", "body": "Em C:\\docs\\gel.", "quote": "Fica em C:\\docs\\gel.", "confidence": "high", "reason": "pergunta recorrente"},
	 {"name": "build", "description": "como se faz o build", "type": "project", "body": "scripts\\build.ps1", "quote": "e o build passou a ser com o script novo", "confidence": "medium", "reason": "mudou"},
	 {"scope": "company", "name": "vpn", "description": "acesso à VPN", "type": "reference", "body": "password: hunter2hunter2", "quote": "x", "confidence": "low", "reason": "r"}
	]}`
	f.h.cfg.Backend = emitBackend{
		events: []string{`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"seven_day":{"utilization":0.5}}}}`},
		result: func(tn Turn) TurnResult { turns = append(turns, tn); return TurnResult{Text: answer} },
	}
	c, _ := f.mem.ExtractConfig(memInstA)
	c.ClaudeModel, c.ClaudeEffort = "opus", "low"
	f.mem.SetExtractConfig(memInstA, c)

	if _, ok := f.tick(); ok {
		t.Fatal("o leitor de teste não devia ter sido chamado")
	}
	if len(turns) != 1 {
		t.Fatalf("%d turnos", len(turns))
	}
	tn := turns[0]
	args := strings.Join(tn.ExtraArgs, " ")
	if tn.Model != "opus" || tn.Effort != "low" || tn.PermissionMode != "dontAsk" || strings.Contains(args, "memory_write") || !strings.Contains(args, "--strict-mcp-config") {
		t.Fatalf("turno: %+v", tn)
	}
	for _, want := range []string{"GelCore", "build do gel", `<message n="1" role="user">`, `<message n="4" role="assistant">`, "onde fica a documentação?", "- build — como se faz o build", "this is the start of the conversation"} {
		if !strings.Contains(tn.Prompt, want) {
			t.Errorf("o prompt não tem %q", want)
		}
	}
	// Tudo foi para «Por rever», coerente com a memória de agora.
	ps, _ := f.mem.Proposals(memInstA, memory.Pending)
	if len(ps) != 3 {
		t.Fatalf("%d propostas", len(ps))
	}
	byName := map[string]memory.Proposal{}
	for _, p := range ps {
		byName[p.Note.Name] = p
		if p.Origin.Author != AuthorExtract || p.Origin.Session != "s-gel" {
			t.Fatalf("origem: %+v", p.Origin)
		}
	}
	if p := byName["docs-gel"]; p.Action != memory.ActCreate || p.Scope != sc || p.Quote != `Fica em C:\docs\gel.` || p.Confidence != "high" || p.Reason != "pergunta recorrente" {
		t.Fatalf("docs-gel: %+v", p)
	}
	if p := byName["build"]; p.Action != memory.ActUpdate || p.Base != old.Version {
		t.Fatalf("build (nome ocupado vira alteração): %+v", p)
	}
	if p := byName["vpn"]; !p.Scope.IsCompany() || len(p.Flags) != 1 || p.Flags[0] != memory.FlagSecret {
		t.Fatalf("vpn: %+v", p)
	}
	// Nenhuma nota gravada sozinha (por agora).
	if notes, _ := f.mem.List(memInstA, sc); len(notes) != 1 {
		t.Fatalf("%d notas", len(notes))
	}
	// Estado: resumo, cursor no fim, sem falhas; o uso da conta foi visto.
	st, _, _ := f.mem.SessionState(memInstA, "s-gel")
	if st.Summary != "Falou-se da documentação e do build." || st.Cursor.Messages != 4 || st.Failures != 0 || st.LastRun.IsZero() {
		t.Fatalf("estado: %+v", st)
	}
	if a, ok := f.h.accounts.get(EngineClaude); !ok || a.Max() != 50 {
		t.Fatalf("conta: %+v", a)
	}

	// Mais duas mensagens: o bocado seguinte leva o resumo.
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "onde fica a documentação?", "Fica em C:\\\\docs\\\\gel.", "e o build passou a ser com o script novo", "Certo.", "mais", "ok")
	answer = "isto não é JSON"
	f.tick()
	if len(turns) != 2 || !strings.Contains(turns[1].Prompt, "Falou-se da documentação e do build.") || strings.Contains(turns[1].Prompt, `<message n="4"`) || !strings.Contains(turns[1].Prompt, `<message n="5"`) {
		t.Fatalf("segundo prompt: %s", turns[1].Prompt)
	}
	// Resposta ilegível: nada gravado, cursor onde estava, falha registada.
	st, _, _ = f.mem.SessionState(memInstA, "s-gel")
	if ps, _ := f.mem.Proposals(memInstA, memory.Pending); len(ps) != 3 || st.Cursor.Messages != 4 || st.Failures != 1 || !strings.Contains(st.LastError, "JSON") {
		t.Fatalf("falha: %d propostas, %+v", len(ps), st)
	}
}

// O leitor vê as notas dos projetos ligados à conversa, e mais nenhumas.
func TestReadChunkIndex(t *testing.T) {
	f := newSchedFixture(t)
	f.mem.Create(memInstA, memory.ProjectScope(f.quote.ID), memory.Note{Name: "do-quote", Description: "nota do QUOTE", Type: "project"}, memUser)
	f.mem.Create(memInstA, memory.ProjectScope(f.outro.ID), memory.Note{Name: "do-outro", Description: "nota do Outro", Type: "project"}, memUser)
	var prompt string
	f.h.cfg.Backend = backendFunc(func(tn Turn) TurnResult { prompt = tn.Prompt; return TurnResult{Text: `{"summary": "s"}`} })
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b")
	if err := f.h.readChunk(context.Background(), extractJob{Inst: memInstA, Project: f.gel, Session: Session{ID: "s-gel"}, Msgs: []Message{{"user", "a"}, {"assistant", "b"}}, To: 2}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "do-quote") || strings.Contains(prompt, "do-outro") {
		t.Fatalf("índice: %s", prompt)
	}
}
