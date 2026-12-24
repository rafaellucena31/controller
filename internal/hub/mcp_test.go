package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/link"
	"app/internal/secure"
)

// linkPair devolve o lado do hub e o lado do agent de um canal cifrado. setup
// regista os tratadores do agent antes de este começar a servir.
func linkPair(t *testing.T, setup func(agent *link.Conn)) (hubSide *link.Conn) {
	t.Helper()
	a, b := net.Pipe()
	var sa, sb *secure.Conn
	var ea, eb error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); sa, ea = secure.Client(a, testPSK) }()
	go func() { defer wg.Done(); sb, eb = secure.Server(b, testPSK) }()
	wg.Wait()
	if ea != nil || eb != nil {
		t.Fatalf("handshake: %v / %v", ea, eb)
	}
	agent, hubLc := link.New(sa), link.New(sb)
	setup(agent)
	go agent.Serve()
	go hubLc.Serve()
	t.Cleanup(func() { agent.Close(); hubLc.Close() })
	return hubLc
}

const fakeTools = `[{"name":"read_file","description":"lê","inputSchema":{"type":"object"}},{"name":"grep","description":"procura","inputSchema":{"type":"object"}}]`

func TestMCPServer(t *testing.T) {
	var got ToolCall
	hubLc := linkPair(t, func(agent *link.Conn) {
		agent.Handle("tool.invoke", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			json.Unmarshal(data, &got)
			if got.Name == "grep" {
				return json.Marshal(ToolResult{Text: "error: padrão inválido", IsError: true})
			}
			return json.Marshal(ToolResult{Text: "     1\tconteúdo remoto"})
		})
	})

	m, err := newMCPServer(t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer m.ln.Close()
	token, release := m.register(hubLc, json.RawMessage(fakeTools), "")

	// Um segredo errado não dá acesso a nada.
	bad, _ := net.Dial("tcp", m.ln.Addr().String())
	bad.Write([]byte("segredo-errado\n" + `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"))
	bad.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _ := bad.Read(make([]byte, 16)); n != 0 {
		t.Fatal("o servidor respondeu a um segredo errado")
	}
	bad.Close()

	c, err := net.Dial("tcp", m.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte(token + "\n"))
	r := bufio.NewReader(c)
	rpc := func(id int, method, params string) map[string]any {
		t.Helper()
		line := `{"jsonrpc":"2.0","id":` + string(rune('0'+id)) + `,"method":"` + method + `"`
		if params != "" {
			line += `,"params":` + params
		}
		c.Write([]byte(line + "}\n"))
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		resp, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		var out map[string]any
		if err := json.Unmarshal(resp, &out); err != nil {
			t.Fatalf("%s: resposta ilegível %s", method, resp)
		}
		return out
	}

	init := rpc(1, "initialize", `{"protocolVersion":"2025-06-18","capabilities":{}}`)
	if res, _ := init["result"].(map[string]any); res == nil || res["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %v", init)
	}
	// Notificações não têm resposta.
	c.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"))

	list := rpc(2, "tools/list", "")
	tl, _ := list["result"].(map[string]any)["tools"].([]any)
	if len(tl) != 2 {
		t.Fatalf("tools/list: %v", list)
	}

	call := rpc(3, "tools/call", `{"name":"read_file","arguments":{"path":"src/a.go"}}`)
	res, _ := call["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if res["isError"] != false || len(content) != 1 || !strings.Contains(content[0].(map[string]any)["text"].(string), "conteúdo remoto") {
		t.Fatalf("tools/call: %v", call)
	}
	if got.Name != "read_file" || !strings.Contains(string(got.Arguments), "src/a.go") {
		t.Fatalf("o agent recebeu %+v", got)
	}

	// Um erro da ferramenta chega ao Claude como resultado com isError.
	call = rpc(4, "tools/call", `{"name":"grep","arguments":{"pattern":"("}}`)
	if res, _ := call["result"].(map[string]any); res["isError"] != true {
		t.Fatalf("erro da ferramenta: %v", call)
	}
	if unk := rpc(5, "resources/list", ""); unk["error"] == nil {
		t.Fatalf("método desconhecido: %v", unk)
	}

	// Depois do turno, o segredo deixa de valer.
	release()
	if m.lookup(token) != nil {
		t.Fatal("o segredo continuou válido depois de release")
	}
}

func TestToolNames(t *testing.T) {
	names := toolNames(json.RawMessage(`[{"name":"read_file"},{"name":"mau,nome"},{"name":""},{"name":"grep"}]`))
	if strings.Join(names, " ") != "read_file grep" {
		t.Fatalf("nomes %v", names)
	}
	if toolNames(json.RawMessage(`lixo`)) != nil {
		t.Fatal("lista ilegível devia dar nil")
	}
}

// Com os artefactos ligados, o turno recebe a pasta de artefactos do hub (só
// ficheiros, sem comandos) e a configuração MCP é estrita mesmo sem agent.
func TestArtifactTurn(t *testing.T) {
	m, err := newMCPServer(t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer m.ln.Close()
	dir := t.TempDir()

	args, cleanup, err := m.mcpArgs(turnTools{artifacts: dir})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, "\x00")
	for _, want := range []string{"--strict-mcp-config", "mcp__hub__write_file", "Artifact", "NO access to the user's files"} {
		if !strings.Contains(joined, want) {
			t.Errorf("falta %q nos argumentos", want)
		}
	}
	rule, _ := readRule(dir)
	if !strings.Contains(joined, rule) || !strings.HasPrefix(rule, "Read(//") || !strings.HasSuffix(rule, "/**)") || strings.Contains(rule, `\`) {
		t.Errorf("regra de leitura %q em falta ou mal formada", rule)
	}
	if _, err := readRule(filepath.Join(dir, "a(b)")); err == nil {
		t.Error("uma pasta com parênteses devia ser recusada")
	}
	if strings.Contains(joined, "run_command") {
		t.Error("o hub não pode oferecer run_command")
	}
	if len(m.sessions) != 1 {
		t.Fatalf("sessões: %d", len(m.sessions))
	}
	var sess *mcpSession
	for _, s := range m.sessions {
		sess = s
	}
	rpc := func(method, params string) map[string]any {
		t.Helper()
		var out map[string]any
		m.handle(context.Background(), sess, rpcRequest{ID: json.RawMessage("1"), Method: method, Params: json.RawMessage(params)}, func(r rpcResponse) {
			b, _ := json.Marshal(r.Result)
			json.Unmarshal(b, &out)
		})
		return out
	}
	text := func(res map[string]any) string {
		c, _ := res["content"].([]any)
		if len(c) == 0 {
			return ""
		}
		s, _ := c[0].(map[string]any)["text"].(string)
		return s
	}
	if list := rpc("tools/list", `{}`); len(list["tools"].([]any)) != 4 {
		t.Fatalf("tools/list: %v", list)
	}
	if res := rpc("tools/call", `{"name":"write_file","arguments":{"path":"pagina.html","content":"<h1>ola</h1>"}}`); res["isError"] != false {
		t.Fatalf("write_file: %v", res)
	}
	if res := rpc("tools/call", `{"name":"read_file","arguments":{"path":"pagina.html"}}`); !strings.Contains(text(res), "<h1>ola</h1>") {
		t.Fatalf("read_file: %v", res)
	}
	outside, _ := json.Marshal(map[string]any{"name": "write_file", "arguments": map[string]string{"path": filepath.Join(filepath.Dir(dir), "fora.html"), "content": "x"}})
	if res := rpc("tools/call", string(outside)); res["isError"] != true {
		t.Fatalf("escrita fora da pasta de artefactos: %v", res)
	}
	if res := rpc("tools/call", `{"name":"run_command","arguments":{"command":"echo x"}}`); res["isError"] != true {
		t.Fatalf("run_command no hub: %v", res)
	}
	cleanup()
	if len(m.sessions) != 0 {
		t.Fatal("os segredos continuaram válidos depois do turno")
	}

	// Sem agent e sem artefactos: nenhum servidor, mas a configuração continua estrita.
	args, cleanup, err = m.mcpArgs(turnTools{})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	joined = strings.Join(args, "\x00")
	if !strings.Contains(joined, "--strict-mcp-config") || strings.Contains(joined, "--allowedTools") {
		t.Fatalf("argumentos sem ferramentas: %q", args)
	}

	// Com os conectores e as ferramentas embutidas ligados, a configuração deixa
	// de ser estrita e o Claude é avisado de que essas ferramentas são do hub.
	args, cleanup2, err := m.mcpArgs(turnTools{connectors: true, local: true})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	joined = strings.Join(args, " ")
	if strings.Contains(joined, "--strict-mcp-config") || !strings.Contains(joined, "act on the hub machine") {
		t.Fatalf("argumentos com tudo ligado: %q", args)
	}
}

// As skills do hub: só num pedido do dono, sem planeamento, e com as
// ferramentas embutidas ligadas.
func TestSkillGuidance(t *testing.T) {
	for _, tc := range []struct {
		name        string
		local, want bool
		mode        string
		sess        *mcpSession
	}{
		{"dono", true, true, "bypassPermissions", &mcpSession{}},
		{"sem sessão", true, true, "bypassPermissions", nil},
		{"convidado", true, false, "bypassPermissions", &mcpSession{guest: true}},
		{"plano", true, false, "plan", &mcpSession{}},
		{"sem ferramentas do hub", false, false, "bypassPermissions", &mcpSession{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := filesFixture(t)
			h.cfg.LocalTools = tc.local
			args, cleanup, _, err := h.turnArgs(t.Context(), nil, "", t.TempDir(), tc.sess, nil, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cleanup(); h.mcp.ln.Close() })
			if got := strings.Contains(strings.Join(args, " "), skillGuidance); got != tc.want {
				t.Fatalf("instruções das skills = %v, queria %v", got, tc.want)
			}
		})
	}
}

func TestBuiltinTools(t *testing.T) {
	init := []string{"Artifact", "ArtifactComments", "ArtifactData", "Read", "mcp__remote__read_file"}
	if bad := builtinTools(init, strings.Join(ArtifactTools, ",")); len(bad) != 0 {
		t.Fatalf("ferramentas pedidas dadas como a mais: %v", bad)
	}
	if bad := builtinTools(append(init, "Bash"), strings.Join(ArtifactTools, ",")); len(bad) != 1 || bad[0] != "Bash" {
		t.Fatalf("Bash devia ser recusado: %v", bad)
	}
	if bad := builtinTools(init, ""); len(bad) != 4 {
		t.Fatalf("sem ferramentas ligadas, todas as embutidas são a mais: %v", bad)
	}
}
