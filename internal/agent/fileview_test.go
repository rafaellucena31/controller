package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"app/internal/hub"
	"app/internal/tools"
)

// Do telemóvel ao ficheiro, com tudo verdadeiro menos o Claude: a app pede ao
// hub um ficheiro da lista da conversa e o hub lê-o no PC, com um bilhete só de
// leitura que o PC emite (e pode retirar).
func TestFileViewEndToEnd(t *testing.T) {
	// O hub ainda grava a hora a que as máquinas se desligam quando o teste
	// acaba: a pasta dele apaga-se sem exigir que já esteja parada.
	dir, err := os.MkdirTemp("", "fileview")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	st, err := hub.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Config{PSK: testPSK, Store: st, Backend: echoBackend{}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go h.Serve(ln)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const inst = "instancia-a-0001"

	code, elsewhere := t.TempDir(), t.TempDir()
	file := filepath.Join(code, "preco.ts")
	far := filepath.Join(elsewhere, "fora.txt")
	os.WriteFile(file, []byte("export const preco = 42;\n"), 0o600)
	os.WriteFile(far, []byte("fora do projeto"), 0o600)
	ts, err := tools.New([]string{code}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Sem Unrestricted: as pastas das definições são o limite.
	pc := &Server{Target: Target{HubAddr: ln.Addr().String(), PSK: testPSK, Instance: inst, Tools: ts}}
	pcUI := openUI(t, ctx, pc)
	phone := &Server{
		Target:  Target{HubAddr: ln.Addr().String(), PSK: testPSK, Instance: inst},
		Machine: &hub.Machine{ID: "maq-tel-0001", Name: "Telemóvel", Kind: hub.KindMobile},
	}
	phUI := openUI(t, ctx, phone)
	_, f := phUI.do("project.create", map[string]string{"name": "P"})
	var p hub.Project
	json.Unmarshal(f.Result, &p)
	share := func(mode string) {
		t.Helper()
		if _, f := pcUI.do("ui.machine", map[string]any{"id": "maq-als-0001", "name": "ALS EUPTFWW069", "host": "EUPTFWW069", "share": mode, "folders": map[string]string{p.ID: code}}); f.Error != "" {
			t.Fatal(f.Error)
		}
	}
	share("read")

	// Uma conversa do PC, com dois ficheiros na lista (como se as ferramentas
	// dele os tivessem escrito).
	chunks, f := phUI.do("chat.send", map[string]any{"project": p.ID, "prompt": "olá", "machine": "maq-als-0001"})
	if f.Error != "" {
		t.Fatal(f.Error)
	}
	var ev struct {
		Session string `json:"session_id"`
	}
	json.Unmarshal([]byte(chunks[0]), &ev)
	entries := map[string]map[string]any{}
	for _, path := range []string{file, far} {
		entries[path] = map[string]any{"path": path, "machine": "compilot", "instance": inst, "host": "EUPTFWW069", "action": "created", "count": 1, "engine": "agent"}
	}
	log, _ := json.Marshal(entries)
	logPath := filepath.Join(dir, "files", fmt.Sprintf("%x.json", sha256.Sum256([]byte(ev.Session))))
	os.MkdirAll(filepath.Dir(logPath), 0o700)
	if err := os.WriteFile(logPath, log, 0o600); err != nil {
		t.Fatal(err)
	}

	type view struct {
		Kind string `json:"kind"`
		Data []byte `json:"data"`
		From string `json:"from"`
		EOF  bool   `json:"eof"`
	}
	read := func(path string) (view, string) {
		t.Helper()
		_, f := phUI.do("session.file", map[string]any{"session": ev.Session, "path": path, "machine": "compilot", "host": "EUPTFWW069"})
		var v view
		json.Unmarshal(f.Result, &v)
		return v, f.Error
	}
	vias := func() int {
		pc.mu.Lock()
		defer pc.mu.Unlock()
		return len(pc.via)
	}
	before := vias()
	for i := 0; i < 3; i++ {
		v, fail := read(file)
		if fail != "" || v.Kind != "text" || string(v.Data) != "export const preco = 42;\n" || !v.EOF || v.From != "ALS EUPTFWW069" {
			t.Fatalf("leitura %d: %+v, %q", i, v, fail)
		}
	}
	// Três leituras, um bilhete: os dos pedidos a correr não são empurrados.
	if n := vias() - before; n != 1 {
		t.Fatalf("bilhetes emitidos para ler = %d, queria 1", n)
	}
	// O bilhete é do projeto: o que está fora das pastas dele não se lê.
	if _, fail := read(far); !strings.Contains(fail, "fora das pastas autorizadas") {
		t.Errorf("ficheiro fora das pastas: %q", fail)
	}

	// O PC deixa de aceitar outros dispositivos: o bilhete acaba e não há outro.
	share("")
	if _, fail := read(file); !strings.Contains(fail, "não deixou ler") || !strings.Contains(fail, "não aceita pedidos") {
		t.Errorf("com o PC fechado a outros dispositivos: %q", fail)
	}
	// Volta a aceitar: o hub pede um bilhete novo sozinho.
	share("read")
	if v, fail := read(file); fail != "" || string(v.Data) != "export const preco = 42;\n" {
		t.Errorf("depois de voltar a aceitar: %+v, %q", v, fail)
	}

	// O PC desliga-se: o ficheiro deixa de se poder ler, e diz-se porquê.
	pcUI.do("link.disconnect", nil)
	var fail string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, fail = read(file); strings.Contains(fail, "offline") {
			break
		}
	}
	if !strings.Contains(fail, "«ALS EUPTFWW069» está offline") {
		t.Errorf("com o PC desligado: %q", fail)
	}
}
