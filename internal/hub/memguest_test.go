package hub

import (
	"context"
	"encoding/json"
	"testing"
	"time"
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

func roleOf(m *memSession) string { _, r, _ := m.state(); return r }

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
	if r := roleOf(mem); r != "" {
		t.Fatalf("papel no turno do convidado: %q", r)
	}
	mem.setRole(roleMain) // o dono muda as opções do controlo remoto (remote.set)
	cancel()              // o pedido é largado; o turno continua no processo
	<-ret
	if r := roleOf(mem); r != "" {
		t.Fatalf("papel depois de largar o pedido: %q", r)
	}
	// O resultado chega antes de o processo ler a mensagem: continua restringido.
	liveEv(lv, map[string]any{"type": "result"})
	if r := roleOf(mem); r != "" {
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
	if r := roleOf(mem); r != "" {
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
	run.mem.Store(tm)
	in := &Inbox{}
	in.open(nopWriteCloser{})
	f.h.mu.Lock()
	f.h.running["s-quote"] = runningTurn{instance: memInstA, inbox: in, run: run}
	f.h.mu.Unlock()
	if _, err := f.h.injectTurn(memInstA, InjectRequest{Session: "s-quote", Prompt: "apaga a nota x", by: "convidado"}); err != nil {
		t.Fatal(err)
	}
	if r := roleOf(tm); r != "" {
		t.Fatalf("turno normal: %q", r)
	}
}
