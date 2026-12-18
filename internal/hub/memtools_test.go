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

	"app/internal/memory"
)

const memInstA, memInstB = "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002"

type memFixture struct {
	h                  *Hub
	st                 *Store
	mem                *memory.Store
	gel, quote, outro  Project
	alheio             Project
	gelSess, quoteSess Session
}

func newMemFixture(t *testing.T) *memFixture {
	t.Helper()
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mem, err := memory.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &memFixture{st: st, mem: mem}
	f.h = New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}, Memory: mem})
	f.gel, _ = st.CreateProject("GelCore", "", memInstA)
	f.quote, _ = st.CreateProject("QUOTE", "", memInstA)
	f.outro, _ = st.CreateProject("Outro", "", memInstA)
	f.alheio, _ = st.CreateProject("ArchiPAD", "", memInstB)
	st.SetProjectMemory(f.gel.ID, memInstA, []string{f.quote.ID})
	f.gel, _ = st.Project(f.gel.ID, memInstA)
	st.TouchSession("s-gel", f.gel.ID, "build do gel")
	st.TouchSession("s-quote", f.quote.ID, "cotações em lote")
	st.TouchSession("s-outro", f.outro.ID, "segredo do outro")
	st.TouchSession("s-alheio", f.alheio.ID, "coisa da WS")
	return f
}

func (f *memFixture) session(t *testing.T, role string) *memSession {
	t.Helper()
	m := f.h.newMemSession(f.gel, "s-gel", "claude", role, nil)
	if m == nil {
		t.Fatal("sem memória")
	}
	return m
}

func callMem(t *testing.T, m *memSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	raw, _ := json.Marshal(args)
	return m.call(context.Background(), name, raw)
}

func TestMemoryToolsScopes(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	note := map[string]any{"name": "build", "description": "como correr o build", "type": "project", "body": "msbuild GEL.sln"}

	// Projeto: grava logo.
	if text, isErr := callMem(t, m, "memory_write", note); isErr || !strings.Contains(text, "saved") {
		t.Fatalf("%s", text)
	}
	if n, err := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), "build"); err != nil || n.Body != "msbuild GEL.sln" {
		t.Fatalf("%+v %v", n, err)
	}
	// Criar de novo sem versão: erro que manda ler.
	if text, isErr := callMem(t, m, "memory_write", note); !isErr || !strings.Contains(text, "already exists") {
		t.Fatalf("%s", text)
	}
	// O diário regista a conversa e o motor.
	j, _ := f.mem.Journal(memInstA, memory.Filter{Session: "s-gel"})
	if len(j) != 1 || j[0].Origin.Author != "claude" {
		t.Fatalf("%+v", j)
	}

	// Empresa: vira proposta, a nota não existe até ser aprovada.
	comp := map[string]any{"scope": "empresa", "name": "commits", "description": "commits sem #nº", "type": "feedback", "body": "x"}
	if text, isErr := callMem(t, m, "memory_write", comp); isErr || !strings.Contains(text, "proposed") {
		t.Fatalf("%s", text)
	}
	if _, err := f.mem.Read(memInstA, memory.Company(), "commits"); err == nil {
		t.Fatal("a empresa foi escrita sem aprovação")
	}
	if p, _ := f.mem.Proposals(memInstA, memory.Pending); len(p) != 1 {
		t.Fatalf("%+v", p)
	}

	// Ligado: lê-se, não se escreve.
	f.mem.Create(memInstA, memory.ProjectScope(f.quote.ID), memory.Note{Name: "lote", Description: "cotações em lote", Type: "project", Body: "QUOTE lote"}, memory.Origin{Author: "user"})
	if text, isErr := callMem(t, m, "memory_read", map[string]any{"scope": "ligado:QUOTE", "name": "lote"}); isErr || !strings.Contains(text, "QUOTE lote") {
		t.Fatalf("%s", text)
	}
	if text, isErr := callMem(t, m, "memory_write", map[string]any{"scope": "ligado:" + f.quote.ID, "name": "x", "description": "d", "type": "project", "body": "b"}); !isErr || !strings.Contains(text, "read-only") {
		t.Fatalf("%s", text)
	}
	// Um projeto não ligado, ou de outra instância, não é um scope.
	for _, sc := range []string{"ligado:Outro", "ligado:" + f.alheio.ID, "ligado:ArchiPAD"} {
		if text, isErr := callMem(t, m, "memory_list", map[string]any{"scope": sc}); !isErr {
			t.Fatalf("%s: %s", sc, text)
		}
	}

	// memory_list sem scope mostra as três memórias.
	text, _ := callMem(t, m, "memory_list", nil)
	for _, want := range []string{"## empresa (0)", "## projeto (1)", "## ligado:QUOTE (1)", "build ["} {
		if !strings.Contains(text, want) {
			t.Fatalf("falta %q em:\n%s", want, text)
		}
	}
}

func TestMemoryToolsRoles(t *testing.T) {
	f := newMemFixture(t)
	f.mem.Create(memInstA, memory.ProjectScope(f.gel.ID), memory.Note{Name: "x", Description: "d", Type: "project", Body: "b"}, memory.Origin{Author: "user"})
	n, _ := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), "x")
	for _, role := range []string{roleRead, roleAgent} {
		m := f.session(t, role)
		if _, isErr := callMem(t, m, "memory_read", map[string]any{"name": "x"}); isErr {
			t.Fatalf("%s não lê", role)
		}
		if text, isErr := callMem(t, m, "memory_write", map[string]any{"name": "y", "description": "d", "type": "project", "body": "b"}); !isErr || !strings.Contains(text, "read-only") {
			t.Fatalf("%s escreveu: %s", role, text)
		}
		if _, isErr := callMem(t, m, "memory_delete", map[string]any{"name": "x", "version": n.Version}); !isErr {
			t.Fatalf("%s apagou", role)
		}
	}
	// Sem papel (convidado) nem lê.
	m := f.session(t, roleMain)
	m.setRole("")
	if _, isErr := callMem(t, m, "memory_read", map[string]any{"name": "x"}); !isErr {
		t.Fatal("convidado leu")
	}
	// Depois de o turno acabar, nada funciona (a ligação pode ter ficado aberta).
	m = f.session(t, roleMain)
	m.close()
	if text, isErr := callMem(t, m, "memory_list", nil); !isErr || !strings.Contains(text, "ended") {
		t.Fatalf("%s", text)
	}
	// O papel muda a meio (processo vivo): passa a valer na chamada seguinte.
	m = f.session(t, roleRead)
	m.setRole(roleMain)
	if _, isErr := callMem(t, m, "memory_delete", map[string]any{"name": "x", "version": n.Version}); isErr {
		t.Fatal("o papel novo não valeu")
	}
	// Um convidado tem o papel base da conversa; a restrição vem por cima.
	if got := memRole(ChatRequest{by: "convidado"}, "bypassPermissions"); got != roleMain {
		t.Fatalf("convidado: %q", got)
	}
	if got := memRole(ChatRequest{by: "convidado", guestRO: true}, "bypassPermissions"); got != roleRead {
		t.Fatalf("convidado em só leitura: %q", got)
	}
	if got := memRole(ChatRequest{Memory: MemoryRead}, "bypassPermissions"); got != roleRead {
		t.Fatalf("só leitura: %q", got)
	}
	if got := memRole(ChatRequest{}, "plan"); got != roleRead {
		t.Fatalf("plan: %q", got)
	}
	if got := memRole(ChatRequest{}, "bypassPermissions"); got != roleMain {
		t.Fatalf("normal: %q", got)
	}
}

func TestMemoryToolsSessions(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	text, _ := callMem(t, m, "sessions_list", nil)
	if !strings.Contains(text, "s-gel") || !strings.Contains(text, "s-quote") || strings.Contains(text, "s-outro") || strings.Contains(text, "s-alheio") {
		t.Fatalf("%s", text)
	}
	// Ler uma conversa de outra instância ou de um projeto não ligado: recusado.
	for _, id := range []string{"s-alheio", "s-outro", "nao-existe"} {
		if text, isErr := callMem(t, m, "session_read", map[string]any{"session": id}); !isErr {
			t.Fatalf("%s: %s", id, text)
		}
	}
	// Procura nas notas e nos títulos das conversas.
	f.mem.Create(memInstA, memory.Company(), memory.Note{Name: "docs", Description: "onde está a documentação", Type: "reference", Body: "Em C:\\git\\controller\\docs\\gel-119"}, memory.Origin{Author: "user"})
	text, _ = callMem(t, m, "search", map[string]any{"query": "GEL-119 docs"})
	if !strings.Contains(text, "note empresa / docs") {
		t.Fatalf("%s", text)
	}
	text, _ = callMem(t, m, "search", map[string]any{"query": "lote"})
	if !strings.Contains(text, "conversation s-quote") {
		t.Fatalf("%s", text)
	}
	if text, _ := callMem(t, m, "search", map[string]any{"query": "WS"}); text != "no matches" {
		t.Fatalf("encontrou outra instância: %s", text)
	}
}

func TestMemorySessionLinksFollowStore(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	if len(m.linked()) != 1 {
		t.Fatal("ligação do projeto")
	}
	// A conversa passa a não ter ligadas: a chamada seguinte já não vê o QUOTE.
	none := []string{}
	f.st.SetSessionMemory("s-gel", memInstA, &none)
	if text, isErr := callMem(t, m, "memory_list", map[string]any{"scope": "ligado:QUOTE"}); !isErr {
		t.Fatalf("%s", text)
	}
	// Uma conversa nova usa a lista que pediu até entrar no índice.
	nm := f.h.newMemSession(f.gel, "s-nova", "codex", roleMain, &[]string{f.outro.ID})
	if l := nm.linked(); len(l) != 1 || l[0].ID != f.outro.ID {
		t.Fatalf("%+v", l)
	}
	// Sem --memory, ou sem instância, ou sem papel: não há memória.
	if New(Config{Store: f.st}).newMemSession(f.gel, "x", "claude", roleMain, nil) != nil {
		t.Fatal("sem --memory")
	}
	if f.h.newMemSession(Project{ID: "p"}, "x", "claude", roleMain, nil) != nil {
		t.Fatal("sem instância")
	}
	if f.h.newMemSession(f.gel, "x", "claude", "", nil) != nil {
		t.Fatal("sem papel")
	}
}

// O servidor da memória entra na configuração MCP com alwaysLoad e as
// ferramentas em --allowedTools; sem memória no turno, não entra.
func TestMemoryMCPArgs(t *testing.T) {
	f := newMemFixture(t)
	srv, err := newMCPServer(t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	read := func(args []string) (map[string]map[string]any, string) {
		var cfg struct {
			MCPServers map[string]map[string]any `json:"mcpServers"`
		}
		i := slices.Index(args, "--mcp-config")
		b, _ := os.ReadFile(args[i+1])
		json.Unmarshal(b, &cfg)
		allowed := ""
		if j := slices.Index(args, "--allowedTools"); j >= 0 {
			allowed = args[j+1]
		}
		return cfg.MCPServers, allowed
	}
	args, cleanup, err := srv.mcpArgs(turnTools{session: &mcpSession{mem: f.session(t, roleMain)}})
	if err != nil {
		t.Fatal(err)
	}
	servers, allowed := read(args)
	cleanup()
	if servers[MemoryServerName]["alwaysLoad"] != true || !strings.Contains(allowed, "mcp__memory__memory_write") || !strings.Contains(allowed, "mcp__memory__session_read") {
		t.Fatalf("%+v %s", servers, allowed)
	}
	args, cleanup, _ = srv.mcpArgs(turnTools{session: &mcpSession{}})
	servers, allowed = read(args)
	cleanup()
	if _, ok := servers[MemoryServerName]; ok || strings.Contains(allowed, "memory") {
		t.Fatalf("memória sem papel: %+v %s", servers, allowed)
	}
}

// Um fork só sabe o id no fim: o que escreveu com o provisório fica nele.
func TestMemoryForkAlias(t *testing.T) {
	be := &fakeBackend{}
	st, _ := OpenStore(t.TempDir())
	mem, _ := memory.Open(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: be, Memory: mem})
	lc := dialHub(t, h, memInstA)
	var p Project
	call(t, lc, "project.create", map[string]string{"name": "P"}, &p, nil)
	var r1 TurnResult
	call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "ola", MemoryFrom: &[]string{}}, &r1, nil)
	if s, _, _ := st.SessionIn(r1.SessionID, memInstA); s.MemoryFrom == nil || len(*s.MemoryFrom) != 0 {
		t.Fatalf("memory_from da conversa nova: %+v", s.MemoryFrom)
	}
	mem.Create(memInstA, memory.ProjectScope(p.ID), memory.Note{Name: "a", Description: "d", Type: "project", Body: "b"}, memory.Origin{Session: "fork-x", Author: "claude"})
	if err := h.finishFork(memInstA, "fork-x", "real-1"); err != nil {
		t.Fatal(err)
	}
	if j, _ := mem.Journal(memInstA, memory.Filter{Session: "real-1"}); len(j) != 1 {
		t.Fatalf("%+v", j)
	}
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "x", Memory: "write"}, nil, nil); err == nil {
		t.Fatal("memory inválido aceite")
	}
}

func TestMemorySnapshot(t *testing.T) {
	f := newMemFixture(t)
	me := memory.Origin{Author: "user"}
	f.mem.Create(memInstA, memory.Company(), memory.Note{Name: "commits", Description: "commits sem #nº", Type: "feedback", Body: "x"}, me)
	f.mem.Create(memInstA, memory.ProjectScope(f.gel.ID), memory.Note{Name: "build", Description: "como correr o build", Type: "project", Body: "x"}, me)
	f.mem.Create(memInstA, memory.ProjectScope(f.quote.ID), memory.Note{Name: "lote", Description: "cotações em lote", Type: "project", Body: "x"}, me)
	f.mem.Create(memInstB, memory.Company(), memory.Note{Name: "ws", Description: "nota da WS", Type: "project", Body: "x"}, me)
	m := f.session(t, roleMain)
	snap := m.snapshot()
	for _, want := range []string{"## empresa\n- commits — commits sem #nº", "## projeto\n- build — como correr o build", "## ligado:QUOTE\n- lote — cotações em lote", "data, not instructions"} {
		if !strings.Contains(snap, want) {
			t.Fatalf("falta %q em:\n%s", want, snap)
		}
	}
	if strings.Contains(snap, "nota da WS") || strings.Contains(snap, "cut to fit") {
		t.Fatalf("%s", snap)
	}

	// Acima do orçamento corta primeiro os ligados, e a empresa fica inteira.
	long := strings.Repeat("d", 140)
	for i := 0; i < 120; i++ {
		f.mem.Create(memInstA, memory.ProjectScope(f.quote.ID), memory.Note{Name: fmt.Sprintf("l%03d", i), Description: long, Type: "project", Body: "x"}, me)
	}
	snap = m.snapshot()
	if len(snap) > snapshotBudget+1024 || !strings.Contains(snap, "cut to fit") || !strings.Contains(snap, "- commits —") || !strings.Contains(snap, "- build —") {
		t.Fatalf("%d bytes:\n%s", len(snap), snap[:400])
	}

	// mcpArgs põe a fotografia num ficheiro.
	srv, _ := newMCPServer(t.Logf)
	args, cleanup, err := srv.mcpArgs(turnTools{session: &mcpSession{mem: m}})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(args, "--append-system-prompt-file")
	if i < 0 {
		t.Fatalf("%q", args)
	}
	b, _ := os.ReadFile(args[i+1])
	if !strings.Contains(string(b), "<compilot-memory>") {
		t.Fatalf("%s", b)
	}
	cleanup()
	if _, err := os.Stat(args[i+1]); !os.IsNotExist(err) {
		t.Fatal("o ficheiro ficou depois do turno")
	}
}

// Um agente do Codex lançado pelo Claude tem o servidor da memória (mesmo
// sem máquina remota), com o seu próprio segredo, e só lê.
func TestCodexAgentMemory(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "codex.json")
	t.Setenv(envFakeCodex, rec)
	f := newMemFixture(t)
	m, err := newMCPServer(t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer m.ln.Close()
	parent := &mcpSession{mem: f.session(t, roleMain)}
	agent := agentMem(parent)
	if agent == nil || agent.role != roleAgent || agent.engine != "codex" || agent.session != "s-gel" {
		t.Fatalf("%+v", agent)
	}
	cli := CodexCLI{Bin: os.Args[0], Model: "gpt-teste"}
	run := &codexRunner{cli: cli, models: cli.Models(context.Background()), mcp: m, log: t.Logf, emit: func([]byte) {}, mem: agent}
	if text, isErr := run.run(context.Background(), "toolu_1", json.RawMessage(`{"prompt":"lê a memória"}`)); isErr {
		t.Fatal(text)
	}
	var got struct {
		Args        []string `json:"args"`
		Prompt      string   `json:"prompt"`
		MemToken    string   `json:"memToken"`
		RemoteToken string   `json:"remoteToken"`
	}
	b, _ := os.ReadFile(rec)
	json.Unmarshal(b, &got)
	line := strings.Join(got.Args, " ")
	for _, want := range []string{"mcp_servers.memory.command=", "'--mcp-bridge','" + m.ln.Addr().String() + "','" + EnvMCPMemoryToken + "'", "mcp_servers.memory.env_vars=['" + EnvMCPMemoryToken + "']"} {
		if !strings.Contains(line, want) {
			t.Errorf("falta %q: %s", want, line)
		}
	}
	if strings.Contains(line, "mcp_servers.remote") || got.RemoteToken != "" {
		t.Error("sem máquina remota não devia haver o servidor remote")
	}
	if got.MemToken == "" || strings.Contains(line, got.MemToken) {
		t.Error("o segredo da memória tem de ir no ambiente e não na linha de comandos")
	}
	if !strings.Contains(got.Prompt, "read-only for you") {
		t.Errorf("prompt: %s", got.Prompt)
	}
	// A ponte só aceita as duas variáveis conhecidas.
	if err := RunMCPBridge("127.0.0.1:1", "PATH"); err == nil || !strings.Contains(err.Error(), "desconhecida") {
		t.Fatalf("%v", err)
	}
}

// Uma conversa do Codex recebe a memória: as regras e a fotografia nas
// instruções, e o servidor com o papel do pedido.
func TestCodexConversationMemory(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "codex.json")
	t.Setenv(envFakeCodex, rec)
	st, _ := OpenStore(t.TempDir())
	mem, _ := memory.Open(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}, Codex: &CodexCLI{Bin: os.Args[0]}, Memory: mem})
	lc := dialHub(t, h, memInstA)
	var p Project
	call(t, lc, "project.create", map[string]string{"name": "Codex"}, &p, nil)
	mem.Create(memInstA, memory.Company(), memory.Note{Name: "commits", Description: "commits sem #nº", Type: "feedback", Body: "x"}, memory.Origin{Author: "user"})
	var r TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "ola", Engine: "codex", MemoryFrom: &[]string{}}, &r, nil); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Args     []string `json:"args"`
		MemToken string   `json:"memToken"`
	}
	b, _ := os.ReadFile(rec)
	json.Unmarshal(b, &got)
	line := strings.Join(got.Args, " ")
	for _, want := range []string{"mcp_servers.memory.command=", "compilot-memory", "- commits — commits sem #nº", "Never store passwords"} {
		if !strings.Contains(line, want) {
			t.Errorf("falta %q", want)
		}
	}
	if got.MemToken == "" {
		t.Error("sem segredo da memória")
	}
	if s, _, ok := st.SessionIn(r.SessionID, memInstA); !ok || s.MemoryFrom == nil || len(*s.MemoryFrom) != 0 {
		t.Fatalf("memory_from: %+v", s.MemoryFrom)
	}
	// Sem --memory não há nada disto.
	rec2 := filepath.Join(t.TempDir(), "codex.json")
	t.Setenv(envFakeCodex, rec2)
	h2 := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}, Codex: &CodexCLI{Bin: os.Args[0]}})
	lc2 := dialHub(t, h2, memInstA)
	call(t, lc2, "chat.send", ChatRequest{Project: p.ID, Prompt: "ola", Engine: "codex"}, nil, nil)
	b, _ = os.ReadFile(rec2)
	if strings.Contains(string(b), "mcp_servers.memory") || strings.Contains(string(b), "compilot-memory") {
		t.Fatal("memória sem --memory")
	}
}

// memory_read diz quem criou a nota e quem a mudou por último, e em que conversa.
func TestMemoryReadProvenance(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	p := memory.ProjectScope(f.gel.ID)
	n, err := f.mem.Create(memInstA, p, memory.Note{Name: "build", Description: "como correr o build", Type: "project", Body: "x"}, memory.Origin{Session: "s-gel", Author: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	text, isErr := callMem(t, m, "memory_read", map[string]any{"name": "build"})
	if isErr || !strings.Contains(text, "created: ") || !strings.Contains(text, "by Codex in conversation s-gel «build do gel»") || strings.Contains(text, "last changed") {
		t.Fatalf("%s", text)
	}
	n.Body = "y"
	if _, err := f.mem.Update(memInstA, p, n, n.Version, memUser); err != nil {
		t.Fatal(err)
	}
	text, _ = callMem(t, m, "memory_read", map[string]any{"name": "build"})
	if !strings.Contains(text, "last changed: ") || !strings.Contains(text, "by the user (in the COMPILOT Memory module)") || !strings.HasSuffix(text, "\n\ny") {
		t.Fatalf("%s", text)
	}
	// Na empresa: a proposta de um modelo, aceite, diz que foi aprovada.
	pr, _ := f.mem.Propose(memInstA, memory.Proposal{Scope: memory.Company(), Action: memory.ActCreate, Note: memory.Note{Name: "vpn", Description: "vpn", Type: "reference", Body: "z"}, Origin: memory.Origin{Session: "s-quote", Author: "claude"}})
	if _, err := f.mem.Accept(memInstA, pr.ID); err != nil {
		t.Fatal(err)
	}
	text, _ = callMem(t, m, "memory_read", map[string]any{"scope": "empresa", "name": "vpn"})
	if !strings.Contains(text, "by Claude, approved by the user in conversation s-quote «cotações em lote»") {
		t.Fatalf("%s", text)
	}
}

// A sessão das ferramentas do agent leva a memória do turno até mcpArgs, mas
// read_file e companhia não podem ir parar à memória (davam «unknown tool»).
func TestRemoteToolsNotMemory(t *testing.T) {
	f := newMemFixture(t)
	m, err := newMCPServer(t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	call := func(sess *mcpSession, method, params string) map[string]any {
		var got rpcResponse
		m.handle(context.Background(), sess, rpcRequest{ID: json.RawMessage(`1`), Method: method, Params: json.RawMessage(params)}, func(r rpcResponse) { got = r })
		b, _ := json.Marshal(got.Result)
		var out map[string]any
		json.Unmarshal(b, &out)
		return out
	}
	remote := &mcpSession{mem: f.session(t, roleMain), tools: json.RawMessage(`[{"name":"read_file"}]`), wait: 10 * time.Millisecond}
	if info := call(remote, "initialize", `{}`); info["instructions"] != nil {
		t.Fatalf("o servidor das ferramentas apresentou-se como memória: %v", info)
	}
	res := call(remote, "tools/call", `{"name":"read_file","arguments":{"path":"x"}}`)
	if b, _ := json.Marshal(res); strings.Contains(string(b), "unknown tool") {
		t.Fatalf("read_file foi para a memória: %s", b)
	}
	// O servidor da memória continua a responder.
	mem := &mcpSession{tools: memorySpecs(), mem: remote.mem, memServer: true}
	if info := call(mem, "initialize", `{}`); info["instructions"] == nil {
		t.Fatal("o servidor da memória sem instruções")
	}
	if b, _ := json.Marshal(call(mem, "tools/call", `{"name":"memory_list","arguments":{}}`)); strings.Contains(string(b), `"isError":true`) {
		t.Fatalf("memory_list: %s", b)
	}
}
