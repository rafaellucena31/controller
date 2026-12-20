package hub

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func turnOf(id, key, session, inst string, started time.Time) *turnRun {
	return &turnRun{id: id, key: key, session: session, instance: inst, started: started}
}

func TestTurnLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "turns.json")
	var logged []string
	logf := func(f string, a ...any) { logged = append(logged, f) }
	l := openTurnLog(path, logf)
	now := time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	if len(logged) != 0 {
		t.Fatalf("um diário que ainda não existe não é erro: %v", logged)
	}

	l.begin(turnOf("t1", "chave-um-0001", "s1", "inst-a", now))
	l.begin(turnOf("t2", "", "s2", "inst-a", now))
	l.begin(turnOf("t3", "chave-tres-001", "s3", "inst-b", now))
	if e, ok := l.find("inst-a", "chave-um-0001", ""); !ok || e.State != TurnRunning || e.Turn != "t1" || e.Session != "s1" {
		t.Fatalf("pela chave: %+v %v", e, ok)
	}
	if e, ok := l.find("inst-a", "", "t2"); !ok || e.Session != "s2" || e.Key != "" {
		t.Fatalf("pelo turn: %+v %v", e, ok)
	}
	// Só na instância do pedido, e nunca sem dizer o que se procura.
	if _, ok := l.find("inst-b", "chave-um-0001", ""); ok {
		t.Fatal("outra instância encontrou o pedido pela chave")
	}
	if _, ok := l.find("inst-b", "", "t1"); ok {
		t.Fatal("outra instância encontrou o pedido pelo turn")
	}
	if _, ok := l.find("inst-a", "", ""); ok {
		t.Fatal("sem chave nem turn não se encontra nada (t2 não tem chave)")
	}
	if _, ok := l.find("inst-a", "chave-que-nao-ha", "turn-que-nao-ha"); ok {
		t.Fatal("encontrou um pedido que não existe")
	}

	// Acabar: bem, mal, e noutra conversa (um fork).
	l.end(turnOf("t1", "", "", "", now), "s1-fork", nil)
	l.end(turnOf("t2", "", "", "", now), "", errors.New("turno cancelado"))
	l.end(turnOf("nao-existe", "", "", "", now), "x", nil)
	if e, _ := l.find("inst-a", "", "t1"); e.State != TurnDone || e.Session != "s1-fork" || e.Error != "" {
		t.Fatalf("acabou bem: %+v", e)
	}
	if e, _ := l.find("inst-a", "", "t2"); e.State != TurnFailed || e.Error != "turno cancelado" || e.Session != "s2" {
		t.Fatalf("acabou mal: %+v", e)
	}

	// Outro hub sobre o mesmo ficheiro (um reinício): o que estava a correr
	// foi interrompido, e isso fica escrito.
	l2 := openTurnLog(path, logf)
	if e, ok := l2.find("inst-b", "chave-tres-001", ""); !ok || e.State != TurnInterrupted {
		t.Fatalf("depois do reinício: %+v %v", e, ok)
	}
	if e, _ := l2.find("inst-a", "", "t1"); e.State != TurnDone {
		t.Fatalf("o que tinha acabado mudou: %+v", e)
	}
	var onDisk []turnEntry
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &onDisk); err != nil || len(onDisk) != 3 || onDisk[2].State != TurnInterrupted {
		t.Fatalf("no disco: %s (%v)", b, err)
	}
	if st, _ := os.Stat(path + ".tmp"); st != nil {
		t.Fatal("ficou o ficheiro temporário")
	}

	// Os antigos saem pelo prazo; um que ainda corre fica, seja de quando for.
	l2.now = func() time.Time { return now.Add(turnLogKeep + time.Minute) }
	l2.begin(turnOf("t9", "", "s9", "inst-a", now.Add(-30*24*time.Hour)))
	if _, ok := l2.find("inst-a", "", "t1"); ok {
		t.Fatal("um pedido fora do prazo ficou")
	}
	if e, ok := l2.find("inst-a", "", "t9"); !ok || e.State != TurnRunning {
		t.Fatalf("um pedido a correr saiu pelo prazo: %+v %v", e, ok)
	}
	// E pelo número: ficam os mais recentes.
	l3 := openTurnLog(filepath.Join(t.TempDir(), "turns.json"), logf)
	l3.now = func() time.Time { return now }
	for i := 0; i < turnLogMax+3; i++ {
		r := turnOf("n"+strings.Repeat("0", 3)+string(rune('a'+i%26))+time.Duration(i).String(), "", "s", "inst-a", now)
		l3.begin(r)
		l3.end(r, "", nil)
	}
	l3.mu.Lock()
	n, first := len(l3.list), l3.list[0].Turn
	l3.mu.Unlock()
	if n != turnLogMax || first != "n000d3ns" {
		t.Fatalf("ficaram %d (limite %d), o mais antigo é %q", n, turnLogMax, first)
	}

	// Um ficheiro estragado não impede o hub de arrancar.
	bad := filepath.Join(t.TempDir(), "turns.json")
	os.WriteFile(bad, []byte("{isto não é uma lista"), 0600)
	logged = nil
	lb := openTurnLog(bad, logf)
	if len(logged) != 1 || len(lb.list) != 0 {
		t.Fatalf("ficheiro ilegível: avisos=%v, entradas=%d", logged, len(lb.list))
	}
	lb.begin(turnOf("t1", "", "s1", "inst-a", now))
	if _, ok := openTurnLog(bad, logf).find("inst-a", "", "t1"); !ok {
		t.Fatal("depois de um ficheiro estragado o diário não voltou a gravar")
	}
}

func TestValidTurnKey(t *testing.T) {
	for k, want := range map[string]bool{
		"abcdefgh": true, "Pedido-2026-0001": true, strings.Repeat("a", maxTurnKey): true,
		"": false, "curta": false, strings.Repeat("a", maxTurnKey+1): false,
		"com espaço 1": false, "com/barra-01": false, "acentuação-1": false, "ponto.final1": false,
	} {
		if got := validTurnKey(k); got != want {
			t.Errorf("validTurnKey(%q) = %v", k, got)
		}
	}
}

// Quem perdeu a ligação a meio de um pedido pergunta ao hub o que foi feito
// dele: pela chave que lhe deu, mesmo sem ter chegado a saber o turn.
func TestChatLookup(t *testing.T) {
	old := finishedKeep
	finishedKeep = 150 * time.Millisecond
	t.Cleanup(func() { finishedKeep = old })
	dir := t.TempDir()
	st, _ := OpenStore(dir)
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const inst = "instancia-a-0001"
	a := dialHub(t, h, inst)
	var inf Info
	if err := call(t, a, "hub.info", nil, &inf, nil); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"turn.lookup", "memory.over", "files.raw", "files.read", "machines", "attach.watch"} {
		if !hasName(inf.Features, f) {
			t.Errorf("hub.info não anuncia %q: %v", f, inf.Features)
		}
	}
	var p Project
	if err := call(t, a, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	lookup := func(_ any, req map[string]string) (LookupResult, error) {
		var r LookupResult
		err := call(t, a, "chat.lookup", req, &r, nil)
		return r, err
	}
	const key = "pedido-da-app-0001"
	if r, err := lookup(a, map[string]string{"key": key}); err != nil || r.State != TurnNone || r.Session != "" {
		t.Fatalf("antes de pedir: %+v %v", r, err)
	}
	if _, err := lookup(a, map[string]string{}); err == nil {
		t.Fatal("lookup sem chave nem turn devia falhar")
	}
	if err := call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "x", Detach: true, Key: "má chave"}, nil, nil); err == nil || !strings.Contains(err.Error(), "chave do pedido inválida") {
		t.Fatalf("chave inválida: %v", err)
	}

	got := newTexts()
	sent := make(chan error, 1)
	go func() {
		sent <- call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "trabalho", Detach: true, Key: key}, nil, got.see)
	}()
	be.step <- "um"
	got.waitFor(t, "um")
	_, _, turn, sid := got.snapshot()
	r, err := lookup(a, map[string]string{"key": key})
	if err != nil || r.State != TurnRunning || r.Session != sid || r.Turn != turn || turn == "" {
		t.Fatalf("a correr: %+v %v (sessão %s, turn %s)", r, err, sid, turn)
	}
	// O mesmo pedido outra vez (a app não soube que chegou): não corre de novo.
	err = call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "trabalho", Detach: true, Key: key}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "pedido repetido") {
		t.Fatalf("pedido repetido: %v", err)
	}
	// Outra instância não sabe dele.
	other := dialHub(t, h, "instancia-b-0002")
	var none LookupResult
	if err := call(t, other, "chat.lookup", map[string]string{"key": key, "turn": turn}, &none, nil); err != nil || none.State != TurnNone {
		t.Fatalf("outra instância: %+v %v", none, err)
	}

	// Um hub que arranca sobre o mesmo sítio com o pedido a meio (um
	// reinício): para ele o pedido foi interrompido, e diz-o a quem o retoma.
	st2, _ := OpenStore(dir)
	h2 := New(Config{PSK: testPSK, Store: st2, Backend: &fakeBackend{}})
	b := dialHub(t, h2, inst)
	var cut LookupResult
	if err := call(t, b, "chat.lookup", map[string]string{"key": key}, &cut, nil); err != nil || cut.State != TurnInterrupted || cut.Session != sid || cut.Turn != turn {
		t.Fatalf("depois do reinício: %+v %v", cut, err)
	}
	var att AttachResult
	if err := call(t, b, "chat.attach", AttachRequest{Session: sid, Turn: turn, Watch: true}, &att, nil); err != nil || att.State != "none" || att.Last != TurnInterrupted || att.Session != sid {
		t.Fatalf("retomar depois do reinício: %+v %v", att, err)
	}
	// Um pedido de que o diário não sabe continua a ser só "none".
	var unknown AttachResult
	if err := call(t, b, "chat.attach", AttachRequest{Session: sid, Turn: "outro-turn"}, &unknown, nil); err != nil || unknown.State != "none" || unknown.Last != "" || unknown.Session != "" {
		t.Fatalf("turn desconhecido: %+v %v", unknown, err)
	}

	// No hub original o pedido acaba. Passado o tempo em que se pode retomar,
	// quem volta fica a saber que acabou (e em que conversa), sem erro.
	close(be.step)
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if r, _ := lookup(a, map[string]string{"turn": turn}); r.State != TurnDone || r.Session != sid {
		t.Fatalf("acabado: %+v", r)
	}
	var live AttachResult
	if err := call(t, a, "chat.attach", AttachRequest{Session: sid, Turn: turn}, &live, nil); err != nil || live.State != "done" || live.Last != "" {
		t.Fatalf("acabado há pouco ainda se retoma: %+v %v", live, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		live = AttachResult{}
		if err := call(t, a, "chat.attach", AttachRequest{Session: sid, Turn: turn}, &live, nil); err != nil {
			t.Fatal(err)
		}
		if live.State == "none" || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if live.State != "none" || live.Last != TurnDone || live.Session != sid || live.Error != "" {
		t.Fatalf("acabado há muito: %+v", live)
	}
}

// Um pedido que falha fica no diário com o erro.
func TestChatLookupFailed(t *testing.T) {
	old := finishedKeep
	finishedKeep = 50 * time.Millisecond
	t.Cleanup(func() { finishedKeep = old })
	st, _ := OpenStore(t.TempDir())
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const inst = "instancia-a-0001"
	a := dialHub(t, h, inst)
	var p Project
	call(t, a, "project.create", map[string]string{"name": "P"}, &p, nil)
	got := newTexts()
	sent := make(chan error, 1)
	go func() {
		sent <- call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "para cancelar", Detach: true, Key: "pedido-cancelado-1"}, nil, got.see)
	}()
	be.step <- "um"
	got.waitFor(t, "um")
	_, _, turn, sid := got.snapshot()
	var res map[string]bool
	if err := call(t, a, "chat.cancel", map[string]string{"session": sid}, &res, nil); err != nil || !res["cancelled"] {
		t.Fatalf("cancelar: %v %v", res, err)
	}
	<-sent
	var r LookupResult
	if err := call(t, a, "chat.lookup", map[string]string{"key": "pedido-cancelado-1"}, &r, nil); err != nil || r.State != TurnFailed || r.Error != "turno cancelado" || r.Turn != turn {
		t.Fatalf("falhado: %+v %v", r, err)
	}
	time.Sleep(200 * time.Millisecond)
	var att AttachResult
	if err := call(t, a, "chat.attach", AttachRequest{Session: sid, Turn: turn}, &att, nil); err != nil || att.State != "none" || att.Last != TurnFailed || att.Error != "turno cancelado" {
		t.Fatalf("retomar um falhado antigo: %+v %v", att, err)
	}
}
