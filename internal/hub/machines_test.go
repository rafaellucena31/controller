package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/link"
	"app/internal/secure"
)

// desk é um COMPILOT de faz-de-conta: apresenta-se como máquina, empresta
// ferramentas e responde a machine.grant.
type desk struct {
	lc *link.Conn

	mu     sync.Mutex
	grants []map[string]any // os pedidos de bilhete recebidos
	calls  []ToolCall
	deny   string // se não for vazio, machine.grant falha com isto
	share  string
	// invoke, se existir, responde às ferramentas em vez da resposta fixa.
	invoke func(ToolCall) ToolResult
}

func (d *desk) granted() []map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]map[string]any(nil), d.grants...)
}

// dialMachine liga ao hub uma máquina. tools: empresta ferramentas (um
// COMPILOT); sem isso é só um cliente (a app móvel).
func dialMachine(t *testing.T, h *Hub, inst string, m Machine, tools bool) *desk {
	t.Helper()
	a, b := net.Pipe()
	served := make(chan struct{})
	go func() { h.ServeConn(b); close(served) }()
	sc, err := secure.Client(a, testPSK)
	if err != nil {
		t.Fatal(err)
	}
	d := &desk{lc: link.New(sc), share: m.Share}
	if tools {
		d.lc.Handle("tool.list", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			var ask struct {
				Scope string `json:"scope"`
			}
			json.Unmarshal(data, &ask)
			list := []map[string]any{{"name": "read_file", "description": "lê", "inputSchema": map[string]any{"type": "object"}}}
			if strings.HasPrefix(ask.Scope, "escrita") {
				list = append(list, map[string]any{"name": "write_file", "description": "escreve", "inputSchema": map[string]any{"type": "object"}})
			}
			return json.Marshal(list)
		})
		d.lc.Handle("tool.invoke", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			var c ToolCall
			json.Unmarshal(data, &c)
			d.mu.Lock()
			d.calls = append(d.calls, c)
			invoke := d.invoke
			d.mu.Unlock()
			if invoke != nil {
				return json.Marshal(invoke(c))
			}
			return json.Marshal(ToolResult{Text: m.Name + ":" + c.Name + ":" + c.Scope})
		})
		d.lc.Handle("machine.grant", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			var ask map[string]any
			json.Unmarshal(data, &ask)
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.deny != "" {
				return nil, errors.New(d.deny)
			}
			d.grants = append(d.grants, ask)
			write := ask["write"] == true && d.share == ShareWrite
			scope := "leitura-"
			if write {
				scope = "escrita-"
			}
			return json.Marshal(MachineGrant{Scope: scope + m.Name, Write: write, TitlePrefix: "[" + m.Name + "]"})
		})
	}
	go d.lc.Serve()
	// O hub grava a hora a que a máquina se desligou: espera-se por isso antes
	// de a pasta do teste ser apagada.
	t.Cleanup(func() {
		d.lc.Close()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
		}
	})
	if err := call(t, d.lc, "hub.hello", map[string]any{"instance": inst, "machine": m}, nil, nil); err != nil {
		t.Fatalf("hub.hello: %v", err)
	}
	return d
}

func machineNames(list []Machine) string {
	var out []string
	for _, m := range list {
		s := m.Name
		if m.Online {
			s += "+"
		}
		if m.Self {
			s += "*"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func waitMachines(t *testing.T, lc *link.Conn, all bool, want string) []Machine {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var list []Machine
		if err := call(t, lc, "machine.list", map[string]bool{"all": all}, &list, nil); err != nil {
			t.Fatal(err)
		}
		if got := machineNames(list); got == want {
			return list
		} else if time.Now().After(deadline) {
			t.Fatalf("máquinas = %q, queria %q", got, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Uma máquina registada só pelo ecrã aparece marcada, sem emprestar nada, e
// deixa de o ser quando o COMPILOT dela se apresenta.
func TestMachineScreenOnly(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	const a = "instancia-a-0001"
	phone := dialMachine(t, h, a, Machine{ID: "maq-tel-0001", Name: "Telemóvel", Kind: KindMobile, ScreenOnly: true}, false)
	reg := dialMachine(t, h, a, Machine{ID: "maq-os-00001", Name: "OS", Host: "OS", Share: ShareWrite, Screen: true, ScreenOnly: true}, false)
	reg.lc.Close()
	list := waitMachines(t, phone.lc, false, "Telemóvel+* OS")
	if !list[1].ScreenOnly || list[1].Share != "" || list[1].Screen || list[0].ScreenOnly {
		t.Fatalf("lista = %+v", list)
	}
	dialMachine(t, h, a, Machine{ID: "maq-os-00001", Name: "OS", Host: "OS", Share: ShareWrite}, true)
	if list = waitMachines(t, phone.lc, false, "OS+ Telemóvel+*"); list[0].ScreenOnly || list[0].Share != ShareWrite {
		t.Fatalf("com o COMPILOT ligado: %+v", list[0])
	}
}

// As máquinas ligadas aparecem na lista da sua instância; as de outra só com
// "all" e só se se declararam visíveis. Ao desligar ficam na lista, desligadas.
func TestMachineListAndPresence(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	const a, b = "instancia-a-0001", "instancia-b-0002"
	als := dialMachine(t, h, a, Machine{ID: "maq-als-0001", Name: "ALS EUPTFWW069", Host: "EUPTFWW069", Share: ShareWrite, Visible: true}, true)
	dialMachine(t, h, b, Machine{ID: "maq-ws-00001", Name: "WS WSPTLWLB4M2W273", Share: ShareRead, Visible: true}, true)
	dialMachine(t, h, b, Machine{ID: "maq-escondida", Name: "Escondida"}, true)
	phone := dialMachine(t, h, a, Machine{ID: "maq-tel-0001", Name: "Telemóvel", Kind: KindMobile, Share: ShareWrite}, false)

	// Na instância A: a ALS e o telemóvel (que é quem pergunta).
	list := waitMachines(t, phone.lc, false, "ALS EUPTFWW069+ Telemóvel+*")
	if list[0].Kind != KindDesktop || list[0].Share != ShareWrite || list[0].Host != "EUPTFWW069" || !list[0].Seen.IsZero() {
		t.Fatalf("ALS = %+v", list[0])
	}
	if list[1].Kind != KindMobile || list[1].Share != "" {
		t.Fatalf("o telemóvel não empresta ferramentas: %+v", list[1])
	}
	// Com "all": também a WS, com o código da instância dela; a escondida não.
	list = waitMachines(t, phone.lc, true, "ALS EUPTFWW069+ Telemóvel+* WS WSPTLWLB4M2W273+")
	if list[2].Instance != b {
		t.Fatalf("a WS devia trazer a instância: %+v", list[2])
	}

	// A ALS muda de nome e do que aceita com a ligação aberta.
	if err := call(t, als.lc, "hub.hello", map[string]any{"instance": a, "machine": Machine{ID: "maq-als-0001", Name: "ALS nova", Share: ShareRead}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	list = waitMachines(t, phone.lc, false, "ALS nova+ Telemóvel+*")
	if list[0].Share != ShareRead {
		t.Fatalf("share = %q", list[0].Share)
	}
	// Sem nome fica o nome na rede; sem um nem outro, é recusada.
	if err := call(t, als.lc, "hub.hello", map[string]any{"instance": a, "machine": Machine{ID: "maq-als-0001", Host: "EUPTFWW069", Share: ShareRead}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitMachines(t, phone.lc, false, "EUPTFWW069+ Telemóvel+*")
	if err := call(t, als.lc, "hub.hello", map[string]any{"instance": a, "machine": Machine{ID: "maq-als-0001", Name: " \t "}}, nil, nil); err == nil {
		t.Fatal("aceitou uma máquina sem nome")
	}
	if err := call(t, als.lc, "hub.hello", map[string]any{"instance": a, "machine": Machine{ID: "maq-als-0001", Name: "ALS nova", Share: ShareRead}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitMachines(t, phone.lc, false, "ALS nova+ Telemóvel+*")
	// Mas não pode passar a ser outra máquina, nem outra instância.
	if err := call(t, als.lc, "hub.hello", map[string]any{"instance": a, "machine": Machine{ID: "maq-outra-001", Name: "X"}}, nil, nil); err == nil {
		t.Fatal("a ligação mudou de máquina")
	}
	if err := call(t, als.lc, "hub.hello", map[string]any{"instance": b}, nil, nil); err == nil {
		t.Fatal("a ligação mudou de instância")
	}

	// Quem acompanha recebe a mudança quando a ALS se desliga.
	seen := make(chan string, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go phone.lc.Call(ctx, "machine.watch", nil, func(c []byte) {
		var l []Machine
		json.Unmarshal(c, &l)
		seen <- machineNames(l)
	})
	if got := <-seen; got != "ALS nova+ Telemóvel+*" {
		t.Fatalf("primeira lista = %q", got)
	}
	// Com a ALS ligada não se esquece.
	if err := call(t, phone.lc, "machine.forget", map[string]string{"machine": "maq-als-0001"}, nil, nil); err == nil {
		t.Fatal("esqueceu uma máquina ligada")
	}
	before := time.Now().Add(-time.Second)
	als.lc.Close()
	select {
	case got := <-seen:
		if got != "Telemóvel+* ALS nova" {
			t.Fatalf("depois de desligar = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("machine.watch não avisou")
	}
	list = waitMachines(t, phone.lc, false, "Telemóvel+* ALS nova")
	if list[1].Seen.Before(before) {
		t.Fatalf("seen = %v", list[1].Seen)
	}
	// Desligada, pode esquecer-se; de outra instância não.
	if err := call(t, phone.lc, "machine.forget", map[string]string{"machine": "maq-ws-00001"}, nil, nil); err == nil {
		t.Fatal("esqueceu uma máquina de outra instância")
	}
	if err := call(t, phone.lc, "machine.forget", map[string]string{"machine": "maq-als-0001"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitMachines(t, phone.lc, false, "Telemóvel+*")

	// Dados inválidos não entram.
	for _, bad := range []Machine{{ID: "x", Name: "curto"}, {ID: "maq-boa-00001", Name: strings.Repeat("n", 61)}, {ID: "maq-boa-00001", Name: "n", Kind: "torradeira"}, {ID: "maq-boa-00001", Name: "n", Share: "tudo"}} {
		c := dialHub(t, h, "")
		if err := call(t, c, "hub.hello", map[string]any{"instance": a, "machine": bad}, nil, nil); err == nil {
			t.Fatalf("aceitou %+v", bad)
		}
	}
}

// toolsOf devolve a sessão das ferramentas do pedido a correr na conversa.
func toolsOf(t *testing.T, h *Hub, session string) *mcpSession {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.Lock()
		r := h.running[session].run
		h.mu.Unlock()
		if r != nil && r.tools != nil {
			return r.tools
		}
		if time.Now().After(deadline) {
			t.Fatal("o pedido não tem ferramentas")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type firstEvent struct {
	Session string `json:"session_id"`
	Tools   int    `json:"remote_tools"`
	Machine *struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		State string `json:"state"`
		Write bool   `json:"write"`
	} `json:"machine"`
}

// sendVia faz um chat.send e devolve o primeiro evento; o pedido fica a correr
// até se fechar be.step.
func sendVia(t *testing.T, lc *link.Conn, req map[string]any) (firstEvent, chan error) {
	t.Helper()
	got := make(chan firstEvent, 1)
	done := make(chan error, 1)
	go func() {
		var once sync.Once
		done <- call(t, lc, "chat.send", req, nil, func(c []byte) {
			var ev firstEvent
			var typ struct {
				Type string `json:"type"`
			}
			json.Unmarshal(c, &typ)
			if typ.Type == "compilot_session" {
				json.Unmarshal(c, &ev)
				once.Do(func() { got <- ev })
			}
		})
	}()
	select {
	case ev := <-got:
		return ev, done
	case err := <-done:
		t.Fatalf("chat.send acabou sem começar: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("chat.send não começou")
	}
	return firstEvent{}, nil
}

// Um pedido feito no telemóvel «a partir da» ALS usa as ferramentas da ALS,
// com um bilhete que ela emite, e a conversa fica dela.
func TestChatViaMachineUsesItsTools(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const inst = "instancia-a-0001"
	als := dialMachine(t, h, inst, Machine{ID: "maq-als-0001", Name: "ALS", Share: ShareWrite}, true)
	phone := dialMachine(t, h, inst, Machine{ID: "maq-tel-0001", Name: "Tel", Kind: KindMobile}, false)
	var p Project
	if err := call(t, phone.lc, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}

	ev, done := sendVia(t, phone.lc, map[string]any{"project": p.ID, "prompt": "olá", "detach": true, "machine": "maq-als-0001", "machine_write": true, "scope": "bilhete-do-telemovel"})
	if ev.Machine == nil || ev.Machine.State != ViaOnline || !ev.Machine.Write || ev.Machine.Name != "ALS" || ev.Tools != 2 {
		t.Fatalf("primeiro evento = %+v (%+v)", ev, ev.Machine)
	}
	g := als.granted()
	if len(g) != 1 || g[0]["project"] != p.ID || g[0]["write"] != true {
		t.Fatalf("bilhetes pedidos = %v", g)
	}
	// As ferramentas do pedido são as da ALS, com o bilhete dela (o do telemóvel não vale).
	tools := toolsOf(t, h, ev.Session)
	if text, isErr := tools.invoke(context.Background(), "read_file", nil); isErr || text != "ALS:read_file:escrita-ALS" {
		t.Fatalf("ferramenta = %q, %v", text, isErr)
	}

	// A ALS cai a meio e volta: o pedido retoma as ferramentas na ligação nova.
	als.lc.Close()
	waitMachines(t, phone.lc, false, "Tel+* ALS")
	als2 := dialMachine(t, h, inst, Machine{ID: "maq-als-0001", Name: "ALS", Share: ShareWrite}, true)
	deadline := time.Now().Add(5 * time.Second)
	for len(als2.granted()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("a ALS voltou e o hub não lhe pediu um bilhete novo")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if g := als2.granted(); g[0]["session"] != ev.Session || g[0]["write"] != true {
		t.Fatalf("bilhete novo = %v", g)
	}
	for {
		if cur, _ := tools.target(); cur != nil && !linkDown(cur) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("as ferramentas não passaram para a ligação nova")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if text, isErr := tools.invoke(context.Background(), "read_file", nil); isErr || text != "ALS:read_file:escrita-ALS" {
		t.Fatalf("depois de voltar = %q, %v", text, isErr)
	}

	close(be.step)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// A conversa ficou da ALS, com o prefixo dela no título.
	s, ok := st.Session(ev.Session)
	if !ok || s.Machine != "maq-als-0001" || !strings.HasPrefix(s.Title, "[ALS] ") {
		t.Fatalf("conversa = %+v", s)
	}
	var list []Session
	if err := call(t, phone.lc, "session.list", map[string]string{"project": p.ID}, &list, nil); err != nil || len(list) != 1 || list[0].Machine != "maq-als-0001" {
		t.Fatalf("session.list = %+v, %v", list, err)
	}
}

// Sem a máquina ligada, ou se ela não aceitar, o pedido corre sem as
// ferramentas dela e o modelo fica a saber porquê.
func TestChatViaMachineOfflineOrDenied(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	var mu sync.Mutex
	var turns []Turn
	h := New(Config{PSK: testPSK, Store: st, Backend: backendFunc(func(tn Turn) TurnResult {
		mu.Lock()
		turns = append(turns, tn)
		mu.Unlock()
		return TurnResult{SessionID: tn.SessionID, Text: "feito"}
	})})
	const inst = "instancia-a-0001"
	als := dialMachine(t, h, inst, Machine{ID: "maq-als-0001", Name: "ALS", Share: ShareRead}, true)
	phone := dialMachine(t, h, inst, Machine{ID: "maq-tel-0001", Name: "Tel", Kind: KindMobile}, false)
	other := dialMachine(t, h, "instancia-b-0002", Machine{ID: "maq-ws-00001", Name: "WS", Share: ShareWrite, Visible: true}, true)
	var p Project
	if err := call(t, phone.lc, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	send := func(req map[string]any) (firstEvent, error) {
		var ev firstEvent
		err := call(t, phone.lc, "chat.send", req, nil, func(c []byte) {
			var typ struct {
				Type string `json:"type"`
			}
			json.Unmarshal(c, &typ)
			if typ.Type == "compilot_session" {
				json.Unmarshal(c, &ev)
			}
		})
		return ev, err
	}
	prompt := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(turns[len(turns)-1].ExtraArgs, "\n")
	}

	// A máquina só dá leitura: o pedido pede escrita e fica só com leitura.
	ev, err := send(map[string]any{"project": p.ID, "prompt": "um", "machine": "maq-als-0001", "machine_write": true})
	if err != nil || ev.Machine == nil || ev.Machine.State != ViaOnline || ev.Machine.Write || ev.Tools != 1 {
		t.Fatalf("só leitura: %+v (%+v), %v", ev, ev.Machine, err)
	}
	sid := ev.Session

	// A máquina recusa.
	als.mu.Lock()
	als.deny = "esta máquina não aceita pedidos de outros dispositivos"
	als.mu.Unlock()
	ev, err = send(map[string]any{"project": p.ID, "session": sid, "prompt": "dois", "machine": "maq-als-0001"})
	if err != nil || ev.Machine == nil || ev.Machine.State != ViaDenied || ev.Tools != 0 {
		t.Fatalf("recusado: %+v (%+v), %v", ev, ev.Machine, err)
	}
	if !strings.Contains(prompt(), "does not accept requests made from other devices") {
		t.Fatalf("o modelo não sabe que a máquina recusou:\n%s", prompt())
	}

	// A máquina desliga-se: o pedido corre na mesma, sem ferramentas.
	als.lc.Close()
	waitMachines(t, phone.lc, false, "Tel+* ALS")
	ev, err = send(map[string]any{"project": p.ID, "session": sid, "prompt": "três", "machine": "maq-als-0001", "machine_write": true})
	if err != nil || ev.Machine == nil || ev.Machine.State != ViaOffline || ev.Tools != 0 {
		t.Fatalf("desligada: %+v (%+v), %v", ev, ev.Machine, err)
	}
	if !strings.Contains(prompt(), `"ALS", which is offline right now`) {
		t.Fatalf("o modelo não sabe que a máquina está desligada:\n%s", prompt())
	}

	// Uma máquina de outra instância, um telemóvel ou uma desconhecida: recusado.
	dialMachine(t, h, inst, Machine{ID: "maq-tel-0002", Name: "Outro telemóvel", Kind: KindMobile}, false)
	for _, id := range []string{"maq-ws-00001", "maq-tel-0002", "maq-nao-existe"} {
		if _, err := send(map[string]any{"project": p.ID, "prompt": "x", "machine": id}); err == nil || !strings.Contains(err.Error(), "máquina desconhecida") {
			t.Fatalf("máquina %s: %v", id, err)
		}
	}
	if len(other.granted()) != 0 {
		t.Fatal("pediu um bilhete a uma máquina de outra instância")
	}
	// Sem "machine", o pedido do telemóvel não toca na máquina nem marca a conversa.
	ev, err = send(map[string]any{"project": p.ID, "prompt": "do hub"})
	if err != nil || ev.Machine != nil {
		t.Fatalf("sem máquina: %+v, %v", ev, err)
	}
	if s, _ := st.Session(ev.Session); s.Machine != "" {
		t.Fatalf("a conversa do hub ficou com máquina: %+v", s)
	}
	// Com "hub", a conversa fica marcada como só do hub, e assim continua mesmo
	// que depois seja pedida a partir de uma máquina.
	ev, err = send(map[string]any{"project": p.ID, "prompt": "só do hub", "machine": MachineHub})
	if err != nil || ev.Machine != nil {
		t.Fatalf("só do hub: %+v, %v", ev, err)
	}
	if _, err := send(map[string]any{"project": p.ID, "session": ev.Session, "prompt": "outra vez", "machine": "maq-als-0001"}); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Session(ev.Session); s.Machine != MachineHub {
		t.Fatalf("a conversa só do hub mudou de máquina: %+v", s)
	}
}

// A conversa fica com a máquina do COMPILOT que a começou; uma conversa
// anterior às máquinas é adotada pelo primeiro COMPILOT que nela pedir.
func TestSessionKeepsItsMachine(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	const inst = "instancia-a-0001"
	als := dialMachine(t, h, inst, Machine{ID: "maq-als-0001", Name: "ALS"}, true)
	pc2 := dialMachine(t, h, inst, Machine{ID: "maq-pc2-0001", Name: "PC2"}, true)
	old := dialHub(t, h, inst) // um agent antigo: não diz que máquina é
	var p Project
	if err := call(t, als.lc, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	var res TurnResult
	if err := call(t, als.lc, "chat.send", map[string]any{"project": p.ID, "prompt": "na ALS"}, &res, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Session(res.SessionID); s.Machine != "maq-als-0001" {
		t.Fatalf("conversa da ALS = %+v", s)
	}
	// Outro COMPILOT continua-a: a máquina da conversa não muda.
	if err := call(t, pc2.lc, "chat.send", map[string]any{"project": p.ID, "session": res.SessionID, "prompt": "no PC2"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Session(res.SessionID); s.Machine != "maq-als-0001" {
		t.Fatalf("a conversa mudou de máquina: %+v", s)
	}
	// Uma conversa sem máquina (agent antigo) é adotada por quem lá pedir.
	var legacy TurnResult
	if err := call(t, old, "chat.send", map[string]any{"project": p.ID, "prompt": "antiga"}, &legacy, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Session(legacy.SessionID); s.Machine != "" {
		t.Fatalf("conversa antiga = %+v", s)
	}
	if err := call(t, pc2.lc, "chat.send", map[string]any{"project": p.ID, "session": legacy.SessionID, "prompt": "adota"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Session(legacy.SessionID); s.Machine != "maq-pc2-0001" {
		t.Fatalf("conversa adotada = %+v", s)
	}
	// Um pedido «a partir de» si própria é um pedido normal: não pede bilhete.
	if err := call(t, als.lc, "chat.send", map[string]any{"project": p.ID, "prompt": "eu", "machine": "maq-als-0001"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(als.granted()); n != 0 {
		t.Fatalf("a ALS pediu %d bilhetes a si própria", n)
	}
}

// busyOf devolve os pedidos a correr de uma máquina numa lista.
func busyOf(list []Machine, id string) int {
	for _, m := range list {
		if m.ID == id {
			return m.Busy
		}
	}
	return -1
}

// Cada máquina diz quantos pedidos tem a correr nas conversas dela, também a
// quem está noutra instância (com "all"), e machine.watch avisa quando acabam:
// é assim que a app sabe que um pedido deixado noutra empresa acabou.
func TestMachineBusy(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const a, b = "instancia-a-0001", "instancia-b-0002"
	dialMachine(t, h, a, Machine{ID: "maq-als-0001", Name: "ALS", Share: ShareWrite, Visible: true}, true)
	dialMachine(t, h, b, Machine{ID: "maq-ws-00001", Name: "WS", Share: ShareWrite, Visible: true}, true)
	phone := dialMachine(t, h, a, Machine{ID: "maq-tel-0001", Name: "Tel", Kind: KindMobile}, false)
	// O mesmo telemóvel, já na outra instância, a acompanhar as máquinas.
	other := dialMachine(t, h, b, Machine{ID: "maq-tel-0001", Name: "Tel", Kind: KindMobile}, false)

	var mu sync.Mutex
	var seen [][]Machine
	wake := make(chan struct{}, 64)
	watched := make(chan error, 1)
	go func() {
		watched <- call(t, other.lc, "machine.watch", map[string]bool{"all": true}, nil, func(c []byte) {
			var list []Machine
			json.Unmarshal(c, &list)
			mu.Lock()
			seen = append(seen, list)
			mu.Unlock()
			wake <- struct{}{}
		})
	}()
	// waitBusy espera que o machine.watch diga isto da ALS e da WS.
	waitBusy := func(als, ws int) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			mu.Lock()
			var last []Machine
			if len(seen) > 0 {
				last = seen[len(seen)-1]
			}
			mu.Unlock()
			if last != nil && busyOf(last, "maq-als-0001") == als && busyOf(last, "maq-ws-00001") == ws {
				return
			}
			select {
			case <-wake:
			case <-deadline:
				t.Fatalf("machine.watch: ALS=%d WS=%d, queria %d e %d", busyOf(last, "maq-als-0001"), busyOf(last, "maq-ws-00001"), als, ws)
			}
		}
	}
	waitBusy(0, 0)

	var p Project
	if err := call(t, phone.lc, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	// Um pedido a partir da ALS: a ALS fica com um pedido a correr.
	_, done := sendVia(t, phone.lc, map[string]any{"project": p.ID, "prompt": "olá", "detach": true, "machine": "maq-als-0001"})
	waitBusy(1, 0)
	// Um pedido só do hub não conta para máquina nenhuma.
	_, doneHub := sendVia(t, phone.lc, map[string]any{"project": p.ID, "prompt": "só no hub", "detach": true, "machine": MachineHub})
	var list []Machine
	if err := call(t, other.lc, "machine.list", map[string]bool{"all": true}, &list, nil); err != nil {
		t.Fatal(err)
	}
	if busyOf(list, "maq-als-0001") != 1 || busyOf(list, "maq-ws-00001") != 0 || busyOf(list, "maq-tel-0001") != 0 {
		t.Fatalf("machine.list = %+v", list)
	}
	// O que uma máquina diz de si não mexe na conta, nem fica gravado.
	if err := call(t, phone.lc, "hub.hello", map[string]any{"instance": a, "machine": map[string]any{"id": "maq-tel-0001", "name": "Tel", "kind": KindMobile, "busy": 7}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if m, _ := st.Machine("maq-tel-0001", a); m.Busy != 0 {
		t.Fatalf("o busy ficou gravado: %+v", m)
	}

	// O telemóvel sai desta instância (foi ver a outra): o pedido continua lá.
	phone.lc.Close()
	time.Sleep(50 * time.Millisecond)
	if err := call(t, other.lc, "machine.list", map[string]bool{"all": true}, &list, nil); err != nil || busyOf(list, "maq-als-0001") != 1 {
		t.Fatalf("depois de o telemóvel sair: %+v, %v", list, err)
	}

	// Os pedidos acabam: quem acompanha as máquinas fica a saber.
	close(be.step)
	waitBusy(0, 0)
	<-done
	<-doneHub
}

// Uma conversa anterior às máquinas conta para a única máquina da instância;
// com mais do que uma, não se sabe de qual é e não conta para nenhuma.
func TestMachineBusyOldSession(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	h := New(Config{PSK: testPSK, Store: st, Backend: be})
	const inst = "instancia-a-0001"
	old := dialHub(t, h, inst) // um agent que não se apresenta como máquina
	als := dialMachine(t, h, inst, Machine{ID: "maq-als-0001", Name: "ALS", Share: ShareWrite}, true)
	var p Project
	if err := call(t, old, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	_, done := sendVia(t, old, map[string]any{"project": p.ID, "prompt": "olá", "detach": true})
	busy := func() []Machine {
		t.Helper()
		var list []Machine
		if err := call(t, als.lc, "machine.list", nil, &list, nil); err != nil {
			t.Fatal(err)
		}
		return list
	}
	if list := busy(); busyOf(list, "maq-als-0001") != 1 {
		t.Fatalf("com uma só máquina: %+v", list)
	}
	dialMachine(t, h, inst, Machine{ID: "maq-ws-00001", Name: "WS"}, true)
	if list := busy(); busyOf(list, "maq-als-0001") != 0 || busyOf(list, "maq-ws-00001") != 0 {
		t.Fatalf("com duas máquinas: %+v", list)
	}
	close(be.step)
	<-done
}

// A máquina de um pedido é a da conversa; só uma conversa sem máquina fica com
// a de quem pede (um pedido feito noutra máquina não a muda de sítio).
func TestHomeOf(t *testing.T) {
	if got := homeOf(nil, "maq-b"); got != "maq-b" {
		t.Fatalf("conversa nova = %q", got)
	}
	if got := homeOf(&Session{}, "maq-b"); got != "maq-b" {
		t.Fatalf("conversa sem máquina = %q", got)
	}
	if got := homeOf(&Session{Machine: "maq-a"}, "maq-b"); got != "maq-a" {
		t.Fatalf("conversa da máquina A pedida na B = %q", got)
	}
	if got := homeOf(&Session{Machine: MachineHub}, ""); got != MachineHub {
		t.Fatalf("conversa do hub = %q", got)
	}
}
