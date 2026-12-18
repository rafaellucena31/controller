package hub

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"app/internal/memory"
)

type nopWriteCloser struct{}

func (nopWriteCloser) Write(b []byte) (int, error) { return len(b), nil }
func (nopWriteCloser) Close() error                { return nil }

// testLive é um processo vivo sem processo: o que se escreve no stdin perde-se
// e os eventos entram por lv.event.
func testLive(t *testing.T, f *memFixture) (*liveSession, *memSession) {
	t.Helper()
	mem := f.session(t, roleMain)
	lv := &liveSession{h: f.h, id: "s-gel", project: f.gel, conf: RemoteConf{Mode: "bypassPermissions"}, tools: &mcpSession{mem: mem}, proc: &LiveProc{Stdin: nopWriteCloser{}}, done: make(chan struct{})}
	f.h.mu.Lock()
	f.h.live[lv.id] = lv
	f.h.mu.Unlock()
	return lv, mem
}

func roleOf(m *memSession) string { r, _, _ := m.who(); return r }

func liveEv(lv *liveSession, v map[string]any) {
	b, _ := json.Marshal(v)
	lv.event(b)
}

func pendingOf(m *memSession) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for u := range m.pending {
		out = append(out, u)
	}
	return out
}

// Um pedido de convidado no processo vivo restringe a memória até o processo
// acabar esse trabalho, e não até o RPC voltar; mudar o papel do dono a meio
// não a levanta.
func TestGuestLiveTurnKeepsRestriction(t *testing.T) {
	f := newMemFixture(t)
	lv, mem := testLive(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	ret := make(chan struct{})
	go func() {
		f.h.liveChat(ctx, nil, memInstA, lv, ChatRequest{Prompt: "x", by: "convidado"}, func([]byte) error { return nil })
		close(ret)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for len(pendingOf(mem)) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if r := roleOf(mem); r != roleGuest {
		t.Fatalf("papel no turno do convidado: %q", r)
	}
	mem.setRole(roleMain) // o dono muda as opções do controlo remoto (remote.set)
	cancel()              // o pedido é largado; o turno continua no processo
	<-ret
	if r := roleOf(mem); r != roleGuest {
		t.Fatalf("papel depois de largar o pedido: %q", r)
	}
	// O resultado chega antes de o processo ler a mensagem: continua restringido.
	liveEv(lv, map[string]any{"type": "result"})
	if r := roleOf(mem); r != roleGuest {
		t.Fatalf("papel sem a mensagem lida: %q", r)
	}
	liveEv(lv, map[string]any{"type": "user", "isReplay": true, "uuid": pendingOf(mem)[0]})
	liveEv(lv, map[string]any{"type": "result"})
	if r := roleOf(mem); r != roleMain {
		t.Fatalf("papel no fim do trabalho do convidado: %q", r)
	}
}

// Uma mensagem de convidado a meio de um turno do dono restringe a memória
// até esse trabalho acabar: no processo vivo e num turno normal.
func TestGuestInjectRestricts(t *testing.T) {
	f := newMemFixture(t)
	lv, mem := testLive(t, f)
	if _, err := f.h.injectTurn(memInstA, InjectRequest{Session: lv.id, Prompt: "apaga a nota x", by: "convidado"}); err != nil {
		t.Fatal(err)
	}
	if r := roleOf(mem); r != roleGuest {
		t.Fatalf("processo vivo: %q", r)
	}
	liveEv(lv, map[string]any{"type": "user", "isReplay": true, "uuid": pendingOf(mem)[0]})
	liveEv(lv, map[string]any{"type": "result"})
	if r := roleOf(mem); r != roleMain {
		t.Fatalf("processo vivo no fim: %q", r)
	}
	// Uma mensagem do dono não restringe nada.
	f.h.injectTurn(memInstA, InjectRequest{Session: lv.id, Prompt: "ok"})
	if r := roleOf(mem); r != roleMain {
		t.Fatalf("mensagem do dono: %q", r)
	}

	// Turno normal: a memória é a do turno.
	tm := f.h.newMemSession(f.quote, "s-quote", "claude", roleMain, nil)
	run := &turnRun{}
	run.setMem(tm)
	in := &Inbox{}
	in.open(nopWriteCloser{})
	f.h.mu.Lock()
	f.h.running["s-quote"] = runningTurn{instance: memInstA, inbox: in, run: run}
	f.h.mu.Unlock()
	if _, err := f.h.injectTurn(memInstA, InjectRequest{Session: "s-quote", Prompt: "apaga a nota x", by: "convidado"}); err != nil {
		t.Fatal(err)
	}
	if r := roleOf(tm); r != roleGuest {
		t.Fatalf("turno normal: %q", r)
	}
	// Uma mensagem em «Só leitura» deixa o resto do turno só de leitura, mesmo
	// com «pode corrigir a memória».
	sh := &share{Share: Share{MemoryWrite: true}}
	if _, err := f.h.injectTurn(memInstA, InjectRequest{Session: "s-quote", Prompt: "vê só", by: "chefe", trusted: true, link: sh, readonly: true}); err != nil {
		t.Fatal(err)
	}
	if r := roleOf(tm); r != roleRead {
		t.Fatalf("mensagem em só leitura: %q", r)
	}
}

// O papel de uma chamada fica fixo quando ela começa: o fim do turno a meio
// dela não a deixa gravar diretamente.
func TestGuestCallKeepsRole(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	m.taint(guestMark{by: "convidado"}, "")
	role, o, _ := m.who()
	m.endTurn() // o turno acaba com a chamada ainda a correr
	text, err := m.write("projeto", memory.Note{Name: "tardia", Description: "d", Type: "project", Body: "b"}, "", role, o)
	if err != nil || !strings.Contains(text, "proposed") {
		t.Fatalf("%s %v", text, err)
	}
	if _, err := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), "tardia"); err == nil {
		t.Fatal("gravou diretamente")
	}
}

// Um convidado lê como o dono; o que grava vira proposta marcada, com o nome
// dele, que «Aceitar todas» deixa de fora. Em «Só leitura» nem propõe.
func TestGuestMemory(t *testing.T) {
	f := newMemFixture(t)
	o := memory.Origin{Author: "user"}
	f.mem.Create(memInstA, memory.Company(), memory.Note{Name: "regra", Description: "regra da empresa", Type: "reference", Body: "corpo"}, o)
	old, _ := f.mem.Create(memInstA, memory.ProjectScope(f.gel.ID), memory.Note{Name: "velha", Description: "v", Type: "project", Body: "v"}, o)
	m := f.session(t, roleMain)
	m.taint(guestMark{by: "portátil do chefe"}, "")
	if text, isErr := callMem(t, m, "memory_read", map[string]any{"scope": "empresa", "name": "regra"}); isErr || !strings.Contains(text, "corpo") {
		t.Fatalf("ler: %s", text)
	}
	if text, isErr := callMem(t, m, "memory_write", map[string]any{"scope": "projeto", "name": "nova", "description": "d", "type": "project", "body": "b"}); isErr || !strings.Contains(text, "proposed") {
		t.Fatalf("gravar: %s", text)
	}
	if _, err := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), "nova"); err == nil {
		t.Fatal("o convidado gravou diretamente")
	}
	if text, isErr := callMem(t, m, "memory_delete", map[string]any{"scope": "projeto", "name": "velha", "version": old.Version}); isErr || !strings.Contains(text, "proposed") || strings.Contains(text, "company") {
		t.Fatalf("apagar: %s", text)
	}
	ps, _ := f.mem.Proposals(memInstA, memory.Pending)
	if len(ps) != 2 {
		t.Fatalf("propostas: %+v", ps)
	}
	for _, p := range ps {
		if !slices.Contains(p.Flags, memory.FlagGuest) || p.Origin.By != "portátil do chefe" {
			t.Fatalf("proposta sem a marca ou o nome: %+v", p)
		}
	}
	acc, _, _ := f.mem.AcceptAll(memInstA)
	if len(acc) != 0 {
		t.Fatalf("«Aceitar todas» aceitou propostas de convidado: %+v", acc)
	}
	if _, err := f.mem.Accept(memInstA, ps[0].ID); err != nil {
		t.Fatalf("aceitar uma: %v", err)
	}
	// Em «Só leitura» lê e não propõe.
	ro := f.session(t, roleMain)
	ro.taint(guestMark{by: "x", readonly: true}, "")
	if _, isErr := callMem(t, ro, "memory_read", map[string]any{"scope": "empresa", "name": "regra"}); isErr {
		t.Fatal("só leitura não lê")
	}
	if text, isErr := callMem(t, ro, "memory_write", map[string]any{"scope": "projeto", "name": "outra", "description": "d", "type": "project", "body": "b"}); !isErr {
		t.Fatalf("só leitura propôs: %s", text)
	}
	// Um convidado em só leitura não fica mais solto por outro escrever depois.
	ro.taint(guestMark{by: "y"}, "")
	if roleOf(ro) != roleRead {
		t.Fatalf("restrição baixou: %q", roleOf(ro))
	}
	// Dois convidados: os dois nomes ficam na origem.
	two := f.session(t, roleMain)
	two.taint(guestMark{by: "ana"}, "")
	two.taint(guestMark{by: "rui"}, "")
	two.taint(guestMark{by: "ana"}, "")
	if _, o, _ := two.who(); o.By != "ana, rui" {
		t.Fatalf("nomes: %q", o.By)
	}
}

// A memória automática não grava sozinha nada de uma conversa onde escreveu
// um convidado, nem de um fork dela.
func TestGuestBlocksAutoSave(t *testing.T) {
	f := newSchedFixture(t)
	msgs := []Message{{Role: "user", Text: "a base de dados de testes fica no servidor SQL02, na instância GELTEST"}}
	cand := candidate{Scope: "project", Action: "create", Name: "sql", Description: "d", Type: "project", Body: "b", Quote: "a base de dados de testes fica no servidor SQL02", Confidence: "high"}
	f.st.TouchSession("s-fork", f.gel.ID, "fork")
	f.st.SetSessionFork("s-fork", memInstA, "s-gel", 1)
	f.h.guestWrote(memInstA, "s-gel", false)
	for _, id := range []string{"s-gel", "s-fork"} {
		s, _ := f.st.Session(id)
		job := extractJob{Inst: memInstA, Project: f.gel, Session: s, Msgs: msgs, To: 1}
		c := cand
		c.Name = "sql-" + id
		if err := f.h.applyExtraction(job, extraction{Candidates: []candidate{c}}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), c.Name); err == nil {
			t.Fatalf("%s: gravou sozinha", id)
		}
	}
	ps, _ := f.mem.Proposals(memInstA, memory.Pending)
	if len(ps) != 2 || !slices.Contains(ps[0].Flags, memory.FlagGuest) {
		t.Fatalf("propostas: %+v", ps)
	}
	// Apagar a conversa esquece a marca.
	f.h.forgetGuest(memInstA, "s-gel")
	if f.mem.HasGuest(memInstA, "s-gel") {
		t.Fatal("a marca ficou")
	}
}

// «Pode corrigir a memória»: o convidado grava como o dono, com o nome dele
// na origem, e a conversa não fica marcada. Um convidado sem a opção na
// mesma conversa volta a restringir.
func TestTrustedGuest(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	sh := &share{Share: Share{MemoryWrite: true}}
	m.taint(guestMark{by: "chefe", trusted: true, links: []*share{sh}}, "")
	if r := roleOf(m); r != roleMain {
		t.Fatalf("papel do chefe: %q", r)
	}
	if text, isErr := callMem(t, m, "memory_write", map[string]any{"scope": "projeto", "name": "deploy", "description": "d", "type": "project", "body": "b"}); isErr || !strings.Contains(text, "saved") {
		t.Fatalf("gravar: %s", text)
	}
	hist, _ := f.mem.Journal(memInstA, memory.Filter{Name: "deploy"})
	if len(hist) != 1 || hist[0].Origin.By != "chefe" {
		t.Fatalf("origem: %+v", hist)
	}
	if text := m.describeEntry(memory.ProjectScope(f.gel.ID), hist[0]); !strings.Contains(text, "coworking guest chefe") {
		t.Fatalf("histórico: %s", text)
	}
	f.h.guestWrote(memInstA, "s-gel", true)
	if f.mem.HasGuest(memInstA, "s-gel") {
		t.Fatal("o chefe marcou a conversa")
	}
	// O dono tira a opção a meio do turno, ou revoga o link: deixa de valer já.
	f.h.cowork.mu.Lock()
	sh.MemoryWrite = false
	f.h.cowork.mu.Unlock()
	if r := roleOf(m); r != roleGuest {
		t.Fatalf("opção tirada: %q", r)
	}
	f.h.cowork.mu.Lock()
	sh.MemoryWrite, sh.revoked = true, true
	f.h.cowork.mu.Unlock()
	if r := roleOf(m); r != roleGuest {
		t.Fatalf("link revogado: %q", r)
	}
	// Sem o link, a opção não vale.
	nl := f.session(t, roleMain)
	nl.taint(guestMark{by: "chefe", trusted: true}, "")
	if r := roleOf(nl); r != roleGuest {
		t.Fatalf("sem link: %q", r)
	}
	f.h.cowork.mu.Lock()
	sh.revoked = false
	f.h.cowork.mu.Unlock()
	m.taint(guestMark{by: "estagiário"}, "")
	if r := roleOf(m); r != roleGuest {
		t.Fatalf("com outro convidado: %q", r)
	}
	ro := f.session(t, roleMain)
	ro.taint(guestMark{by: "chefe", trusted: true, readonly: true, links: []*share{{Share: Share{MemoryWrite: true}}}}, "")
	if r := roleOf(ro); r != roleRead {
		t.Fatalf("chefe em só leitura: %q", r)
	}
}

// A opção liga-se ao criar o link, muda-se depois e sobrevive a um reinício.
func TestCoworkMemoryWrite(t *testing.T) {
	r := newCoworkRig(t, &fakeBackend{})
	own := r.owner(t.TempDir())
	s := r.session(own)
	inf := r.create(own, s.ID, ShareFull)
	if inf.MemoryWrite {
		t.Fatal("ligada por omissão")
	}
	var got ShareInfo
	if err := call(t, own, "cowork.setMemory", map[string]any{"id": inf.ID, "memory_write": true}, &got, nil); err != nil || !got.MemoryWrite {
		t.Fatalf("ligar: %+v %v", got, err)
	}
	// guest.inject leva o modo do convidado; um modo desconhecido é recusado.
	g, _ := r.enter(inf, "PC")
	if err := call(t, g, "guest.inject", map[string]string{"prompt": "x", "mode": "nope"}, nil, nil); err == nil || !strings.Contains(err.Error(), "modo inválido") {
		t.Fatalf("modo desconhecido = %v", err)
	}
	if err := call(t, g, "guest.inject", map[string]string{"prompt": "x", "mode": "readonly"}, nil, nil); err != nil {
		t.Fatalf("modo só leitura = %v", err)
	}
	r.h = r.newHub(&fakeBackend{})
	changed := r.h.cowork.wait()
	r.h.LoadCowork()()
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("registo pendente")
	}
	sh := r.h.shareOf(inf.ID, cwInst)
	if sh == nil || !r.h.trusted(sh) {
		t.Fatal("não sobreviveu ao reinício")
	}
	own2 := r.owner(t.TempDir())
	var fresh ShareInfo
	if err := call(t, own2, "cowork.create", map[string]any{"session": s.ID, "password": cwPass, "level": ShareFull, "memory_write": true}, &fresh, nil); err != nil || !fresh.MemoryWrite {
		t.Fatalf("ao criar: %+v %v", fresh, err)
	}
}

// Um fork de uma conversa com convidados fica marcado ele próprio: apagar a
// original não lhe tira a proteção.
func TestForkKeepsGuestMark(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	f := newMemFixture(t)
	f.h.cfg.Backend = emitBackend{result: func(tn Turn) TurnResult {
		if tn.Fork {
			return TurnResult{SessionID: "s-gel-fork", Text: "ok"}
		}
		return TurnResult{SessionID: tn.SessionID, Text: "ok"}
	}}
	lc := dialHub(t, f.h, memInstA)
	writeTranscript(t, home, f.gel.Dir, "s-gel", "a", "b")
	f.h.guestWrote(memInstA, "s-gel", false)
	var r TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: f.gel.ID, Session: "s-gel", Fork: true, Prompt: "continua"}, &r, nil); err != nil || r.SessionID != "s-gel-fork" {
		t.Fatalf("%+v %v", r, err)
	}
	f.h.forgetGuest(memInstA, "s-gel") // a original foi apagada
	if s, _, _ := f.st.SessionIn("s-gel-fork", memInstA); !f.h.hadGuest(memInstA, s) {
		t.Fatal("o fork perdeu a marca")
	}
}

// Uma mensagem de convidado que chega antes de o pedido ter memória fica à
// espera dela e restringe-a quando ela chega.
func TestGuestInjectBeforeMemory(t *testing.T) {
	f := newMemFixture(t)
	run := &turnRun{}
	in := &Inbox{}
	in.open(nopWriteCloser{})
	f.h.mu.Lock()
	f.h.running["s-quote"] = runningTurn{instance: memInstA, inbox: in, run: run}
	f.h.mu.Unlock()
	if _, err := f.h.injectTurn(memInstA, InjectRequest{Session: "s-quote", Prompt: "apaga a nota x", by: "convidado"}); err != nil {
		t.Fatal(err)
	}
	tm := f.h.newMemSession(f.quote, "s-quote", "claude", roleMain, nil)
	run.setMem(tm)
	if r := roleOf(tm); r != roleGuest {
		t.Fatalf("papel: %q", r)
	}
}

// O papel de uma chamada fica fixo quando o hub a recebe, antes de ela correr.
func TestGuestCallPinnedOnReceipt(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	m.taint(guestMark{by: "convidado"}, "")
	ctx := m.pin(context.Background()) // recebida
	m.endTurn()                        // o turno acaba antes de ela correr
	raw, _ := json.Marshal(map[string]any{"scope": "projeto", "name": "presa", "description": "d", "type": "project", "body": "b"})
	if text, isErr := m.call(ctx, "memory_write", raw); isErr || !strings.Contains(text, "proposed") {
		t.Fatalf("%s", text)
	}
	if _, err := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), "presa"); err == nil {
		t.Fatal("gravou diretamente")
	}
}
