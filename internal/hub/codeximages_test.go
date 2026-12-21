package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Numa conversa do Codex, a imagem que ele gera (image_gen, gravada no hub e
// sem evento) chega a quem acompanha o pedido e fica na conversa. Uma imagem
// de um pedido anterior da mesma conversa não volta a aparecer.
func TestImagesCodexGenerated(t *testing.T) {
	h, p, _ := filesFixture(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	t.Setenv(envFakeCodex, filepath.Join(t.TempDir(), "codex.json"))
	src := filepath.Join(t.TempDir(), "gerada.png")
	os.WriteFile(src, testPNG(t, 24, 16), 0o600)
	t.Setenv(envFakeCodexImage, src)
	h.cfg.Codex = &CodexCLI{Bin: os.Args[0]}

	dir := filepath.Join(home, "generated_images", fakeImageThread)
	os.MkdirAll(dir, 0o700)
	old := filepath.Join(dir, "exec-antiga.png")
	os.WriteFile(old, testPNG(t, 4, 4), 0o600)
	past := time.Now().Add(-time.Hour)
	os.Chtimes(old, past, past)

	var seen events
	req := ChatRequest{Project: p.ID, Engine: EngineCodex, Prompt: "gerar imagem"}
	out, err := h.codexChat(t.Context(), nil, p.Instance, p, nil, req, func(b []byte) error { seen.add(b); return nil })
	if h.mcp != nil {
		defer h.mcp.ln.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	var result TurnResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	images := h.sessionImages(result.SessionID)
	if len(images) != 1 || images[0].Name != "exec-0788fec7.png" || images[0].Width != 24 || images[0].Height != 16 || images[0].Host != host {
		t.Fatalf("imagens da conversa: %+v", images)
	}
	if !seen.has(`"type":"compilot_image"`) || !seen.has(images[0].ID) {
		t.Errorf("quem acompanha não soube da imagem: %v", seen.list)
	}
	// No histórico fica na resposta desse pedido.
	hist, err := h.codexHistory(result.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	msgs := withImages(hist, images, false)
	if n := len(msgs); n == 0 || len(msgs[n-1].Images) != 1 {
		t.Errorf("histórico: %+v", msgs)
	}
}

// Uma imagem acabada de gravar pode estar a meio: só vai na volta seguinte, ou
// no fim; e cada uma vai uma vez.
func TestCodexImagesSettle(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineCodex, false)
	var seen events
	l.watch(func(b []byte) { seen.add(b) })
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	c := newCodexImages("", time.Now())
	now := time.Now()
	c.now = func() time.Time { return now }

	c.see([]byte(`{"type":"thread.started","thread_id":"`+fakeImageThread+`"}`), l)
	if c.thread != fakeImageThread {
		t.Fatalf("thread = %q", c.thread)
	}
	dir := filepath.Join(home, "generated_images", fakeImageThread)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "a.png"), testPNG(t, 5, 5), 0o600)
	c.see([]byte(`{"type":"item.completed","item":{"type":"reasoning"}}`), l)
	if len(seen.list) != 0 {
		t.Fatalf("mostrou uma imagem acabada de gravar: %v", seen.list)
	}
	now = now.Add(5 * time.Second)
	c.see([]byte(`{"type":"item.completed","item":{"type":"agent_message"}}`), l)
	c.scan(l, true)
	if len(seen.list) != 1 || len(h.sessionImages(id)) != 1 {
		t.Fatalf("eventos = %v; imagens = %+v", seen.list, h.sessionImages(id))
	}
	// Um id que não é de uma conversa do Codex não serve de caminho.
	c.thread = `..\..\outra`
	c.scan(l, true)
	if len(seen.list) != 1 {
		t.Errorf("leu fora da pasta das imagens: %v", seen.list)
	}
}
