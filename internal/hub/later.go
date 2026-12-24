package hub

// O controlo remoto pedido com a conversa a meio de um pedido. O pedido corre
// num processo que acaba com ele, e o controlo remoto precisa de outro, que
// fica: ligá-lo já cortava o pedido. O hub guarda a intenção e liga-o assim que
// o pedido acabar, mesmo que quem o pediu já se tenha desligado.
//
//	app móvel ── remote.set {when_done} ──► hub: há um pedido a correr, fica à espera
//	                          fim do pedido ──► remoteNow ──► processo vivo
//
// Só para quem não empresta ferramentas suas (a app móvel): o bilhete da
// máquina é pedido na altura. Um COMPILOT continua a ter de esperar.

import (
	"context"
	"errors"
)

// laterRemote é um controlo remoto à espera do fim do pedido em curso.
type laterRemote struct {
	inst string
	conf RemoteConf
	err  string // tentou-se e não ligou: fica à vista até ao pedido seguinte
}

// RemoteLater diz, em session.list, que o controlo remoto se liga quando o
// pedido acabar ou, com Error, porque é que não se ligou.
type RemoteLater struct {
	Error string `json:"error,omitempty"`
}

// laterDue devolve o controlo remoto que se pode ligar já, ou nil.
func (h *Hub) laterDue(session string) *laterRemote {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.later[session]
	if _, busy := h.running[session]; busy || l == nil || l.err != "" {
		return nil
	}
	return l
}

// laterInfo é o que session.list diz do que está à espera. Chama-se com h.mu.
func (h *Hub) laterInfo(session string) *RemoteLater {
	if l := h.later[session]; l != nil {
		return &RemoteLater{Error: l.err}
	}
	return nil
}

// freshSession é a conversa nova cujo primeiro pedido ainda corre: só entra no
// índice quando ele acabar.
func (h *Hub) freshSession(id, inst string) (Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.running[id].run
	if r == nil || !r.keep || r.instance != inst {
		return Session{}, false
	}
	return Session{ID: id, Project: r.project, Engine: r.engine}, true
}

// remoteNow liga o controlo remoto que esperava pelo fim do pedido. Chama-se
// quando ele acaba e antes de cada pedido novo, que assim vai já para o processo
// vivo em vez de lhe disputar a conversa. Sem nada à espera não faz nada.
func (h *Hub) remoteNow(session string) {
	h.mu.Lock()
	some := h.later[session] != nil
	h.mu.Unlock()
	if !some {
		return
	}
	// Se já se está a ligar, a conversa parece ocupada: espera-se aqui por isso.
	defer h.lockLive(session)()
	l := h.laterDue(session)
	if l == nil {
		return
	}
	err := errors.New("sessão desconhecida")
	if s, ok := h.cfg.Store.Session(session); ok {
		if p, ok := h.cfg.Store.Project(s.Project, l.inst); ok {
			lc, scope, away := h.liveTools(context.Background(), nil, "", p, session, l.conf)
			_, err = h.launchLive(nil, lc, scope, away, p, s, l.conf)
		}
	}
	if errors.Is(err, errLiveBusy) {
		return // outro pedido entrou primeiro: tenta-se no fim dele
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		l.err = err.Error()
		return
	}
	delete(h.later, session)
}
