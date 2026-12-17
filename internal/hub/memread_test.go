package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	// A nota nova, com confiança alta e citação confirmada, foi gravada; as
	// outras foram para «Por rever», coerentes com a memória de agora.
	ps, _ := f.mem.Proposals(memInstA, memory.Pending)
	if len(ps) != 2 {
		t.Fatalf("%d propostas", len(ps))
	}
	byName := map[string]memory.Proposal{}
	for _, p := range ps {
		byName[p.Note.Name] = p
		if p.Origin.Author != AuthorExtract || p.Origin.Session != "s-gel" {
			t.Fatalf("origem: %+v", p.Origin)
		}
	}
	if n, err := f.mem.Read(memInstA, sc, "docs-gel"); err != nil || n.Body != `Em C:\docs\gel.` {
		t.Fatalf("docs-gel: %+v %v", n, err)
	}
	es, _ := f.mem.Journal(memInstA, memory.Filter{})
	if e := es[0]; e.Name != "docs-gel" || e.Origin.Author != AuthorExtract || e.Origin.Session != "s-gel" || e.Origin.Why != `pergunta recorrente — «Fica em C:\docs\gel.»` {
		t.Fatalf("diário: %+v", e)
	}
	if p := byName["build"]; p.Action != memory.ActUpdate || p.Base != old.Version || p.Confidence != "medium" || p.Quote == "" || len(p.Flags) != 0 {
		t.Fatalf("build (nome ocupado vira alteração): %+v", p)
	}
	if p := byName["vpn"]; !p.Scope.IsCompany() || !slices.Equal(p.Flags, []string{memory.FlagSecret, memory.FlagNoQuote}) {
		t.Fatalf("vpn: %+v", p)
	}
	if notes, _ := f.mem.List(memInstA, sc); len(notes) != 2 {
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
	if ps, _ := f.mem.Proposals(memInstA, memory.Pending); len(ps) != 2 || st.Cursor.Messages != 4 || st.Failures != 1 || !strings.Contains(st.LastError, "JSON") {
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
	if err := f.h.readChunk(context.Background(), extractJob{Inst: memInstA, Project: f.gel, Session: Session{ID: "s-gel"}, Msgs: []Message{{Role: "user", Text: "a", Time: time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)}, {Role: "assistant", Text: "b"}}, To: 2}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, `<message n="1" role="user" date="2026-12-17 (Thursday)">`) || !strings.Contains(prompt, `<message n="2" role="assistant">`) || !strings.Contains(prompt, "Today is ") || !strings.Contains(prompt, "Never infer one") {
		t.Fatalf("datas e regras: %s", prompt)
	}
	if !strings.Contains(prompt, "do-quote") || strings.Contains(prompt, "do-outro") {
		t.Fatalf("índice: %s", prompt)
	}
}

// As regras de gravação: quem decide é o hub.
func TestApplyExtractionRules(t *testing.T) {
	f := newSchedFixture(t)
	sc := memory.ProjectScope(f.gel.ID)
	msgs := []Message{
		{Role: "user", Text: "a base de dados de testes fica no servidor   SQL02, na instância GELTEST"},
		{Role: "assistant", Text: "Combinado: passo a usar sempre o SQL02\\GELTEST nos testes."},
	}
	job := extractJob{Inst: memInstA, Project: f.gel, Session: Session{ID: "s-gel"}, Msgs: msgs, To: 2}
	quote := "a base de dados de testes fica no servidor SQL02, na instância GELTEST" // espaços normalizados
	cand := func(name, conf, q string) candidate {
		return candidate{Scope: "project", Action: "create", Name: name, Description: "d " + name, Type: "project", Body: "b " + name, Quote: q, Confidence: conf, Reason: "r"}
	}
	pending := func() map[string]memory.Proposal {
		ps, _ := f.mem.Proposals(memInstA, memory.Pending)
		out := map[string]memory.Proposal{}
		for _, p := range ps {
			out[p.Note.Name] = p
		}
		return out
	}
	saved := func(name string) bool { _, err := f.mem.Read(memInstA, sc, name); return err == nil }

	ex := extraction{Candidates: []candidate{
		cand("inventada", "high", "uma frase que ninguém disse na conversa"),
		cand("curta", "high", "SQL02"),
		cand("media", "medium", quote),
		{Scope: "company", Action: "create", Name: "empresa", Description: "d", Type: "reference", Body: "b", Quote: quote, Confidence: "high"},
		cand("segredo", "high", quote),
		cand("um", "high", quote),
		cand("dois", "high", quote),
		cand("tres", "high", "Combinado: passo a usar sempre"),
		cand("quatro", "high", quote),
	}}
	ex.Candidates[4].Body = "password=hunter2hunter2"
	if err := f.h.applyExtraction(job, ex); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"um", "dois", "tres"} {
		if !saved(n) {
			t.Errorf("%s devia estar gravada", n)
		}
	}
	ps := pending()
	for name, flags := range map[string][]string{
		"inventada": {memory.FlagNoQuote}, "curta": {memory.FlagNoQuote}, "media": nil, "empresa": nil,
		"segredo": {memory.FlagSecret}, "quatro": nil,
	} {
		p, ok := ps[name]
		if !ok || saved(name) {
			t.Errorf("%s devia estar em «Por rever»", name)
			continue
		}
		if !slices.Equal(p.Flags, flags) {
			t.Errorf("%s: marcas %v", name, p.Flags)
		}
	}
	if len(ps) != 6 {
		t.Fatalf("%d propostas", len(ps))
	}

	// O memory_read diz quem gravou e porquê.
	if out, _ := callMem(t, f.session(t, roleRead), "memory_read", map[string]any{"scope": "projeto", "name": "um"}); !strings.Contains(out, "by the automatic memory") || !strings.Contains(out, "(why: r — «"+quote+"»)") {
		t.Fatalf("memory_read: %s", out)
	}
	// Ler de novo o mesmo bocado (depois de uma falha): nada se duplica.
	if err := f.h.applyExtraction(job, ex); err != nil {
		t.Fatal(err)
	}
	if n := len(pending()); n != 6 {
		t.Fatalf("repetição: %d propostas", n)
	}
	// Um nome ocupado vira alteração em «Por rever», mesmo com tudo certo.
	c := cand("um", "high", quote)
	c.Body = "corpo novo"
	if err := f.h.applyExtraction(job, extraction{Candidates: []candidate{c}}); err != nil {
		t.Fatal(err)
	}
	if p := pending()["um"]; p.Action != memory.ActUpdate || p.Base == "" {
		t.Fatalf("um: %+v", p)
	}
	// Conversa relida ou anterior: tudo para «Por rever», marcado.
	for i, j := range []extractJob{{Reread: true}, {Past: true}} {
		j.Inst, j.Project, j.Session, j.Msgs, j.To = memInstA, f.gel, Session{ID: "s-gel"}, msgs, 2
		name := fmt.Sprintf("relida-%d", i)
		if err := f.h.applyExtraction(j, extraction{Candidates: []candidate{cand(name, "high", quote)}}); err != nil {
			t.Fatal(err)
		}
		want := []string{memory.FlagReread}
		if j.Past {
			want = []string{memory.FlagPast}
		}
		if p, ok := pending()[name]; !ok || saved(name) || !slices.Equal(p.Flags, want) {
			t.Fatalf("%s: %+v", name, p)
		}
	}
	// A citação só conta dentro do bocado lido.
	if quoteIn(extractJob{Msgs: msgs, From: 1, To: 2}, quote) {
		t.Fatal("citação fora do bocado")
	}
}

func TestPickEngine(t *testing.T) {
	f := newMemFixture(t)
	f.h.cfg.Codex = &CodexCLI{Bin: os.Args[0]}
	clock := time.Now()
	f.h.accounts.now = func() time.Time { return clock }
	claudeAt := func(used float64, status string) {
		f.h.accounts.put(AccountUsage{Engine: EngineClaude, Status: status, Windows: []AccountWindow{{Name: "seven_day", Used: used}}})
	}
	pick := func(engine, conv string) string {
		c := memory.DefaultExtractConfig()
		c.Engine = engine
		e, err := f.h.pickEngine(c, conv)
		if err != nil {
			return "erro"
		}
		return e
	}
	// Sem dados da conta: fica o Claude.
	if pick(memory.ExtractAuto, "") != EngineClaude {
		t.Fatal("auto sem dados")
	}
	claudeAt(50, "allowed")
	cases := []struct{ engine, conv, want string }{
		{memory.ExtractClaude, EngineCodex, EngineClaude},
		{memory.ExtractCodex, EngineClaude, EngineCodex},
		{memory.ExtractSplit, EngineCodex, EngineCodex},
		{memory.ExtractSplit, EngineClaude, EngineClaude},
		{memory.ExtractSplit, "", EngineClaude},
		{memory.ExtractAuto, "", EngineClaude},
	}
	for _, c := range cases {
		if got := pick(c.engine, c.conv); got != c.want {
			t.Errorf("%s/%s: %s", c.engine, c.conv, got)
		}
	}
	claudeAt(91, "allowed") // passou dos 90 %
	if pick(memory.ExtractAuto, "") != EngineCodex {
		t.Fatal("auto acima do limiar")
	}
	claudeAt(10, "rejected") // esgotada
	if pick(memory.ExtractAuto, "") != EngineCodex {
		t.Fatal("auto com a conta esgotada")
	}
	clock = clock.Add(7 * time.Hour) // o valor ficou velho
	if pick(memory.ExtractAuto, "") != EngineClaude {
		t.Fatal("auto com dados velhos")
	}
	// Sem Codex: o modo automático fica no Claude; pedir o Codex é um erro.
	f.h.cfg.Codex = nil
	clock = time.Now()
	claudeAt(99, "allowed")
	if pick(memory.ExtractAuto, "") != EngineClaude || pick(memory.ExtractCodex, "") != "erro" || pick(memory.ExtractSplit, EngineCodex) != "erro" {
		t.Fatal("sem Codex")
	}
}

// O Codex lê uma conversa: mesmo prompt, mesma saída, só com a memória em leitura.
func TestReadChunkCodex(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "codex.json")
	t.Setenv(envFakeCodex, rec)
	t.Setenv(envFakeCodexReply, `{"summary": "Resumo do Codex.", "candidates": [{"name": "nota-codex", "description": "d", "type": "project", "body": "b", "quote": "a frase que o utilizador disse", "confidence": "high", "reason": "r"}]}`)
	f := newSchedFixture(t)
	f.h.extract.run = f.h.readChunk
	f.h.cfg.Codex = &CodexCLI{Bin: os.Args[0]}
	c, _ := f.mem.ExtractConfig(memInstA)
	c.Engine, c.CodexModel, c.CodexEffort = memory.ExtractCodex, "gpt-rapido", "medium"
	f.mem.SetExtractConfig(memInstA, c)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a frase que o utilizador disse", "ok")
	f.tick()

	var r struct {
		Args     []string `json:"args"`
		Prompt   string   `json:"prompt"`
		MemToken string   `json:"memToken"`
	}
	b, _ := os.ReadFile(rec)
	json.Unmarshal(b, &r)
	args := strings.Join(r.Args, " ")
	if !strings.Contains(args, "-m gpt-rapido") || !strings.Contains(args, `model_reasoning_effort="medium"`) || !strings.Contains(args, `sandbox_mode="read-only"`) ||
		!strings.Contains(args, "mcp_servers.memory") || strings.Contains(args, "mcp_servers.remote") || strings.Contains(args, "--ephemeral") || r.MemToken == "" {
		t.Fatalf("args: %s", args)
	}
	if !strings.Contains(r.Prompt, `<message n="1" role="user">`) || !strings.Contains(r.Prompt, "Do not run shell commands") {
		t.Fatalf("prompt: %s", r.Prompt)
	}
	if n, err := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), "nota-codex"); err != nil || n.Body != "b" {
		t.Fatalf("nota: %+v %v", n, err)
	}
	if st, _, _ := f.mem.SessionState(memInstA, "s-gel"); st.Engine != EngineCodex || st.Summary != "Resumo do Codex." || st.Cursor.Messages != 2 {
		t.Fatalf("estado: %+v", st)
	}

	// «Pedir correção» segue as mesmas definições: vai ao Codex.
	t.Setenv(envFakeCodexReply, `{"action": "update", "description": "d2", "type": "project", "body": "b2", "reason": "ok"}`)
	n, _ := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), "nota-codex")
	lc := dialHub(t, f.h, memInstA)
	var cor Correction
	if err := call(t, lc, "memory.correct", map[string]any{"project": f.gel.ID, "name": "nota-codex", "version": n.Version, "instruction": "muda"}, &cor, nil); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(rec)
	json.Unmarshal(b, &r)
	if cor.Engine != EngineCodex || cor.Note.Body != "b2" || !strings.Contains(r.Prompt, "<request>\nmuda") {
		t.Fatalf("correção: %+v", cor)
	}
}

// Os resumos aparecem no sessions_list, no search, no session_read e no módulo.
func TestSummaries(t *testing.T) {
	f := newSchedFixture(t)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b", "c")
	b := cursorAt([]Message{{Role: "user", Text: "a"}}, 1)
	f.mem.PutSessionState(memInstA, memory.SessionState{Session: "s-gel", Project: f.gel.ID, Summary: "Compilámos o AngelGit na .119 com o MSBuild.", Cursor: cursorAt([]Message{{Role: "user", Text: "a"}, {Role: "assistant", Text: "b"}}, 2), Baseline: &b, Engine: EngineCodex})
	f.mem.PutSessionState(memInstA, memory.SessionState{Session: "s-outro", Project: f.outro.ID, Summary: "Outro projeto, também MSBuild."})
	m := f.session(t, roleRead)

	out, _ := callMem(t, m, "sessions_list", nil)
	if !strings.Contains(out, "s-gel") || !strings.Contains(out, "summary: Compilámos o AngelGit") || strings.Contains(out, "Outro projeto") {
		t.Fatalf("sessions_list: %s", out)
	}
	// Procura pelo resumo (o título não tem a palavra); o projeto não ligado não aparece.
	out, _ = callMem(t, m, "search", map[string]any{"query": "msbuild"})
	if !strings.Contains(out, "conversation s-gel") || !strings.Contains(out, "summary:") || strings.Contains(out, "s-outro") {
		t.Fatalf("search: %s", out)
	}
	out, _ = callMem(t, m, "session_read", map[string]any{"session": "s-gel"})
	if !strings.Contains(out, "summary (written by the automatic memory") {
		t.Fatalf("session_read: %s", out)
	}
	if out, _ = callMem(t, m, "session_read", map[string]any{"session": "s-gel", "offset": 1}); strings.Contains(out, "summary") {
		t.Fatalf("session_read a meio: %s", out)
	}

	lc := dialHub(t, f.h, memInstA)
	var list []memSessionState
	if err := call(t, lc, "memory.sessions", map[string]any{"project": f.gel.ID}, &list, nil); err != nil || len(list) != 1 {
		t.Fatalf("memory.sessions: %+v %v", list, err)
	}
	if s := list[0]; s.Session != "s-gel" || s.Read != 2 || s.Baseline != 1 || s.ReadBy != EngineCodex || s.Engine != EngineClaude || s.Title != "build do gel" || !strings.Contains(s.Summary, "AngelGit") {
		t.Fatalf("estado: %+v", s)
	}
	if err := call(t, lc, "memory.sessions", nil, &list, nil); err != nil || len(list) != 3 {
		t.Fatalf("todas: %d %v", len(list), err)
	}
	var hits []memHit
	// No módulo a procura é na instância toda (o Outro também aparece).
	if err := call(t, lc, "memory.search", map[string]any{"query": "msbuild", "sessions": true}, &hits, nil); err != nil || len(hits) != 2 || hits[0].Session == nil || hits[1].Session == nil || !slices.ContainsFunc(hits, func(h memHit) bool { return h.Session.Session == "s-gel" }) {
		t.Fatalf("memory.search: %+v %v", hits, err)
	}
	// Sem sessions, só notas (como antes).
	if err := call(t, lc, "memory.search", map[string]any{"query": "msbuild"}, &hits, nil); err != nil || len(hits) != 0 {
		t.Fatalf("memory.search só notas: %+v", hits)
	}
	// Outra instância não vê.
	ws := dialHub(t, f.h, memInstB)
	if err := call(t, ws, "memory.sessions", map[string]any{"project": f.gel.ID}, &list, nil); err == nil {
		t.Fatal("outra instância")
	}
}
