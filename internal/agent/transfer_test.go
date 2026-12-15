package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rafaellucena31/controller/internal/hub"
	"github.com/rafaellucena31/controller/internal/link"
	"github.com/rafaellucena31/controller/internal/secure"
	"github.com/rafaellucena31/controller/internal/tools"
)

// O log do agent diz que ficheiro foi copiado, mas nunca o conteúdo, nem uma
// linha por cada bloco.
func TestTransferLogHasNoContent(t *testing.T) {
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
	root := t.TempDir()
	var mu sync.Mutex
	var lines []string
	target := Target{Tools: &tools.Set{Roots: []string{root}, Write: true}, Logf: func(f string, v ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(f, v...))
		mu.Unlock()
	}}
	agent, hubSide := link.New(sa), link.New(sb)
	target.registerTools(agent)
	go agent.Serve()
	go hubSide.Serve()
	defer agent.Close()

	secret := []byte("conteudo-secreto")
	id := strings.Repeat("a", 32)
	for _, c := range []struct {
		op string
		a  tools.TransferArgs
	}{
		{"begin", tools.TransferArgs{Path: "a.bin", ID: id, Size: 16}},
		{"write", tools.TransferArgs{Path: "a.bin", ID: id, Data: secret}},
		{"write", tools.TransferArgs{Path: "a.bin", ID: id, Offset: -1, Data: secret}}, // falha: fica no log
		{"commit", tools.TransferArgs{Path: "a.bin", ID: id, Size: 1}},                 // SHA-256 errado
	} {
		args, _ := json.Marshal(c.a)
		data, _ := json.Marshal(hub.ToolCall{Name: tools.TransferPrefix + c.op, Arguments: args})
		if _, err := hubSide.Call(context.Background(), "tool.invoke", data, nil); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	all := strings.Join(lines, "\n")
	if strings.Contains(all, string(secret)) || strings.Contains(all, base64.StdEncoding.EncodeToString(secret)) {
		t.Errorf("o conteúdo foi para o log:\n%s", all)
	}
	if len(lines) != 3 || !strings.Contains(all, "a.bin") {
		t.Errorf("log com %d linhas, queria 3 (begin, o bloco que falhou e commit):\n%s", len(lines), all)
	}
	if _, err := os.Stat(filepath.Join(root, "a.bin")); err == nil {
		t.Error("o destino foi criado com o SHA-256 errado")
	}
}
