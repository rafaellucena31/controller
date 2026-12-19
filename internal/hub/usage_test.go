package hub

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSessionUsageClaude(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	f := newMemFixture(t)
	f.h.cfg.Backend = ClaudeCLI{}
	f.h.accounts.seeClaude([]byte(claudeRateEvent))
	f.h.accounts.put(AccountUsage{Engine: EngineCodex})
	p, err := f.st.CreateProject("Uso", "", memInstA)
	if err != nil {
		t.Fatal(err)
	}
	s, err := f.st.AddSession(NewSessionID(), p.ID, "teste")
	if err != nil {
		t.Fatal(err)
	}
	req := map[string]string{"session": s.ID}
	lc := dialHub(t, f.h, memInstA)
	read := func() conversationUsage {
		t.Helper()
		var u conversationUsage
		if err := call(t, lc, "session.usage", req, &u, nil); err != nil {
			t.Fatal(err)
		}
		return u
	}
	u := read()
	if u.Engine != EngineClaude || u.Context != (contextUsage{}) || len(u.Accounts) != 1 || u.Accounts[0].Engine != EngineClaude || u.Accounts[0].Max() == 0 {
		t.Fatalf("sem ficheiro: %+v", u)
	}
	dir := filepath.Join(home, ".claude", "projects", encodeDir(p.Dir))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const msg = `{"type":"assistant","message":{"id":"a","usage":{"input_tokens":13,"cache_creation_input_tokens":20,"cache_read_input_tokens":30,"output_tokens":4}}}`
	log := msg + "\n" + msg + "\n" + `{"type":"assistant","isSidechain":true,"message":{"id":"b","usage":{"input_tokens":5000}}}`
	write := func() {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, s.ID+".jsonl"), []byte(log+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	u = read()
	if u.Total != (tokenTotals{Input: 13, Output: 4, CacheRead: 30, CacheWrite: 20}) || u.Context.Used != 67 || u.Context.Window != 0 {
		t.Fatalf("mensagem repetida ou subagente: %+v", u)
	}
	log += "\n" + `{"type":"system","subtype":"compact_boundary","timestamp":"2026-12-19T13:03:00Z","compactMetadata":{"trigger":"manual","preTokens":367076,"postTokens":19307}}` + "\n" + msg
	write()
	u = read()
	if u.Compactions != 1 || !u.Context.Compacted || u.Context.Pre != 367076 || u.Context.Used != 19307 || u.Context.At.Hour() != 13 {
		t.Fatalf("após compactar: %+v", u)
	}
	log += "\n" + `{"type":"assistant","message":{"id":"b","content":"` + strings.Repeat("x", 100000) + `","usage":{"input_tokens":20000,"output_tokens":5}}}`
	write()
	u = read()
	if u.Compactions != 1 || u.Context.Compacted || u.Context.Pre != 367076 || u.Context.Used != 20005 || u.Total.Input != 20013 || u.Total.Output != 9 {
		t.Fatalf("após nova mensagem: %+v", u)
	}
	if err := f.st.touchClaude(s.ID, p.ID, "", "", 200000); err != nil {
		t.Fatal(err)
	}
	f.h.accounts.put(AccountUsage{Engine: EngineClaude, Windows: []AccountWindow{{Used: 42}}})
	if next := read(); next.Context.Window != 200000 || next.Accounts[0].Max() != 42 || next.Total != u.Total {
		t.Fatalf("janela ou contas desatualizadas: %+v", next)
	}
	if err := call(t, dialHub(t, f.h, memInstB), "session.usage", req, nil, nil); err == nil {
		t.Fatal("outra instância leu o uso da conversa")
	}
}

func TestSessionUsageCodex(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	const thread = "01a283c5-9c46-7492-a52c-e3b83d987a19"
	dir := filepath.Join(home, "sessions", "2026", "12", "19")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f := newMemFixture(t)
	f.h.cfg.Backend = nil
	f.h.cfg.Codex = &CodexCLI{}
	p, err := f.st.CreateProject("Uso", "", memInstA)
	if err != nil {
		t.Fatal(err)
	}
	id := NewSessionID()
	if err := f.st.TouchCodexSession(id, p.ID, "teste", "", thread); err != nil {
		t.Fatal(err)
	}
	lc := dialHub(t, f.h, memInstA)
	read := func(log string) conversationUsage {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "rollout-data-"+thread+".jsonl"), []byte(log+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		var u conversationUsage
		if err := call(t, lc, "session.usage", map[string]string{"session": id}, &u, nil); err != nil {
			t.Fatal(err)
		}
		return u
	}
	const count = `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":900,"cached_input_tokens":360,"output_tokens":100,"total_tokens":1000},"last_token_usage":{"input_tokens":100,"cached_input_tokens":60,"output_tokens":21,"reasoning_output_tokens":10,"total_tokens":121},"model_context_window":258400}}}`
	log := count + "\n" + count
	u := read(log)
	if u.Engine != EngineCodex || u.Context.Used != 121 || u.Context.Window != 258400 || u.Total != (tokenTotals{Input: 540, CacheRead: 360, Output: 100}) || len(u.Accounts) != 1 || u.Accounts[0].Engine != EngineCodex || len(u.Accounts[0].Windows) != 0 {
		t.Fatalf("contagem: %+v", u)
	}
	log += "\n" + `{"type":"compacted","timestamp":"2026-12-19T12:00:00Z"}
{"type":"event_msg","payload":{"type":"token_count","info":null}}`
	u = read(log)
	if u.Compactions != 1 || !u.Context.Compacted || u.Context.Used != 0 || u.Context.Pre != 121 || u.Context.At.Hour() != 12 {
		t.Fatalf("compactada: %+v", u)
	}
	u = read(log + "\n" + count)
	if u.Context.Compacted || u.Context.Used != 121 || u.Compactions != 1 {
		t.Fatalf("nova contagem: %+v", u)
	}
}

func TestUsageIncremental(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessao.jsonl")
	appendLog := func(data string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(data); err != nil {
			t.Fatal(err)
		}
	}
	read := func(c *usageCache) conversationUsage {
		t.Helper()
		u, err := c.read(path, EngineClaude)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	const first = `{"type":"assistant","message":{"id":"a","usage":{"input_tokens":10}}}` + "\r\n"
	const compact = `{"type":"system","subtype":"compact_boundary","compactMetadata":{"preTokens":10,"postTokens":4}}` + "\n"
	const second = `{"type":"assistant","message":{"id":"b","usage":{"output_tokens":5}}}`
	var cache usageCache
	appendLog(first + compact + second[:20])
	u := read(&cache)
	if !u.Context.Compacted || u.Context.Used != 4 || u.Total.Input != 10 || cache.entries[path].offset != int64(len(first+compact)) {
		t.Fatalf("linha parcial: %+v, posição %d", u, cache.entries[path].offset)
	}
	// Mesmo um objeto JSON válido só conta quando chegar o fim de linha.
	appendLog(second[20:])
	if got := read(&cache); !reflect.DeepEqual(got, u) {
		t.Fatalf("linha sem terminador: %+v", got)
	}
	appendLog("\n" + first)
	got, want := read(&cache), read(&usageCache{})
	if !reflect.DeepEqual(got, want) || got.Total != (tokenTotals{Input: 10, Output: 5}) || got.Context.Used != 5 || got.Compactions != 1 {
		t.Fatalf("leitura incremental %+v, leitura completa %+v", got, want)
	}
	if err := os.Truncate(path, int64(len(first))); err != nil {
		t.Fatal(err)
	}
	if got := read(&cache); got.Compactions != 0 || got.Context.Used != 10 || got.Total != (tokenTotals{Input: 10}) {
		t.Fatalf("após truncagem: %+v", got)
	}
}

func TestUsageReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessao.jsonl")
	var cache usageCache
	check := func(n int) {
		t.Helper()
		u, err := cache.read(path, EngineClaude)
		if err != nil || u.Total.Input != n {
			t.Fatalf("esperava %d tokens, obtive %+v (%v)", n, u, err)
		}
	}
	write := func(name string, n int, stamp time.Time) {
		t.Helper()
		line := `{"type":"assistant","message":{"id":"a","usage":{"input_tokens":` + strconv.Itoa(n) + "}}}\n"
		if err := os.WriteFile(name, []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(name, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	write(path, 1, now.Add(-time.Hour))
	check(1)
	write(path, 2, now)
	check(2)
	// Outro ficheiro com o mesmo tamanho e a mesma data de alteração.
	write(path+".novo", 3, now)
	if err := os.Rename(path+".novo", path); err != nil {
		t.Fatal(err)
	}
	check(3)
}

func TestUsageClaudeSynthetic(t *testing.T) {
	var u conversationUsage
	seen := make(map[string]bool)
	u.claude([]byte(`{"type":"assistant","message":{"id":"a","usage":{"input_tokens":12}}}`), seen)
	before := u
	for _, line := range []string{
		`{"type":"assistant","message":{"id":"b","model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"type":"assistant","message":{"id":"b","usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"type":"assistant","message":{"id":"b","model":"<synthetic>","usage":{"input_tokens":9}}}`,
	} {
		u.claude([]byte(line), seen)
		if !reflect.DeepEqual(u, before) || seen["b"] {
			t.Fatalf("a mensagem sintética alterou o uso: %+v, ids %v", u, seen)
		}
	}
}

func TestUsageCacheLimit(t *testing.T) {
	var c usageCache
	for i := range usageCacheLimit {
		c.entry(strconv.Itoa(i))
	}
	first := c.entry("0")
	c.entry("nova")
	if len(c.entries) != usageCacheLimit || c.entries["0"] != first || c.entries["1"] != nil || c.entries["nova"] == nil {
		t.Fatalf("a cache devia descartar apenas a entrada 1: %v", c.entries)
	}
}

func TestSessionUsageWindow(t *testing.T) {
	const result = `{"type":"result","modelUsage":{"claude":{"contextWindow":1000000}}}`
	be := emitBackend{events: []string{result}, result: func(tn Turn) TurnResult { return TurnResult{SessionID: tn.SessionID} }}
	lc, st := startHub(t, be)
	p, err := st.CreateProject("Uso", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var r TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "teste"}, &r, nil); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		reopened, err := OpenStore(st.dir)
		if err != nil {
			t.Fatal(err)
		}
		if s, ok := reopened.Session(r.SessionID); !ok || s.ContextWindow != want {
			t.Fatalf("janela no índice: %+v", s)
		}
		var u conversationUsage
		if err := call(t, lc, "session.usage", map[string]string{"session": r.SessionID}, &u, nil); err != nil || u.Context.Window != want {
			t.Fatalf("janela na app: %+v (%v)", u, err)
		}
	}
	check(1000000)
	h := New(Config{Store: st, Backend: be})
	lv := liveSession{h: h, id: r.SessionID, project: p, tools: &mcpSession{}}
	lv.event([]byte(`{"type":"result","modelUsage":{"claude":{"contextWindow":200000}}}`))
	lv.event([]byte(`{"type":"result"}`))
	check(200000)
}
