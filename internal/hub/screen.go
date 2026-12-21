package hub

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// O ecrã de uma máquina visto noutro dispositivo da mesma instância (a app do
// tablet): screen.start, screen.frame, screen.input e screen.stop. O hub só
// escolhe a máquina e passa o pedido: quem decide é ela (a opção está nas
// Definições do COMPILOT de lá), e é ela que mostra o aviso e guarda a sessão.
//
//	app ── screen.* {machine, ...} ──► hub ──► agent da máquina
//
// O que se escreve no teclado passa por aqui dentro do pedido: nunca vai
// para o registo.

var (
	errScreenUnknown = errors.New("máquina desconhecida")
	errScreenOffline = errors.New("essa máquina está offline: o COMPILOT dela tem de estar aberto e ligado ao hub")
	errScreenOff     = errors.New("essa máquina não deixa ver o ecrã a partir de outros dispositivos (liga-se nas Definições do COMPILOT dela, em «Esta máquina»)")
	errScreenSelf    = errors.New("é o ecrã deste dispositivo")
)

// screenWait é o prazo de um pedido à máquina: uma imagem espera pela mudança
// do ecrã (até 2 s, do lado dela) e ainda tem de atravessar a rede.
var screenWait = 20 * time.Second

// screenCall passa um pedido screen.* à máquina indicada, se ela for da
// instância de quem pede, estiver ligada e o permitir.
func (h *Hub) screenCall(ctx context.Context, pr *peer, method string, data []byte) ([]byte, error) {
	var req struct {
		Machine string `json:"machine"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	pr.mu.Lock()
	inst, said := pr.instance, pr.said
	pr.mu.Unlock()
	if !said {
		return nil, errors.New("falta apresentar-se (hub.hello)")
	}
	// Uma máquina de outra instância responde como se não existisse.
	m, ok := h.cfg.Store.Machine(req.Machine, inst)
	if !ok || m.Kind != KindDesktop {
		return nil, errScreenUnknown
	}
	me, _ := pr.Machine()
	if me == m.ID {
		return nil, errScreenSelf
	}
	if !m.Screen {
		return nil, errScreenOff
	}
	lc := h.machines.link(machineKey{inst, m.ID})
	if lc == nil {
		return nil, errScreenOffline
	}
	// O pedido segue como veio, mais quem está a ver (para o aviso na máquina).
	var fwd map[string]json.RawMessage
	if err := json.Unmarshal(data, &fwd); err != nil {
		return nil, errors.New("pedido mal formado")
	}
	delete(fwd, "machine")
	viewer := "outro dispositivo"
	if v, ok := h.cfg.Store.Machine(me, inst); ok && me != "" {
		viewer = v.Name
	}
	fwd["viewer"], _ = json.Marshal(viewer)
	out, _ := json.Marshal(fwd)
	ctx, cancel := context.WithTimeout(ctx, screenWait)
	defer cancel()
	res, err := lc.Call(ctx, method, out, nil)
	switch method {
	case "screen.start":
		if err == nil {
			h.cfg.Log.Printf("ecrã: «%s» começou a ver o ecrã de «%s» (instância %s)", viewer, m.Name, shortInstance(inst))
		}
	case "screen.stop":
		h.cfg.Log.Printf("ecrã: «%s» deixou de ver o ecrã de «%s»", viewer, m.Name)
	}
	return res, err
}
