package hub

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"app/internal/memory"
)

// «Processar conversas anteriores»: lê o passado de cada conversa (o que já lá
// estava quando a memória automática foi ligada, até à linha de base). Corre
// em segundo plano, uma conversa de cada vez, só com o hub sem pedidos a
// correr. As propostas seguem a opção de aprovação automática e a leitura
// não conta no limite diário (o utilizador confirmou a estimativa). O progresso fica nos cursores
// (SessionState.Past): parar e voltar a começar continua onde ficou.

// backfillPoll é de quanto em quanto tempo espera pela vez (hub ocupado ou
// outra leitura em curso).
var backfillPoll = 15 * time.Second

// pastItem é o passado de uma conversa por ler.
type pastItem struct {
	Project Project
	Session Session
	From    int // até onde já foi lido (State.Past)
	End     int // a linha de base
	Bytes   int
	Chunks  int
	Engine  string
}

// BackfillEstimate é a resposta de memory.backfill.estimate.
type BackfillEstimate struct {
	Conversations int      `json:"conversations"`
	KB            int      `json:"kb"`
	Chunks        int      `json:"chunks"` // execuções (bocados de 60 KB)
	Engines       []string `json:"engines"`
	// Models diz com que modelo e esforço cada motor lê (ex.: "claude sonnet low").
	Models []string `json:"models"`
}

// BackfillStatus é a resposta de memory.backfill.status.
type BackfillStatus struct {
	Instance      string    `json:"instance,omitempty"`
	Running       bool      `json:"running"`
	Waiting       bool      `json:"waiting,omitempty"` // à espera da vez (o hub está a ser usado)
	Conversations int       `json:"conversations"`
	Done          int       `json:"done"` // conversas acabadas
	Chunks        int       `json:"chunks"`
	ChunksDone    int       `json:"chunks_done"`
	Current       string    `json:"current,omitempty"` // título da conversa em curso
	Started       time.Time `json:"started,omitzero"`
	Finished      time.Time `json:"finished,omitzero"`
	Stopped       bool      `json:"stopped,omitempty"`
	Error         string    `json:"error,omitempty"`
}

type backfill struct {
	mu     sync.Mutex
	status BackfillStatus
	cancel context.CancelFunc
	done   chan struct{}
}

func (b *backfill) update(f func(s *BackfillStatus)) {
	b.mu.Lock()
	f(&b.status)
	b.mu.Unlock()
}

func (b *backfill) get() BackfillStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

// pastRange é o passado por ler de uma conversa: de Past até à linha de base.
// Uma conversa reescrita antes da linha de base não tem passado aqui: a
// extração automática relê-a (reread). Um passado reescrito recomeça do zero.
func pastRange(st memory.SessionState, msgs []Message) (from, end int, ok bool) {
	b := st.Baseline
	if b == nil || b.Messages == 0 || b.Messages > len(msgs) || cursorAt(msgs, b.Messages).Hash != b.Hash {
		return 0, 0, false
	}
	from = st.Past.Messages
	if from > b.Messages || cursorAt(msgs, from).Hash != st.Past.Hash {
		from = 0
	}
	return from, b.Messages, from < b.Messages
}

// pastItems lista o passado por ler das conversas da instância.
func (h *Hub) pastItems(inst string, c memory.ExtractConfig) ([]pastItem, error) {
	var out []pastItem
	for _, p := range h.cfg.Store.Projects(inst) {
		for _, s := range h.cfg.Store.Sessions(p.ID) {
			st, ok, err := h.cfg.Memory.SessionState(inst, s.ID)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			msgs, err := h.conversationText(s, p)
			if err != nil {
				continue
			}
			from, end, ok := pastRange(st, msgs)
			if !ok {
				continue
			}
			it := pastItem{Project: p, Session: s, From: from, End: end}
			for i := from; i < end; {
				to := min(chunkEnd(msgs, i), end)
				for _, m := range msgs[i:to] {
					it.Bytes += len(m.Text)
				}
				it.Chunks++
				i = to
			}
			if it.Engine, err = h.pickEngine(c, s.Engine); err != nil {
				return nil, err
			}
			out = append(out, it)
		}
	}
	// As mais antigas primeiro: o passado lê-se pela ordem em que aconteceu.
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Session, out[j].Session
		if !a.Created.Equal(b.Created) {
			return a.Created.Before(b.Created)
		}
		return a.ID < b.ID
	})
	return out, nil
}

func (h *Hub) backfillCheck(inst string) (memory.ExtractConfig, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return memory.ExtractConfig{}, err
	}
	if !h.cfg.MemoryExtract {
		return memory.ExtractConfig{}, errNoExtract
	}
	c, err := h.cfg.Memory.ExtractConfig(inst)
	if err != nil {
		return c, err
	}
	if !c.Enabled {
		return c, errors.New("liga primeiro a memória automática nas Definições")
	}
	return c, nil
}

func (h *Hub) memBackfillEstimate(inst string, _ []byte) ([]byte, error) {
	c, err := h.backfillCheck(inst)
	if err != nil {
		return nil, err
	}
	items, err := h.pastItems(inst, c)
	if err != nil {
		return nil, err
	}
	est := BackfillEstimate{Conversations: len(items), Engines: []string{}}
	bytes := 0
	for _, it := range items {
		bytes += it.Bytes
		est.Chunks += it.Chunks
		if !contains(est.Engines, it.Engine) {
			est.Engines = append(est.Engines, it.Engine)
		}
	}
	est.KB = (bytes + 1023) / 1024
	sort.Strings(est.Engines)
	est.Models = []string{}
	for _, e := range est.Engines {
		r := askReq{Engine: e}
		if p := c.ForPast(); e == EngineCodex {
			r.Model, r.Effort = p.CodexModel, p.CodexEffort
		} else {
			r.Model, r.Effort = p.ClaudeModel, p.ClaudeEffort
		}
		est.Models = append(est.Models, strings.TrimSpace(e+" "+r.Model+" "+r.Effort))
	}
	return reply(est)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (h *Hub) memBackfillStart(inst string, _ []byte) ([]byte, error) {
	c, err := h.backfillCheck(inst)
	if err != nil {
		return nil, err
	}
	x := h.extract
	x.mu.Lock()
	if x.back != nil && x.back.get().Running {
		x.mu.Unlock()
		return nil, errors.New("já está a processar conversas anteriores: espera que acabe ou pára-o")
	}
	if x.run == nil {
		x.run = h.readChunk
	}
	items, err := h.pastItems(inst, c)
	if err != nil {
		x.mu.Unlock()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &backfill{cancel: cancel, done: make(chan struct{})}
	b.status = BackfillStatus{Instance: inst, Running: true, Conversations: len(items), Started: x.now()}
	for _, it := range items {
		b.status.Chunks += it.Chunks
	}
	x.back = b
	x.mu.Unlock()
	h.cfg.Log.Printf("memória: a processar conversas anteriores da instância %s (%d conversa(s), %d bocado(s))", shortInstance(inst), len(items), b.status.Chunks)
	go h.runBackfill(ctx, b, inst, items)
	return reply(b.get())
}

func (h *Hub) memBackfillStatus(inst string, _ []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	h.extract.mu.Lock()
	b := h.extract.back
	h.extract.mu.Unlock()
	if b == nil {
		return reply(BackfillStatus{})
	}
	s := b.get()
	if s.Instance != inst {
		// O de outra instância não se mostra: só se diz que está ocupado.
		return reply(BackfillStatus{Running: s.Running, Error: map[bool]string{true: "outra instância está a processar as suas conversas anteriores"}[s.Running]})
	}
	return reply(s)
}

func (h *Hub) memBackfillStop(inst string, _ []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	h.extract.mu.Lock()
	b := h.extract.back
	h.extract.mu.Unlock()
	if b == nil || b.get().Instance != inst {
		return reply(BackfillStatus{})
	}
	b.cancel()
	<-b.done
	return reply(b.get())
}

// runBackfill lê o passado conversa a conversa, bocado a bocado.
func (h *Hub) runBackfill(ctx context.Context, b *backfill, inst string, items []pastItem) {
	defer close(b.done)
	finish := func(err error) {
		b.update(func(s *BackfillStatus) {
			s.Running, s.Waiting, s.Current, s.Finished = false, false, "", h.extract.now()
			if ctx.Err() != nil {
				s.Stopped = true
			} else if err != nil {
				s.Error = err.Error()
			}
		})
		st := b.get()
		h.cfg.Log.Printf("memória: conversas anteriores: %d de %d bocado(s) lidos%s", st.ChunksDone, st.Chunks, map[bool]string{true: " (parado)"}[st.Stopped]+map[bool]string{true: ": " + st.Error}[st.Error != ""])
	}
	for _, it := range items {
		b.update(func(s *BackfillStatus) { s.Current = it.Session.Title })
		if err := h.backfillOne(ctx, b, inst, it); err != nil {
			finish(err)
			return
		}
		b.update(func(s *BackfillStatus) { s.Done++ })
	}
	finish(nil)
}

// backfillOne lê o passado de uma conversa; no fim junta o resumo do passado
// ao da conversa.
func (h *Hub) backfillOne(ctx context.Context, b *backfill, inst string, it pastItem) error {
	x := h.extract
	for {
		// Espera pela vez: hub livre e nenhuma outra leitura em curso.
		for h.hubBusy() || !x.tryLock() {
			b.update(func(s *BackfillStatus) { s.Waiting = true })
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backfillPoll):
			}
		}
		b.update(func(s *BackfillStatus) { s.Waiting = false })
		if ctx.Err() != nil {
			x.unlock()
			return ctx.Err()
		}
		done, err := h.backfillChunk(ctx, inst, it)
		x.unlock()
		if ctx.Err() != nil {
			return ctx.Err() // parado: o bocado em curso ficou gravado, se acabou
		}
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		b.update(func(s *BackfillStatus) { s.ChunksDone++ })
	}
}

// backfillChunk lê o bocado seguinte do passado (done = já não havia nada).
func (h *Hub) backfillChunk(ctx context.Context, inst string, it pastItem) (done bool, err error) {
	st, ok, err := h.cfg.Memory.SessionState(inst, it.Session.ID)
	if err != nil || !ok {
		return true, err
	}
	msgs, err := h.conversationText(it.Session, it.Project)
	if err != nil {
		return true, err
	}
	from, end, ok := pastRange(st, msgs)
	if !ok {
		defer h.lockConversation(inst, it.Session.ID)()
		if !h.sameProject(inst, it.Session.ID, it.Project.ID) {
			return true, nil
		}
		return true, h.mergePastSummary(inst, it.Session.ID)
	}
	if from == 0 && st.Past.Messages != 0 {
		st.PastSummary = "" // o passado foi reescrito: o resumo dele já não serve
	}
	job := extractJob{Inst: inst, Project: it.Project, Session: it.Session, State: st, Msgs: msgs, Past: true,
		From: from, To: min(chunkEnd(msgs, from), end)}
	if err := h.extract.run(ctx, job); err != nil {
		return false, err
	}
	return false, nil
}

// mergePastSummary junta o resumo do passado ao resumo da conversa (o da
// extração automática só conhece o que veio depois da linha de base).
func (h *Hub) mergePastSummary(inst, session string) error {
	st, ok, err := h.cfg.Memory.SessionState(inst, session)
	if err != nil || !ok || st.PastSummary == "" {
		return err
	}
	switch {
	case st.Summary == "":
		st.Summary = st.PastSummary
	case st.Baseline != nil && st.Cursor.Messages > st.Baseline.Messages:
		// Há resumo do que veio depois: fica o passado primeiro.
		half := extractSummary/2 - 16
		st.Summary = clipBytes(st.PastSummary, half) + "\n\nDepois: " + clipBytes(st.Summary, half)
	default:
		st.Summary = st.PastSummary
	}
	st.PastSummary = ""
	return h.cfg.Memory.PutSessionState(inst, st)
}
