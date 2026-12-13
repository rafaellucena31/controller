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
)

// O binário de testes faz de Codex CLI quando esta variável aponta para um
// ficheiro: grava lá o que recebeu e escreve os eventos que o Codex escreveria.
const envFakeCodex = "COMPILOT_FAKE_CODEX"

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
	rec, _ := json.Marshal(map[string]any{"args": os.Args[1:], "prompt": string(prompt), "token": os.Getenv(EnvMCPToken) != ""})
	os.WriteFile(out, rec, 0o600)
	if strings.Contains(string(prompt), "ESPERA") {
		time.Sleep(time.Minute) // até ser cancelado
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
	}
	b, _ := os.ReadFile(rec)
	json.Unmarshal(b, &got)
	line := strings.Join(got.Args, " ")
	for _, want := range []string{"exec --json --ephemeral", "--ignore-user-config", "--sandbox read-only", `approval_policy="never"`, "-m gpt-teste", `model_reasoning_effort="low"`,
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
	if line := strings.Join(got.Args, " "); !strings.Contains(line, "--sandbox danger-full-access") || !strings.Contains(line, "-C "+run.dir) || !strings.Contains(line, `approval_policy="never"`) {
		t.Errorf("modo aberto: %s", line)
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
	args, cleanup, err := m.mcpArgs(turnTools{codex: &CodexCLI{Bin: os.Args[0]}, emit: evs.emit})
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
	fmt.Fprintln(c, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"codex","arguments":{"description":"d","prompt":"p"},"_meta":{"claudecode/toolUseId":"toolu_9"}}}`)
	res := read()["result"].(map[string]any)
	if res["isError"] != false || !strings.Contains(fmt.Sprint(res["content"]), "AZUL") {
		t.Fatalf("resultado = %v", res)
	}
	if evs.list()[0]["id"] != "toolu_9" {
		t.Fatalf("o agente não ficou com o id da chamada do Claude: %v", evs.list()[0])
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
