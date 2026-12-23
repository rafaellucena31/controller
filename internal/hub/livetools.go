package hub

// As ferramentas de um processo vivo (controlo remoto) ligado a partir de outro
// dispositivo. A app móvel não tem ferramentas suas: diz de que máquina são
// ("machine", como no chat.send) e o hub pede-lhe um bilhete.
//
//	app móvel ── remote.set {machine: WS} ──► hub ── machine.grant ──► COMPILOT da WS
//	                                           └─► processo vivo, com as ferramentas da WS
//
// O Claude só conhece as ferramentas com que arranca. Se a máquina estava
// desligada, o processo arranca sem elas e é relançado quando ela volta (o link
// do claude.ai é o mesmo).

import (
	"context"
	"strings"
	"sync"
	"time"

	"app/internal/link"
)

// lockLive reserva uma conversa para lhe ligar, desligar ou relançar o processo
// vivo. Devolve como a largar.
func (h *Hub) lockLive(session string) func() {
	mu, _ := h.liveLocks.LoadOrStore(session, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// liveTools dá a ligação e o bilhete das ferramentas de um processo vivo: os de
// quem o liga ou, com conf.Machine, os dessa máquina. Se ela não estiver ao
// alcance, a ligação é nil e away explica-o ao modelo.
func (h *Hub) liveTools(ctx context.Context, lc *link.Conn, scope string, p Project, session string, conf RemoteConf) (tl *link.Conn, ticket, away string) {
	if conf.Machine == "" {
		return lc, scope, ""
	}
	m, ok := h.cfg.Store.Machine(conf.Machine, p.Instance)
	if !ok {
		return nil, "", ""
	}
	req := ChatRequest{Session: session, via: &viaMachine{m: m, write: conf.MachineWrite}}
	tl = h.toolsLink(ctx, nil, p.Instance, p.ID, &req)
	return tl, req.Scope, req.via.away()
}

// renewTools pede outro bilhete à máquina da conversa (ver mcpSession.renew).
func (lv *liveSession) renewTools(ctx context.Context) (*link.Conn, string, bool) {
	lv.mu.Lock()
	conf := lv.conf
	lv.mu.Unlock()
	if conf.Machine == "" {
		return nil, "", false
	}
	lc, scope, _ := lv.h.liveTools(ctx, nil, "", lv.project, lv.id, conf)
	return lc, scope, lc != nil
}

// launchLive lança o processo vivo de uma conversa no lugar de old (que pode ser
// nil) e grava-o no índice. Quem vigiava o antigo passa para o novo. Chama-se
// com lockLive.
func (h *Hub) launchLive(old *liveSession, lc *link.Conn, scope, away string, p Project, s Session, conf RemoteConf) (*liveSession, error) {
	if old != nil {
		moved := make(chan struct{})
		defer close(moved)
		old.mu.Lock()
		old.moved = moved
		old.mu.Unlock()
		h.dropLive(old)
		old.shutdown()
	}
	lv, err := h.startLive(lc, scope, away, p, s.ID, s.Title, conf)
	if err != nil {
		h.cfg.Log.Printf("controlo remoto falhou: projeto=%s sessão=%s: %v", p.Name, s.ID, err)
		return nil, err
	}
	lv.mu.Lock()
	saved := lv.conf
	lv.mu.Unlock()
	if err := h.cfg.Store.SetRemote(s.ID, &saved); err != nil {
		h.cfg.Log.Printf("gravar índice: %v", err)
	}
	h.cfg.Log.Printf("controlo remoto ligado: projeto=%s sessão=%s ferramentas=%d %s (a conversa fica aberta no claude.ai desta conta)", p.Name, s.ID, lv.toolCount(), saved.URL)
	return lv, nil
}

// idleLook é de quanto em quanto tempo se vê se um processo vivo acabou o turno.
var idleLook = time.Second

// refreshLive dá a um processo vivo as ferramentas da máquina dele, que acabou
// de se ligar. Se não são as mesmas com que ele arrancou, relança-o, depois de
// acabar o turno em curso.
func (h *Hub) refreshLive(inst, session, machine string) {
	for {
		lv, lc := h.refreshLiveOnce(inst, session, machine)
		if lv == nil {
			return
		}
		for lv.isBusy() {
			select {
			case <-lv.done:
				return
			case <-lc.Done():
				return // quando voltar, há outro refreshLive
			case <-time.After(idleLook):
			}
		}
	}
}

// refreshLiveOnce faz uma tentativa. Devolve o processo e a ligação à máquina se
// for preciso esperar pelo fim do turno.
func (h *Hub) refreshLiveOnce(inst, session, machine string) (*liveSession, *link.Conn) {
	defer h.lockLive(session)()
	lv := h.liveOf(session, inst)
	s, ok := h.cfg.Store.Session(session)
	if lv == nil || !ok {
		return nil, nil
	}
	lv.mu.Lock()
	conf := lv.conf
	lv.mu.Unlock()
	if conf.Machine != machine {
		return nil, nil // entretanto outro COMPILOT ficou com ela
	}
	lc, scope, _ := h.liveTools(context.Background(), nil, "", lv.project, session, conf)
	_, names := agentTools(context.Background(), lc, scope, h.canCopy(modes[conf.Mode]))
	if len(names) == 0 {
		return nil, nil
	}
	if lv.names != "" {
		lv.tools.retarget(lc, scope)
	}
	if strings.Join(names, ",") == lv.names {
		return nil, nil
	}
	if lv.isBusy() {
		return lv, lc
	}
	h.launchLive(lv, lc, scope, "", lv.project, s, conf)
	return nil, nil
}

// healLive serve um pedido feito «a partir de» uma máquina numa conversa cujo
// processo vivo arrancou sem ferramentas nenhumas (foi ligado por uma app
// anterior, ou com a máquina desligada): relança-o com as dela. Devolve o
// processo que fica com o pedido.
func (h *Hub) healLive(ctx context.Context, inst string, lv *liveSession, req ChatRequest) *liveSession {
	if req.via == nil || req.by != "" || lv.names != "" {
		return lv
	}
	defer h.lockLive(lv.id)()
	cur := h.liveOf(lv.id, inst)
	s, ok := h.cfg.Store.Session(lv.id)
	if cur == nil || !ok || cur.names != "" || cur.isBusy() {
		return orLive(cur, lv)
	}
	cur.mu.Lock()
	conf := cur.conf
	cur.mu.Unlock()
	conf.Machine, conf.MachineWrite = req.via.m.ID, req.via.write
	lc, scope, _ := h.liveTools(ctx, nil, "", cur.project, cur.id, conf)
	if _, names := agentTools(ctx, lc, scope, h.canCopy(modes[conf.Mode])); len(names) == 0 {
		return cur
	}
	next, err := h.launchLive(cur, lc, scope, "", cur.project, s, conf)
	if err != nil {
		return cur // já terminou: o pedido diz que o processo acabou
	}
	return next
}

func orLive(a, b *liveSession) *liveSession {
	if a != nil {
		return a
	}
	return b
}
