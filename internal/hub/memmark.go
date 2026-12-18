package hub

import (
	"fmt"
	"sync"

	"app/internal/memory"
)

type conversationKey struct{ inst, session string }

type conversationLock struct {
	sync.Mutex
	users int // inclui quem espera, protegido por h.mu
}

// lockConversation não segura h.mu enquanto espera nem durante o trabalho.
// O último a sair liberta também a entrada (incluindo os ids provisórios).
func (h *Hub) lockConversation(inst, session string) func() {
	key := conversationKey{inst, session}
	h.mu.Lock()
	l := h.conversations[key]
	if l == nil {
		l = new(conversationLock)
		h.conversations[key] = l
	}
	l.users++
	h.mu.Unlock()
	l.Lock()
	return func() {
		l.Unlock()
		h.mu.Lock()
		l.users--
		if l.users == 0 {
			delete(h.conversations, key)
		}
		h.mu.Unlock()
	}
}

// markConnector só autoriza a entrega de texto depois de gravar as fontes.
func (h *Hub) markConnector(inst, session string, sources []memory.ConnectorSource) error {
	if h.cfg.Memory == nil {
		return errNoMemory
	}
	defer h.lockConversation(inst, session)()
	return h.cfg.Memory.MarkConnector(inst, session, memory.ConnectorMark{Sources: sources})
}

// withConnectorMark mantém a conversa trancada desde a leitura da marca até
// ao fim de fn. A gravação inteira (ou proposta) deve correr dentro de fn.
func (h *Hub) withConnectorMark(inst, session string, fn func(memory.ConnectorMark) error) error {
	if h.cfg.Memory == nil {
		return errNoMemory
	}
	defer h.lockConversation(inst, session)()
	return fn(h.cfg.Memory.ConnectorMark(inst, session))
}

// inheritConnector tira a fotografia ao começar o fork, antes de o modelo
// poder usar as ferramentas. Leituras posteriores da origem não passam.
func (h *Hub) inheritConnector(inst string, origin Session, provisional string) error {
	if h.cfg.Memory == nil || inst == "" {
		return nil
	}
	unlock := h.lockConversation(inst, origin.ID)
	if !h.sameProject(inst, origin.ID, origin.Project) {
		unlock()
		return fmt.Errorf("a conversa de origem foi apagada ou mudou de projeto")
	}
	mark := h.cfg.Memory.ConnectorMark(inst, origin.ID)
	unlock()
	if !mark.Marked() {
		return nil
	}
	defer h.lockConversation(inst, provisional)()
	return h.cfg.Memory.MarkConnector(inst, provisional, mark)
}

// finishFork corre com a memória do turno fechada, antes do índice. O alias
// permite repetir a transferência no arranque se o hub cair a meio.
func (h *Hub) finishFork(inst, provisional, real string) error {
	mem := h.cfg.Memory
	if mem == nil || inst == "" || provisional == real {
		return nil
	}
	if err := mem.AliasSession(inst, provisional, real); err != nil {
		h.cfg.Log.Printf("memória: ligar %s a %s: %v", provisional, real, err)
	}
	mark := mem.ConnectorMark(inst, provisional)
	if !mark.Marked() {
		return nil
	}
	defer h.lockConversation(inst, real)()
	if err := mem.MarkConnector(inst, real, mark); err != nil {
		h.cfg.Log.Printf("memória: fontes do fork %s desconhecidas: %v", real, err)
		if err := mem.MarkConnectorUnknown(inst, real); err != nil {
			return fmt.Errorf("não foi possível proteger a memória do fork %s: %w", real, err)
		}
	}
	return nil
}

func (h *Hub) forgetConnector(inst, session string) {
	if h.cfg.Memory != nil && inst != "" {
		if err := h.cfg.Memory.ForgetConnector(inst, session); err != nil {
			h.cfg.Log.Printf("memória: esquecer as fontes de %s: %v", session, err)
		}
	}
}

func (h *Hub) reconcileConnectorMarks() {
	if h.cfg.Memory == nil {
		return
	}
	live := map[string]map[string]bool{}
	for _, inst := range h.cfg.Store.Instances() {
		key, _ := memory.InstanceKey(inst)
		live[key] = map[string]bool{}
		for _, p := range h.cfg.Store.Projects(inst) {
			for _, s := range h.cfg.Store.Sessions(p.ID) {
				live[key][s.ID] = true
			}
		}
	}
	if err := h.cfg.Memory.ReconcileConnectorMarks(live); err != nil {
		h.cfg.Log.Printf("memória: reconciliar as marcas das conversas: %v", err)
	}
}
