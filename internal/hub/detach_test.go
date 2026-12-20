package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/link"
	"app/internal/secure"
)

// stepBackend emite um evento por cada valor recebido em step e acaba quando
// o canal fecha (ou quando o pedido é cancelado).
type stepBackend struct {
	step chan string
	dead chan struct{} // fechado se o pedido for cancelado
}

func (b *stepBackend) Run(ctx context.Context, t Turn, emit func([]byte)) (TurnResult, error) {
	for {
		select {
		case w, ok := <-b.step:
			if !ok {
				return TurnResult{SessionID: t.SessionID, Text: "feito: " + t.Prompt}, nil
			}
			ev, _ := json.Marshal(map[string]string{"type": "delta", "text": w})
			emit(ev)
		case <-ctx.Done():
			close(b.dead)
			return TurnResult{}, errors.New("turno cancelado")
		}
	}
}

// texts junta o texto dos eventos "delta" recebidos, por ordem.
type texts struct {
	mu   sync.Mutex
	all  []string
	n    int // todos os eventos, com o compilot_session
	turn string
	sid  string
	wake chan struct{}
}

func newTexts() *texts { return &texts{wake: make(chan struct{}, 64)} }

func (x *texts) see(c []byte) {
	var ev struct {
		Type      string `json:"type"`
		Text      string `json:"text"`
		Turn      string `json:"turn"`
		SessionID string `json:"session_id"`
	}
	json.Unmarshal(c, &ev)
	x.mu.Lock()
	x.n++
	switch ev.Type {
	case "delta":
		x.all = append(x.all, ev.Text)
	case "compilot_session":
		x.turn, x.sid = ev.Turn, ev.SessionID
	case "compilot_gap":
		x.all = append(x.all, "<gap>")
	}
	x.mu.Unlock()
	select {
	case x.wake <- struct{}{}:
	default:
	}
}

func (x *texts) snapshot() (string, int, string, string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return strings.Join(x.all, " "), x.n, x.turn, x.sid
}

func (x *texts) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		if got, _, _, _ := x.snapshot(); got == want {
			return
		}
		select {
		case <-x.wake:
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			got, _, _, _ := x.snapshot()
			t.Fatalf("eventos = %q, queria %q", got, want)
		}
	}
}

func TestDetachedTurnSurvivesLinkDrop(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const inst = "instancia-a-0001"
	a := dialHub(t, h, inst)
	var p Project
	if err := call(t, a, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}

	// O pedido começa e a ligação cai a meio.
	got := newTexts()
	sent := make(chan error, 1)
	go func() {
		sent <- call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "trabalho longo", Detach: true}, nil, got.see)
	}()
	be.step <- "um"
	be.step <- "dois"
	got.waitFor(t, "um dois")
	_, seen, turn, sid := got.snapshot()
	if turn == "" || sid == "" {
		t.Fatalf("o primeiro evento devia trazer a sessão e o pedido: sessão=%q pedido=%q", sid, turn)
	}
	a.Close()
	if err := <-sent; err == nil {
		t.Fatal("o chat.send devia falhar quando a ligação cai")
	}

	// O pedido continua a correr sem ninguém ligado.
	be.step <- "três"
	select {
	case <-be.dead:
		t.Fatal("o pedido foi cancelado com a queda da ligação")
	default:
	}

	// Volta a ligar: a conversa aparece como estando a correr, mesmo sendo nova.
	b := dialHub(t, h, inst)
	var list []Session
	if err := call(t, b, "session.list", map[string]string{"project": p.ID}, &list, nil); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != sid || list[0].Running == nil || list[0].Running.Turn != turn || list[0].Running.Prompt != "trabalho longo" {
		t.Fatalf("session.list = %+v", list)
	}
	var hist []Message
	if err := call(t, b, "session.history", map[string]string{"session": sid}, &hist, nil); err != nil || len(hist) != 0 {
		t.Fatalf("histórico de uma conversa nova a correr = %v, %v", hist, err)
	}
	// Outra instância não vê nem retoma o pedido.
	other := dialHub(t, h, "instancia-b-0002")
	var none AttachResult
	if err := call(t, other, "chat.attach", AttachRequest{Session: sid, Turn: turn}, &none, nil); err != nil || none.State != "none" {
		t.Fatalf("outra instância: %+v, %v", none, err)
	}
	// Um pedido que não é o esperado também não.
	if err := call(t, b, "chat.attach", AttachRequest{Session: sid, Turn: "outro"}, &none, nil); err != nil || none.State != "none" {
		t.Fatalf("pedido errado: %+v, %v", none, err)
	}

	// Retoma de onde ficou: recebe o que perdeu e depois o resto, até ao resultado.
	attached := make(chan AttachResult, 1)
	go func() {
		var r AttachResult
		if err := call(t, b, "chat.attach", AttachRequest{Session: sid, Turn: turn, From: seen}, &r, got.see); err != nil {
			r.State = "erro: " + err.Error()
		}
		attached <- r
	}()
	got.waitFor(t, "um dois três")
	be.step <- "quatro"
	got.waitFor(t, "um dois três quatro")
	close(be.step)
	r := <-attached
	var res TurnResult
	json.Unmarshal(r.Result, &res)
	if r.State != "done" || res.Text != "feito: trabalho longo" || res.SessionID != sid {
		t.Fatalf("resultado da retoma = %+v (%+v)", r, res)
	}

	// Acabado há pouco: quem perdeu o fim ainda o vai buscar, do princípio.
	late := newTexts()
	var again AttachResult
	if err := call(t, b, "chat.attach", AttachRequest{Session: sid, Turn: turn}, &again, late.see); err != nil || again.State != "done" {
		t.Fatalf("retoma depois do fim: %+v, %v", again, err)
	}
	if all, _, _, _ := late.snapshot(); all != "um dois três quatro" {
		t.Fatalf("eventos da retoma depois do fim = %q", all)
	}
	// Já não está a correr, e ficou no índice.
	var after []Session
	if err := call(t, b, "session.list", map[string]string{"project": p.ID}, &after, nil); err != nil || len(after) != 1 || after[0].Running != nil {
		t.Fatalf("session.list depois do fim = %+v, %v", after, err)
	}
}

func TestTurnWithoutDetachDiesWithLink(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const inst = "instancia-a-0001"
	a := dialHub(t, h, inst)
	var p Project
	call(t, a, "project.create", map[string]string{"name": "P"}, &p, nil)
	got := newTexts()
	go func() { call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "curto"}, nil, got.see) }()
	be.step <- "um"
	got.waitFor(t, "um")
	if _, _, turn, _ := got.snapshot(); turn != "" {
		t.Fatalf("sem detach o pedido não é retomável, mas veio turn=%q", turn)
	}
	a.Close()
	select {
	case <-be.dead:
	case <-time.After(5 * time.Second):
		t.Fatal("sem detach o pedido devia acabar com a ligação")
	}
}

func TestAttachFailedAndCancelled(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const inst = "instancia-a-0001"
	a := dialHub(t, h, inst)
	var p Project
	call(t, a, "project.create", map[string]string{"name": "P"}, &p, nil)
	got := newTexts()
	go func() {
		call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "para cancelar", Detach: true}, nil, got.see)
	}()
	be.step <- "um"
	got.waitFor(t, "um")
	_, seen, turn, sid := got.snapshot()
	a.Close()

	// Retoma e cancela: o cancelamento continua a funcionar e a retoma recebe o erro.
	b := dialHub(t, h, inst)
	attached := make(chan AttachResult, 1)
	go func() {
		var r AttachResult
		call(t, b, "chat.attach", AttachRequest{Session: sid, Turn: turn, From: seen}, &r, nil)
		attached <- r
	}()
	var res map[string]bool
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := call(t, b, "chat.cancel", map[string]string{"session": sid}, &res, nil); err != nil {
			t.Fatal(err)
		}
		if res["cancelled"] || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !res["cancelled"] {
		t.Fatal("o pedido retomado devia poder ser cancelado")
	}
	if r := <-attached; r.State != "failed" || r.Error != "turno cancelado" {
		t.Fatalf("retoma de um pedido cancelado = %+v", r)
	}
}

func TestRunBufferGap(t *testing.T) {
	r := newTurnRun("s", "i", "p", "", "x", true)
	big := []byte(`{"type":"delta","text":"` + strings.Repeat("a", maxRunBuffer/2) + `"}`)
	r.emit([]byte(`{"type":"delta","text":"primeiro"}`))
	r.emit(big)
	r.emit(big) // já não cabe tudo: sai o mais antigo
	r.emit([]byte(`{"type":"delta","text":"último"}`))
	r.finish([]byte(`{}`), nil)
	var types []string
	_, err := r.follow(context.Background(), 0, func(c []byte) error {
		var ev struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		json.Unmarshal(c, &ev)
		if len(ev.Text) > 20 {
			ev.Text = "grande"
		}
		types = append(types, strings.TrimSpace(ev.Type+" "+ev.Text))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(types, ","); !strings.HasPrefix(got, "compilot_gap,") || !strings.HasSuffix(got, "delta último") {
		t.Fatalf("retoma com eventos perdidos = %s", got)
	}
}

// agentLink é uma ligação a um agent falso que responde a tool.invoke.
func agentLink(t *testing.T, answer func(ToolCall) (ToolResult, error)) (agent, hubSide *link.Conn) {
	t.Helper()
	a, b := net.Pipe()
	var sa, sb *secure.Conn
	var ea, eb error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); sa, ea = secure.Client(a, testPSK) }()
	go func() { defer wg.Done(); sb, eb = secure.Server(b, testPSK) }()
	wg.Wait()
	if ea != nil || eb != nil {
		t.Fatalf("handshake: %v / %v", ea, eb)
	}
	agent, hubSide = link.New(sa), link.New(sb)
	agent.Handle("tool.invoke", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		var c ToolCall
		json.Unmarshal(data, &c)
		res, err := answer(c)
		if err != nil {
			return nil, err
		}
		return json.Marshal(res)
	})
	go agent.Serve()
	go hubSide.Serve()
	t.Cleanup(func() { agent.Close(); hubSide.Close() })
	return agent, hubSide
}

func waitDown(t *testing.T, lc *link.Conn) {
	t.Helper()
	select {
	case <-lc.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a ligação não fechou")
	}
}

func TestToolsWaitForReconnect(t *testing.T) {
	old := reconnectWait
	defer func() { reconnectWait = old }()
	reconnectWait = 5 * time.Second
	echo := func(tag string) func(ToolCall) (ToolResult, error) {
		return func(c ToolCall) (ToolResult, error) {
			return ToolResult{Text: fmt.Sprintf("%s:%s:%s", tag, c.Name, c.Scope)}, nil
		}
	}
	agent1, hub1 := agentLink(t, echo("primeira"))
	s := &mcpSession{patient: true}
	s.retarget(hub1, "bilhete-1")
	if text, isErr := s.invoke(context.Background(), "read_file", nil); isErr || text != "primeira:read_file:bilhete-1" {
		t.Fatalf("chamada normal = %q, %v", text, isErr)
	}

	// A ligação cai: a chamada seguinte espera pela nova e segue por ela, com o bilhete novo.
	agent1.Close()
	waitDown(t, hub1)
	out := make(chan string, 1)
	go func() {
		text, isErr := s.invoke(context.Background(), "grep", nil)
		out <- fmt.Sprintf("%s|%v", text, isErr)
	}()
	select {
	case got := <-out:
		t.Fatalf("a chamada devia esperar pela ligação, mas respondeu %q", got)
	case <-time.After(150 * time.Millisecond):
	}
	_, hub2 := agentLink(t, echo("segunda"))
	s.retarget(hub2, "bilhete-2")
	select {
	case got := <-out:
		if got != "segunda:grep:bilhete-2|false" {
			t.Fatalf("depois de religar = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a chamada não seguiu depois de religar")
	}

	// A ligação cai com uma chamada a meio: não é repetida, o modelo é avisado.
	started := make(chan struct{})
	agent3, hub3 := agentLink(t, func(ToolCall) (ToolResult, error) {
		close(started)
		time.Sleep(10 * time.Second)
		return ToolResult{}, nil
	})
	s.retarget(hub3, "bilhete-3")
	go func() {
		text, isErr := s.invoke(context.Background(), "run_command", nil)
		out <- fmt.Sprintf("%s|%v", text, isErr)
	}()
	<-started
	agent3.Close()
	waitDown(t, hub3)
	_, hub4 := agentLink(t, echo("quarta"))
	s.retarget(hub4, "bilhete-4")
	select {
	case got := <-out:
		if got != toolDropped+"|true" {
			t.Fatalf("chamada apanhada pela queda = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a chamada apanhada pela queda não respondeu")
	}

	// Sem o COMPILOT voltar, a espera acaba e as chamadas seguintes falham logo.
	reconnectWait = 200 * time.Millisecond
	agent4 := hub4
	agent4.Close()
	waitDown(t, hub4)
	start := time.Now()
	if text, isErr := s.invoke(context.Background(), "read_file", nil); !isErr || text != toolOffline {
		t.Fatalf("sem religar = %q, %v", text, isErr)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > 3*time.Second {
		t.Fatalf("esperou %s, devia esperar cerca de 200ms", d)
	}
	start = time.Now()
	if text, isErr := s.invoke(context.Background(), "read_file", nil); !isErr || text != toolOffline {
		t.Fatalf("depois de desistir = %q, %v", text, isErr)
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("depois de desistir devia falhar logo, demorou %s", d)
	}

	// Um pedido que não sobrevive à ligação falha logo, como sempre.
	plain := &mcpSession{}
	plain.retarget(hub4, "")
	if text, isErr := plain.invoke(context.Background(), "read_file", nil); !isErr || !strings.Contains(text, "did not answer") {
		t.Fatalf("sem paciência = %q, %v", text, isErr)
	}
}

// Um segundo cliente da mesma instância (o telemóvel) acompanha com "watch":
// vê os eventos todos sem tirar o pedido a quem o fez nem lhe mexer nas
// ferramentas.
func TestAttachWatchDoesNotTakeOver(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const inst = "instancia-a-0001"
	a := dialHub(t, h, inst)
	var p Project
	if err := call(t, a, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	var inf Info
	if err := call(t, a, "hub.info", nil, &inf, nil); err != nil || !contains(inf.Features, "attach.watch") {
		t.Fatalf("hub.info devia anunciar attach.watch: %+v, %v", inf, err)
	}

	owner := newTexts()
	sent := make(chan error, 1)
	var res TurnResult
	go func() {
		sent <- call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "do PC", Detach: true}, &res, owner.see)
	}()
	be.step <- "um"
	owner.waitFor(t, "um")
	_, _, turn, sid := owner.snapshot()

	// As ferramentas do pedido: um alvo que o watch não pode mudar.
	h.mu.Lock()
	run := h.running[sid].run
	h.mu.Unlock()
	mark := &mcpSession{scope: "bilhete-do-pc"}
	run.tools = mark

	watch := func(lc *link.Conn, x *texts) chan AttachResult {
		out := make(chan AttachResult, 1)
		go func() {
			var r AttachResult
			if err := call(t, lc, "chat.attach", AttachRequest{Session: sid, Turn: turn, Watch: true}, &r, x.see); err != nil {
				r.State = "erro: " + err.Error()
			}
			out <- r
		}()
		return out
	}
	b, c := dialHub(t, h, inst), dialHub(t, h, inst)
	seenB, seenC := newTexts(), newTexts()
	doneB, doneC := watch(b, seenB), watch(c, seenC)
	seenB.waitFor(t, "um")
	seenC.waitFor(t, "um")

	be.step <- "dois"
	owner.waitFor(t, "um dois") // quem fez o pedido continua a recebê-lo
	seenB.waitFor(t, "um dois")
	seenC.waitFor(t, "um dois")
	select {
	case err := <-sent:
		t.Fatalf("o chat.send de quem fez o pedido acabou com o watch: %v", err)
	default:
	}
	if lc, scope := mark.target(); lc != nil || scope != "bilhete-do-pc" {
		t.Fatalf("o watch mexeu nas ferramentas: %v %q", lc, scope)
	}

	// Quem chega a meio com «from» só recebe o que ainda não viu.
	_, already, _, _ := owner.snapshot()
	d := dialHub(t, h, inst)
	seenD := newTexts()
	doneD := make(chan AttachResult, 1)
	go func() {
		var r AttachResult
		call(t, d, "chat.attach", AttachRequest{Session: sid, Turn: turn, From: already, Watch: true}, &r, seenD.see)
		doneD <- r
	}()

	// Um watcher que sai não afeta os outros.
	c.Close()
	<-doneC
	be.step <- "três"
	owner.waitFor(t, "um dois três")
	seenB.waitFor(t, "um dois três")
	seenD.waitFor(t, "três")

	close(be.step)
	if err := <-sent; err != nil || res.Text != "feito: do PC" {
		t.Fatalf("resultado de quem fez o pedido: %+v, %v", res, err)
	}
	if r := <-doneD; r.State != "done" {
		t.Fatalf("watch a meio = %+v", r)
	}
	r := <-doneB
	var got TurnResult
	json.Unmarshal(r.Result, &got)
	if r.State != "done" || got.Text != "feito: do PC" {
		t.Fatalf("resultado do watch = %+v (%+v)", r, got)
	}

	// Sem watch, o segundo cliente toma o pedido: é o comportamento antigo.
	be2 := make(chan string)
	be.step = be2
	owner2 := newTexts()
	sent2 := make(chan error, 1)
	go func() {
		sent2 <- call(t, a, "chat.send", ChatRequest{Project: p.ID, Session: sid, Prompt: "outra vez", Detach: true}, nil, owner2.see)
	}()
	be2 <- "x"
	owner2.waitFor(t, "x")
	_, _, turn2, _ := owner2.snapshot()
	taken := make(chan AttachResult, 1)
	go func() {
		var r AttachResult
		call(t, b, "chat.attach", AttachRequest{Session: sid, Turn: turn2}, &r, nil)
		taken <- r
	}()
	if err := <-sent2; err == nil || !strings.Contains(err.Error(), "acompanhado por outra ligação") {
		t.Fatalf("sem watch o chat.send devia ser substituído: %v", err)
	}
	close(be2)
	if r := <-taken; r.State != "done" {
		t.Fatalf("retoma sem watch = %+v", r)
	}
}
