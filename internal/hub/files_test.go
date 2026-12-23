package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/link"
	"app/internal/tools"
)

func filesFixture(t *testing.T) (*Hub, Project, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject("Teste", "", "instancia-a")
	if err != nil {
		t.Fatal(err)
	}
	id := NewSessionID()
	if err := st.TouchSession(id, p.ID, "teste"); err != nil {
		t.Fatal(err)
	}
	return New(Config{Store: st}), p, id
}

func fileRequest(id string) []byte {
	b, _ := json.Marshal(map[string]string{"session": id})
	return b
}

func listed(t *testing.T, h *Hub, p Project, id string) []conversationFile {
	t.Helper()
	b, err := h.sessionFiles(p.Instance, fileRequest(id))
	if err != nil {
		t.Fatal(err)
	}
	var files []conversationFile
	if err := json.Unmarshal(b, &files); err != nil {
		t.Fatal(err)
	}
	return files
}

func fileEvents(name, path string, fail bool) []string {
	return []string{
		fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":%q,"input":{"file_path":%q,"notebook_path":%q}}]}}`, name, path, "book.ipynb"),
		fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","is_error":%t,"content":"File created successfully at: test"}]}}`, fail),
	}
}

func TestFilesConcurrent(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, false)
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			l.record(fmt.Sprintf("ficheiro-%d", i), "created", "claude", "", false, time.Time{})
		})
		wg.Go(func() {
			b, err := h.sessionFiles(p.Instance, fileRequest(id))
			var files []conversationFile
			if err != nil || json.Unmarshal(b, &files) != nil {
				t.Errorf("session.files: %s %v", b, err)
			}
		})
	}
	wg.Wait()
	files := listed(t, h, p, id)
	if len(files) != 24 {
		t.Fatalf("ficaram %d de 24 entradas", len(files))
	}
	for _, file := range files {
		if file.Count != 1 {
			t.Errorf("%s: %d registos", file.Path, file.Count)
		}
	}
}

func TestFilesRenameRetry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.json")
	var names []string
	for range 2 {
		attempts := 0
		err := writeFileLog(path, []byte("{}"), func(tmp, dest string) error {
			attempts++
			if attempts == 1 {
				names = append(names, tmp)
				return os.ErrPermission
			}
			return os.Rename(tmp, dest)
		})
		if err != nil || attempts != 2 {
			t.Fatalf("rename: %d tentativas, %v", attempts, err)
		}
	}
	if names[0] == names[1] {
		t.Fatal("reutilizou o nome temporário")
	}
	if err := writeFileLog(path, nil, func(string, string) error { return os.ErrNotExist }); err == nil {
		t.Fatal("ignorou a falha definitiva")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 || files[0].Name() != "session.json" {
		t.Fatalf("temporários: %v %v", files, err)
	}
}

func TestFilesLiveReservation(t *testing.T) {
	h, p, id := filesFixture(t)
	h.cfg.Backend = fakeCLI(t)
	t.Cleanup(h.StopRemote)
	h.running[id] = runningTurn{instance: p.Instance, project: p.ID}
	if _, err := h.startLive(nil, "", "", p, id, "", RemoteConf{}); err == nil {
		t.Error("iniciou controlo remoto numa sessão ocupada")
	}
	if _, err := os.Stat(h.filePath(id)); !os.IsNotExist(err) {
		t.Fatalf("mexeu no registo sem reservar a sessão: %v", err)
	}
	delete(h.running, id)
	h.live[id] = &liveSession{}
	defer delete(h.live, id)
	run := newTurnRun(id, p.Instance, p.ID, "", "teste", false)
	if err := h.startRun(run, runningTurn{}); err == nil {
		t.Fatal("iniciou um segundo turno depois de o processo ficar pronto")
	}
	if err := h.startRun(run, runningTurn{fork: true}); err != nil {
		t.Fatalf("fork de conversa viva: %v", err)
	}
}

func TestFilesLiveSession(t *testing.T) {
	_, lc, _, s := liveHub(t)
	if err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	req := ChatRequest{Project: s.Project, Session: s.ID, Prompt: "escrever: nota.txt"}
	if err := call(t, lc, "chat.send", req, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: false}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var files []conversationFile
	if err := call(t, lc, "session.files", map[string]string{"session": s.ID}, &files, nil); err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || filepath.Base(files[0].Path) != "nota.txt" || files[0].Action != "created" {
		t.Fatalf("registo após desligar o controlo remoto: %+v", files)
	}
}

func TestFilesNewestFirst(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, false)
	at := time.Unix(100, 0)
	l.record("z", "created", "claude", "", false, at)
	l.record("a", "created", "claude", "", false, at.Add(time.Minute))
	l.record("z", "modified", "claude", "", false, at.Add(2*time.Minute))
	files := listed(t, h, p, id)
	if len(files) != 2 || filepath.Base(files[0].Path) != "z" || filepath.Base(files[1].Path) != "a" {
		t.Fatalf("ordem da última alteração: %+v", files)
	}
}

func TestFilesWindowsPath(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, false)
	// O agent pode ser Windows mesmo quando o hub não é.
	l.record(`C:\Dir\a.txt`, "created", "agent", "PC", true, time.Time{})
	l.record("c:/dir/A.txt", "modified", "agent", "PC", true, time.Time{})
	if files := listed(t, h, p, id); len(files) != 1 || files[0].Count != 2 {
		t.Fatalf("caminhos equivalentes: %+v", files)
	}
}

func TestFilesClaude(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, false)
	for _, name := range []string{"Write", "Edit", "MultiEdit", "NotebookEdit", "Bash", "Read"} {
		for _, fail := range []bool{true, false} {
			for _, line := range fileEvents(name, name, fail) {
				l.claude([]byte(line), false)
			}
		}
	}
	l.claude([]byte(fileEvents("Write", "sem-resultado", false)[0]), false)
	files := listed(t, h, p, id)
	want := map[string]string{"Write": "created", "Edit": "modified", "MultiEdit": "modified", "book.ipynb": "modified"}
	if len(files) != len(want) {
		t.Fatalf("%+v", files)
	}
	for _, f := range files {
		if !filepath.IsAbs(f.Path) || f.Count != 1 || f.Action != want[filepath.Base(f.Path)] || f.Machine != "hub" || f.Engine != "claude" || f.First.IsZero() {
			t.Errorf("%+v", f)
		}
	}
}

func TestFilesCodex(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineCodex, false)
	for _, kind := range []string{"file_change", "apply_patch"} {
		for _, event := range []string{"item.started", "item.updated", "item.completed"} {
			for _, status := range []string{"failed", "declined", "completed"} {
				l.codex([]byte(fmt.Sprintf(`{"type":%q,"item":{"type":%q,"status":%q,"changes":[{"path":"novo","kind":"add"},{"path":"existente","kind":"update"},{"path":"antigo","kind":"delete"}]}}`, event, kind, status)), "codex")
			}
		}
	}
	l.codex([]byte(`{"type":"item.completed","item":{"type":"command_execution","command":"rm novo"}}`), "codex")
	l.codex([]byte(`{"type":"item.completed","item":{"type":"file_change","status":"completed","error":{"message":"falhou"},"changes":[{"path":"falhou","kind":"add"}]}}`), "codex")
	files := listed(t, h, p, id)
	want := map[string]string{"novo": "created", "existente": "modified", "antigo": "deleted"}
	if len(files) != 3 {
		t.Fatal(files)
	}
	for _, f := range files {
		if f.Count != 2 || f.Engine != "codex" || f.Action != want[filepath.Base(f.Path)] || f.Last.Before(f.First) {
			t.Error(f)
		}
	}
}

func TestFilesAgentPatch(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, false)
	for _, ok := range []bool{false, true} {
		l.codex([]byte(fmt.Sprintf(`{"type":"item.completed","item":{"type":"apply_patch","success":%t,"changes":{"origem":{"type":"update","move_path":"destino"}}}}`, ok)), "agent")
	}
	files := listed(t, h, p, id)
	if len(files) != 2 {
		t.Fatal(files)
	}
	for _, f := range files {
		if f.Engine != "agent" || f.Count != 1 || (f.Action == "created") != (filepath.Base(f.Path) == "destino") {
			t.Error(f)
		}
	}
}

func TestFilesMCP(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, false)
	// Até uma leitura pode devolver texto com o formato de uma escrita.
	l.tool("read_file", "created falso.txt (2 bytes)", "PC", true, time.Time{})
	l.tool("write_file", "edited falso.txt (2 bytes)", "PC", true, time.Time{})
	l.tool("edit_file", "created falso.txt (2 bytes)", "PC", true, time.Time{})
	if files := listed(t, h, p, id); len(files) != 0 {
		t.Fatalf("resultados alheios à escrita: %+v", files)
	}
	dir := t.TempDir()
	set, err := tools.New([]string{dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	set.Write = true
	lc := fileAgent(t, set)
	m := &mcpServer{log: t.Logf}
	for _, session := range []*mcpSession{{changes: l, local: set}, {changes: l, lc: lc}} {
		for _, params := range []string{
			`{"name":"write_file","arguments":{"path":"ola (1).txt","content":"oi"}}`,
			`{"name":"edit_file","arguments":{"path":"ola (1).txt","old_string":"oi","new_string":"olá"}}`,
			`{"name":"edit_file","arguments":{"path":"ola (1).txt","old_string":"falha","new_string":"x"}}`,
		} {
			m.handle(t.Context(), session, rpcRequest{Method: "tools/call", Params: json.RawMessage(params)}, func(rpcResponse) {})
		}
	}
	files := listed(t, h, p, id)
	if len(files) != 2 {
		t.Fatalf("%+v", files)
	}
	for _, f := range files {
		if !filepath.IsAbs(f.Path) || f.Count != 2 || filepath.Base(f.Path) != "ola (1).txt" {
			t.Error(f)
		}
		if f.Machine == "compilot" && (f.Engine != "agent" || f.Instance != p.Instance || f.Host != "PC" || f.Action != "modified") {
			t.Error(f)
		}
		if f.Machine == "hub" && f.Action != "created" {
			t.Error(f)
		}
	}
}

func fileAgent(t *testing.T, set *tools.Set) *link.Conn {
	t.Helper()
	return linkPair(t, func(agent *link.Conn) {
		agent.Handle("tool.list", func(context.Context, []byte, func([]byte) error) ([]byte, error) {
			return json.Marshal(set.List())
		})
		agent.Handle("tool.invoke", func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			var c ToolCall
			if err := json.Unmarshal(data, &c); err != nil {
				return nil, err
			}
			text, failed := set.Invoke(ctx, c.Name, c.Arguments)
			return json.Marshal(ToolResult{Text: text, IsError: failed, Host: "PC"})
		})
	})
}

func TestFilesCodexRemote(t *testing.T) {
	h, p, _ := filesFixture(t)
	t.Setenv(envFakeCodex, filepath.Join(t.TempDir(), "codex.json"))
	h.cfg.Codex = &CodexCLI{Bin: os.Args[0]}
	set, err := tools.New([]string{t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	set.Write = true
	req := ChatRequest{Project: p.ID, Engine: EngineCodex, Prompt: "criar nota remota"}
	out, err := h.codexChat(t.Context(), fileAgent(t, set), p.Instance, p, nil, req, func([]byte) error { return nil })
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
	files := listed(t, h, p, result.SessionID)
	if len(files) != 1 || files[0].Machine != "compilot" || files[0].Host != "PC" ||
		files[0].Path != filepath.Join(set.Roots[0], "nota.txt") || files[0].Action != "created" || files[0].Count != 2 {
		t.Fatalf("escrita remota na conversa do Codex: %+v", files)
	}
}

type filesBackend struct{}

func (filesBackend) Run(_ context.Context, t Turn, emit func([]byte)) (TurnResult, error) {
	id := t.SessionID
	if t.Fork {
		id = NewSessionID()
	}
	for _, line := range fileEvents("Write", t.Prompt, false) {
		emit([]byte(line))
	}
	return TurnResult{SessionID: id}, nil
}

func TestFilesRPCForkAndRestart(t *testing.T) {
	lc, st := startHub(t, filesBackend{})
	inst := "instancia-a"
	if err := call(t, lc, "hub.hello", map[string]string{"instance": inst}, nil, nil); err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject("origem", "", inst)
	if err != nil {
		t.Fatal(err)
	}
	q, err := st.CreateProject("outro", "", inst)
	if err != nil {
		t.Fatal(err)
	}
	chat := func(id, name string, fork bool) string {
		var r TurnResult
		if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Session: id, Prompt: name, Fork: fork}, &r, nil); err != nil {
			t.Fatal(err)
		}
		return r.SessionID
	}
	id := chat("", "a", false)
	fork := chat(id, "b", true)
	chat(id, "c", false)
	var files []conversationFile
	if err := call(t, lc, "session.files", map[string]string{"session": fork}, &files, nil); err != nil || len(files) != 2 || fork == id {
		t.Fatal(err, files)
	}
	for _, f := range files {
		if filepath.Base(f.Path) == "c" {
			t.Fatal(files)
		}
	}
	reopened, err := OpenStore(st.dir)
	if err != nil {
		t.Fatal(err)
	}
	h := New(Config{Store: reopened})
	if _, err := h.sessionFiles("instancia-b", fileRequest(id)); err == nil {
		t.Fatal("outra instância")
	}
	if _, err := h.sessionFiles(inst, fileRequest("inexistente")); err == nil {
		t.Fatal("sem conversa")
	}
	move, _ := json.Marshal(map[string]string{"session": id, "project": q.ID})
	if _, err := h.sessionMove(inst, move); err != nil {
		t.Fatal(err)
	}
	if got := listed(t, h, q, id); len(got) != 2 {
		t.Fatal(got)
	} else {
		for _, f := range got {
			if filepath.Dir(f.Path) != p.Dir || filepath.Base(f.Path) == "b" {
				t.Fatal(got)
			}
		}
	}
	if _, err := h.sessionDelete(inst, fileRequest(id)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.filePath(id)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(listed(t, h, p, fork)) != 2 {
		t.Fatal("o fork perdeu os ficheiros")
	}
	req, _ := json.Marshal(map[string]string{"project": p.ID})
	if _, err := h.projectDelete(inst, req); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.filePath(fork)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestFilesHistory(t *testing.T) {
	h, p, id := filesFixture(t)
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".claude", "projects", encodeDir(p.Dir))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	lines := append(fileEvents("Write", "a", false), fileEvents("Edit", "b", true)...)
	lines[1] = strings.Replace(lines[1], `"type":"user"`, `"type":"user","timestamp":"2025-01-03T00:00:00Z"`, 1)
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(strings.Join(lines, "\n")), 0600); err != nil {
		t.Fatal(err)
	}
	if got := listed(t, h, p, id); len(got) != 1 || got[0].First.Year() != 2025 {
		t.Fatal(got)
	}
	l := h.trackFiles(p, id, EngineClaude, false)
	for _, line := range fileEvents("Edit", "a", false) {
		l.claude([]byte(line), false)
	}
	if got := listed(t, h, p, id); len(got) != 1 || got[0].Count != 2 || got[0].Action != "created" {
		t.Fatal(got)
	}
}

func TestFilesCopiesAndDetails(t *testing.T) {
	h, p, id := filesFixture(t)
	r := newCopyRig(t, true)
	r.s.changes = h.trackFiles(p, id, EngineClaude, false)
	if err := os.WriteFile(filepath.Join(r.hub, "a.bin"), []byte{0, 1, 2}, 0600); err != nil {
		t.Fatal(err)
	}
	if text, failed := r.run(tools.UploadTool, "a.bin", "local.bin", false); failed {
		t.Fatal(text)
	}
	if _, failed := r.run(tools.UploadTool, "a.bin", "local.bin", false); !failed {
		t.Fatal("não recusou a cópia")
	}
	if text, failed := r.run(tools.DownloadTool, "a.bin", "local.bin", true); failed {
		t.Fatal(text)
	}
	if err := os.Mkdir(filepath.Join(r.hub, "gitdir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.hub, ".git"), []byte("gitdir: gitdir\n"), 0600); err != nil {
		t.Fatal(err)
	}
	head := filepath.Join(r.hub, "gitdir", "HEAD")
	if err := os.WriteFile(head, []byte("ref: refs/heads/teste\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, f := range listed(t, h, p, id) {
		if f.Info != nil {
			t.Errorf("detalhes sem pedido para %s: %+v", f.Path, f.Info)
		}
	}
	req, _ := json.Marshal(map[string]any{"session": id, "details": true})
	b, err := h.sessionFiles(p.Instance, req)
	var files []conversationFile
	if err != nil || json.Unmarshal(b, &files) != nil || len(files) != 2 {
		t.Fatal(err, string(b))
	}
	for _, f := range files {
		if f.Count != 1 || f.Host == "" || f.Engine != "agent" {
			t.Error(f)
		}
		if f.Machine == "compilot" {
			if f.Action != "created" || f.Info != nil || f.Instance != p.Instance {
				t.Error(f)
			}
		} else if f.Action != "modified" || f.Info == nil || f.Info.Kind != "binary" || *f.Info.Size != 3 || f.Info.Repo == nil || f.Info.Repo.Branch != "teste" {
			t.Fatal(string(b))
		}
	}
	if err := os.WriteFile(head, []byte(strings.Repeat("a", 40)), 0600); err != nil {
		t.Fatal(err)
	}
	info := hubFileInfo(filepath.Join(r.hub, "apagado"))
	if info.Kind != "missing" || info.Repo == nil || info.Repo.Branch != "" || info.Repo.Commit != "aaaaaaa" {
		t.Fatal(info)
	}
	// O commit de um ramo: solto em refs/heads, ou só em packed-refs.
	git := filepath.Dir(head)
	if err := os.WriteFile(head, []byte("ref: refs/heads/teste\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if info := hubFileInfo(filepath.Join(r.hub, "apagado")); info.Repo == nil || info.Repo.Branch != "teste" || info.Repo.Commit != "" {
		t.Fatalf("ramo sem commits: %+v", info.Repo)
	}
	if err := os.WriteFile(filepath.Join(git, "packed-refs"), []byte("# pack-refs\n"+strings.Repeat("c", 40)+" refs/heads/teste2\n"+strings.Repeat("B", 40)+" refs/heads/teste\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if info := hubFileInfo(filepath.Join(r.hub, "apagado")); info.Repo == nil || info.Repo.Commit != "bbbbbbb" {
		t.Fatalf("packed-refs: %+v", info.Repo)
	}
	if err := os.MkdirAll(filepath.Join(git, "refs", "heads"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(git, "refs", "heads", "teste"), []byte(strings.Repeat("d", 40)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if info := hubFileInfo(filepath.Join(r.hub, "apagado")); info.Repo == nil || info.Repo.Branch != "teste" || info.Repo.Commit != "ddddddd" {
		t.Fatalf("refs/heads: %+v", info.Repo)
	}
}

func TestFilesUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("sem Node")
	}
	check := exec.Command(node, "-e", `require.resolve("codemirror")`)
	check.Dir = "../../app"
	if check.Run() != nil {
		t.Skip("sem dependências da app")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--experimental-strip-types", "files.test.mjs")
	cmd.Dir = check.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
