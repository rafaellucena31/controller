package hub

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/link"
)

// liveHub cria um hub com o Claude falso e uma conversa já existente.
func liveHub(t *testing.T) (*Hub, *link.Conn, *Store, Session) {
	t.Helper()
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := New(Config{PSK: testPSK, Store: st, Backend: fakeCLI(t)})
	t.Cleanup(h.StopRemote)
	lc := dialHub(t, h, "")
	var p Project
	if err := call(t, lc, "project.create", map[string]string{"name": "Remoto"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	s, err := st.AddSession(NewSessionID(), p.ID, "conversa")
	if err != nil {
		t.Fatal(err)
	}
	return h, lc, st, s
}

// events junta os eventos de um remote.watch.
type events struct {
	mu   sync.Mutex
	list []string
}

func (e *events) add(b []byte) {
	e.mu.Lock()
	e.list = append(e.list, string(b))
	e.mu.Unlock()
}

func (e *events) wait(t *testing.T, substr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		e.mu.Lock()
		for _, s := range e.list {
			if strings.Contains(s, substr) {
				e.mu.Unlock()
				return
			}
		}
		e.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	t.Fatalf("não chegou %q; chegou: %v", substr, e.list)
}

func (e *events) has(substr string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.list {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

func TestRemoteControl(t *testing.T) {
	h, lc, st, s := liveHub(t)

	var on map[string]any
	if err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: true}, &on, nil); err != nil {
		t.Fatal(err)
	}
	if on["url"] != "https://claude.ai/code/session_falsa" {
		t.Fatalf("remote.set: %v", on)
	}
	var list []Session
	call(t, lc, "session.list", map[string]string{"project": s.Project}, &list, nil)
	if len(list) != 1 || list[0].Remote == nil || list[0].Remote.URL == "" {
		t.Fatalf("session.list devia mostrar o controlo remoto: %+v", list)
	}

	// Outra ligação (outro COMPILOT da mesma instância) vigia a conversa.
	other := dialHub(t, h, "")
	var seen events
	watchDone := make(chan map[string]string, 1)
	go func() {
		var r map[string]string
		call(t, other, "remote.watch", map[string]string{"session": s.ID}, &r, seen.add)
		watchDone <- r
	}()
	seen.wait(t, `"state":"on"`)

	// Um pedido do COMPILOT vai para o processo vivo e recebe só o seu resultado.
	var mine events
	var res TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: s.Project, Session: s.ID, Prompt: "olá"}, &res, mine.add); err != nil {
		t.Fatal(err)
	}
	if res.Text != "eco: olá" || res.SessionID != s.ID {
		t.Fatalf("resultado: %+v", res)
	}
	if !mine.has(`"live":true`) || !mine.has(`eco: olá`) {
		t.Fatalf("eventos do pedido: %v", mine.list)
	}
	seen.wait(t, `eco: olá`) // quem vigia noutra ligação também vê

	// Uma mensagem do telemóvel chega a quem vigia, marcada como humana.
	var acc map[string]bool
	if err := call(t, lc, "chat.inject", InjectRequest{Session: s.ID, Prompt: "telemóvel: do bolso"}, &acc, nil); err != nil || !acc["accepted"] {
		t.Fatalf("chat.inject: %v %v", acc, err)
	}
	seen.wait(t, `"origin":{"kind":"human"}`)
	seen.wait(t, `eco: do bolso`)

	// Desligar termina o processo, avisa quem vigia e tira-o do índice.
	var off map[string]any
	if err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: false}, &off, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-watchDone:
		if r["state"] != "off" {
			t.Fatalf("remote.watch acabou com %v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("remote.watch não acabou")
	}
	if x, _ := st.Session(s.ID); x.Remote != nil {
		t.Fatal("o índice ainda tem o controlo remoto ligado")
	}
	var after []Session
	call(t, lc, "session.list", map[string]string{"project": s.Project}, &after, nil)
	if after[0].Remote != nil {
		t.Fatal("session.list ainda mostra o controlo remoto")
	}
	if err := call(t, lc, "chat.inject", InjectRequest{Session: s.ID, Prompt: "x"}, &acc, nil); err != nil || acc["accepted"] {
		t.Fatalf("sem controlo remoto nem turno, chat.inject devia recusar: %v %v", acc, err)
	}
}

func TestTitlePrefixAndRename(t *testing.T) {
	be := &fakeBackend{}
	lc, st := startHub(t, be)
	var p Project
	call(t, lc, "project.create", map[string]string{"name": "Nomes"}, &p, nil)
	var res TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "refaz o relatório", TitlePrefix: " [WS] "}, &res, nil); err != nil {
		t.Fatal(err)
	}
	s, _ := st.Session(res.SessionID)
	if s.Title != "[WS] refaz o relatório" {
		t.Fatalf("título: %q", s.Title)
	}
	// O prefixo só vale para conversas novas.
	call(t, lc, "chat.send", ChatRequest{Project: p.ID, Session: s.ID, Prompt: "outra", TitlePrefix: "[XX]"}, &res, nil)
	if s, _ = st.Session(s.ID); s.Title != "[WS] refaz o relatório" {
		t.Fatalf("o título mudou num pedido seguinte: %q", s.Title)
	}
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "x", TitlePrefix: strings.Repeat("p", maxPrefix+1)}, nil, nil); err == nil {
		t.Fatal("um prefixo demasiado longo devia ser recusado")
	}

	var r map[string]string
	if err := call(t, lc, "session.rename", map[string]string{"session": s.ID, "title": "  Relatório\tde   março "}, &r, nil); err != nil {
		t.Fatal(err)
	}
	if r["title"] != "Relatório de março" {
		t.Fatalf("título arrumado: %q", r["title"])
	}
	if s, _ = st.Session(s.ID); s.Title != "Relatório de março" {
		t.Fatalf("índice: %q", s.Title)
	}
	if err := call(t, lc, "session.rename", map[string]string{"session": s.ID, "title": "   "}, nil, nil); err == nil {
		t.Fatal("um título vazio devia ser recusado")
	}
}

func TestRemoteRenameBothWays(t *testing.T) {
	h, lc, st, s := liveHub(t)
	if err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	// O Claude falso escreve no stderr cada rename_session que recebe.
	renamed := func(name string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(h.liveOf(s.ID, "").proc.Stderr(), "renomeada: "+name) {
			if time.Now().After(deadline) {
				t.Fatalf("o claude.ai não recebeu o nome %q: %s", name, h.liveOf(s.ID, "").proc.Stderr())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	renamed("conversa") // ao ligar, o claude.ai fica com o nome do COMPILOT
	if err := call(t, lc, "session.rename", map[string]string{"session": s.ID, "title": "Nome novo"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	renamed("Nome novo")
	// Renomear no telemóvel chega ao índice.
	var acc map[string]bool
	call(t, lc, "chat.inject", InjectRequest{Session: s.ID, Prompt: "nome no telemóvel: Do bolso"}, &acc, nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		x, _ := st.Session(s.ID)
		if x.Title == "Do bolso" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("o índice não acompanhou o nome do telemóvel: %q", x.Title)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRemoteResumesAfterRestart(t *testing.T) {
	h, lc, st, s := liveHub(t)
	if err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: true, Model: "sonnet"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	h.StopRemote() // o hub a parar: o índice guarda que estava ligado
	x, _ := st.Session(s.ID)
	if x.Remote == nil || x.Remote.Model != "sonnet" {
		t.Fatalf("o índice devia guardar o controlo remoto: %+v", x.Remote)
	}
	if h.liveOf(s.ID, "") != nil {
		t.Fatal("o processo devia ter parado")
	}
	h.ResumeRemote()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if lv := h.liveOf(s.ID, ""); lv != nil {
			lv.mu.Lock()
			url, model := lv.url, lv.conf.Model
			lv.mu.Unlock()
			if url != "" {
				if model != "sonnet" {
					t.Fatalf("modelo depois de religar: %q", model)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("o controlo remoto não voltou a ligar")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRemoteIsPerInstance(t *testing.T) {
	h, lc, _, s := liveHub(t)
	if err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	stranger := dialHub(t, h, "outra-instancia-1")
	if err := call(t, stranger, "remote.set", RemoteRequest{Session: s.ID, Enabled: false}, nil, nil); err == nil {
		t.Fatal("outra instância não pode desligar o controlo remoto")
	}
	var r map[string]string
	if err := call(t, stranger, "remote.watch", map[string]string{"session": s.ID}, &r, nil); err != nil || r["state"] != "off" {
		t.Fatalf("outra instância não pode vigiar a conversa: %v %v", r, err)
	}
	var acc map[string]bool
	call(t, stranger, "chat.inject", InjectRequest{Session: s.ID, Prompt: "x"}, &acc, nil)
	if acc["accepted"] {
		t.Fatal("outra instância não pode escrever na conversa")
	}
}

func TestRemoteNeedsLiveBackend(t *testing.T) {
	lc, st := startHub(t, &fakeBackend{})
	var p Project
	call(t, lc, "project.create", map[string]string{"name": "Sem"}, &p, nil)
	s, _ := st.AddSession(NewSessionID(), p.ID, "c")
	err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "não suporta") {
		t.Fatalf("esperava recusa: %v", err)
	}
}

// Trocar o modelo numa conversa em controlo remoto vale já no pedido seguinte,
// como o /model do Claude Code: o processo recebe um set_model e não é
// relançado. A troca fica no índice, para quando o hub o voltar a ligar; um
// convidado não a faz, e uma recusa do Claude chega a quem pediu.
// Um pedido em controlo remoto vai para as «Concluídas» quando o processo
// acaba o turno, mesmo que a app que o fez já se tenha ido (trocou de
// empresa a meio); um turno parado não vai.
func TestRemoteTurnDoneAfterLeaving(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: fakeCLI(t)})
	t.Cleanup(h.StopRemote)
	const a, b = "instancia-a-0001", "instancia-b-0002"
	const tel = "maq-tel-0001"
	phoneA := dialMachine(t, h, a, Machine{ID: tel, Name: "Tel", Kind: KindMobile}, false)
	phoneB := dialMachine(t, h, b, Machine{ID: tel, Name: "Tel", Kind: KindMobile}, false)
	var p Project
	if err := call(t, phoneA.lc, "project.create", map[string]string{"name": "QUOTE"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	s, err := st.AddSession(NewSessionID(), p.ID, "conversa")
	if err != nil {
		t.Fatal(err)
	}
	if err := call(t, phoneA.lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	lv := h.liveOf(s.ID, a)
	if lv == nil {
		t.Fatal("sem processo vivo")
	}
	onB := watchDone(t, phoneB.lc)
	onB.until(t, "começa vazia", func(l []FinishedTurn) bool { return len(l) == 0 })

	// A app pede e vai-se antes do fim, como quando troca de empresa.
	ctx, leave := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := h.liveChat(ctx, phoneA.lc, a, lv, ChatRequest{Project: p.ID, Session: s.ID, Prompt: "demorar: olá"}, func([]byte) error { return nil })
		errc <- err
	}()
	time.Sleep(200 * time.Millisecond)
	leave()
	if err := <-errc; err == nil {
		t.Fatal("o chat.send não saiu com a app")
	}
	got := onB.until(t, "o fim do pedido, já sem a app", func(l []FinishedTurn) bool { return hasSession(l, s.ID) != nil })
	e := hasSession(got, s.ID)
	if e.Instance != a || e.Project != p.ID || e.Summary != "eco: olá" || e.Turn == "" || e.Error {
		t.Fatalf("entrada = %+v", e)
	}

	// Um pedido parado a meio não conta: a entrada fica a do anterior.
	go func() {
		_, err := h.liveChat(context.Background(), phoneA.lc, a, lv, ChatRequest{Project: p.ID, Session: s.ID, Prompt: "demorar: pára"}, func([]byte) error { return nil })
		errc <- err
	}()
	time.Sleep(200 * time.Millisecond)
	var res map[string]bool
	if err := call(t, phoneA.lc, "chat.cancel", map[string]string{"session": s.ID}, &res, nil); err != nil || !res["cancelled"] {
		t.Fatalf("chat.cancel = %v, %v", res, err)
	}
	<-errc
	deadline := time.Now().Add(3 * time.Second)
	for lv.isBusy() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if x := hasSession(h.done.recent(time.Now()), s.ID); x == nil || x.Turn != e.Turn {
		t.Fatalf("o parado entrou nas Concluídas: %+v", x)
	}

	// O seguinte, até ao fim com a app, conta.
	if _, err := h.liveChat(context.Background(), phoneA.lc, a, lv, ChatRequest{Project: p.ID, Session: s.ID, Prompt: "e agora?"}, func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	onB.until(t, "o pedido seguinte", func(l []FinishedTurn) bool {
		x := hasSession(l, s.ID)
		return x != nil && x.Turn != e.Turn && x.Summary == "eco: e agora?"
	})
}

func TestRemoteSwitchesModel(t *testing.T) {
	h, lc, st, s := liveHub(t)
	if err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: true, Model: "fable"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	lv := h.liveOf(s.ID, "")
	stderr := func() string { return lv.proc.Stderr() }
	send := func(model string) (TurnResult, error) {
		var res TurnResult
		err := call(t, lc, "chat.send", ChatRequest{Project: s.Project, Session: s.ID, Prompt: "olá", Model: model}, &res, nil)
		return res, err
	}

	// O mesmo modelo, ou nenhum: não se pede nada ao Claude.
	for _, m := range []string{"fable", ""} {
		if _, err := send(m); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(stderr(), "modelo:") {
		t.Fatalf("pediu set_model sem o modelo mudar: %s", stderr())
	}

	if res, err := send("opus"); err != nil || res.Text != "eco: olá" {
		t.Fatalf("pedido com outro modelo: %+v, %v", res, err)
	}
	if !strings.Contains(stderr(), "modelo: opus") {
		t.Fatalf("o Claude não recebeu o set_model: %s", stderr())
	}
	if h.liveOf(s.ID, "") != lv {
		t.Fatal("o processo foi relançado")
	}
	if x, _ := st.Session(s.ID); x.Remote == nil || x.Remote.Model != "opus" {
		t.Fatalf("o índice não guardou o modelo novo: %+v", x.Remote)
	}
	// Outra vez o mesmo: não volta a pedir.
	send("opus")
	if n := strings.Count(stderr(), "modelo: "); n != 1 {
		t.Fatalf("set_model pedido %d vezes", n)
	}

	// Um convidado não muda o modelo de quem o convidou.
	if _, err := h.liveChat(context.Background(), nil, "", lv, ChatRequest{Prompt: "x", Model: "sonnet", by: "convidado"}, func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stderr(), "modelo: sonnet") {
		t.Fatal("o pedido de um convidado trocou o modelo")
	}

	// Uma recusa: o pedido não segue, e o modelo fica o que era.
	if _, err := send("inexistente"); err == nil || !strings.Contains(err.Error(), "não trocou para o modelo inexistente") || !strings.Contains(err.Error(), "not_found") {
		t.Fatalf("recusa do Claude: %v", err)
	}
	lv.mu.Lock()
	model := lv.conf.Model
	lv.mu.Unlock()
	if x, _ := st.Session(s.ID); model != "opus" || x.Remote.Model != "opus" {
		t.Fatalf("depois da recusa: processo %q, índice %q", model, x.Remote.Model)
	}

	// O hub a reiniciar volta a ligar com o modelo novo.
	h.StopRemote()
	h.ResumeRemote()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if nv := h.liveOf(s.ID, ""); nv != nil {
			nv.mu.Lock()
			url, m := nv.url, nv.conf.Model
			nv.mu.Unlock()
			if url != "" {
				if m != "opus" {
					t.Fatalf("modelo depois de religar: %q", m)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("o controlo remoto não voltou a ligar")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
