package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"app/internal/link"
)

// Um pedido (chat.send) com "detach" corre no hub sem depender da ligação de
// quem o fez. Se a ligação ao COMPILOT cair, o Claude (ou o Codex) continua a
// trabalhar, com os seus agentes; as ferramentas da máquina remota esperam que
// ele volte (ver mcpSession.invoke). Quando volta, o COMPILOT retoma o pedido
// com chat.attach: recebe os eventos que perdeu e depois os seguintes, até ao
// resultado. O hub guarda para isso os eventos do pedido enquanto ele corre e
// durante finishedKeep depois de acabar.

const (
	// maxRunBuffer é o máximo de eventos de um pedido guardados para retoma.
	// Passado isso saem os mais antigos, e quem retomar de antes deles recebe
	// primeiro {"type":"compilot_gap"}.
	maxRunBuffer = 32 << 20
	// maxRunPrompt é quanto do pedido (em caracteres) vai em session.list, para
	// o mostrar a quem o retoma sem o ter feito.
	maxRunPrompt = 8000
)

// finishedKeep é quanto tempo um pedido acabado fica à espera de quem o retome.
var finishedKeep = 15 * time.Minute

var errFollowedElsewhere = errors.New("este pedido passou a ser acompanhado por outra ligação")

// RunInfo descreve, em session.list, o pedido que está a correr numa conversa
// e que pode ser retomado com chat.attach.
type RunInfo struct {
	Turn    string    `json:"turn"`
	Prompt  string    `json:"prompt"`
	Started time.Time `json:"started"`
	// Write: o pedido começou com ferramentas de escrita na máquina remota
	// (quem o retoma deve pedir um bilhete igual).
	Write bool `json:"write,omitempty"`
	// By: o pedido foi feito por um link de coworking, neste dispositivo.
	By string `json:"by,omitempty"`
}

// turnRun é um pedido a correr (ou acabado há pouco) e os seus eventos.
type turnRun struct {
	mem atomic.Pointer[memSession] // a memória do turno, para as mensagens a meio
	// early são as marcas de convidados que chegaram antes de a memória do
	// turno existir: aplicam-se quando ela chega (setMem).
	gmu      sync.Mutex
	memSet   bool
	early    []guestMark
	id       string // distingue este pedido do seguinte na mesma conversa
	key      string // a chave que o cliente lhe deu (chat.send "key"), para o diário
	session  string
	instance string
	project  string
	engine   string
	window   atomic.Int64 // janela do Claude entre o evento result e a gravação no índice
	// cancelled: alguém o parou (chat.cancel). Não vai para os acabados (done.go).
	cancelled atomic.Bool
	prompt    string
	started   time.Time
	keep      bool // sobrevive à ligação e pode ser retomado
	write     atomic.Bool
	by        string // dispositivo que o fez por um link de coworking (vazio = o COMPILOT)
	via       string // a máquina cujas ferramentas usa, num pedido feito noutro dispositivo
	home      string // a máquina da conversa (vazio = não se sabe aqui: vê-se no índice)
	// base: quantas mensagens a conversa tinha antes deste pedido (-1 = não se
	// sabe). session.history corta aí enquanto ele corre: o resto vem pelos eventos.
	base  int
	tools *mcpSession // as ferramentas do agent, para as passar à ligação nova

	mu     sync.Mutex
	events [][]byte
	first  int // índice do primeiro evento ainda guardado
	size   int
	subs   map[any]*runSub // quem acompanha: nil é o COMPILOT, cada convidado é ele próprio
	ended  bool
	res    []byte
	err    error
	done   chan struct{}
}

// running diz se o pedido ainda corre.
func (r *turnRun) running() bool {
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// runSub é quem está a receber os eventos de um pedido.
type runSub struct {
	emit func([]byte) error
	gone chan struct{} // fechado quando outro o substitui
}

func newTurnRun(session, inst, project, engine, prompt string, keep bool) *turnRun {
	var b [8]byte
	rand.Read(b[:])
	return &turnRun{
		id: hex.EncodeToString(b[:]), session: session, instance: inst, project: project, engine: engine,
		prompt: prompt, started: time.Now(), keep: keep, base: -1, done: make(chan struct{}),
	}
}

// emit guarda um evento e entrega-o a quem estiver a acompanhar. Se a entrega
// falhar (a ligação caiu), o pedido fica sem ninguém e continua.
func (r *turnRun) emit(ev []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ev = append([]byte(nil), ev...)
	r.events = append(r.events, ev)
	r.size += len(ev)
	for r.size > maxRunBuffer && len(r.events) > 1 {
		r.size -= len(r.events[0])
		r.events[0] = nil
		r.events = r.events[1:]
		r.first++
	}
	for who, sub := range r.subs {
		if sub.emit(ev) != nil {
			delete(r.subs, who)
		}
	}
}

// finish fecha o pedido com o resultado (ou o erro) que chat.send devolve.
func (r *turnRun) finish(res []byte, err error) {
	r.mu.Lock()
	if !r.ended {
		r.ended, r.res, r.err = true, res, err
		close(r.done)
	}
	if !r.keep {
		r.events, r.size = nil, 0 // ninguém o vai retomar
	}
	r.mu.Unlock()
}

// follow entrega os eventos a partir do número from (os que quem chama ainda
// não viu) e depois os seguintes, até o pedido acabar; devolve o resultado.
// Se ctx acabar primeiro (a ligação caiu), larga o pedido, que continua.
func (r *turnRun) follow(ctx context.Context, from int, emit func([]byte) error) ([]byte, error) {
	return r.followAs(ctx, nil, from, emit)
}

// followAs é o follow de quem acompanha ao lado do COMPILOT. Um segundo
// acompanhamento com o mesmo who substitui o primeiro; os dos outros ficam.
func (r *turnRun) followAs(ctx context.Context, who any, from int, emit func([]byte) error) ([]byte, error) {
	sub := &runSub{emit: emit, gone: make(chan struct{})}
	r.mu.Lock()
	if old := r.subs[who]; old != nil {
		close(old.gone)
		delete(r.subs, who)
	}
	total := r.first + len(r.events)
	if from < 0 || from > total {
		from = total
	}
	ok := true
	if from < r.first {
		from = r.first
		// next é o número do evento seguinte, para quem conta os que recebeu.
		ok = emit([]byte(fmt.Sprintf(`{"type":"compilot_gap","next":%d}`, r.first))) == nil
	}
	for _, ev := range r.events[from-r.first:] {
		if !ok {
			break
		}
		ok = emit(ev) == nil
	}
	if r.ended {
		res, err := r.res, r.err
		r.mu.Unlock()
		if !ok && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return res, err
	}
	if ok {
		if r.subs == nil {
			r.subs = map[any]*runSub{}
		}
		r.subs[who] = sub
	}
	r.mu.Unlock()

	select {
	case <-r.done:
		return r.res, r.err
	case <-sub.gone:
		return nil, errFollowedElsewhere
	case <-ctx.Done():
		r.mu.Lock()
		if r.subs[who] == sub {
			delete(r.subs, who)
		}
		r.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (r *turnRun) info() *RunInfo {
	p := r.prompt
	if rs := []rune(p); len(rs) > maxRunPrompt {
		p = string(rs[:maxRunPrompt]) + "…"
	}
	return &RunInfo{Turn: r.id, Prompt: p, Started: r.started, Write: r.write.Load(), By: r.by}
}

// startRun regista um pedido como o que está a correr na conversa.
func (h *Hub) startRun(r *turnRun, rt runningTurn) error {
	defer h.cowork.bump() // corre depois de largar h.mu
	defer h.machines.bump()
	h.mu.Lock()
	defer h.mu.Unlock()
	// O controlo remoto pode ter arrancado entre liveOf e esta reserva.
	if _, busy := h.running[r.session]; busy || (!rt.fork && h.live[r.session] != nil) {
		return errors.New("esta sessão já tem um pedido em curso")
	}
	rt.instance, rt.project, rt.run = r.instance, r.project, r
	h.running[r.session] = rt
	if l := h.later[r.session]; l != nil && l.err != "" {
		delete(h.later, r.session) // o que falhou antes já foi visto
	}
	delete(h.finished, r.session) // o anterior já não pode ser retomado
	h.turns.begin(r)
	return nil
}

// endRun tira o pedido dos que estão a correr e fecha-o. Um pedido que
// sobrevive à ligação fica mais algum tempo à espera de quem o retome.
func (h *Hub) endRun(r *turnRun, res []byte, err error) {
	h.mu.Lock()
	if rt, ok := h.running[r.session]; ok && rt.run == r {
		delete(h.running, r.session)
	}
	if r.keep {
		h.finished[r.session] = r
		time.AfterFunc(finishedKeep, func() {
			h.mu.Lock()
			if h.finished[r.session] == r {
				delete(h.finished, r.session)
			}
			h.mu.Unlock()
		})
	}
	h.mu.Unlock()
	// O diário fica com a conversa em que o pedido acabou (num fork é outra).
	var out struct {
		SessionID string `json:"session_id"`
	}
	json.Unmarshal(res, &out)
	h.turns.end(r, out.SessionID, err)
	h.noteRunDone(r, res, err)
	r.finish(res, err)
	go h.remoteNow(r.session)
	h.cowork.bump()
	h.machines.bump() // a máquina da conversa tem menos um pedido a correr
}

// runOf devolve o pedido retomável da conversa: o que está a correr ou, se
// done, também o que acabou há pouco.
func (h *Hub) runOf(session, inst string, done bool) *turnRun {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.running[session].run
	if r == nil && done {
		r = h.finished[session]
	}
	if r == nil || !r.keep || r.instance != inst {
		return nil
	}
	return r
}

// AttachRequest retoma um pedido a correr no hub.
type AttachRequest struct {
	Session string `json:"session"`
	// Turn é o pedido esperado (o "turn" do evento compilot_session ou de
	// session.list); vazio aceita o que estiver a correr na conversa.
	Turn string `json:"turn,omitempty"`
	// From é quantos eventos do pedido quem chama já recebeu.
	From int `json:"from,omitempty"`
	// Scope é o bilhete novo das ferramentas do agent (o do chat.send acabou
	// com a ligação antiga).
	Scope string `json:"scope,omitempty"`
	// Watch: só acompanha. Não substitui quem já acompanha o pedido nem lhe
	// muda as ferramentas: é para um segundo cliente da mesma instância (o
	// telemóvel) ver um pedido que corre com as ferramentas de outro. Os hubs
	// com isto anunciam "attach.watch" em hub.info.
	Watch bool `json:"watch,omitempty"`
}

// AttachResult é a resposta de chat.attach. State: "done" (com o resultado do
// chat.send), "failed" (com o erro dele), "replaced" (outra ligação passou a
// acompanhar o pedido) ou "none" (o hub já não tem esse pedido). Com "none",
// Last diz o que o diário sabe dele (ver turnlog.go): "done", "failed" (com
// Error) ou "interrupted"; vazio = nada. Session é a conversa em que ficou.
type AttachResult struct {
	State   string          `json:"state"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   string          `json:"error,omitempty"`
	Last    string          `json:"last,omitempty"`
	Session string          `json:"session,omitempty"`
}

// chatAttach retoma um pedido feito com "detach": passa as ferramentas do
// agent para esta ligação, envia os eventos em falta e fica até ao resultado.
// Com Watch só envia os eventos: as ferramentas e quem acompanha ficam.
func (h *Hub) chatAttach(ctx context.Context, lc *link.Conn, inst string, data []byte, stream func([]byte) error) ([]byte, error) {
	var req AttachRequest
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if len(req.Scope) > 128 {
		return nil, errors.New("scope inválido")
	}
	r := h.runOf(req.Session, inst, true)
	if r == nil || (req.Turn != "" && req.Turn != r.id) {
		gone := AttachResult{State: "none"}
		if e, ok := h.turns.find(inst, "", req.Turn); ok && e.State != TurnRunning {
			gone.Last, gone.Error, gone.Session = e.State, e.Error, e.Session
		}
		return reply(gone)
	}
	var (
		res []byte
		err error
	)
	if req.Watch {
		// Cada ligação é o seu próprio lugar: várias podem ver ao mesmo tempo,
		// ao lado de quem acompanha com as ferramentas.
		res, err = r.followAs(ctx, lc, req.From, stream)
	} else {
		select {
		case <-r.done:
		default:
			if r.tools != nil {
				r.tools.retarget(lc, req.Scope)
			}
			h.cfg.Log.Printf("pedido retomado: sessão=%s a partir do evento %d", r.session, req.From)
		}
		res, err = r.follow(ctx, req.From, stream)
	}
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, errFollowedElsewhere):
		return reply(AttachResult{State: "replaced"})
	case err != nil:
		return reply(AttachResult{State: "failed", Error: err.Error()})
	}
	return reply(AttachResult{State: "done", Result: res})
}

// setMem dá ao pedido a sua memória e aplica-lhe as marcas de convidados que
// chegaram antes dela.
func (r *turnRun) setMem(m *memSession) {
	r.gmu.Lock()
	defer r.gmu.Unlock()
	for _, g := range r.early {
		m.taint(g, "")
	}
	r.early, r.memSet = nil, true
	r.mem.Store(m)
}

// taintGuest restringe a memória do pedido por uma mensagem de convidado a
// meio; se ela ainda não existe, a marca espera por ela.
func (r *turnRun) taintGuest(g guestMark) {
	r.gmu.Lock()
	defer r.gmu.Unlock()
	if !r.memSet {
		r.early = append(r.early, g)
		return
	}
	r.mem.Load().taint(g, "")
}
