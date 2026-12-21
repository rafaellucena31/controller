package hub

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"app/internal/memory"
)

// Memória automática: de 5 em 5 minutos, o hub escolhe UMA conversa parada
// com mensagens por ler e entrega-a a quem a lê (extractJob). Só corre com o
// hub sem pedidos a correr e dentro do limite diário da instância.

const (
	extractEvery   = 5 * time.Minute  // de quanto em quanto tempo procura
	extractIdle    = 20 * time.Minute // há quanto tempo a conversa tem de estar parada
	extractMinNew  = 2                // mensagens novas, no mínimo
	extractMaxWait = 6 * time.Hour    // espera máxima depois de falhas seguidas
	extractChunk   = 60 << 10         // texto lido de cada vez (cerca de 15 mil tokens)
)

// extractJob é um bocado de uma conversa a ler: as mensagens From a To
// (exclusive). State.Summary é o resumo do que está antes de From.
type extractJob struct {
	Inst    string
	Project Project
	Session Session
	State   memory.SessionState
	Msgs    []Message // a conversa inteira (texto)
	From    int
	To      int
	// Reread: a conversa foi reescrita (o hash do cursor já não bate) e é lida
	// de novo; o que daí sair vai todo para «Por rever».
	Reread bool
	// Past: conversa anterior à extração («Processar conversas anteriores»):
	// também vai tudo para «Por rever», e o cursor é State.Past.
	Past bool
}

// prior é o resumo do que está antes deste bocado.
func (j extractJob) prior() string {
	if j.Past {
		return j.State.PastSummary
	}
	return j.State.Summary
}

// extractor é o ciclo da memória automática.
type extractor struct {
	mu      sync.Mutex
	running bool // há uma leitura em curso (só uma de cada vez)
	now     func() time.Time
	// run lê um bocado da conversa e grava o resultado: notas, propostas e o
	// estado (resumo e cursor em To).
	run func(ctx context.Context, job extractJob) error
	// back é «Processar conversas anteriores» (nil = nunca correu).
	back *backfill
}

// tryLock toma a vez de ler (o ciclo e o botão partilham-na, um bocado de
// cada vez); false se outra leitura está em curso.
func (x *extractor) tryLock() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.running {
		return false
	}
	x.running = true
	return true
}

func (x *extractor) unlock() {
	x.mu.Lock()
	x.running = false
	x.mu.Unlock()
}

// Instances devolve as instâncias que têm projetos.
func (s *Store) Instances() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	seen := map[string]bool{}
	var out []string
	for _, p := range s.data.Projects {
		if p.Instance != "" && !seen[p.Instance] {
			seen[p.Instance] = true
			out = append(out, p.Instance)
		}
	}
	sort.Strings(out)
	return out
}

// hubBusy diz se o hub tem algum pedido a correr (turnos ou processos vivos).
// O estado de cada processo vivo é perguntado sem h.mu (cada um tem o seu).
func (h *Hub) hubBusy() bool {
	h.mu.Lock()
	busy := len(h.running) > 0
	lives := make([]*liveSession, 0, len(h.live))
	for _, lv := range h.live {
		lives = append(lives, lv)
	}
	h.mu.Unlock()
	if busy {
		return true
	}
	for _, lv := range lives {
		if lv.isBusy() {
			return true
		}
	}
	return false
}

// sessionBusy diz se esta conversa tem um pedido a correr.
func (h *Hub) sessionBusy(id string) bool {
	h.mu.Lock()
	_, busy := h.running[id]
	lv := h.live[id]
	h.mu.Unlock()
	return busy || (lv != nil && lv.isBusy())
}

// lastActivity é a última vez que a conversa mexeu: no índice ou no ficheiro
// do Claude Code (um processo vivo escreve nele antes de o índice saber).
func lastActivity(s Session, p Project) time.Time {
	t := s.Updated
	if s.Engine != EngineCodex {
		if home, err := os.UserHomeDir(); err == nil {
			if fi, err := os.Stat(filepath.Join(home, ".claude", "projects", encodeDir(p.Dir), s.ID+".jsonl")); err == nil && fi.ModTime().After(t) {
				t = fi.ModTime()
			}
		}
	}
	return t
}

// pickJob escolhe a conversa a ler agora (ok = false se nenhuma). Entre as
// que podem, escolhe a que está parada há mais tempo.
func (h *Hub) pickJob(now time.Time) (extractJob, bool) {
	if h.cfg.Memory == nil || !h.cfg.MemoryExtract || h.hubBusy() {
		return extractJob{}, false
	}
	var best extractJob
	var bestAt time.Time
	found := false
	for _, inst := range h.cfg.Store.Instances() {
		c, err := h.cfg.Memory.ExtractConfig(inst)
		if err != nil || !c.Enabled {
			continue
		}
		if !h.underDailyLimit(inst) {
			continue
		}
		for _, p := range h.cfg.Store.Projects(inst) {
			for _, s := range h.cfg.Store.Sessions(p.ID) {
				at := lastActivity(s, p)
				if now.Sub(at) < extractIdle || (found && !at.Before(bestAt)) || h.sessionBusy(s.ID) {
					continue
				}
				job, ok := h.jobFor(inst, p, s, now, false)
				if ok {
					best, bestAt, found = job, at, true
				}
			}
		}
	}
	return best, found
}

// jobFor vê se a conversa tem mensagens por ler e de onde começar. now
// (pedido do utilizador, «Ler agora»): sem esperar pela tentativa seguinte
// depois de uma falha, e basta uma mensagem nova.
func (h *Hub) jobFor(inst string, p Project, s Session, now time.Time, force bool) (extractJob, bool) {
	st, ok, err := h.cfg.Memory.SessionState(inst, s.ID)
	if err != nil {
		return extractJob{}, false
	}
	if ok && !force && now.Before(st.NextTry) {
		return extractJob{}, false
	}
	msgs, err := h.conversationText(s, p)
	if err != nil {
		return extractJob{}, false
	}
	job := extractJob{Inst: inst, Project: p, Session: s, State: st, Msgs: msgs}
	switch {
	case !ok:
		// Conversa sem estado: nasceu depois de a extração ser ligada. Um fork
		// começa onde a original estava.
		job.State = memory.SessionState{Session: s.ID, Project: p.ID}
		job.From = h.forkStart(p, s, msgs)
	case cursorAt(msgs, st.Cursor.Messages).Hash != st.Cursor.Hash || st.Cursor.Messages > len(msgs):
		// Reescrita: lê de novo desde a linha de base, se ela ainda bater (o
		// que está antes é passado, só o botão o lê), ou desde o início. O
		// resumo antigo já não descreve esta conversa.
		job.Reread, job.State.Summary = true, ""
		if b := st.Baseline; b != nil && b.Messages <= len(msgs) && cursorAt(msgs, b.Messages).Hash == b.Hash {
			job.From = b.Messages
		}
	default:
		job.From = st.Cursor.Messages
	}
	if minNew := map[bool]int{false: extractMinNew, true: 1}[force]; len(msgs)-job.From < minNew {
		return extractJob{}, false
	}
	return job, true
}

// forkStart é onde começa a leitura de uma conversa nova: 0, ou o ponto do
// fork. Para os forks antigos (sem ForkAt), o prefixo comum mais longo com
// outra conversa do mesmo projeto.
func (h *Hub) forkStart(p Project, s Session, msgs []Message) int {
	if s.ForkOf != "" {
		if s.ForkAt <= len(msgs) {
			return s.ForkAt
		}
		return 0
	}
	best := 0
	for _, o := range h.cfg.Store.Sessions(p.ID) {
		if o.ID == s.ID || o.Engine != s.Engine || !o.Created.Before(s.Created) {
			continue
		}
		other, err := h.conversationText(o, p)
		if err != nil {
			continue
		}
		n := 0
		for n < len(msgs) && n < len(other) && msgs[n].Role == other[n].Role && msgs[n].Text == other[n].Text && msgs[n].Time == other[n].Time {
			n++
		}
		best = max(best, n)
	}
	if best < 2 { // uma mensagem igual não faz um fork
		return 0
	}
	return best
}

// extractTick é uma volta do ciclo: escolhe uma conversa e lê-a.
func (h *Hub) extractTick(ctx context.Context) {
	x := h.extract
	if !x.tryLock() {
		return
	}
	defer x.unlock()

	now := x.now()
	job, ok := h.pickJob(now)
	if !ok {
		return
	}
	h.runJob(ctx, job, now)
}

// chunkEnd é o fim do bocado que começa em from: mensagens até somar
// extractChunk de texto, pelo menos uma.
func chunkEnd(msgs []Message, from int) int {
	size := 0
	for i := from; i < len(msgs); i++ {
		size += len(msgs[i].Text) + 32
		if size > extractChunk && i > from {
			return i
		}
	}
	return len(msgs)
}

// runJob lê a conversa bocado a bocado. Cada bocado é uma execução e conta no
// uso de hoje; pára no limite diário ou se o hub ficar ocupado (o cursor fica
// no último bocado lido e o resto vem numa volta seguinte). Uma falha deixa o
// cursor onde estava e afasta a próxima tentativa (5 min, 10, 20, ... até 6 h).
func (h *Hub) runJob(ctx context.Context, job extractJob, now time.Time) {
	for from := job.From; from < len(job.Msgs); {
		if from > job.From {
			if h.hubBusy() || !h.underDailyLimit(job.Inst) || ctx.Err() != nil {
				return
			}
		}
		job.From, job.To = from, chunkEnd(job.Msgs, from)
		kb := 0
		for _, m := range job.Msgs[job.From:job.To] {
			kb += len(m.Text)
		}
		if _, err := h.cfg.Memory.AddUsage(job.Inst, 1, (kb+1023)/1024); err != nil {
			h.cfg.Log.Printf("memória automática: contar o uso: %v", err)
		}
		if err := h.extract.run(ctx, job); err != nil {
			h.extractFailed(job, now, err)
			return
		}
		st, ok, err := h.cfg.Memory.SessionState(job.Inst, job.Session.ID)
		if err != nil || !ok || st.Cursor.Messages != job.To {
			return // o leitor não avançou o cursor: não insiste agora
		}
		job.State, from = st, job.To
	}
}

// underDailyLimit diz se a instância ainda pode correr leituras hoje.
func (h *Hub) underDailyLimit(inst string) bool {
	c, err := h.cfg.Memory.ExtractConfig(inst)
	if err != nil || !c.Enabled {
		return false
	}
	u, err := h.cfg.Memory.UsageToday(inst)
	return err == nil && u.Runs < c.Daily
}

func (h *Hub) extractFailed(job extractJob, now time.Time, err error) {
	defer h.lockConversation(job.Inst, job.Session.ID)()
	if errors.Is(err, errExtractionChanged) || !h.sameProject(job.Inst, job.Session.ID, job.Project.ID) {
		return
	}
	st, ok, rerr := h.cfg.Memory.SessionState(job.Inst, job.Session.ID)
	if rerr != nil {
		return
	}
	if !ok {
		st = job.State
	}
	st.Failures++
	wait := extractEvery << min(st.Failures-1, 7)
	st.NextTry = now.Add(min(wait, extractMaxWait))
	st.LastError = err.Error()
	if perr := h.cfg.Memory.PutSessionState(job.Inst, st); perr != nil {
		h.cfg.Log.Printf("memória automática: gravar a falha: %v", perr)
	}
	h.cfg.Log.Printf("memória automática: a leitura da conversa %s falhou (%d.ª vez, volta às %s): %v", job.Session.ID, st.Failures, st.NextTry.Local().Format("15:04"), err)
}

// memExtractRun é memory.extract.run {session}: «Ler agora». Lê a conversa
// já (sem esperar que pare 20 minutos), dentro do limite diário, e devolve o
// estado dela depois da leitura (com o erro, se falhou).
func (h *Hub) memExtractRun(inst string, data []byte) ([]byte, error) {
	var req struct {
		Session string `json:"session"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, err := h.backfillCheck(inst); err != nil {
		return nil, err
	}
	s, p, ok := h.cfg.Store.SessionIn(req.Session, inst)
	if !ok {
		return nil, errors.New("a conversa não existe")
	}
	if h.sessionBusy(s.ID) {
		return nil, errors.New("a conversa tem um pedido em curso: lê-a quando acabar")
	}
	if !h.underDailyLimit(inst) {
		return nil, errors.New("chegou ao limite diário de leituras (muda-o nas Definições)")
	}
	x := h.extract
	x.mu.Lock()
	if x.run == nil {
		x.run = h.readChunk
	}
	x.mu.Unlock()
	if !x.tryLock() {
		return nil, errors.New("há outra leitura em curso: tenta daqui a pouco")
	}
	now := x.now()
	if job, ok := h.jobFor(inst, p, s, now, true); ok {
		h.runJob(context.Background(), job, now)
	}
	x.unlock()
	states, err := h.memSessionStates(inst, p.ID)
	if err != nil {
		return nil, err
	}
	for _, st := range states {
		if st.Session == s.ID {
			return reply(st)
		}
	}
	return nil, errors.New("a conversa não existe")
}

// StartExtractor arranca o ciclo da memória automática (só com --memory e
// --memory-extract). Acaba com ctx.
func (h *Hub) StartExtractor(ctx context.Context) {
	if h.cfg.Memory == nil || !h.cfg.MemoryExtract {
		return
	}
	if h.extract.run == nil {
		h.extract.run = h.readChunk
	}
	h.cfg.Log.Printf("memória automática: à procura de conversas paradas de %s em %s", extractIdle, extractEvery)
	go func() {
		t := time.NewTicker(extractEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				h.extractTick(ctx)
			}
		}
	}()
}
