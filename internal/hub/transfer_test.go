package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/link"
	"github.com/rafaellucena31/controller/internal/tools"
)

// copyRig é um pedido com ferramentas de cópia: hub e remote são as pastas de
// cada lado. hook, se existir, vê cada operação antes de o agent a fazer.
type copyRig struct {
	t           *testing.T
	hub, remote string
	set         *tools.Set // o lado do agent
	s           *mcpSession
	mu          sync.Mutex
	hook        func(ToolCall)
	ops         []string
}

func newCopyRig(t *testing.T, write bool) *copyRig {
	t.Helper()
	r := &copyRig{t: t, hub: t.TempDir(), remote: t.TempDir()}
	var err error
	if r.set, err = tools.New([]string{r.remote}, nil); err != nil {
		t.Fatal(err)
	}
	r.set.Write = write
	files, err := tools.New([]string{r.hub}, nil)
	if err != nil {
		t.Fatal(err)
	}
	files.Write = true
	list, _ := json.Marshal(r.set.List())
	r.s = &mcpSession{tools: list, files: files, patient: true}
	r.connect()
	return r
}

// connect liga (ou religa) o agent e devolve o lado dele.
func (r *copyRig) connect() *link.Conn {
	agent, hubSide := agentLink(r.t, func(c ToolCall) (ToolResult, error) {
		r.mu.Lock()
		hook := r.hook
		r.ops = append(r.ops, strings.TrimPrefix(c.Name, tools.TransferPrefix))
		r.mu.Unlock()
		if hook != nil {
			hook(c)
		}
		text, isErr := r.set.Invoke(context.Background(), c.Name, c.Arguments)
		return ToolResult{Text: text, IsError: isErr}, nil
	})
	r.s.retarget(hubSide, "")
	return agent
}

func (r *copyRig) setHook(f func(ToolCall)) {
	r.mu.Lock()
	r.hook = f
	r.mu.Unlock()
}

func (r *copyRig) run(name, hubPath, remotePath string, overwrite bool) (string, bool) {
	args, _ := json.Marshal(map[string]any{"hub_path": hubPath, "remote_path": remotePath, "overwrite": overwrite})
	return r.s.copyTool(context.Background(), name, args)
}

func (r *copyRig) noTemps() {
	r.t.Helper()
	for _, dir := range []string{r.hub, r.remote} {
		if m, _ := filepath.Glob(filepath.Join(dir, tools.TransferTempGlob)); len(m) != 0 {
			r.t.Errorf("ficaram temporários: %v", m)
		}
	}
}

func noise(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(int64(n))).Read(b)
	return b
}

func TestCopyRoundTrip(t *testing.T) {
	r := newCopyRig(t, true)
	for name, data := range map[string][]byte{
		"livro.xlsx": noise(2*tools.TransferBlock + 123), "certo.bin": noise(tools.TransferBlock), "vazio.bin": {},
	} {
		os.WriteFile(filepath.Join(r.hub, name), data, 0o644)
		text, isErr := r.run(tools.UploadTool, name, "sub/"+name, false)
		if isErr || !strings.Contains(text, "sha256: ") {
			t.Fatalf("upload de %s: %s", name, text)
		}
		if text, isErr := r.run(tools.DownloadTool, "volta/"+name, "sub/"+name, false); isErr {
			t.Fatalf("download de %s: %s", name, text)
		}
		for _, p := range []string{filepath.Join(r.remote, "sub", name), filepath.Join(r.hub, "volta", name)} {
			if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, data) {
				t.Errorf("%s: %d bytes, %v; queria %d", p, len(got), err, len(data))
			}
		}
	}
	r.noTemps()
}

func TestCopyOverwrite(t *testing.T) {
	r := newCopyRig(t, true)
	h, rm := filepath.Join(r.hub, "a.bin"), filepath.Join(r.remote, "a.bin")
	os.WriteFile(h, []byte("do hub"), 0o644)
	os.WriteFile(rm, []byte("remoto"), 0o644)
	for _, name := range []string{tools.UploadTool, tools.DownloadTool} {
		if text, isErr := r.run(name, "a.bin", "a.bin", false); !isErr || !strings.Contains(text, "already exists") {
			t.Fatalf("%s por cima = %s", name, text)
		}
	}
	a, _ := os.ReadFile(h)
	b, _ := os.ReadFile(rm)
	if string(a) != "do hub" || string(b) != "remoto" {
		t.Fatalf("um destino mudou: %q %q", a, b)
	}
	if text, isErr := r.run(tools.UploadTool, "a.bin", "a.bin", true); isErr {
		t.Fatal(text)
	}
	if b, _ = os.ReadFile(rm); string(b) != "do hub" {
		t.Fatalf("overwrite não substituiu: %q", b)
	}
	r.noTemps()
}

func TestCopyRefused(t *testing.T) {
	r := newCopyRig(t, true)
	out := filepath.Join(t.TempDir(), "fora.bin")
	os.WriteFile(out, []byte("x"), 0o644)
	os.WriteFile(filepath.Join(r.hub, "a.bin"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(r.remote, "a.bin"), []byte("x"), 0o644)
	for _, c := range []struct{ name, hub, remote string }{
		{tools.UploadTool, out, "b.bin"}, {tools.UploadTool, "a.bin", out + "2"},
		{tools.UploadTool, "a.bin", ".git/config"}, {tools.UploadTool, "a.bin", ".controller/x"},
		{tools.DownloadTool, "b.bin", out}, {tools.DownloadTool, out + "2", "a.bin"},
		{tools.DownloadTool, ".git/config", "a.bin"}, {tools.DownloadTool, ".controller/x", "a.bin"},
		{tools.UploadTool, "", "b.bin"}, {tools.UploadTool, "nada.bin", "b.bin"},
	} {
		if text, isErr := r.run(c.name, c.hub, c.remote, false); !isErr {
			t.Errorf("%s %q %q passou: %s", c.name, c.hub, c.remote, text)
		}
	}

	// Só de leitura: não há upload, nem que o modelo o chame na mesma. E mesmo
	// que a lista dissesse que há, o agent recusa.
	ro := newCopyRig(t, false)
	os.WriteFile(filepath.Join(ro.hub, "a.bin"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(ro.remote, "b.bin"), []byte("y"), 0o644)
	if text, isErr := ro.run(tools.UploadTool, "a.bin", "a.bin", false); !isErr || !strings.Contains(text, "not available") {
		t.Errorf("upload só de leitura = %s", text)
	}
	if text, isErr := ro.run(tools.DownloadTool, "b.bin", "b.bin", false); isErr {
		t.Errorf("download só de leitura = %s", text)
	}
	ro.s.tools = r.s.tools
	if text, isErr := ro.run(tools.UploadTool, "a.bin", "a.bin", false); !isErr || !strings.Contains(text, "read-only") {
		t.Errorf("upload recusado pelo agent = %s", text)
	}
	if _, err := os.Stat(filepath.Join(ro.remote, "a.bin")); err == nil {
		t.Error("o upload só de leitura escreveu")
	}
	r.noTemps()
	ro.noTemps()
}

// As operações internas não são do modelo, e sem acesso ao hub a chamada é
// recusada.
func TestCopyThroughMCP(t *testing.T) {
	r := newCopyRig(t, true)
	os.WriteFile(filepath.Join(r.hub, "a.bin"), []byte{0, 1}, 0o644)
	m := &mcpServer{log: t.Logf}
	ask := func(name, args string) string {
		var out string
		m.handle(context.Background(), r.s, rpcRequest{ID: json.RawMessage("1"), Method: "tools/call",
			Params: json.RawMessage(`{"name":"` + name + `","arguments":` + args + `}`)}, func(resp rpcResponse) {
			b, _ := json.Marshal(resp.Result)
			out = string(b)
		})
		return out
	}
	if out := ask("transfer.stat", `{"path":"a.bin"}`); !strings.Contains(out, "unknown tool") || len(r.ops) != 0 {
		t.Fatalf("operação interna = %s (o agent viu %v)", out, r.ops)
	}
	const up = `{"hub_path":"a.bin","remote_path":"a.bin"}`
	if out := ask(tools.UploadTool, up); !strings.Contains(out, "copied and verified") {
		t.Fatalf("upload = %s", out)
	}
	r.s.files = nil
	if out := ask(tools.UploadTool, up); !strings.Contains(out, "not available") {
		t.Fatalf("upload sem acesso ao hub = %s", out)
	}
}

// Uma origem que muda a meio da cópia é apanhada pelo SHA-256.
func TestCopySourceChanges(t *testing.T) {
	r := newCopyRig(t, true)
	src := filepath.Join(r.remote, "a.bin")
	os.WriteFile(src, noise(tools.TransferBlock*2), 0o644)
	dst := filepath.Join(r.hub, "a.bin")
	os.WriteFile(dst, []byte("antigo"), 0o644)
	var once sync.Once
	r.setHook(func(c ToolCall) {
		if c.Name == "transfer.read" {
			once.Do(func() { os.WriteFile(src, make([]byte, tools.TransferBlock*2), 0o644) })
		}
	})
	if text, isErr := r.run(tools.DownloadTool, "a.bin", "a.bin", true); !isErr || !strings.Contains(text, "does not match") {
		t.Fatalf("origem alterada = %s", text)
	}
	if b, _ := os.ReadFile(dst); string(b) != "antigo" {
		t.Fatal("o destino mudou")
	}
	r.noTemps()
}

// A ligação cai em cada operação, antes ou depois de o agent a fazer: a cópia
// continua de onde ia e acaba certa.
func TestCopySurvivesDrop(t *testing.T) {
	old := reconnectWait
	defer func() { reconnectWait = old }()
	reconnectWait = 10 * time.Second
	data := noise(3*tools.TransferBlock + 7)
	for _, tc := range []struct {
		tool, op string
		after    bool // a operação chega ao fim, mas a resposta perde-se
	}{
		{tools.UploadTool, "begin", true}, {tools.UploadTool, "write", false}, {tools.UploadTool, "write", true},
		{tools.UploadTool, "commit", false}, {tools.UploadTool, "commit", true},
		{tools.DownloadTool, "stat", false}, {tools.DownloadTool, "read", false},
	} {
		name := tc.tool + "/" + tc.op
		if tc.after {
			name += "/feita"
		}
		t.Run(name, func(t *testing.T) {
			r := newCopyRig(t, true)
			src, dst := r.hub, r.remote
			if tc.tool == tools.DownloadTool {
				src, dst = dst, src
			}
			os.WriteFile(filepath.Join(src, "a.bin"), data, 0o644)
			agent := r.connect()
			dropped := false
			r.setHook(func(c ToolCall) {
				if dropped || c.Name != "transfer."+tc.op {
					return
				}
				dropped = true
				if tc.after {
					r.set.Invoke(context.Background(), c.Name, c.Arguments)
				}
				lc, _ := r.s.target()
				agent.Close()
				waitDown(t, lc)
				go func() {
					time.Sleep(50 * time.Millisecond)
					r.connect()
				}()
				time.Sleep(200 * time.Millisecond)
			})
			if text, isErr := r.run(tc.tool, "a.bin", "a.bin", false); isErr {
				t.Fatalf("depois da queda: %s", text)
			}
			if !dropped {
				t.Fatal("a ligação não chegou a cair")
			}
			if got, _ := os.ReadFile(filepath.Join(dst, "a.bin")); !bytes.Equal(got, data) {
				t.Fatalf("destino com %d bytes, queria %d", len(got), len(data))
			}
			if tc.op == "write" || tc.op == "read" {
				if n := strings.Count(strings.Join(r.ops, " "), tc.op); n != 5 {
					t.Errorf("%d blocos pedidos, queria 5 (4 e um repetido): %v", n, r.ops)
				}
			}
			time.Sleep(250 * time.Millisecond) // o agent caído acaba o que tinha
			r.noTemps()
		})
	}
}

// Cancelar o pedido apaga o temporário antes de o bilhete acabar.
func TestCopyCancelled(t *testing.T) {
	r := newCopyRig(t, true)
	os.WriteFile(filepath.Join(r.hub, "a.bin"), noise(4*tools.TransferBlock), 0o644)
	writing := make(chan struct{})
	var once sync.Once
	r.setHook(func(c ToolCall) {
		if c.Name == "transfer.write" {
			once.Do(func() { close(writing) })
			time.Sleep(50 * time.Millisecond)
		}
	})
	out := make(chan string, 1)
	go func() {
		text, _ := r.run(tools.UploadTool, "a.bin", "a.bin", false)
		out <- text
	}()
	<-writing
	r.s.endCopies()
	time.Sleep(100 * time.Millisecond)
	r.noTemps()
	if _, err := os.Stat(filepath.Join(r.remote, "a.bin")); err == nil {
		t.Error("o destino ficou a meio")
	}
	select {
	case text := <-out:
		if !strings.HasPrefix(text, "error: ") {
			t.Errorf("cópia cancelada = %s", text)
		}
	case <-time.After(time.Second):
		t.Fatal("a cópia não acabou")
	}
	if text, isErr := r.run(tools.UploadTool, "a.bin", "a.bin", false); !isErr || !strings.Contains(text, "ended") {
		t.Errorf("cópia depois do fim = %s", text)
	}
}

// Que acesso ao hub tem cada pedido, e o que isso faz à lista de ferramentas
// e às instruções, no Claude e no Codex.
func TestCopyAccess(t *testing.T) {
	remote := t.TempDir()
	set := &tools.Set{Roots: []string{remote}, Write: true}
	listing := func(specs []tools.Spec) *link.Conn {
		return linkPair(t, func(agent *link.Conn) {
			agent.Handle("tool.list", func(context.Context, []byte, func([]byte) error) ([]byte, error) { return json.Marshal(specs) })
		})
	}
	lc := listing(set.List())
	newHub := func(local, artifacts bool) *Hub {
		st, err := OpenStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return New(Config{Store: st, LocalTools: local, Artifacts: artifacts, Log: log.New(io.Discard, "", 0)})
	}
	for _, tc := range []struct {
		name             string
		local, artifacts bool
		mode             string
		want             string // "", "open" ou "artifacts"
	}{
		{"só conversa", false, false, "bypassPermissions", ""},
		{"tudo ligado", true, false, "bypassPermissions", "open"},
		{"tudo ligado a planear", true, false, "plan", ""},
		{"artefactos", false, true, "bypassPermissions", "artifacts"},
		{"os dois", true, true, "bypassPermissions", "open"},
		{"os dois a planear", true, true, "plan", "artifacts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHub(tc.local, tc.artifacts)
			dir := t.TempDir()
			outside := filepath.Join(t.TempDir(), "segredo.txt")
			os.WriteFile(outside, []byte("x"), 0o644)
			sess := &mcpSession{}
			args, cleanup, names, err := h.turnArgs(context.Background(), lc, "", dir, sess, nil, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			got := hasName(names, tools.UploadTool) && hasName(names, tools.DownloadTool)
			if got != (tc.want != "") || h.canCopy(tc.mode) != got || !hasName(names, "write_file") {
				t.Fatalf("ferramentas = %v", names)
			}
			text := strings.Join(args, "\n") + codexInstructions(true, sess)
			if n := strings.Count(text, "upload_file copies a file"); (n == 2) != got || (!got && n != 0) {
				t.Errorf("as instruções falam %d vezes da cópia", n)
			}
			if got && strings.Contains(text, "read it with the tools of one side") {
				t.Error("as instruções ainda mandam recriar o conteúdo")
			}
			if tc.want == "" {
				return
			}
			_, refused := sess.files.Invoke(context.Background(), "transfer.stat", json.RawMessage(`{"path":`+jsonString(outside)+`}`))
			if refused != (tc.want == "artifacts") {
				t.Errorf("ler fora da pasta: recusado=%v", refused)
			}
			if tc.want == "artifacts" && filepath.Base(sess.files.Roots[0]) != "artifacts" {
				t.Errorf("pasta = %s", sess.files.Roots[0])
			}
		})
	}

	// Um agent antigo não as tem: o hub não as oferece nem fala delas.
	var before []tools.Spec
	for _, sp := range set.List() {
		if !isCopyTool(sp.Name) {
			before = append(before, sp)
		}
	}
	h := newHub(true, false)
	args, cleanup, names, err := h.turnArgs(context.Background(), listing(before), "", t.TempDir(), &mcpSession{}, nil, "bypassPermissions")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if len(names) != len(before) || strings.Contains(strings.Join(args, "\n"), "upload_file") {
		t.Errorf("com um agent antigo = %v", names)
	}
}

func jsonString(s string) string { b, _ := json.Marshal(s); return string(b) }
