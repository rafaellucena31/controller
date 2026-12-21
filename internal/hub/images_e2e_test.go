package hub

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"app/internal/link"
	"app/internal/secure"
	"app/internal/tools"
)

// imageBackend faz de Claude Code num pedido verdadeiro: lê o --mcp-config que
// o hub lhe dá, liga-se à ponte das ferramentas da máquina e chama show_image,
// como o modelo faria. Depois repete o resultado como o Claude Code o repete
// nos eventos (com os bytes da imagem lá dentro).
type imageBackend struct {
	mu      sync.Mutex
	content []map[string]any // o que o modelo recebeu da ferramenta
	err     error
}

func (b *imageBackend) Run(ctx context.Context, t Turn, emit func([]byte)) (TurnResult, error) {
	content, err := b.callTool(t, "show_image", `{"path":"grafico.png"}`)
	b.mu.Lock()
	b.content, b.err = content, err
	b.mu.Unlock()
	if err != nil {
		return TurnResult{}, err
	}
	var blocks []map[string]any
	for _, c := range content {
		if c["type"] == "image" {
			blocks = append(blocks, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": c["mimeType"], "data": c["data"]}})
		} else {
			blocks = append(blocks, c)
		}
	}
	ev, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user",
		"content": []map[string]any{{"type": "tool_result", "tool_use_id": "toolu_e2e", "content": blocks}}}})
	emit(ev)
	return TurnResult{SessionID: t.SessionID, Text: "aqui está"}, nil
}

func (b *imageBackend) callTool(t Turn, name, args string) ([]map[string]any, error) {
	var path string
	for i, a := range t.ExtraArgs {
		if a == "--mcp-config" && i+1 < len(t.ExtraArgs) {
			path = t.ExtraArgs[i+1]
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("o pedido não trouxe as ferramentas da máquina")
	}
	var cfg struct {
		Servers map[string]struct {
			Args []string          `json:"args"`
			Env  map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	srv, ok := cfg.Servers[MCPServerName]
	if !ok || len(srv.Args) != 2 {
		return nil, errors.New("sem o servidor das ferramentas da máquina")
	}
	c, err := net.Dial("tcp", srv.Args[1])
	if err != nil {
		return nil, err
	}
	defer c.Close()
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `,"_meta":{"claudecode/toolUseId":"toolu_e2e"}}}`
	if _, err := c.Write([]byte(srv.Env[EnvMCPToken] + "\n" + req + "\n")); err != nil {
		return nil, err
	}
	line, err := bufio.NewReaderSize(c, 1<<20).ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var resp struct {
		Result struct {
			Content []map[string]any `json:"content"`
			IsError bool             `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, err
	}
	if resp.Result.IsError {
		return nil, errors.New("a ferramenta falhou")
	}
	return resp.Result.Content, nil
}

// De ponta a ponta, por um chat.send: o modelo mostra uma imagem da máquina,
// quem acompanha o pedido recebe o aviso (sem os bytes, nem no aviso nem no
// resultado da ferramenta), e os bytes vêm por image.get.
func TestImagesInAChat(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	root := t.TempDir()
	// Maior do que o limite do modelo nos lados, para ele receber outra versão.
	data := testPNG(t, 2000, 300)
	os.WriteFile(filepath.Join(root, "grafico.png"), data, 0600)
	set, err := tools.New([]string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}

	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	be := &imageBackend{}
	h := New(Config{PSK: testPSK, Store: st, Backend: be, MaxFails: 2})
	a, b := net.Pipe()
	go h.ServeConn(b)
	sc, err := secure.Client(a, testPSK)
	if err != nil {
		t.Fatal(err)
	}
	lc := link.New(sc)
	// Quem faz o pedido é também a máquina: o hub pede-lhe as ferramentas.
	var asked []byte
	lc.Handle("tool.list", func(_ context.Context, q []byte, _ func([]byte) error) ([]byte, error) {
		asked = append([]byte(nil), q...)
		return json.Marshal(append(set.List(), set.ImageSpecs()...))
	})
	lc.Handle("tool.invoke", func(ctx context.Context, q []byte, stream func([]byte) error) ([]byte, error) {
		var c ToolCall
		if err := json.Unmarshal(q, &c); err != nil {
			return nil, err
		}
		res := ToolResult{Host: "PC"}
		var img *tools.Image
		if res.Text, img, res.IsError = set.InvokeImage(ctx, c.Name, c.Arguments); img != nil {
			if err := stream(img.Data); err != nil {
				return nil, err
			}
			res.Images = []ToolImage{{Name: img.Name, MediaType: img.MediaType, Size: len(img.Data)}}
		}
		return json.Marshal(res)
	})
	go lc.Serve()
	t.Cleanup(func() {
		lc.Close()
		if h.mcp != nil {
			h.mcp.ln.Close()
		}
	})

	inst := "instancia-a"
	if err := call(t, lc, "hub.hello", map[string]string{"instance": inst}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var info Info
	if err := call(t, lc, "hub.info", nil, &info, nil); err != nil || !strings.Contains(","+strings.Join(info.Features, ",")+",", ",images,") {
		t.Fatalf("hub.info sem images: %v %v", info.Features, err)
	}
	p, err := st.CreateProject("Imagens", "", inst)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var events []string
	var result TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "mostra o gráfico"}, &result, func(ev []byte) {
		mu.Lock()
		events = append(events, string(ev))
		mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	if be.err != nil {
		t.Fatal(be.err)
	}
	if !strings.Contains(string(asked), `"images":true`) {
		t.Errorf("o hub pediu as ferramentas com %s", asked)
	}

	// O modelo recebeu a imagem reduzida e o texto.
	if len(be.content) != 2 || be.content[0]["type"] != "image" || be.content[0]["mimeType"] != "image/jpeg" || be.content[1]["type"] != "text" {
		t.Fatalf("o modelo recebeu %d blocos", len(be.content))
	}
	seen, _ := base64.StdEncoding.DecodeString(be.content[0]["data"].(string))
	if w, hgt := tools.ImageSize(seen); w != modelImageSide || hgt != 235 {
		t.Errorf("o modelo viu %dx%d", w, hgt)
	}

	// Quem acompanha o pedido recebeu o aviso, uma vez, sem bytes.
	var ref ImageRef
	notices := 0
	for _, ev := range events {
		var e struct {
			Type      string   `json:"type"`
			Image     ImageRef `json:"image"`
			ToolUseID string   `json:"tool_use_id"`
		}
		json.Unmarshal([]byte(ev), &e)
		switch e.Type {
		case "compilot_image":
			notices++
			ref = e.Image
			if e.ToolUseID != "toolu_e2e" {
				t.Errorf("aviso sem a chamada: %s", ev)
			}
		case "user":
			// O resultado da ferramenta segue sem os bytes que o modelo viu.
			if strings.Contains(ev, be.content[0]["data"].(string)[:64]) || !strings.Contains(ev, `"media_type":"image/jpeg"`) {
				t.Errorf("o resultado da ferramenta seguiu com %d bytes", len(ev))
			}
		}
		if len(ev) > 4000 {
			t.Errorf("um evento de %d bytes foi para a app", len(ev))
		}
	}
	if notices != 1 || ref.Name != "grafico.png" || ref.MediaType != "image/png" || ref.Size != len(data) || ref.Width != 2000 || ref.Height != 300 || ref.Host != "PC" {
		t.Fatalf("avisos=%d ficha=%+v", notices, ref)
	}

	// Os bytes são os do ficheiro, não os que o modelo viu.
	var block struct {
		Data []byte
		EOF  bool
		Size int
	}
	if err := call(t, lc, "image.get", map[string]any{"id": ref.ID, "offset": 0}, &block, nil); err != nil || !block.EOF || block.Size != len(data) || string(block.Data) != string(data) {
		t.Fatalf("image.get: %v (%d bytes)", err, len(block.Data))
	}
	// Outra instância não lhe chega.
	if err := h.imageGetAs(t, "instancia-b", ref.ID); err == nil || err.Error() != "imagem desconhecida" {
		t.Errorf("outra instância: %v", err)
	}
	// Fica registada na conversa, e sai com ela.
	if imgs := h.sessionImages(result.SessionID); len(imgs) != 1 || imgs[0].ID != ref.ID {
		t.Fatalf("registo %+v", imgs)
	}
	// O Claude Code guarda o que o modelo viu numa pasta ao lado da conversa: sai com ela.
	claudeDir := filepath.Join(home, ".claude", "projects", encodeDir(p.Dir))
	seenFile := filepath.Join(claudeDir, result.SessionID, "tool-results", "mcp-remote-blob-1.jpg")
	other := filepath.Join(claudeDir, NewSessionID(), "tool-results", "mcp-remote-blob-2.jpg")
	for _, f := range []string{seenFile, other, filepath.Join(claudeDir, result.SessionID+".jsonl")} {
		os.MkdirAll(filepath.Dir(f), 0700)
		os.WriteFile(f, seen, 0600)
	}
	if err := call(t, lc, "session.delete", map[string]string{"session": result.SessionID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, result.SessionID)); !os.IsNotExist(err) {
		t.Errorf("a pasta com o que o modelo viu ficou: %v", err)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, result.SessionID+".jsonl")); !os.IsNotExist(err) {
		t.Errorf("o registo da conversa ficou: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a pasta de outra conversa foi apagada: %v", err)
	}
	if err := call(t, lc, "image.get", map[string]any{"id": ref.ID, "offset": 0}, nil, nil); err == nil {
		t.Error("a imagem ficou depois de a conversa ser apagada")
	}
}

func (h *Hub) imageGetAs(t *testing.T, inst, id string) error {
	t.Helper()
	req, _ := json.Marshal(map[string]any{"id": id, "offset": 0})
	_, err := h.imageGet(inst, req)
	return err
}

// Um id que não é um UUID não apaga pastas: nem a do projeto, nem a de cima.
func TestRemoveTranscriptOnlyItsOwnFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	project := filepath.Join(home, "projeto")
	dir := filepath.Join(home, ".claude", "projects", encodeDir(project))
	keep := filepath.Join(dir, "memory", "nota.md")
	os.MkdirAll(filepath.Dir(keep), 0700)
	os.WriteFile(keep, []byte("x"), 0600)
	for _, id := range []string{"", ".", "..", "memory", `..\..`, "../..", "a/b"} {
		removeTranscript(project, id)
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("id %q apagou o que não devia: %v", id, err)
		}
	}
}
