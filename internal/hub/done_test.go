package hub

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/link"
)

func TestSummarize(t *testing.T) {
	long := strings.Repeat("palavra ", 60)
	cases := []struct{ name, in, summary, question string }{
		{"curta", "Feito.", "Feito.", ""},
		{"vazia", "  \n\n ", "", ""},
		{"markdown",
			"## Resumo\n\n- **Build** passou\n- ver [o log](http://x/y)\n\n```go\nx := 1\n```\n> nota `a`\n\n---\nAvanço?",
			"Resumo Build passou ver o log nota a Avanço?", ""},
		{"tabela", "| a | b |\n|---|:-:|\n| 1 | 2 |", "a b 1 2", ""},
		{"pergunta no fim", long + "\n\nJá está tudo. Faço o commit e o push?",
			strings.TrimSpace(clipWords(strings.TrimSpace(long)+" Já está tudo. Faço o commit e o push?", doneSummary)),
			"Faço o commit e o push?"},
		{"sem pergunta", long + "\n\nFica assim.", clipWords(strings.TrimSpace(long)+" Fica assim.", doneSummary), ""},
	}
	for _, c := range cases {
		s, q := summarize(c.in)
		if s != c.summary || q != c.question {
			t.Errorf("%s: summarize = %q, %q; queria %q, %q", c.name, s, q, c.summary, c.question)
		}
	}
	if s, _ := summarize(long); !strings.HasSuffix(s, "…") || len([]rune(s)) > doneSummary+1 {
		t.Errorf("o princípio não foi cortado: %q", s)
	}
	// Uma pergunta muito comprida fica com o fim.
	q := strings.Repeat("x", 300) + "?"
	if _, got := summarize(long + "\n" + q); !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "x?") || len([]rune(got)) != doneQuestion+1 {
		t.Errorf("pergunta comprida = %q", got)
	}
}

func TestDoneLog(t *testing.T) {
	var d doneLog
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	d.add(FinishedTurn{Instance: "a", Session: "s1", Turn: "t1", Ended: t0})
	d.add(FinishedTurn{Instance: "a", Session: "s2", Turn: "t2", Ended: t0.Add(time.Minute)})
	d.add(FinishedTurn{Instance: "a", Session: "s1", Turn: "t3", Ended: t0.Add(2 * time.Minute)})
	turns := func(list []FinishedTurn) string {
		var out []string
		for _, e := range list {
			out = append(out, e.Turn)
		}
		return strings.Join(out, " ")
	}
	// Só o último de cada conversa, do mais recente para o mais antigo.
	if got := turns(d.recent(t0.Add(3 * time.Minute))); got != "t3 t2" {
		t.Fatalf("recent = %q", got)
	}
	// Passado doneKeep já não conta, e o seguinte a entrar tira-o de vez.
	if got := turns(d.recent(t0.Add(doneKeep + 90*time.Second))); got != "t3" {
		t.Fatalf("depois de doneKeep = %q", got)
	}
	d.add(FinishedTurn{Instance: "a", Session: "s3", Turn: "t4", Ended: t0.Add(doneKeep + 90*time.Second)})
	if len(d.list) != 2 {
		t.Fatalf("lista = %+v", d.list)
	}
	for i := 0; i < doneMax+10; i++ {
		d.add(FinishedTurn{Instance: "b", Session: "x" + string(rune('A'+i%26)) + strings.Repeat("y", i/26), Turn: "n", Ended: t0.Add(doneKeep + 2*time.Minute)})
	}
	if len(d.list) != doneMax {
		t.Fatalf("o máximo não se cumpriu: %d", len(d.list))
	}
}

// doneWatcher acompanha turn.watch numa ligação e guarda a última lista.
type doneWatcher struct {
	mu   sync.Mutex
	last []FinishedTurn
	n    int
	wake chan struct{}
}

func watchDone(t *testing.T, lc *link.Conn) *doneWatcher {
	t.Helper()
	w := &doneWatcher{wake: make(chan struct{}, 64)}
	// Sem t: o pedido acaba com a ligação, no fim do teste, e isso não é um erro.
	go lc.Call(context.Background(), "turn.watch", nil, func(c []byte) {
		var list []FinishedTurn
		json.Unmarshal(c, &list)
		w.mu.Lock()
		w.last, w.n = list, w.n+1
		w.mu.Unlock()
		w.wake <- struct{}{}
	})
	return w
}

// until espera por uma lista que cumpra ok.
func (w *doneWatcher) until(t *testing.T, what string, ok func([]FinishedTurn) bool) []FinishedTurn {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		w.mu.Lock()
		last, n := w.last, w.n
		w.mu.Unlock()
		if n > 0 && ok(last) {
			return last
		}
		select {
		case <-w.wake:
		case <-deadline:
			t.Fatalf("turn.watch: %s; última lista: %+v", what, last)
		}
	}
}

func hasSession(list []FinishedTurn, session string) *FinishedTurn {
	for i := range list {
		if list[i].Session == session {
			return &list[i]
		}
	}
	return nil
}

// Um pedido que acaba noutra instância chega à app móvel que também lá está,
// com o título e o princípio da resposta; não chega a um computador da outra
// instância nem a um telemóvel que lá não está. Essa app responde-lhe sem
// trocar de ligação.
func TestTurnWatchAcrossInstances(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const a, b = "instancia-a-0001", "instancia-b-0002"
	const tel, ws = "maq-tel-0001", "maq-ws-00001"
	als := dialMachine(t, h, a, Machine{ID: "maq-als-0001", Name: "ALS", Share: ShareWrite, Visible: true}, true)
	dialMachine(t, h, b, Machine{ID: ws, Name: "WS", Share: ShareWrite, Visible: true}, true)
	phoneA := dialMachine(t, h, a, Machine{ID: tel, Name: "Tel", Kind: KindMobile}, false)
	phoneB := dialMachine(t, h, b, Machine{ID: tel, Name: "Tel", Kind: KindMobile}, false)
	stranger := dialMachine(t, h, a, Machine{ID: "maq-tel-0002", Name: "Outro", Kind: KindMobile}, false)

	onA, onALS, onStranger := watchDone(t, phoneA.lc), watchDone(t, als.lc), watchDone(t, stranger.lc)
	empty := func(l []FinishedTurn) bool { return len(l) == 0 }
	onA.until(t, "começa vazia", empty)

	var p Project
	if err := call(t, phoneB.lc, "project.create", map[string]string{"name": "Whitestar"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	first, done := sendVia(t, phoneB.lc, map[string]any{"project": p.ID, "prompt": "olá", "detach": true, "machine": ws})
	close(be.step) // o pedido acaba: "feito: olá"
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	sid := first.Session
	got := onA.until(t, "o pedido da outra instância", func(l []FinishedTurn) bool { return hasSession(l, sid) != nil })
	e := hasSession(got, sid)
	if e.Instance != b || e.Project != p.ID || e.ProjectName != "Whitestar" || e.Machine != ws || e.Error || e.Summary != "feito: olá" || e.Turn == "" ||
		!strings.Contains(e.Title, "olá") || e.Ended.IsZero() {
		t.Fatalf("entrada = %+v", e)
	}
	// O computador da outra instância e o telemóvel que só está nesta não o veem.
	time.Sleep(100 * time.Millisecond)
	onALS.until(t, "o computador da instância a não vê a b", empty)
	onStranger.until(t, "um telemóvel que não está na b não a vê", empty)

	// A resposta pelo cartão: corre na instância b, na mesma conversa.
	_, again := sendVia(t, phoneA.lc, map[string]any{"instance": b, "project": p.ID, "session": sid, "prompt": "e agora?", "detach": true, "machine": ws})
	if err := <-again; err != nil {
		t.Fatal(err)
	}
	onA.until(t, "a resposta acabou", func(l []FinishedTurn) bool {
		x := hasSession(l, sid)
		return x != nil && x.Turn != e.Turn && x.Summary == "feito: e agora?" && len(l) == 1
	})
	// Quem não está na outra instância não o pode pedir; nem uma conversa nova.
	for _, c := range []struct {
		lc  *link.Conn
		req map[string]any
	}{
		{stranger.lc, map[string]any{"instance": b, "project": p.ID, "session": sid, "prompt": "x", "detach": true}},
		{als.lc, map[string]any{"instance": b, "project": p.ID, "session": sid, "prompt": "x", "detach": true}},
		{phoneA.lc, map[string]any{"instance": b, "project": p.ID, "prompt": "nova", "detach": true}},
	} {
		if err := call(t, c.lc, "chat.send", c.req, nil, nil); err == nil || !strings.Contains(err.Error(), "nessa instância") {
			t.Fatalf("chat.send %v: %v", c.req, err)
		}
	}
	// Sem "instance" continua a ser a instância da ligação: o projeto da b não existe na a.
	if err := call(t, phoneA.lc, "chat.send", map[string]any{"project": p.ID, "session": sid, "prompt": "x"}, nil, nil); err == nil {
		t.Fatal("o projeto de outra instância foi aceite sem instance")
	}

	// Uma conversa apagada sai da lista.
	if err := call(t, phoneB.lc, "session.delete", map[string]string{"session": sid}, nil, nil); err != nil {
		t.Fatal(err)
	}
	h.machines.bump()
	onA.until(t, "a conversa apagada sai", empty)
}

// Um pedido cancelado não vai para os acabados: quem o parou já sabe.
func TestTurnDoneSkipsCancelled(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const a = "instancia-a-0001"
	phone := dialMachine(t, h, a, Machine{ID: "maq-tel-0001", Name: "Tel", Kind: KindMobile}, false)
	var p Project
	if err := call(t, phone.lc, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	first, done := sendVia(t, phone.lc, map[string]any{"project": p.ID, "prompt": "olá", "detach": true, "machine": MachineHub})
	var res map[string]bool
	if err := call(t, phone.lc, "chat.cancel", map[string]string{"session": first.Session}, &res, nil); err != nil || !res["cancelled"] {
		t.Fatalf("chat.cancel = %v, %v", res, err)
	}
	<-be.dead
	<-done
	if list := h.done.recent(time.Now()); len(list) != 0 {
		t.Fatalf("o cancelado ficou: %+v", list)
	}
}
