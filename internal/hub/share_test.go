package hub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"app/internal/tools"
)

// share_file põe na lista um ficheiro que um comando criou, com o nome da
// máquina, e a app abre-o dali como aos outros.
func TestShareFile(t *testing.T) {
	h, p, id, root := machineFixture(t)
	m := Machine{ID: "maq-als-0001", Name: "ALS", Host: "EUPTFWW069", Share: ShareRead}
	fileDesk(t, h, p.Instance, m, root)
	lc := h.machines.link(machineKey{p.Instance, m.ID})
	if lc == nil {
		t.Fatal("a máquina não ficou ligada")
	}
	set, err := tools.New([]string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := json.Marshal(set.List())
	list = withShare(list)
	if !hasName(toolNames(list), shareTool) {
		t.Fatalf("share_file não foi anunciada: %v", toolNames(list))
	}
	if again := withShare(list); len(toolNames(again)) != len(toolNames(list)) {
		t.Fatalf("share_file anunciada duas vezes: %v", toolNames(again))
	}
	s := &mcpSession{tools: list, changes: h.trackFiles(p, id, EngineClaude, false)}
	s.retarget(lc, "turno-ALS")
	srv := &mcpServer{log: t.Logf}
	share := func(path, action string) (string, bool) {
		args, _ := json.Marshal(map[string]string{"path": path, "action": action})
		var text string
		var isErr bool
		srv.handle(context.Background(), s, rpcRequest{ID: json.RawMessage("1"), Method: "tools/call",
			Params: json.RawMessage(`{"name":"` + shareTool + `","arguments":` + string(args) + `}`)}, func(resp rpcResponse) {
			r := resp.Result.(map[string]any)
			content := r["content"].([]map[string]any)
			text, isErr = content[len(content)-1]["text"].(string), r["isError"].(bool)
		})
		return text, isErr
	}
	files := func() map[string]conversationFile {
		l, err := h.readFiles(p, Session{ID: id, Engine: EngineClaude})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]conversationFile{}
		for _, f := range l.entries {
			out[filepath.Base(f.Path)] = f
		}
		return out
	}

	pdf := filepath.Join(root, "Downloads", "evidencia.pdf")
	os.MkdirAll(filepath.Dir(pdf), 0o700)
	os.WriteFile(pdf, []byte("%PDF-1.7 relatório"), 0o600)
	if text, isErr := share(filepath.Join("Downloads", "evidencia.pdf"), "created"); isErr || !strings.Contains(text, "listed: "+pdf) {
		t.Fatalf("partilhar o PDF: %q (erro=%v)", text, isErr)
	}
	f, ok := files()["evidencia.pdf"]
	if !ok || f.Path != pdf || f.Machine != "compilot" || f.Instance != p.Instance || f.Host != m.Host || f.Action != "created" || f.Count != 1 || f.Engine != "agent" {
		t.Fatalf("entrada do PDF: %+v (ok=%v)", f, ok)
	}
	// A app abre-o da lista, inteiro, pela máquina.
	raw, _ := json.Marshal(map[string]any{"session": id, "path": f.Path, "machine": f.Machine, "host": f.Host, "raw": true})
	out, err := h.sessionFile(context.Background(), p.Instance, raw)
	if err != nil {
		t.Fatalf("abrir o PDF partilhado: %v", err)
	}
	var v fileView
	if json.Unmarshal(out, &v); v.Kind != "raw" || string(v.Data) != "%PDF-1.7 relatório" || v.From != "ALS" {
		t.Fatalf("PDF aberto: %+v", v)
	}

	// Voltar a partilhar não o tira de «Criados» nem conta como mudança.
	if _, isErr := share(pdf, "shared"); isErr {
		t.Fatal("voltar a partilhar falhou")
	}
	if f := files()["evidencia.pdf"]; f.Action != "created" || f.Count != 1 {
		t.Fatalf("depois de voltar a partilhar: %+v", f)
	}

	// Um que só se quer abrir fica «partilhado»; a primeira mudança a sério
	// passa-o a «alterado», e conta como a primeira.
	old := filepath.Join(root, "relatorio.xlsx")
	os.WriteFile(old, []byte("PK"), 0o600)
	if _, isErr := share(old, "shared"); isErr {
		t.Fatal("partilhar um ficheiro antigo falhou")
	}
	if f := files()["relatorio.xlsx"]; f.Action != "shared" || f.Count != 1 {
		t.Fatalf("ficheiro só partilhado: %+v", f)
	}
	s.changes.record(old, "modified", "agent", m.Host, true, time.Time{})
	if f := files()["relatorio.xlsx"]; f.Action != "modified" || f.Count != 1 {
		t.Fatalf("partilhado e depois alterado: %+v", f)
	}

	before := len(files())
	outside := filepath.Join(t.TempDir(), "fora.pdf")
	os.WriteFile(outside, []byte("x"), 0o600)
	for _, c := range []struct{ path, action, want string }{
		{"nao-existe.pdf", "created", "does not exist"},
		{"Downloads", "created", "can be listed"},
		{outside, "created", "outside the allowed folders"},
		{pdf, "apagado", "action must be one of"},
		{"", "created", "path is required"},
	} {
		if text, isErr := share(c.path, c.action); !isErr || !strings.Contains(text, c.want) {
			t.Errorf("share_file %q %q = %q (erro=%v), queria %q", c.path, c.action, text, isErr, c.want)
		}
	}
	if n := len(files()); n != before {
		t.Errorf("as recusas mexeram na lista: %d entradas, eram %d", n, before)
	}
}

// Um COMPILOT sem as operações das cópias (sem download_file) não a tem, e um
// pedido sem ela recusa a chamada.
func TestShareFileNeedsCopyOps(t *testing.T) {
	old := json.RawMessage(`[{"name":"read_file","description":"lê","inputSchema":{"type":"object"}}]`)
	if got := withShare(old); string(got) != string(old) {
		t.Fatalf("agent antigo ganhou share_file: %s", got)
	}
	s := &mcpSession{tools: old, changes: &fileLog{entries: map[string]conversationFile{}}}
	if text, isErr := s.shareFile(context.Background(), json.RawMessage(`{"path":"a.pdf","action":"created"}`)); !isErr || !strings.Contains(text, "not available") {
		t.Fatalf("sem share_file na lista: %q (erro=%v)", text, isErr)
	}
	if g := shareGuidance(toolNames(old), "mcp__remote__"); g != "" {
		t.Fatalf("instruções sem a ferramenta: %q", g)
	}
	if g := shareGuidance([]string{"read_file", shareTool}, "mcp__remote__"); !strings.Contains(g, "mcp__remote__share_file") || !strings.Contains(g, "run_command") {
		t.Fatalf("instruções: %q", g)
	}
}
