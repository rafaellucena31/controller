package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"app/internal/link"
	"app/internal/screen"
)

// O ecrã de uma máquina visto noutro dispositivo da mesma instância (a app do
// tablet): screen.start, screen.frame, screen.input e screen.stop. O hub só
// escolhe a máquina e passa o pedido: quem decide é ela (a opção está nas
// Definições do COMPILOT de lá), e é ela que mostra o aviso e guarda a sessão.
//
//	app ── screen.* {machine, ...} ──► hub ──► agent da máquina
//
// Com --screen o hub mostra também o ecrã da máquina onde corre, sem COMPILOT:
// é a máquina "hub" (MachineHub). Não é de instância nenhuma: basta a password
// do link. Se essa máquina tiver também um COMPILOT que deixa ver o ecrã, os
// dois mostram o mesmo: só fica uma sessão aberta, a que começou por último.
//
// O controller-server dessa máquina, com --screen, oferece também o ecrã dela
// (screen.offer, com a instância e o nome na rede). Está sempre a correr, por
// isso é por ele que os pedidos vão, com o COMPILOT aberto ou fechado:
//
//	app ── screen.* {machine} ──► hub ─┬─► controller-server, se o oferecer
//	                                   └─► agent (COMPILOT), se não
//
// O que se escreve no teclado passa por aqui dentro do pedido: nunca vai
// para o registo.

var (
	errScreenUnknown = errors.New("máquina desconhecida")
	errScreenOffline = errors.New("essa máquina está offline: o COMPILOT dela tem de estar aberto e ligado ao hub")
	errScreenOff     = errors.New("essa máquina não deixa ver o ecrã a partir de outros dispositivos (liga-se nas Definições do COMPILOT dela, em «Esta máquina»)")
	errScreenSelf    = errors.New("é o ecrã deste dispositivo")
	errScreenHub     = errors.New("este hub não mostra o ecrã da máquina dele (liga-se com --screen, na máquina do hub)")
)

// screenWait é o prazo de um pedido à máquina: uma imagem espera pela mudança
// do ecrã (até 2 s, do lado dela) e ainda tem de atravessar a rede.
var screenWait = 20 * time.Second

// deskScreens é a última sessão aberta, sem ser pelo hub, do ecrã da máquina
// onde o hub corre.
type deskScreens struct {
	mu      sync.Mutex
	lc      *link.Conn // quem a tem: o COMPILOT ou o controller-server de lá
	session string
}

func shortHost(host string) string {
	s, _, _ := strings.Cut(strings.TrimSpace(host), ".")
	return strings.ToLower(s)
}

// screenKey é a chave de um ecrã oferecido: a instância e o nome na rede.
func screenKey(inst, host string) machineKey { return machineKey{inst, shortHost(host)} }

// screenOffer: esta ligação (um controller-server) mostra o ecrã da máquina
// com este nome, aos dispositivos da instância em que se apresentou.
func (h *Hub) screenOffer(lc *link.Conn, pr *peer, data []byte) ([]byte, error) {
	var req struct {
		Host string `json:"host"`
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
	k := screenKey(inst, req.Host)
	if k.id == "" || len(k.id) > 64 {
		return nil, errors.New("nome de máquina inválido")
	}
	if old, ok := h.screens.keyOf(lc); ok && old != k {
		return nil, errors.New("esta ligação já ofereceu o ecrã de outra máquina")
	}
	h.screens.add(k, lc)
	h.machines.bump()
	h.cfg.Log.Printf("ecrã: o controller-server de «%s» oferece o ecrã (instância %s)", k.id, shortInstance(inst))
	return []byte("{}"), nil
}

// screenGone: a ligação fechou.
func (h *Hub) screenGone(lc *link.Conn) {
	if k, ok := h.screens.keyOf(lc); ok {
		h.screens.remove(k, lc)
		h.machines.bump()
	}
}

// sameHost diz se host é o nome desta máquina (sem o domínio, e sem olhar a
// maiúsculas).
func sameHost(host string) bool {
	hn, err := os.Hostname()
	return err == nil && shortHost(host) != "" && shortHost(host) == shortHost(hn)
}

// hubScreen responde a um pedido screen.* sobre a máquina do hub.
func (h *Hub) hubScreen(ctx context.Context, method string, data []byte) ([]byte, error) {
	if h.cfg.Screen == nil {
		return nil, errScreenHub
	}
	res, err := h.cfg.Screen.Call(ctx, method, data)
	if method != "screen.start" || err != nil {
		return res, err
	}
	// O COMPILOT (ou o controller-server) desta máquina estava a mostrar o mesmo ecrã: essa sessão acaba.
	h.desk.mu.Lock()
	lc, session := h.desk.lc, h.desk.session
	h.desk.lc, h.desk.session = nil, ""
	h.desk.mu.Unlock()
	if session != "" && !linkDown(lc) {
		stop, _ := json.Marshal(map[string]string{"session": session})
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), screenWait)
			defer cancel()
			lc.Call(ctx, "screen.stop", stop, nil)
		}()
	}
	return res, nil
}

// deskStarted: a ligação lc começou a mostrar o ecrã da máquina m. Se for a
// máquina do hub, a sessão que o hub tivesse aberta acaba.
func (h *Hub) deskStarted(m Machine, lc *link.Conn, res []byte) {
	if h.cfg.Screen == nil || !sameHost(m.Host) {
		return
	}
	var s struct {
		Session string `json:"session"`
	}
	json.Unmarshal(res, &s)
	h.desk.mu.Lock()
	h.desk.lc, h.desk.session = lc, s.Session
	h.desk.mu.Unlock()
	h.cfg.Screen.End("", screen.ErrOther)
}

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
	me, _ := pr.Machine()
	if req.Machine == MachineHub {
		out, err := h.screenRequest(data, me, inst)
		if err != nil {
			return nil, err
		}
		return h.hubScreen(ctx, method, out)
	}
	if !said {
		return nil, errors.New("falta apresentar-se (hub.hello)")
	}
	// Uma máquina de outra instância responde como se não existisse.
	m, ok := h.cfg.Store.Machine(req.Machine, inst)
	if !ok || m.Kind != KindDesktop {
		return nil, errScreenUnknown
	}
	if me == m.ID {
		return nil, errScreenSelf
	}
	lc := h.screens.link(screenKey(inst, m.Host))
	if lc == nil { // sem controller-server a mostrá-lo: é o COMPILOT de lá
		if !m.Screen {
			return nil, errScreenOff
		}
		if lc = h.machines.link(machineKey{inst, m.ID}); lc == nil {
			return nil, errScreenOffline
		}
	}
	out, err := h.screenRequest(data, me, inst)
	if err != nil {
		return nil, err
	}
	viewer := h.viewerName(me, inst)
	ctx, cancel := context.WithTimeout(ctx, screenWait)
	defer cancel()
	res, err := lc.Call(ctx, method, out, nil)
	switch method {
	case "screen.start":
		if err == nil {
			h.deskStarted(m, lc, res)
			h.cfg.Log.Printf("ecrã: «%s» começou a ver o ecrã de «%s» (instância %s)", viewer, m.Name, shortInstance(inst))
		}
	case "screen.stop":
		h.cfg.Log.Printf("ecrã: «%s» deixou de ver o ecrã de «%s»", viewer, m.Name)
	}
	return res, err
}

// viewerName é o nome de quem está a ver.
func (h *Hub) viewerName(me, inst string) string {
	if v, ok := h.cfg.Store.Machine(me, inst); ok && me != "" {
		return v.Name
	}
	return "outro dispositivo"
}

// screenRequest é o pedido que segue para a máquina: como veio, mais o nome de
// quem está a ver.
func (h *Hub) screenRequest(data []byte, me, inst string) ([]byte, error) {
	var fwd map[string]json.RawMessage
	if err := json.Unmarshal(data, &fwd); err != nil {
		return nil, errors.New("pedido mal formado")
	}
	delete(fwd, "machine")
	fwd["viewer"], _ = json.Marshal(h.viewerName(me, inst))
	return json.Marshal(fwd)
}
