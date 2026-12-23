package hub

import (
	"context"
	"strings"
	"testing"
	"time"
)

const remoteInst = "instancia-a-0001"

// remoteDesk é um hub com um telemóvel e uma conversa da máquina «WS».
func remoteDesk(t *testing.T) (*Hub, *desk, *Store, Session) {
	t.Helper()
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := New(Config{PSK: testPSK, Store: st, Backend: fakeCLI(t)})
	t.Cleanup(h.StopRemote)
	phone := dialMachine(t, h, remoteInst, Machine{ID: "maq-tel-0001", Name: "Tel", Kind: KindMobile}, false)
	var p Project
	if err := call(t, phone.lc, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	s, err := st.AddSession(NewSessionID(), p.ID, "conversa")
	if err != nil {
		t.Fatal(err)
	}
	return h, phone, st, s
}

func dialWS(t *testing.T, h *Hub) *desk {
	return dialMachine(t, h, remoteInst, Machine{ID: "maq-ws-00001", Name: "WS", Share: ShareWrite}, true)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

func liveNames(h *Hub, id string) string {
	if lv := h.liveOf(id, remoteInst); lv != nil {
		return lv.names
	}
	return "-"
}

var viaWS = map[string]any{"enabled": true, "machine": "maq-ws-00001", "machine_write": true}

func remoteOn(t *testing.T, d *desk, id string, req map[string]any) {
	t.Helper()
	ask := map[string]any{"session": id}
	for k, v := range req {
		ask[k] = v
	}
	if err := call(t, d.lc, "remote.set", ask, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// Ligado no telemóvel, o processo vivo tem as ferramentas da máquina da conversa.
func TestRemoteFromPhoneUsesMachineTools(t *testing.T) {
	h, phone, st, s := remoteDesk(t)
	ws := dialWS(t, h)
	remoteOn(t, phone, s.ID, viaWS)
	lv := h.liveOf(s.ID, remoteInst)
	if !strings.Contains(lv.names, "read_file") || !strings.Contains(lv.names, "write_file") {
		t.Fatalf("ferramentas = %q", lv.names)
	}
	if text, isErr := lv.tools.invoke(context.Background(), "read_file", nil); isErr || text != "WS:read_file:escrita-WS" {
		t.Fatalf("ferramenta = %q, %v", text, isErr)
	}
	if x, _ := st.Session(s.ID); x.Remote == nil || x.Remote.Machine != "maq-ws-00001" || !x.Remote.MachineWrite {
		t.Fatalf("índice = %+v", x.Remote)
	}

	// A máquina já não tem o bilhete: pede-se outro e a chamada repete-se.
	refused := false
	ws.mu.Lock()
	ws.invoke = func(c ToolCall) ToolResult {
		if !refused {
			refused = true
			return ToolResult{Text: toolEnded, IsError: true}
		}
		return ToolResult{Text: "ok " + c.Scope}
	}
	ws.mu.Unlock()
	if text, isErr := lv.tools.invoke(context.Background(), "read_file", nil); isErr || text != "ok escrita-WS" || len(ws.granted()) != 2 {
		t.Fatalf("com o bilhete acabado = %q, %v, bilhetes %d", text, isErr, len(ws.granted()))
	}

	// A máquina cai e volta: o mesmo processo passa a usar a ligação nova.
	ws.lc.Close()
	waitMachines(t, phone.lc, false, "Tel+* WS")
	dialWS(t, h)
	eventually(t, "as ferramentas não passaram para a ligação nova", func() bool {
		cur, _ := lv.tools.target()
		return cur != nil && !linkDown(cur)
	})
	if h.liveOf(s.ID, remoteInst) != lv {
		t.Fatal("o processo foi relançado sem precisar")
	}

	// Uma máquina que não é da instância é recusada.
	if err := call(t, phone.lc, "remote.set", map[string]any{"session": s.ID, "enabled": true, "machine": "maq-nao-existe"}, nil, nil); err == nil {
		t.Fatal("aceitou uma máquina desconhecida")
	}
}

// Com a máquina desligada o processo arranca sem ferramentas, e é relançado
// quando ela volta; quem vigiava continua a vigiar, sem ver um «desligado».
func TestRemoteGetsToolsWhenMachineReturns(t *testing.T) {
	h, phone, _, s := remoteDesk(t)
	ws := dialWS(t, h)
	ws.lc.Close()
	waitMachines(t, phone.lc, false, "Tel+* WS")
	remoteOn(t, phone, s.ID, viaWS)
	lv := h.liveOf(s.ID, remoteInst)
	if lv.names != "" || !strings.Contains(lv.tools.away, "offline right now") {
		t.Fatalf("ferramentas %q, aviso %q", lv.names, lv.tools.away)
	}
	var seen events
	go func() { call(t, phone.lc, "remote.watch", map[string]string{"session": s.ID}, nil, seen.add) }()
	seen.wait(t, `"state":"on"`)

	// Com um turno a correr, espera que ele acabe.
	defer func(d time.Duration) { idleLook = d }(idleLook)
	idleLook = 10 * time.Millisecond
	lv.mu.Lock()
	lv.busy = true
	lv.mu.Unlock()
	ws = dialWS(t, h)
	eventually(t, "não pediu o bilhete", func() bool { return len(ws.granted()) > 0 })
	time.Sleep(100 * time.Millisecond)
	if h.liveOf(s.ID, remoteInst) != lv {
		t.Fatal("relançou o processo a meio de um turno")
	}
	lv.mu.Lock()
	lv.busy = false
	lv.mu.Unlock()
	eventually(t, "o processo não ficou com as ferramentas", func() bool { return strings.Contains(liveNames(h, s.ID), "write_file") })

	var res TurnResult
	if err := call(t, phone.lc, "chat.send", ChatRequest{Project: s.Project, Session: s.ID, Prompt: "olá"}, &res, nil); err != nil || res.Text != "eco: olá" {
		t.Fatalf("depois de relançado: %+v, %v", res, err)
	}
	inject := InjectRequest{Session: s.ID, Prompt: "telemóvel: do bolso"}
	call(t, phone.lc, "chat.inject", inject, nil, nil)
	seen.wait(t, "eco: do bolso")
	if seen.has(`"state":"off"`) {
		t.Fatal("quem vigiava viu o controlo remoto desligar-se")
	}
}

// O hub reinicia: as ferramentas voltam com a máquina, sem ninguém as pedir.
func TestRemoteFromPhoneSurvivesRestart(t *testing.T) {
	h, phone, _, s := remoteDesk(t)
	ws := dialWS(t, h)
	remoteOn(t, phone, s.ID, viaWS)
	h.StopRemote()
	ws.lc.Close()
	waitMachines(t, phone.lc, false, "Tel+* WS")
	h.ResumeRemote()
	eventually(t, "não religou", func() bool { return liveNames(h, s.ID) == "" })
	dialWS(t, h)
	eventually(t, "as ferramentas não voltaram", func() bool { return strings.Contains(liveNames(h, s.ID), "write_file") })
}

// Uma conversa que já estava em controlo remoto sem ferramentas (ligada por uma
// app anterior) ganha-as no pedido seguinte feito a partir da máquina.
func TestRemoteWithoutToolsHealsOnNextRequest(t *testing.T) {
	h, phone, _, s := remoteDesk(t)
	dialWS(t, h)
	remoteOn(t, phone, s.ID, map[string]any{"enabled": true})
	if n := liveNames(h, s.ID); n != "" {
		t.Fatalf("ferramentas = %q", n)
	}
	var res TurnResult
	req := map[string]any{"project": s.Project, "session": s.ID, "prompt": "olá", "machine": "maq-ws-00001", "machine_write": true}
	if err := call(t, phone.lc, "chat.send", req, &res, nil); err != nil || res.Text != "eco: olá" {
		t.Fatalf("%+v, %v", res, err)
	}
	if n := liveNames(h, s.ID); !strings.Contains(n, "write_file") {
		t.Fatalf("ferramentas = %q", n)
	}
}
