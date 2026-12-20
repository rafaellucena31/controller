package hub

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"app/internal/memory"
)

// Evento real do Claude Code 2.1.346 (só a parte que interessa).
const claudeRateEvent = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1797645600,"rateLimitType":"seven_day","overageStatus":"rejected","isUsingOverage":false,"unifiedWindows":{"seven_day":{"utilization":0.22,"resetsAt":1797645600,"status":"allowed"},"five_hour":{"utilization":0.051,"resetsAt":1797600000,"status":"allowed"}}}}`

// Linha real de um registo do Codex CLI 0.178.
const codexRateLine = `{"timestamp":"2026-12-17T11:31:46.000Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":"codex","limit_name":null,"primary":{"used_percent":18.0,"window_minutes":10080,"resets_at":1797670835},"secondary":null,"credits":{"has_credits":false,"unlimited":false,"balance":"0"},"individual_limit":null,"spend_control_reached":null,"plan_type":"pro","rate_limit_reached_type":null}}}`

func TestAccountsClaude(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage-accounts.json")
	a := newAccounts(path)
	a.seeClaude([]byte(`{"type":"assistant","message":{}}`))
	if len(a.list()) != 0 {
		t.Fatal("um evento qualquer não é uso")
	}
	a.seeClaude([]byte(claudeRateEvent))
	u, ok := a.get(EngineClaude)
	if !ok || u.Status != "allowed" || len(u.Windows) != 2 || u.Windows[0].Name != "five_hour" || u.Windows[0].Used != 5.1 || u.Windows[1].Used != 22 || u.Max() != 22 {
		t.Fatalf("%+v", u)
	}
	if !u.Windows[1].ResetsAt.Equal(time.Unix(1797645600, 0)) {
		t.Fatalf("renova: %v", u.Windows[1].ResetsAt)
	}
	// Um evento sem janelas mantém as que se sabiam; o estado muda.
	a.seeClaude([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}`))
	if u, _ := a.get(EngineClaude); u.Status != "rejected" || len(u.Windows) != 2 {
		t.Fatalf("%+v", u)
	}
	// Fica gravado.
	if u, ok := newAccounts(path).get(EngineClaude); !ok || u.Status != "rejected" {
		t.Fatalf("depois de reabrir: %+v %v", u, ok)
	}
}

func TestAccountsCodex(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	const thread = "01a283c5-9c46-7492-a52c-e3b83d987a19"
	dir := filepath.Join(home, "sessions", "2026", "12", "17")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "rollout-2026-12-17T11-31-35-"+thread+".jsonl"), []byte(`{"type":"session_meta","payload":{}}
`+strings.Replace(codexRateLine, "18.0", "11.0", 1)+`
{"type":"response_item","payload":{}}
`+codexRateLine+`
`), 0o600)
	a := newAccounts("")
	a.seeCodexThread("não-é-um-id")
	a.seeCodexThread("01a283c5-9c46-7492-a52c-000000000000")
	if len(a.list()) != 0 {
		t.Fatal("sem registo não há uso")
	}
	a.seeCodexThread(thread)
	u, ok := a.get(EngineCodex)
	if !ok || u.Plan != "pro" || u.Status != "allowed" || len(u.Windows) != 1 || u.Windows[0].Name != "seven_day" || u.Windows[0].Used != 18 {
		t.Fatalf("o último valor do registo: %+v", u)
	}
}

// Ligar a memória automática marca a linha de base nas conversas que já
// existiam; as que nascem depois começam do zero.
func TestExtractConfigAndBaseline(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	f := newMemFixture(t)
	lc := dialHub(t, f.h, memInstA)
	// Uma conversa do GelCore com 3 mensagens de texto.
	writeTranscript(t, home, f.gel.Dir, "s-gel", "olá", "bom dia", "como corro o build?")

	var info extractInfo
	if err := call(t, lc, "memory.config.get", nil, &info, nil); err != nil || info.Allowed || info.Config != memory.DefaultExtractConfig() {
		t.Fatalf("%+v %v", info, err)
	}
	on := memory.DefaultExtractConfig()
	on.Enabled = true
	if err := call(t, lc, "memory.config.set", on, nil, nil); err == nil || !strings.Contains(err.Error(), "--memory-extract") {
		t.Fatalf("sem --memory-extract: %v", err)
	}
	f.h.cfg.MemoryExtract = true
	for name, bad := range map[string]func(c *memory.ExtractConfig){
		"codex sem codex": func(c *memory.ExtractConfig) { c.Engine = memory.ExtractSplit },
		"modelo":          func(c *memory.ExtractConfig) { c.ClaudeModel = "a b" },
		"esforço":         func(c *memory.ExtractConfig) { c.ClaudeEffort = "ultra" },
		"limite":          func(c *memory.ExtractConfig) { c.Daily = 9999 },
	} {
		c := on
		bad(&c)
		if err := call(t, lc, "memory.config.set", c, nil, nil); err == nil {
			t.Errorf("%s: aceite", name)
		}
	}
	if err := call(t, lc, "memory.config.set", on, &info, nil); err != nil || !info.Allowed || !info.Config.Enabled || info.Config.EnabledAt.IsZero() {
		t.Fatalf("%+v %v", info, err)
	}
	st, ok, _ := f.mem.SessionState(memInstA, "s-gel")
	if !ok || st.Cursor.Messages != 3 || st.Baseline == nil || *st.Baseline != st.Cursor || st.Project != f.gel.ID || st.Past.Messages != 0 {
		t.Fatalf("linha de base: %+v", st)
	}
	// As conversas sem texto também ficam marcadas (no zero).
	if st, ok, _ := f.mem.SessionState(memInstA, "s-quote"); !ok || st.Cursor.Messages != 0 || st.Baseline == nil {
		t.Fatalf("conversa vazia: %+v", st)
	}
	// A outra instância não foi tocada.
	if _, ok, _ := f.mem.SessionState(memInstB, "s-alheio"); ok {
		t.Fatal("linha de base noutra instância")
	}
	// Gravar de novo não volta a marcar: uma conversa nova fica sem estado.
	f.st.TouchSession("s-nova", f.gel.ID, "nova")
	if err := call(t, lc, "memory.config.set", info.Config, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := f.mem.SessionState(memInstA, "s-nova"); ok {
		t.Fatal("uma conversa nova não tem linha de base")
	}
	// Apagar a conversa apaga o estado.
	if err := call(t, lc, "session.delete", map[string]string{"session": "s-gel"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := f.mem.SessionState(memInstA, "s-gel"); ok {
		t.Fatal("o estado ficou depois de apagar a conversa")
	}
	// O uso das contas vem na resposta.
	f.h.accounts.seeClaude([]byte(claudeRateEvent))
	if err := call(t, lc, "memory.config.get", nil, &info, nil); err != nil || len(info.Accounts) != 1 || info.Accounts[0].Engine != EngineClaude {
		t.Fatalf("contas: %+v %v", info.Accounts, err)
	}
}

// writeTranscript escreve uma conversa do Claude Code com mensagens alternadas.
func writeTranscript(t *testing.T, home, dir, session string, msgs ...string) {
	t.Helper()
	d := filepath.Join(home, ".claude", "projects", encodeDir(dir))
	os.MkdirAll(d, 0o700)
	var b strings.Builder
	for i, m := range msgs {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		b.WriteString(`{"type":"` + role + `","message":{"role":"` + role + `","content":"` + m + `"}}` + "\n")
	}
	if err := os.WriteFile(filepath.Join(d, session+".jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// emitBackend emite eventos e devolve um resultado, com o id que quiser.
type emitBackend struct {
	events []string
	result func(t Turn) TurnResult
}

func (b emitBackend) Run(_ context.Context, t Turn, emit func([]byte)) (TurnResult, error) {
	for _, e := range b.events {
		emit([]byte(e))
	}
	return b.result(t), nil
}

// Um fork guarda de onde nasceu e quantas mensagens a original tinha; o uso
// da conta do Claude é apanhado nos eventos do turno.
func TestForkAtAndAccountUsage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	f := newMemFixture(t)
	f.h.cfg.Backend = emitBackend{events: []string{claudeRateEvent}, result: func(tn Turn) TurnResult {
		if tn.Fork {
			return TurnResult{SessionID: "s-gel-fork", Text: "ok"}
		}
		return TurnResult{SessionID: tn.SessionID, Text: "ok"}
	}}
	lc := dialHub(t, f.h, memInstA)
	writeTranscript(t, home, f.gel.Dir, "s-gel", "a", "b", "c", "d")
	var r TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: f.gel.ID, Session: "s-gel", Fork: true, Prompt: "continua", Key: "pedido-do-fork-01"}, &r, nil); err != nil || r.SessionID != "s-gel-fork" {
		t.Fatalf("%+v %v", r, err)
	}
	// O diário dos pedidos fica com a conversa em que o pedido acabou (a nova).
	var found LookupResult
	if err := call(t, lc, "chat.lookup", map[string]string{"key": "pedido-do-fork-01"}, &found, nil); err != nil || found.State != TurnDone || found.Session != "s-gel-fork" {
		t.Fatalf("diário depois do fork: %+v %v", found, err)
	}
	s, _, ok := f.st.SessionIn("s-gel-fork", memInstA)
	if !ok || s.ForkOf != "s-gel" || s.ForkAt != 4 {
		t.Fatalf("fork: %+v", s)
	}
	if u, ok := f.h.accounts.get(EngineClaude); !ok || u.Max() != 22 {
		t.Fatalf("uso: %+v", u)
	}
	// Um pedido normal não marca fork.
	if err := call(t, lc, "chat.send", ChatRequest{Project: f.gel.ID, Session: "s-gel", Prompt: "mais"}, &r, nil); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := f.st.SessionIn("s-gel", memInstA); s.ForkOf != "" {
		t.Fatalf("%+v", s)
	}
}
