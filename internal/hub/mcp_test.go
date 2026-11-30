package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/link"
	"github.com/rafaellucena31/controller/internal/secure"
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
