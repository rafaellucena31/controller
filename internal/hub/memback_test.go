package hub

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/memory"
)

// backfillFixture: duas conversas com passado (linha de base no fim) e um
// Claude de teste que propõe uma nota por bocado, com citação certa.
func backfillFixture(t *testing.T) (*schedFixture, *atomic.Int32, *[]Turn) {
	t.Helper()
	f := newSchedFixture(t)
	f.h.extract.run = nil // o leitor verdadeiro (memBackfillStart põe-no)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "o servidor de testes é o SQL02 na instância GELTEST", "ok", "c", "d")
	writeTranscript(t, f.home, f.quote.Dir, "s-quote", "as cotações em lote correm à noite no agendador", "ok")
	if _, err := f.h.baseline(memInstA); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var turns []Turn
	f.h.cfg.Backend = backendFunc(func(tn Turn) TurnResult {
		n := calls.Add(1)
		turns = append(turns, tn)
		quote := "o servidor de testes é o SQL02"
		if strings.Contains(tn.Prompt, "cotações em lote correm") {
			quote = "as cotações em lote correm à noite"
		}
		return TurnResult{Text: `{"summary": "resumo do passado ` + string(rune('0'+n)) + `", "candidates": [{"name": "nota-` + string(rune('a'+n)) + `", "description": "d", "type": "project", "body": "b", "quote": "` + quote + `", "confidence": "high", "reason": "r"}]}`}
	})
	return f, &calls, &turns
}

func waitBackfill(t *testing.T, f *schedFixture) BackfillStatus {
	t.Helper()
	for range 500 {
		b := f.h.extract.back
		if b != nil && !b.get().Running {
			return b.get()
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("não acabou")
	return BackfillStatus{}
}

func TestBackfill(t *testing.T) {
	f, calls, turns := backfillFixture(t)
	lc := dialHub(t, f.h, memInstA)

	var est BackfillEstimate
	if err := call(t, lc, "memory.backfill.estimate", nil, &est, nil); err != nil {
		t.Fatal(err)
	}
	if est.Conversations != 2 || est.Chunks != 2 || est.KB != 1 || len(est.Engines) != 1 || est.Engines[0] != EngineClaude || est.Models[0] != "claude sonnet low" {
		t.Fatalf("estimativa: %+v", est)
	}
	var st BackfillStatus
	if err := call(t, lc, "memory.backfill.start", nil, &st, nil); err != nil || !st.Running || st.Chunks != 2 {
		t.Fatalf("start: %+v %v", st, err)
	}
	st = waitBackfill(t, f)
	if st.Done != 2 || st.ChunksDone != 2 || st.Error != "" || st.Stopped || calls.Load() != 2 {
		t.Fatalf("fim: %+v (%d chamadas)", st, calls.Load())
	}
	// O modelo e o esforço das conversas anteriores.
	if tn := (*turns)[0]; tn.Model != "sonnet" || tn.Effort != "low" {
		t.Fatalf("turno: %s %s", tn.Model, tn.Effort)
	}
	// Tudo para «Por rever», marcado; nada gravado sozinho, mesmo com confiança alta.
	ps, _ := f.mem.Proposals(memInstA, memory.Pending)
	if len(ps) != 2 {
		t.Fatalf("%d propostas", len(ps))
	}
	for _, p := range ps {
		if len(p.Flags) != 1 || p.Flags[0] != memory.FlagPast {
			t.Fatalf("marcas: %+v", p)
		}
	}
	if notes, _ := f.mem.List(memInstA, memory.ProjectScope(f.gel.ID)); len(notes) != 0 {
		t.Fatal("gravou sozinha")
	}
	// Cursores: o passado lido até à linha de base; o da extração automática não mexeu.
	g, _, _ := f.mem.SessionState(memInstA, "s-gel")
	if g.Past.Messages != 4 || g.Cursor.Messages != 4 || g.PastSummary != "" || !strings.HasPrefix(g.Summary, "resumo do passado") {
		t.Fatalf("estado: %+v", g)
	}
	// Não conta no limite diário.
	if u, _ := f.mem.UsageToday(memInstA); u.Runs != 0 {
		t.Fatalf("uso: %+v", u)
	}
	// Outra vez: nada a ler.
	if err := call(t, lc, "memory.backfill.estimate", nil, &est, nil); err != nil || est.Conversations != 0 {
		t.Fatalf("depois: %+v %v", est, err)
	}
	// Outra instância não vê o estado.
	ws := dialHub(t, f.h, memInstB)
	st = BackfillStatus{}
	if err := call(t, ws, "memory.backfill.status", nil, &st, nil); err != nil || st.Conversations != 0 || st.Instance != "" {
		t.Fatalf("outra instância: %+v %v", st, err)
	}
}

// Com o resumo da extração automática, o do passado vem primeiro.
func TestBackfillMergesSummary(t *testing.T) {
	f, _, _ := backfillFixture(t)
	g, _, _ := f.mem.SessionState(memInstA, "s-gel")
	g.Summary, g.Cursor.Messages = "o que veio depois", 6
	f.mem.PutSessionState(memInstA, g)
	f.mem.PutSessionState(memInstA, memory.SessionState{Session: "s-quote", Project: f.quote.ID}) // sem passado
	lc := dialHub(t, f.h, memInstA)
	if err := call(t, lc, "memory.backfill.start", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitBackfill(t, f)
	g, _, _ = f.mem.SessionState(memInstA, "s-gel")
	if !strings.HasPrefix(g.Summary, "resumo do passado") || !strings.HasSuffix(g.Summary, "Depois: o que veio depois") {
		t.Fatalf("resumo: %q", g.Summary)
	}
}

// Parar a meio e começar de novo continua onde ficou; com o hub ocupado espera.
func TestBackfillStopResumeAndWait(t *testing.T) {
	old := backfillPoll
	backfillPoll = 5 * time.Millisecond
	t.Cleanup(func() { backfillPoll = old })
	f, calls, _ := backfillFixture(t)
	big := strings.Repeat("y", 40<<10)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", big, big, big, big) // 4 bocados
	f.mem.DeleteSessionState(memInstA, "s-gel")
	f.mem.DeleteSessionState(memInstA, "s-quote")
	f.h.baseline(memInstA)
	release := make(chan struct{})
	inner := f.h.cfg.Backend
	f.h.cfg.Backend = backendFunc(func(tn Turn) TurnResult {
		if calls.Load() == 1 {
			<-release // o 2.º bocado fica à espera
		}
		r, _ := inner.Run(context.Background(), tn, nil)
		return r
	})
	lc := dialHub(t, f.h, memInstA)
	if err := call(t, lc, "memory.backfill.start", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	for calls.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	// Um segundo start é recusado.
	if err := call(t, lc, "memory.backfill.start", nil, nil, nil); err == nil {
		t.Fatal("dois ao mesmo tempo")
	}
	go func() { time.Sleep(20 * time.Millisecond); close(release) }()
	var st BackfillStatus
	if err := call(t, lc, "memory.backfill.stop", nil, &st, nil); err != nil || !st.Stopped || st.Running {
		t.Fatalf("stop: %+v %v", st, err)
	}
	g, _, _ := f.mem.SessionState(memInstA, "s-gel")
	if g.Past.Messages == 0 || g.Past.Messages >= 4 {
		t.Fatalf("passado a meio: %+v", g.Past)
	}
	stopped := g.Past.Messages

	// O hub está ocupado: espera, sem ler.
	f.h.mu.Lock()
	f.h.running["outra"] = runningTurn{}
	f.h.mu.Unlock()
	before := calls.Load()
	if err := call(t, lc, "memory.backfill.start", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := call(t, lc, "memory.backfill.status", nil, &st, nil); err != nil || !st.Waiting || calls.Load() != before {
		t.Fatalf("à espera: %+v", st)
	}
	f.h.mu.Lock()
	delete(f.h.running, "outra")
	f.h.mu.Unlock()
	st = waitBackfill(t, f)
	g, _, _ = f.mem.SessionState(memInstA, "s-gel")
	// Ao todo, cada bocado foi lido uma vez: 4 do GelCore e 1 do QUOTE.
	q, _, _ := f.mem.SessionState(memInstA, "s-quote")
	if st.Error != "" || g.Past.Messages != 4 || q.Past.Messages != 2 || calls.Load() != 5 || calls.Load()-before != int32(4-stopped)+1 {
		t.Fatalf("retoma: %+v, passado %d, %d chamadas", st, g.Past.Messages, calls.Load()-before)
	}
}

func TestBackfillNeedsExtraction(t *testing.T) {
	f, _, _ := backfillFixture(t)
	c, _ := f.mem.ExtractConfig(memInstA)
	c.Enabled = false
	f.mem.SetExtractConfig(memInstA, c)
	lc := dialHub(t, f.h, memInstA)
	if err := call(t, lc, "memory.backfill.start", nil, nil, nil); err == nil || !strings.Contains(err.Error(), "liga primeiro") {
		t.Fatalf("%v", err)
	}
}

// O modelo e o esforço das conversas anteriores são conferidos como os outros.
func TestPastConfig(t *testing.T) {
	f := newSchedFixture(t)
	lc := dialHub(t, f.h, memInstA)
	c := memory.DefaultExtractConfig()
	c.Enabled, c.PastClaudeEffort = true, "turbo"
	if err := call(t, lc, "memory.config.set", c, nil, nil); err == nil || !strings.Contains(err.Error(), "conversas anteriores") {
		t.Fatalf("esforço inválido: %v", err)
	}
	c.PastClaudeEffort, c.PastClaudeModel = "high", "opus"
	var info extractInfo
	if err := call(t, lc, "memory.config.set", c, &info, nil); err != nil || info.Config.PastClaudeModel != "opus" {
		t.Fatalf("%+v %v", info.Config, err)
	}
	// Vazio = os de todos os dias.
	p := memory.ExtractConfig{ClaudeModel: "sonnet", ClaudeEffort: "medium", PastClaudeEffort: "low"}.ForPast()
	if p.ClaudeModel != "sonnet" || p.ClaudeEffort != "low" {
		t.Fatalf("%+v", p)
	}
}
