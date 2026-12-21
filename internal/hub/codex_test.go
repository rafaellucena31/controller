package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/link"
	"app/internal/secure"
)

// O binário de testes faz de Codex CLI quando esta variável aponta para um
// ficheiro: grava lá o que recebeu e escreve os eventos que o Codex escreveria.
const envFakeCodex = "COMPILOT_FAKE_CODEX"

// envFakeCodexReply, se existir, é a resposta final do Codex de teste.
const envFakeCodexReply = "COMPILOT_FAKE_CODEX_REPLY"

// envFakeCodexImage é a imagem que o Codex de teste «gera» (ver «gerar imagem»).
const envFakeCodexImage = "COMPILOT_FAKE_CODEX_IMAGE"

const fakeImageThread = "0199aaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"

func fakeCodex(out string) {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println("codex-cli 9.9.9")
		return
	}
	if len(os.Args) > 2 && os.Args[1] == "debug" && os.Args[2] == "models" {
		fmt.Println(`{"models":[
			{"slug":"gpt-escondido","description":"Não aparece.","visibility":"hide","priority":1,"default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"}]},
			{"slug":"gpt-rapido","description":"Rápido e barato.","visibility":"list","priority":5,"default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"}]},
			{"slug":"gpt-teste","description":"O mais capaz.","visibility":"list","priority":2,"default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"ultra"}]}]}`)
		return
	}
	prompt, _ := io.ReadAll(os.Stdin)
	cwd, _ := os.Getwd()
	rec, _ := json.Marshal(map[string]any{"args": os.Args[1:], "prompt": string(prompt), "token": os.Getenv(EnvMCPToken) != "", "memToken": os.Getenv(EnvMCPMemoryToken), "remoteToken": os.Getenv(EnvMCPToken), "cwd": cwd})
	os.WriteFile(out, rec, 0o600)
	if reply := os.Getenv(envFakeCodexReply); reply != "" {
		text, _ := json.Marshal(reply)
		fmt.Println(`{"type":"thread.started","thread_id":"t-resposta"}`)
		fmt.Println(`{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":` + string(text) + `,"phase":"final_answer"}}`)
		fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}`)
		return
	}
	if strings.Contains(string(prompt), "ESPERA") {
		time.Sleep(time.Minute) // até ser cancelado
	}
	if strings.Contains(string(prompt), "FALHA") {
		fmt.Println(`{"type":"thread.started","thread_id":"t-falha"}`)
		fmt.Println(`{"type":"turn.failed","error":{"message":"quota esgotada"}}`)
		return
	}
	if strings.HasSuffix(string(prompt), "criar nota local") {
		fmt.Println(`{"type":"item.completed","item":{"type":"file_change","status":"completed","changes":[{"path":"nota.txt","kind":"add"}]}}`)
	}
	if string(prompt) == "criar nota remota" {
		if err := fakeCodexRemote(
			`{"name":"write_file","arguments":{"path":"nota.txt","content":"olá"}}`,
			`{"name":"edit_file","arguments":{"path":"nota.txt","old_string":"olá","new_string":"olá mundo"}}`,
		); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if strings.HasSuffix(string(prompt), "gerar imagem") {
		// Como o image_gen do Codex: grava a imagem na pasta da conversa e
		// nenhum evento a traz.
		data, _ := os.ReadFile(os.Getenv(envFakeCodexImage))
		dir := filepath.Join(os.Getenv("CODEX_HOME"), "generated_images", fakeImageThread)
		os.MkdirAll(dir, 0o700)
		os.WriteFile(filepath.Join(dir, "exec-0788fec7.png"), data, 0o600)
		fmt.Println(`{"type":"thread.started","thread_id":"` + fakeImageThread + `"}`)
		fmt.Println(`{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Está feita.","phase":"final_answer"}}`)
		fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}`)
		return
	}
	if strings.HasSuffix(string(prompt), "mostrar imagem remota") {
		if err := fakeCodexRemote(`{"name":"show_image","arguments":{"path":"logo.png"}}`); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	for _, l := range []string{
		`{"type":"thread.started","thread_id":"t1"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Vou ler o ficheiro.","phase":"commentary"}}`,
		`{"type":"item.started","item":{"id":"item_1","type":"mcp_tool_call","server":"remote","tool":"read_file","arguments":{"path":"notas.txt","content":"não deve aparecer"},"status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"remote","tool":"read_file","arguments":{"path":"notas.txt"},"result":{"content":[]},"error":null,"status":"completed"}}`,
		`{"type":"item.started","item":{"id":"item_2","type":"mcp_tool_call","server":"remote","tool":"grep","arguments":{"pattern":"x"},"status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"item_2","type":"mcp_tool_call","server":"remote","tool":"grep","arguments":{"pattern":"x"},"error":{"message":"falhou"},"status":"failed"}}`,
		`{"type":"item.completed","item":{"id":"item_3","type":"reasoning","text":"a pensar"}}`,
		`{"type":"item.completed","item":{"id":"item_4","type":"agent_message","text":"O segredo é AZUL.","phase":"final_answer"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":900,"output_tokens":50}}`,
	} {
		fmt.Println(l)
	}
}

// O Codex falso usa a ponte MCP que recebeu para esta conversa: faz as
// chamadas pela ordem dada (os params de tools/call).
func fakeCodexRemote(calls ...string) error {
	for _, arg := range os.Args {
		addr, ok := strings.CutPrefix(arg, "mcp_servers.remote.args=['--mcp-bridge','")
		if !ok {
			continue
		}
		c, err := net.DialTimeout("tcp", strings.TrimSuffix(addr, "']"), 5*time.Second)
		if err != nil {
			return err
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintln(c, os.Getenv(EnvMCPToken))
		dec := json.NewDecoder(c)
		for i, params := range calls {
			fmt.Fprintf(c, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":%s}`+"\n", i+1, params)
			var reply struct {
				Result *struct{ IsError bool }
			}
			if err := dec.Decode(&reply); err != nil {
				return err
			}
			if reply.Result == nil || reply.Result.IsError {
				return fmt.Errorf("falhou a chamada remota %d", i+1)
			}
		}
		return nil
	}
	return fmt.Errorf("sem ponte MCP remota")
}

// codexEvents junta os eventos compilot_agent que o hub manda para o COMPILOT.
type codexEvents struct {
	mu  sync.Mutex
	all []map[string]any
}

func (c *codexEvents) emit(b []byte) {
	var ev map[string]any
	json.Unmarshal(b, &ev)
	c.mu.Lock()
	c.all = append(c.all, ev)
	c.mu.Unlock()
}

func (c *codexEvents) list() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]map[string]any(nil), c.all...)
}

func TestCodexAgent(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "codex.json")
	t.Setenv(envFakeCodex, rec)
	m, err := newMCPServer(t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer m.ln.Close()

	var evs codexEvents
	remote := &mcpSession{tools: json.RawMessage(fakeTools)}
	cli := CodexCLI{Bin: os.Args[0], Model: "gpt-teste"}
	models := cli.Models(context.Background())
	if len(models) != 2 || models[0].Slug != "gpt-teste" || models[1].Slug != "gpt-rapido" || strings.Join(models[0].Efforts, ",") != "low,medium,ultra" {
		t.Fatalf("catálogo = %+v", models)
	}
	spec := string(codexSpec(models, cli.Model))
	for _, want := range []string{"gpt-teste: O mais capaz.", "gpt-rapido: Rápido e barato.", "low, medium, ultra (default medium)", `"readOnlyHint":true`} {
		if !strings.Contains(spec, want) {
			t.Errorf("falta %q na descrição da ferramenta: %s", want, spec)
		}
	}
	if strings.Contains(spec, "gpt-escondido") {
		t.Error("um modelo escondido foi oferecido ao Claude")
	}
	run := &codexRunner{cli: cli, models: models, mcp: m, remote: remote, emit: evs.emit, log: t.Logf}

	// Argumentos que mexeriam na linha de comandos não passam.
	for _, bad := range []string{`{"prompt":""}`, `{"prompt":"x","model":"a\" -c x=\"y"}`, `{"prompt":"x","effort":"enorme"}`, `{"prompt":"x","model":"gpt-rapido","effort":"ultra"}`} {
		if _, isErr := run.run(context.Background(), "toolu_x", json.RawMessage(bad)); !isErr {
			t.Fatalf("argumentos aceites: %s", bad)
		}
	}
	// Cada chamada recusada fecha o bloco que o COMPILOT já mostra, sem lançar nada.
	for _, ev := range evs.list() {
		if ev["event"] != "done" || ev["status"] != "failed" || ev["id"] != "toolu_x" {
			t.Fatalf("argumentos inválidos: evento %v", ev)
		}
	}
	if len(evs.list()) != 4 {
		t.Fatalf("argumentos inválidos: %d eventos", len(evs.list()))
	}
	evs.all = nil

	text, isErr := run.run(context.Background(), "toolu_1", json.RawMessage(`{"description":"Ler notas","prompt":"Qual é o segredo?","effort":"low"}`))
	if isErr || text != "O segredo é AZUL." {
		t.Fatalf("resposta = %q (erro=%v)", text, isErr)
	}

	var got struct {
		Args   []string `json:"args"`
		Prompt string   `json:"prompt"`
		Token  bool     `json:"token"`
		Cwd    string   `json:"cwd"`
	}
	b, _ := os.ReadFile(rec)
	json.Unmarshal(b, &got)
	line := strings.Join(got.Args, " ")
	for _, want := range []string{"exec --json", "--ephemeral", "--ignore-user-config", `sandbox_mode="read-only"`, `approval_policy="never"`, "-m gpt-teste", `model_reasoning_effort="low"`,
		"mcp_servers.remote.command=", "'--mcp-bridge','" + m.ln.Addr().String() + "'", "mcp_servers.remote.env_vars=['" + EnvMCPToken + "']", `default_tools_approval_mode="approve"`} {
		if !strings.Contains(line, want) {
			t.Errorf("falta %q na linha de comandos: %s", want, line)
		}
	}
	if !got.Token {
		t.Error("o segredo da ponte MCP não chegou ao ambiente do Codex")
	}
	m.mu.Lock()
	left := len(m.sessions)
	for tok := range m.sessions {
		if strings.Contains(line, tok) {
			t.Error("o segredo da ponte MCP foi para a linha de comandos")
		}
	}
	m.mu.Unlock()
	if left != 0 {
		t.Errorf("ficaram %d segredos registados depois de o agente acabar", left)
	}
	if !strings.Contains(got.Prompt, "NOT on this machine") || !strings.Contains(got.Prompt, "the local folder is empty") || !strings.HasSuffix(got.Prompt, "Qual é o segredo?") {
		t.Errorf("pedido = %q", got.Prompt)
	}

	all := evs.list()
	var kinds []string
	for _, ev := range all {
		if ev["type"] != "compilot_agent" || ev["engine"] != "codex" || ev["id"] != "toolu_1" {
			t.Fatalf("evento mal formado: %v", ev)
		}
		k := ev["event"].(string)
		if tool, ok := ev["tool"].(map[string]any); ok {
			k += ":" + tool["name"].(string) + ":" + tool["state"].(string)
			if strings.Contains(tool["detail"].(string), "não deve aparecer") {
				t.Error("o conteúdo de um ficheiro foi para o detalhe da ferramenta")
			}
		}
		kinds = append(kinds, k)
	}
	want := "started said tool:read_file:running tool:read_file:ok tool:grep:running tool:grep:error said done"
	if strings.Join(kinds, " ") != want {
		t.Fatalf("eventos = %s\nesperado  %s", strings.Join(kinds, " "), want)
	}
	first, last := all[0], all[len(all)-1]
	if first["description"] != "Ler notas" || first["prompt"] != "Qual é o segredo?" || first["model"] != "gpt-teste" {
		t.Errorf("started = %v", first)
	}
	if last["status"] != "completed" || last["summary"] != "O segredo é AZUL." || last["tokens"] != float64(1050) || last["tool_uses"] != float64(2) {
		t.Errorf("done = %v", last)
	}

	// Num turno em que o Claude age no hub sem perguntas, o Codex também: sem
	// sandbox, na pasta do projeto, e avisado de que essa máquina não é a do projeto.
	run.open, run.dir = true, t.TempDir()
	if _, isErr := run.run(context.Background(), "toolu_2", json.RawMessage(`{"prompt":"olá"}`)); isErr {
		t.Fatal("falhou em modo aberto")
	}
	b, _ = os.ReadFile(rec)
	json.Unmarshal(b, &got)
	if line := strings.Join(got.Args, " "); !strings.Contains(line, `sandbox_mode="danger-full-access"`) || !sameDir(got.Cwd, run.dir) || !strings.Contains(line, `approval_policy="never"`) {
		t.Errorf("modo aberto: %s (pasta %s)", line, got.Cwd)
	}
	if !strings.Contains(got.Prompt, "act on the hub machine") {
		t.Errorf("modo aberto: pedido = %q", got.Prompt)
	}
	run.open = false
	for cmd, want := range map[string]string{
		`"C:\Program Files\PowerShell\7\pwsh.exe" -Command "echo ola"`: "echo ola",
		`/bin/bash -lc 'ls -la'`: "ls -la",
		`git status`:             "git status",
	} {
		if got := shellCommand(cmd); got != want {
			t.Errorf("shellCommand(%q) = %q, esperado %q", cmd, got, want)
		}
	}

	// Sem pasta de projeto o Codex corre sem ferramentas e é avisado disso.
	run.remote = nil
	if _, isErr := run.run(context.Background(), "", json.RawMessage(`{"prompt":"olá"}`)); isErr {
		t.Fatal("falhou sem ferramentas remotas")
	}
	b, _ = os.ReadFile(rec)
	got.Token = false
	json.Unmarshal(b, &got)
	if strings.Contains(strings.Join(got.Args, " "), "mcp_servers") || got.Token || !strings.Contains(got.Prompt, "NO access") {
		t.Errorf("sem projeto: args=%v token=%v pedido=%q", got.Args, got.Token, got.Prompt)
	}
	if id, _ := evs.list()[len(evs.list())-1]["id"].(string); !strings.HasPrefix(id, "codex-") {
		t.Errorf("sem id da chamada devia ser gerado um: %q", id)
	}
}

// A ferramenta chega ao Claude pelo servidor MCP, e uma chamada cancelada
// (o utilizador interrompeu o pedido) para o Codex.
func TestCodexToolOverMCP(t *testing.T) {
	t.Setenv(envFakeCodex, filepath.Join(t.TempDir(), "codex.json"))
	m, err := newMCPServer(t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer m.ln.Close()
	var evs codexEvents
	h, p, id := filesFixture(t)
	sess := &mcpSession{changes: h.trackFiles(p, id, EngineClaude, false)}
	args, cleanup, err := m.mcpArgs(turnTools{codex: &CodexCLI{Bin: os.Args[0]}, codexOpen: true, codexDir: p.Dir, session: sess, emit: evs.emit})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	line := strings.Join(args, " ")
	if !strings.Contains(line, "mcp__agents__codex") {
		t.Fatalf("a ferramenta do Codex não foi autorizada: %s", line)
	}
	var cfg struct {
		Servers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	b, _ := os.ReadFile(args[1])
	json.Unmarshal(b, &cfg)
	token := cfg.Servers[AgentsServerName].Env[EnvMCPToken]
	if token == "" {
		t.Fatalf("configuração MCP sem o servidor de agentes: %s", b)
	}

	c, err := net.Dial("tcp", m.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	read := func() map[string]any {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(20 * time.Second))
		l, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		json.Unmarshal(l, &v)
		return v
	}
	fmt.Fprintf(c, "%s\n", token)
	fmt.Fprintln(c, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if l, _ := json.Marshal(read()); !strings.Contains(string(l), `"name":"codex"`) || !strings.Contains(string(l), `"readOnlyHint":true`) {
		t.Fatalf("tools/list = %s", l)
	}
	fmt.Fprintln(c, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"codex","arguments":{"description":"d","prompt":"criar nota local"},"_meta":{"claudecode/toolUseId":"toolu_9"}}}`)
	res := read()["result"].(map[string]any)
	if res["isError"] != false || !strings.Contains(fmt.Sprint(res["content"]), "AZUL") {
		t.Fatalf("resultado = %v", res)
	}
	if evs.list()[0]["id"] != "toolu_9" {
		t.Fatalf("o agente não ficou com o id da chamada do Claude: %v", evs.list()[0])
	}
	files := listed(t, h, p, id)
	if len(files) != 1 || files[0].Path != filepath.Join(p.Dir, "nota.txt") || files[0].Engine != "agent" {
		t.Fatalf("alterações do agente na conversa do Claude: %+v", files)
	}

	start := time.Now()
	fmt.Fprintln(c, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"codex","arguments":{"description":"d","prompt":"ESPERA"}}}`)
	time.Sleep(time.Second)
	fmt.Fprintln(c, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`)
	res = read()["result"].(map[string]any)
	if res["isError"] != true || time.Since(start) > 20*time.Second {
		t.Fatalf("cancelar não parou o Codex: %v (%s)", res, time.Since(start))
	}
	all := evs.list()
	if last := all[len(all)-1]; last["event"] != "done" || last["status"] != "stopped" {
		t.Fatalf("último evento = %v", last)
	}
}

// sameDir compara duas pastas sem ligar a atalhos nem a maiúsculas (Windows).
func sameDir(a, b string) bool {
	ra, _ := filepath.EvalSymlinks(a)
	rb, _ := filepath.EvalSymlinks(b)
	return ra != "" && strings.EqualFold(ra, rb)
}

// Uma conversa inteira com o Codex como motor: criar, continuar, reabrir.
func TestCodexConversation(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "codex.json")
	t.Setenv(envFakeCodex, rec)
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	be := &fakeBackend{}
	h := New(Config{PSK: testPSK, Store: st, Backend: be, Codex: &CodexCLI{Bin: os.Args[0]}})
	a, b := net.Pipe()
	go h.ServeConn(b)
	sc, err := secure.Client(a, testPSK)
	if err != nil {
		t.Fatal(err)
	}
	lc := link.New(sc)
	go lc.Serve()
	t.Cleanup(func() { lc.Close() })

	type record struct {
		Args   []string `json:"args"`
		Prompt string   `json:"prompt"`
		Cwd    string   `json:"cwd"`
	}
	last := func() (record, string) {
		var r record
		b, _ := os.ReadFile(rec)
		json.Unmarshal(b, &r)
		return r, strings.Join(r.Args, " ")
	}

	var inf CodexInfo
	if err := call(t, lc, "codex.info", nil, &inf, nil); err != nil || inf.Version != "codex-cli 9.9.9" || inf.Default != "gpt-teste" || len(inf.Models) != 2 || inf.Models[1].Slug != "gpt-rapido" {
		t.Fatalf("codex.info = %+v (%v)", inf, err)
	}

	var p Project
	if err := call(t, lc, "project.create", map[string]string{"name": "Codex"}, &p, nil); err != nil {
		t.Fatal(err)
	}

	// O que o pedido não pode: modelo ou esforço que o Codex não tem, bifurcar, PDF.
	for name, req := range map[string]ChatRequest{
		"modelo":  {Project: p.ID, Prompt: "x", Engine: "codex", Model: "gpt-inventado"},
		"esforço": {Project: p.ID, Prompt: "x", Engine: "codex", Model: "gpt-rapido", Effort: "ultra"},
		"motor":   {Project: p.ID, Prompt: "x", Engine: "gemini"},
		"pdf":     {Project: p.ID, Prompt: "x", Engine: "codex", Attachments: []Attachment{{Name: "a.pdf", MediaType: "application/pdf", Data: []byte("%PDF")}}},
	} {
		if err := call(t, lc, "chat.send", req, nil, nil); err == nil {
			t.Errorf("%s: o pedido devia ter sido recusado", name)
		}
	}

	var events []map[string]any
	var r1 TurnResult
	req := ChatRequest{Project: p.ID, Prompt: "Qual é o segredo?", Engine: "codex", Model: "gpt-rapido", Effort: "medium", TitlePrefix: "[WS]",
		Attachments: []Attachment{{Name: "nota.txt", MediaType: "text/plain", Data: []byte("uma nota")}, {Name: "ecra.png", MediaType: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}}}}
	err = call(t, lc, "chat.send", req, &r1, func(c []byte) {
		var ev map[string]any
		json.Unmarshal(c, &ev)
		events = append(events, ev)
	})
	if err != nil {
		t.Fatal(err)
	}
	if r1.Text != "O segredo é AZUL." || r1.IsError || r1.SessionID == "" {
		t.Fatalf("resultado = %+v", r1)
	}
	if events[0]["type"] != "compilot_session" || events[0]["engine"] != "codex" || events[0]["session_id"] != r1.SessionID {
		t.Fatalf("primeiro evento = %v", events[0])
	}
	// Os eventos chegam à interface com a forma dos do Claude Code.
	var shape []string
	for _, ev := range events[1:] {
		b, _ := json.Marshal(ev)
		switch {
		case strings.Contains(string(b), `"message_start"`):
			shape = append(shape, "início")
		case strings.Contains(string(b), `"text_delta"`):
			shape = append(shape, "texto")
		case strings.Contains(string(b), `"tool_use"`):
			shape = append(shape, "ferramenta")
			if strings.Contains(string(b), "não deve aparecer") {
				t.Error("o conteúdo de um ficheiro foi para a interface")
			}
		default:
			t.Errorf("evento inesperado: %s", b)
		}
	}
	if got := strings.Join(shape, " "); got != "início texto ferramenta ferramenta início texto" {
		t.Fatalf("eventos = %s", got)
	}
	r, line := last()
	if strings.Contains(line, "resume") || strings.Contains(line, "--ephemeral") || !strings.Contains(line, "-m gpt-rapido") || !strings.Contains(line, `model_reasoning_effort="medium"`) ||
		!strings.Contains(line, "developer_instructions=") || !strings.Contains(line, `sandbox_mode="read-only"`) || !strings.Contains(line, "--image ") || r.Args[len(r.Args)-1] != "-" {
		t.Errorf("primeiro pedido: %s", line)
	}
	if !sameDir(r.Cwd, p.Dir) {
		t.Errorf("o Codex correu em %s e não na pasta do projeto %s", r.Cwd, p.Dir)
	}
	if !strings.HasPrefix(r.Prompt, "Qual é o segredo?") || !strings.Contains(r.Prompt, `<file name="nota.txt">`) || !strings.Contains(r.Prompt, "uma nota") {
		t.Errorf("pedido = %q", r.Prompt)
	}
	if len(be.turns) != 0 {
		t.Fatal("a conversa do Codex passou pelo Claude")
	}

	var ss []Session
	if err := call(t, lc, "session.list", map[string]string{"project": p.ID}, &ss, nil); err != nil || len(ss) != 1 {
		t.Fatalf("session.list: %v %v", ss, err)
	}
	if ss[0].ID != r1.SessionID || ss[0].Engine != "codex" || ss[0].Thread != "t1" || ss[0].Title != "[WS] Qual é o segredo?" {
		t.Fatalf("conversa no índice = %+v", ss[0])
	}

	// Continuar: retoma a conversa do Codex, e o motor é o da conversa (o do pedido não conta).
	var r2 TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Session: r1.SessionID, Prompt: "e agora?", Engine: "claude"}, &r2, nil); err != nil {
		t.Fatal(err)
	}
	r, line = last()
	if r2.SessionID != r1.SessionID || !strings.Contains(line, "exec resume") || len(r.Args) < 2 || r.Args[len(r.Args)-2] != "t1" || len(be.turns) != 0 {
		t.Fatalf("continuação: %+v | %s", r2, line)
	}

	var msgs []Message
	if err := call(t, lc, "session.history", map[string]string{"session": r1.SessionID}, &msgs, nil); err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 4 || msgs[0].Role != "user" || msgs[0].Text != "Qual é o segredo?" || msgs[1].Role != "assistant" || msgs[1].Text != "Vou ler o ficheiro.\n\nO segredo é AZUL." || msgs[2].Text != "e agora?" || msgs[0].Time.IsZero() || msgs[1].Time.Before(msgs[0].Time) {
		t.Fatalf("histórico = %+v", msgs)
	}

	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Session: r1.SessionID, Prompt: "cópia", Fork: true}, nil, nil); err == nil {
		t.Error("bifurcar uma conversa do Codex devia falhar")
	}
	if err := call(t, lc, "remote.set", map[string]any{"session": r1.SessionID, "enabled": true}, nil, nil); err == nil || !strings.Contains(err.Error(), "Claude") {
		t.Errorf("controlo remoto numa conversa do Codex: %v", err)
	}

	// Uma falha do Codex chega como erro, e a conversa que ele já criou fica no índice.
	err = call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "FALHA", Engine: "codex"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "quota esgotada") {
		t.Fatalf("falha do Codex: %v", err)
	}
	call(t, lc, "session.list", map[string]string{"project": p.ID}, &ss, nil)
	if len(ss) != 2 {
		t.Fatalf("depois da falha: %d conversas", len(ss))
	}

	// Uma conversa do Claude continua a ser do Claude, peça o pedido o que pedir.
	var rc TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "ola"}, &rc, nil); err != nil {
		t.Fatal(err)
	}
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Session: rc.SessionID, Prompt: "mais", Engine: "codex"}, nil, nil); err != nil || len(be.turns) != 2 {
		t.Fatalf("conversa do Claude: %v, %d turnos", err, len(be.turns))
	}

	// Apagar leva o registo que o hub guardava.
	path := h.codexPath(r1.SessionID)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("registo da conversa: %v", err)
	}
	if err := call(t, lc, "session.delete", map[string]string{"session": r1.SessionID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("o registo da conversa ficou depois de ela ser apagada")
	}
}
