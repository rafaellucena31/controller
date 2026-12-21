package agent

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"app/internal/hub"
	"app/internal/relay"
	"app/internal/tools"
)

// openUI arranca o WebSocket local de s e devolve um cliente já ligado ao hub.
func openUI(t *testing.T, ctx context.Context, s *Server) *ui {
	t.Helper()
	addr, token, err := s.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ws, _, err := websocket.Dial(ctx, "ws://"+addr+"/ui?token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	u := &ui{t: t, ws: ws, url: "ws://" + addr + "/ui?token=" + token}
	if _, f := u.do("link.connect", nil); f.Error != "" {
		t.Fatalf("link.connect: %s", f.Error)
	}
	return u
}

func machines(t *testing.T, u *ui) map[string]hub.Machine {
	t.Helper()
	_, f := u.do("machine.list", nil)
	if f.Error != "" {
		t.Fatal(f.Error)
	}
	var list []hub.Machine
	json.Unmarshal(f.Result, &list)
	out := map[string]hub.Machine{}
	for _, m := range list {
		out[m.ID] = m
	}
	return out
}

// Do telemóvel ao PC, com tudo verdadeiro menos o Claude: o PC apresenta-se,
// o telemóvel vê-o ligado, e um pedido feito no telemóvel «a partir do» PC
// corre com as ferramentas do PC, na pasta do projeto e com o que o PC aceita.
func TestMachineEndToEnd(t *testing.T) {
	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	waitGoodbyes(t, st, "instancia-a-0001")
	h := hub.New(hub.Config{PSK: testPSK, Store: st, Backend: echoBackend{}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go h.Serve(ln)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // antes da espera pelas despedidas, que corre no fim
	const inst = "instancia-a-0001"

	base, code := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(code, "main.go"), []byte("package main\n"), 0o600)
	ts, err := tools.New([]string{base}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pc := &Server{Unrestricted: true, Target: Target{HubAddr: ln.Addr().String(), PSK: testPSK, Instance: inst, Tools: ts}}
	pcUI := openUI(t, ctx, pc)
	phone := &Server{
		Target:  Target{HubAddr: ln.Addr().String(), PSK: testPSK, Instance: inst},
		Machine: &hub.Machine{ID: "maq-tel-0001", Name: "Telemóvel", Kind: hub.KindMobile},
	}
	phUI := openUI(t, ctx, phone)

	// O PC ainda não disse quem é: só o telemóvel aparece.
	if got := machines(t, phUI); len(got) != 1 || !got["maq-tel-0001"].Self || !got["maq-tel-0001"].Online {
		t.Fatalf("antes de o PC se apresentar: %+v", got)
	}
	_, f := phUI.do("project.create", map[string]string{"name": "P"})
	var p hub.Project
	json.Unmarshal(f.Result, &p)

	// A interface do PC manda a máquina e as pastas com a ligação já aberta.
	pcUI.do("ui.prefix", map[string]string{"prefix": "[ALS]"})
	if _, f := pcUI.do("ui.machine", map[string]any{"id": "maq-als-0001", "name": "ALS EUPTFWW069", "host": "EUPTFWW069", "share": "write", "visible": true, "folders": map[string]string{p.ID: code}}); f.Error != "" {
		t.Fatal(f.Error)
	}
	got := machines(t, phUI)
	if m := got["maq-als-0001"]; !m.Online || m.Name != "ALS EUPTFWW069" || m.Share != hub.ShareWrite || m.Kind != hub.KindDesktop || m.Self {
		t.Fatalf("o PC na lista do telemóvel: %+v", got)
	}

	type first struct {
		Type    string `json:"type"`
		Session string `json:"session_id"`
		Tools   int    `json:"remote_tools"`
		Machine struct {
			State string `json:"state"`
			Write bool   `json:"write"`
		} `json:"machine"`
	}
	send := func(req map[string]any) first {
		t.Helper()
		chunks, f := phUI.do("chat.send", req)
		if f.Error != "" {
			t.Fatal(f.Error)
		}
		var ev first
		json.Unmarshal([]byte(chunks[0]), &ev)
		if ev.Type != "compilot_session" {
			t.Fatalf("primeiro evento: %s", chunks[0])
		}
		return ev
	}
	// Com escrita: o bilhete é emitido no PC, na pasta do projeto.
	ev := send(map[string]any{"project": p.ID, "prompt": "olá", "machine": "maq-als-0001", "machine_write": true})
	if ev.Machine.State != hub.ViaOnline || !ev.Machine.Write || ev.Tools == 0 {
		t.Fatalf("pedido com escrita: %+v", ev)
	}
	pc.mu.Lock()
	n := len(pc.via)
	pc.mu.Unlock()
	if n != 1 {
		t.Fatalf("bilhetes em vigor no PC = %d", n)
	}
	var set *tools.Set
	pc.Target.Scopes.mu.Lock()
	for _, x := range pc.Target.Scopes.m {
		set = x
	}
	pc.Target.Scopes.mu.Unlock()
	want, _ := filepath.EvalSymlinks(code)
	if set == nil || !set.Write || len(set.Roots) != 1 || !strings.EqualFold(set.Roots[0], want) {
		t.Fatalf("bilhete = %+v, queria escrita em %s", set, want)
	}
	// A conversa é do PC e leva o prefixo dele.
	if s, _ := st.Session(ev.Session); s.Machine != "maq-als-0001" || !strings.HasPrefix(s.Title, "[ALS] ") {
		t.Fatalf("conversa = %+v", s)
	}

	// Um projeto sem pasta própria parte da pasta por omissão das definições.
	_, f = phUI.do("project.create", map[string]string{"name": "Outro"})
	var p2 hub.Project
	json.Unmarshal(f.Result, &p2)
	pcUI.do("ui.machine", map[string]any{"id": "maq-als-0001", "name": "ALS EUPTFWW069", "share": "write", "folders": map[string]string{p.ID: code}, "root": base})
	send(map[string]any{"project": p2.ID, "prompt": "olá", "machine": "maq-als-0001"})
	wantBase, _ := filepath.EvalSymlinks(base)
	found := false
	pc.Target.Scopes.mu.Lock()
	for _, x := range pc.Target.Scopes.m {
		if len(x.Roots) == 1 && strings.EqualFold(x.Roots[0], wantBase) && !x.Write {
			found = true
		}
	}
	pc.Target.Scopes.mu.Unlock()
	if !found {
		t.Fatalf("o projeto sem pasta não partiu de %s", wantBase)
	}

	// O PC passa a aceitar só leitura: o mesmo pedido fica sem escrita.
	pcUI.do("ui.machine", map[string]any{"id": "maq-als-0001", "name": "ALS EUPTFWW069", "share": "read", "folders": map[string]string{p.ID: code}})
	ev = send(map[string]any{"project": p.ID, "session": ev.Session, "prompt": "outra", "machine": "maq-als-0001", "machine_write": true})
	if ev.Machine.State != hub.ViaOnline || ev.Machine.Write || ev.Tools == 0 {
		t.Fatalf("pedido com o PC em só leitura: %+v", ev)
	}

	// O PC deixa de aceitar: os bilhetes dados acabam e o pedido corre sem ferramentas.
	pcUI.do("ui.machine", map[string]any{"id": "maq-als-0001", "name": "ALS EUPTFWW069", "share": ""})
	pc.mu.Lock()
	n = len(pc.via)
	pc.mu.Unlock()
	pc.Target.Scopes.mu.Lock()
	left := len(pc.Target.Scopes.m)
	pc.Target.Scopes.mu.Unlock()
	if n != 0 || left != 0 {
		t.Fatalf("depois de deixar de aceitar: %d bilhetes guardados, %d em vigor", n, left)
	}
	ev = send(map[string]any{"project": p.ID, "session": ev.Session, "prompt": "mais uma", "machine": "maq-als-0001"})
	if ev.Machine.State != hub.ViaDenied || ev.Tools != 0 {
		t.Fatalf("pedido com o PC fechado a outros dispositivos: %+v", ev)
	}

	// O PC desliga-se: o telemóvel vê-o desligado e o pedido corre na mesma.
	pcUI.do("link.disconnect", nil)
	deadline := time.Now().Add(5 * time.Second)
	for machines(t, phUI)["maq-als-0001"].Online {
		if time.Now().After(deadline) {
			t.Fatal("o PC continua ligado na lista")
		}
		time.Sleep(20 * time.Millisecond)
	}
	ev = send(map[string]any{"project": p.ID, "session": ev.Session, "prompt": "sozinho", "machine": "maq-als-0001"})
	if ev.Machine.State != hub.ViaOffline || ev.Tools != 0 {
		t.Fatalf("pedido com o PC desligado: %+v", ev)
	}
}

// Com o hub e o relay configurados, a ligação tenta primeiro a rede local; sem
// hub ao alcance vai pelo relay, e uma password errada não tenta o relay.
func TestDirectThenRelay(t *testing.T) {
	old := directWait
	directWait = 500 * time.Millisecond
	defer func() { directWait = old }()
	st, _ := hub.OpenStore(t.TempDir())
	h := hub.New(hub.Config{PSK: testPSK, Store: st, Backend: echoBackend{}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go h.Serve(ln)

	// Um "relay" que nunca devia ser usado quando o hub está ao alcance.
	rl, _ := net.Listen("tcp", "127.0.0.1:0")
	defer rl.Close()
	hits := make(chan struct{}, 8)
	go func() {
		for {
			c, err := rl.Accept()
			if err != nil {
				return
			}
			hits <- struct{}{}
			c.Close()
		}
	}()
	ro := relay.Options{URL: "ws://" + rl.Addr().String(), Room: "compilot", Token: "token-de-teste-0123456789"}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tg := Target{HubAddr: ln.Addr().String(), PSK: testPSK, Relay: ro, Fallback: true}
	lc, route, err := DialRoute(ctx, tg)
	if err != nil || route != RouteDirect {
		t.Fatalf("com o hub ao alcance: rota=%q, %v", route, err)
	}
	lc.Close()
	select {
	case <-hits:
		t.Fatal("foi ao relay com o hub ao alcance")
	default:
	}
	if !strings.Contains(tg.Describe(), "senão relay") {
		t.Fatalf("Describe = %q", tg.Describe())
	}

	// Password errada na ligação direta: falha logo, sem ir ao relay.
	bad := tg
	bad.PSK = []byte("outra-chave-com-32-bytes-de-tamanho!")[:32]
	if _, _, err := DialRoute(ctx, bad); err == nil || !strings.Contains(err.Error(), "autenticação") {
		t.Fatalf("password errada: %v", err)
	}
	select {
	case <-hits:
		t.Fatal("password errada foi tentar o relay")
	default:
	}

	// Sem hub ao alcance: vai pelo relay (que aqui não responde como relay).
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	gone := dead.Addr().String()
	dead.Close()
	tg.HubAddr = gone
	_, _, err = DialRoute(ctx, tg)
	select {
	case <-hits:
	case <-time.After(5 * time.Second):
		t.Fatalf("sem hub ao alcance não tentou o relay: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "nem direto") {
		t.Fatalf("erro das duas rotas = %v", err)
	}

	// Sem Fallback, o hub tem prioridade e o relay não é tentado.
	tg.Fallback = false
	if _, _, err := DialRoute(ctx, tg); err == nil {
		t.Fatal("ligou a um hub que não existe")
	}
	select {
	case <-hits:
		t.Fatal("sem Fallback foi ao relay")
	default:
	}
}
