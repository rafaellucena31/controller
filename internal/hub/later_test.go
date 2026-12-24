package hub

import (
	"testing"
)

// busyPhone põe um pedido da app móvel a correr na conversa ("" = uma nova) e
// devolve o id dela e o canal que dá o fim do pedido.
func busyPhone(t *testing.T, h *Hub, phone *desk, s Session, session string) (string, chan error) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- call(t, phone.lc, "chat.send", ChatRequest{Project: s.Project, Session: session, Prompt: "trabalho", Detach: true}, nil, nil)
	}()
	id := ""
	eventually(t, "o pedido não começou", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		for k, rt := range h.running {
			if rt.run != nil {
				id = k
			}
		}
		return id != ""
	})
	return id, done
}

func askLater(t *testing.T, d *desk, id string) map[string]any {
	t.Helper()
	var r map[string]any
	if err := call(t, d.lc, "remote.set", map[string]any{"session": id, "enabled": true, "machine": "maq-ws-00001", "machine_write": true, "when_done": true}, &r, nil); err != nil {
		t.Fatal(err)
	}
	return r
}

func inList(t *testing.T, d *desk, project, id string) Session {
	t.Helper()
	var list []Session
	if err := call(t, d.lc, "session.list", map[string]string{"project": project}, &list, nil); err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("a conversa %s não está na lista", id)
	return Session{}
}

// Pedido a meio de um pedido, o controlo remoto liga-se no fim dele, com as
// ferramentas da máquina e mesmo com o telemóvel já desligado.
func TestRemoteLaterTurnsOnWhenDone(t *testing.T) {
	h, phone, st, s := remoteDesk(t)
	ws := dialWS(t, h)
	id, _ := busyPhone(t, h, phone, s, s.ID)
	if r := askLater(t, phone, id); r["later"] != true || r["enabled"] != false {
		t.Fatalf("remote.set = %v", r)
	}
	if x := inList(t, phone, s.Project, id); x.RemoteLater == nil || x.Remote != nil || x.Running == nil {
		t.Fatalf("session.list = %+v", x)
	}
	if h.liveOf(id, remoteInst) != nil {
		t.Fatal("ligou a meio do pedido")
	}
	phone.lc.Close()
	eventually(t, "não ligou no fim do pedido", func() bool {
		x, _ := st.Session(id)
		return x.Remote != nil && x.Remote.Machine == "maq-ws-00001"
	})
	if names := liveNames(h, id); names != "read_file,write_file" {
		t.Fatalf("ferramentas = %q", names)
	}
	eventually(t, "a marca ficou", func() bool {
		x := inList(t, ws, s.Project, id)
		return x.RemoteLater == nil && x.Remote != nil
	})
}

// A mensagem que estava na fila da app parte logo que o pedido acaba: não
// disputa a conversa com o arranque, vai para o processo vivo.
func TestRemoteLaterThenNextMessage(t *testing.T) {
	h, phone, _, s := remoteDesk(t)
	dialWS(t, h)
	id, done := busyPhone(t, h, phone, s, s.ID)
	askLater(t, phone, id)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var ev events
	var res TurnResult
	if err := call(t, phone.lc, "chat.send", ChatRequest{Project: s.Project, Session: id, Prompt: "seguinte", Detach: true}, &res, ev.add); err != nil || res.Text != "eco: seguinte" {
		t.Fatalf("mensagem seguinte: %+v, %v", res, err)
	}
	if !ev.has(`"live":true`) {
		t.Fatalf("não foi para o processo vivo: %v", ev.list)
	}
}

func TestRemoteLaterCancelled(t *testing.T) {
	h, phone, st, s := remoteDesk(t)
	id, done := busyPhone(t, h, phone, s, s.ID)
	ask := map[string]any{"session": id, "enabled": true, "when_done": true}
	if err := call(t, phone.lc, "remote.set", ask, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := call(t, phone.lc, "remote.set", map[string]any{"session": id, "enabled": false}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	h.remoteNow(id)
	if x, _ := st.Session(id); x.Remote != nil || h.liveOf(id, remoteInst) != nil || inList(t, phone, s.Project, id).RemoteLater != nil {
		t.Fatal("ligou depois de cancelado")
	}
}

// Numa conversa nova o pedido ainda corre antes de ela entrar no índice.
func TestRemoteLaterNewConversation(t *testing.T) {
	h, phone, _, s := remoteDesk(t)
	dialWS(t, h)
	id, _ := busyPhone(t, h, phone, s, "")
	askLater(t, phone, id)
	if inList(t, phone, s.Project, id).RemoteLater == nil {
		t.Fatal("a conversa nova não diz que está à espera")
	}
	eventually(t, "não ligou", func() bool { return h.liveOf(id, remoteInst) != nil })
}

// Quem empresta as suas ferramentas, ou não pede para esperar, continua a ser
// recusado; e outra instância não chega à conversa.
func TestRemoteLaterRefused(t *testing.T) {
	h, phone, _, s := remoteDesk(t)
	ws := dialWS(t, h)
	id, done := busyPhone(t, h, phone, s, s.ID)
	if err := call(t, ws.lc, "remote.set", map[string]any{"session": id, "enabled": true, "when_done": true}, nil, nil); err == nil {
		t.Fatal("aceitou a espera de um COMPILOT")
	}
	if err := call(t, phone.lc, "remote.set", map[string]any{"session": id, "enabled": true}, nil, nil); err == nil {
		t.Fatal("sem when_done devia recusar")
	}
	if _, ok := h.freshSession(id, "outra"); ok {
		t.Fatal("outra instância viu a conversa")
	}
	<-done
	if h.laterDue(id) != nil {
		t.Fatal("ficou à espera sem ninguém pedir")
	}
}

// Se não ligar, a conversa diz porquê até ao pedido seguinte.
func TestRemoteLaterFailureShows(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	phone := dialMachine(t, h, remoteInst, Machine{ID: "maq-tel-0001", Name: "Tel", Kind: KindMobile}, false)
	var p Project
	if err := call(t, phone.lc, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	s, err := st.AddSession(NewSessionID(), p.ID, "conversa")
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.later[s.ID] = &laterRemote{inst: remoteInst}
	h.mu.Unlock()
	h.remoteNow(s.ID)
	if x := inList(t, phone, p.ID, s.ID); x.RemoteLater == nil || x.RemoteLater.Error == "" {
		t.Fatalf("a falha não aparece: %+v", x.RemoteLater)
	}
	if err := call(t, phone.lc, "chat.send", ChatRequest{Project: p.ID, Session: s.ID, Prompt: "x", Detach: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if x := inList(t, phone, p.ID, s.ID); x.RemoteLater != nil {
		t.Fatal("a falha ficou depois de outro pedido")
	}
}
