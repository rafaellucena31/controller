package hub

// Controlo remoto de uma conversa. Com ele ligado, a conversa tem um processo
// do Claude sempre vivo no hub, com o Remote Control do Claude Code ligado: o
// COMPILOT escreve no stdin desse processo, e a mesma conversa fica aberta no
// claude.ai e na app do telemóvel da conta do hub.
//
//	COMPILOT ── chat.send / chat.inject ──┐
//	                                      ├─► processo claude vivo ◄── Remote Control ── telemóvel
//	COMPILOT ◄── remote.watch (eventos) ──┘
//
// Os pedidos feitos pelo COMPILOT têm um uuid seu: com --replay-user-messages o
// Claude repete cada mensagem no stdout, e o hub sabe assim a partir de que
// evento o turno é daquele pedido. O resto (os pedidos do telemóvel) vai para
// quem estiver a vigiar a conversa (remote.watch).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"app/internal/link"
)

// liveSession é o processo vivo de uma conversa em controlo remoto.
type liveSession struct {
	h       *Hub
	id      string // sessão do Claude Code
	project Project
	conf    RemoteConf
	names   string      // ferramentas do agent com que o processo arrancou
	tools   *mcpSession // a ligação ao agent das ferramentas (muda quando o COMPILOT volta)
	proc    *LiveProc
	stop    context.CancelFunc // mata o processo
	cleanup func()
	done    chan struct{} // fechado quando o processo acabou

	wmu sync.Mutex // escrita no stdin

	mu       sync.Mutex
	url      string
	watchers map[*link.Conn]*watcher
	owner    *liveOwner
	ctl      map[string]chan ctlReply
	ctlSeq   int
	busy     bool
	quitting bool // o fim foi pedido (não é uma falha)
	// moved existe se o processo está a ser relançado com outras ferramentas:
	// fecha-se quando o novo está pronto, e quem vigiava passa para ele.
	moved chan struct{}
	// stopped: alguém parou o turno em curso; o resultado dele não vai para
	// as «Concluídas» (quem o parou já sabe).
	stopped bool
}

// watcher recebe os eventos da conversa numa ligação ao COMPILOT.
type watcher struct {
	emit func([]byte) error
	gone chan struct{} // fechado quando outro remote.watch da mesma ligação o substitui
}

// liveOwner é um pedido do COMPILOT a correr no processo vivo: recebe os
// eventos desde a repetição da sua mensagem até ao resultado seguinte.
type liveOwner struct {
	lc   *link.Conn
	uuid string
	seen bool
	emit func([]byte) error
	done chan TurnResult
}

type ctlReply struct {
	resp json.RawMessage
	err  error
}

var errLiveGuestMode = errors.New("o controlo remoto não permite garantir os modos Só leitura e Plan. Pede ao dono que desligue o controlo remoto")

// errLiveBusy: a conversa já tem um pedido do dono a correr.
var errLiveBusy = errors.New("esta sessão já tem um pedido em curso")

// startLive lança o processo vivo de uma conversa e liga o Remote Control.
// lc pode ser nil (o hub a arrancar, sem COMPILOT ligado): o processo fica sem
// as ferramentas do agent até o COMPILOT o voltar a ligar.
// away é o que se diz ao modelo quando faltam as ferramentas da máquina.
// title é o nome que a conversa passa a ter no claude.ai (o do índice).
func (h *Hub) startLive(lc *link.Conn, scope, away string, p Project, sessionID, title string, conf RemoteConf) (*liveSession, error) {
	be, ok := h.cfg.Backend.(LiveBackend)
	if !ok {
		return nil, errors.New("este hub não suporta o controlo remoto")
	}
	mode, ok := modes[conf.Mode]
	if !ok {
		return nil, errors.New("modo inválido: use bypassPermissions ou plan")
	}
	ctx, stop := context.WithCancel(context.Background())
	// Reservar antes de carregar o registo. Só publicar em live com o
	// processo pronto, sem intervalo em que outro turno possa arrancar.
	h.mu.Lock()
	if _, busy := h.running[sessionID]; busy || h.live[sessionID] != nil {
		h.mu.Unlock()
		stop()
		return nil, errLiveBusy
	}
	h.running[sessionID] = runningTurn{cancel: stop, instance: p.Instance, project: p.ID}
	h.mu.Unlock()
	lv := &liveSession{
		h: h, id: sessionID, project: p, conf: conf, tools: &mcpSession{away: away}, stop: stop,
		done: make(chan struct{}), watchers: map[*link.Conn]*watcher{}, ctl: map[string]chan ctlReply{},
	}
	lv.tools.renew = lv.renewTools
	lv.tools.changes = h.trackFiles(p, sessionID, EngineClaude, false)
	lv.tools.changes.watch(lv.event)
	lv.tools.mem = h.chatMemory(p, sessionID, EngineClaude, ChatRequest{Memory: conf.Memory}, mode, nil)
	targs, cleanup, names, err := h.turnArgs(ctx, lc, scope, p.Dir, lv.tools, lv.event, mode)
	if err != nil {
		h.mu.Lock()
		delete(h.running, sessionID)
		h.mu.Unlock()
		stop()
		return nil, err
	}
	lv.cleanup, lv.names = cleanup, strings.Join(names, ",")
	t := Turn{Dir: p.Dir, SessionID: sessionID, Resume: true, Model: conf.Model, Effort: conf.Effort, PermissionMode: mode, ExtraArgs: targs}
	h.permissionMode(&t)

	h.mu.Lock()
	delete(h.running, sessionID)
	proc, err := be.StartLive(ctx, t)
	if err != nil {
		h.mu.Unlock()
		cleanup()
		stop()
		return nil, err
	}
	lv.proc = proc
	h.live[sessionID] = lv
	h.mu.Unlock()
	h.cowork.bump()
	go lv.read()

	resp, err := lv.control(map[string]any{"subtype": "remote_control", "enabled": true}, time.Minute)
	if err == nil {
		var r struct {
			URL string `json:"session_url"`
		}
		json.Unmarshal(resp, &r)
		if r.URL == "" {
			err = errors.New("o Claude não devolveu o link da sessão")
		}
		lv.mu.Lock()
		lv.url = r.URL
		lv.conf.URL = r.URL
		lv.mu.Unlock()
	}
	if err != nil {
		h.dropLive(lv)
		lv.shutdown()
		msg := err.Error()
		if s := lv.proc.Stderr(); s != "" {
			msg += ": " + s
		}
		return nil, fmt.Errorf("o Claude não ligou o controlo remoto (é preciso ter sessão iniciada no claude.ai, não chave de API): %s", msg)
	}
	// No claude.ai a conversa fica com o nome que tem no COMPILOT.
	if title != "" {
		lv.rename(title)
	}
	return lv, nil
}

// rename muda o nome da conversa no claude.ai, sem esperar. "host" diz ao
// Claude que foi o utilizador a escolhê-lo: deixa de gerar títulos sozinho.
func (lv *liveSession) rename(title string) {
	go func() {
		if _, err := lv.control(map[string]any{"subtype": "rename_session", "title": title, "source": "host"}, 15*time.Second); err != nil {
			lv.h.cfg.Log.Printf("controlo remoto: o nome no claude.ai não mudou: sessão=%s: %v", lv.id, err)
		}
	}()
}

// liveOf devolve o processo vivo de uma conversa da instância, ou nil.
func (h *Hub) liveOf(session, inst string) *liveSession {
	h.mu.Lock()
	lv := h.live[session]
	h.mu.Unlock()
	if lv == nil || lv.project.Instance != inst {
		return nil
	}
	return lv
}

// dropLive tira o processo do mapa (se ainda lá estiver).
func (h *Hub) dropLive(lv *liveSession) {
	h.mu.Lock()
	if h.live[lv.id] == lv {
		delete(h.live, lv.id)
	}
	h.mu.Unlock()
	h.cowork.bump()
}

// ResumeRemote volta a ligar o controlo remoto das conversas que o tinham
// ligado quando o hub parou. Ficam sem as ferramentas do agent até o COMPILOT
// se ligar e as pedir (remote.set) ou, se foram ligadas noutro dispositivo, até
// a máquina delas voltar (machineBack).
func (h *Hub) ResumeRemote() {
	for _, e := range h.cfg.Store.RemoteSessions() {
		go func(e RemoteEntry) {
			defer h.lockLive(e.Session.ID)()
			lc, scope, away := h.liveTools(context.Background(), nil, "", e.Project, e.Session.ID, *e.Session.Remote)
			lv, err := h.startLive(lc, scope, away, e.Project, e.Session.ID, e.Session.Title, *e.Session.Remote)
			if err != nil {
				h.cfg.Log.Printf("controlo remoto não religado: projeto=%s sessão=%s: %v", e.Project.Name, e.Session.ID, err)
				return
			}
			h.cfg.Store.SetRemote(lv.id, &lv.conf)
			h.cfg.Log.Printf("controlo remoto religado: projeto=%s sessão=%s %s", e.Project.Name, lv.id, lv.url)
		}(e)
	}
}

// StopRemote termina todos os processos vivos sem desligar o controlo remoto
// no índice: o hub volta a ligá-los quando arrancar (ResumeRemote).
func (h *Hub) StopRemote() {
	h.mu.Lock()
	all := make([]*liveSession, 0, len(h.live))
	for _, lv := range h.live {
		all = append(all, lv)
	}
	h.live = map[string]*liveSession{}
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, lv := range all {
		wg.Add(1)
		go func(lv *liveSession) { defer wg.Done(); lv.shutdown() }(lv)
	}
	wg.Wait()
}

// write escreve uma linha no stdin do processo.
func (lv *liveSession) write(b []byte) error {
	lv.wmu.Lock()
	defer lv.wmu.Unlock()
	_, err := lv.proc.Stdin.Write(b)
	return err
}

// send entrega uma mensagem do utilizador ao processo.
func (lv *liveSession) send(prompt string, atts []Attachment, uuid string) error {
	msg, err := userMessageID(prompt, atts, uuid)
	if err != nil {
		return err
	}
	if err := lv.write(msg); err != nil {
		return errors.New("o processo do controlo remoto já não aceita mensagens")
	}
	return nil
}

// control faz um pedido de controlo ao Claude (stream-json) e espera a resposta.
func (lv *liveSession) control(req map[string]any, timeout time.Duration) (json.RawMessage, error) {
	lv.mu.Lock()
	lv.ctlSeq++
	id := fmt.Sprintf("hub-%d", lv.ctlSeq)
	ch := make(chan ctlReply, 1)
	lv.ctl[id] = ch
	lv.mu.Unlock()
	forget := func() {
		lv.mu.Lock()
		delete(lv.ctl, id)
		lv.mu.Unlock()
	}
	b, _ := json.Marshal(map[string]any{"type": "control_request", "request_id": id, "request": req})
	if err := lv.write(append(b, '\n')); err != nil {
		forget()
		return nil, err
	}
	select {
	case r := <-ch:
		return r.resp, r.err
	case <-time.After(timeout):
		forget()
		return nil, errors.New("o Claude não respondeu a tempo")
	case <-lv.done:
		return nil, errors.New("o Claude terminou")
	}
}

// switchModel troca o modelo do processo vivo para o do pedido, se for outro,
// como o /model do Claude Code: o set_model vale a partir do turno seguinte,
// sem relançar o processo (o claude.ai fica ligado e nada se corta). A troca
// fica no índice, para quando o hub voltar a ligar o processo e para o
// remote.set com que o COMPILOT o retoma. Só o dono troca: um convidado não
// muda o modelo de quem o convidou. O esforço não muda assim (o Claude só o
// muda gravando nas definições dele); fica o de quando se ligou.
func (lv *liveSession) switchModel(req ChatRequest) error {
	if req.Model == "" || req.by != "" {
		return nil
	}
	lv.mu.Lock()
	cur := lv.conf.Model
	lv.mu.Unlock()
	if req.Model == cur {
		return nil
	}
	if _, err := lv.control(map[string]any{"subtype": "set_model", "model": req.Model}, 20*time.Second); err != nil {
		return fmt.Errorf("o Claude não trocou para o modelo %s: %v", req.Model, err)
	}
	lv.mu.Lock()
	lv.conf.Model = req.Model
	saved := lv.conf
	lv.mu.Unlock()
	if err := lv.h.cfg.Store.SetRemote(lv.id, &saved); err != nil {
		lv.h.cfg.Log.Printf("gravar índice: %v", err)
	}
	lv.h.cfg.Log.Printf("controlo remoto: modelo trocado: sessão=%s %s → %s", lv.id, orDefault(cur), req.Model)
	return nil
}

// injectEvent mostra a quem acompanha uma conversa uma mensagem que outro lá
// escreveu. By é o dispositivo, se ela veio por um link de coworking.
type injectEvent struct {
	Type   string `json:"type"` // "compilot_inject"
	Prompt string `json:"prompt"`
	By     string `json:"by,omitempty"`
}

// announce mostra no COMPILOT uma mensagem escrita por um link de coworking.
// Os convidados não precisam: veem todas quando o Claude as repete.
func (lv *liveSession) announce(prompt, by string) {
	if by == "" {
		return
	}
	ev, _ := json.Marshal(injectEvent{"compilot_inject", prompt, by})
	guests := map[*link.Conn]bool{}
	c := lv.h.cowork
	c.mu.Lock()
	for _, s := range c.shares {
		for g := range s.guests {
			guests[g.lc] = true
		}
	}
	c.mu.Unlock()
	lv.mu.Lock()
	o := lv.owner
	var ws []*watcher
	for lc, w := range lv.watchers {
		if !guests[lc] && (o == nil || lc != o.lc) {
			ws = append(ws, w)
		}
	}
	lv.mu.Unlock()
	if o != nil && o.lc != nil {
		o.emit(ev)
	}
	for _, w := range ws {
		w.emit(ev)
	}
}

// interrupt para o turno em curso, sem esperar.
func (lv *liveSession) interrupt() {
	lv.mu.Lock()
	lv.stopped = true
	lv.mu.Unlock()
	go lv.control(map[string]any{"subtype": "interrupt"}, 15*time.Second)
}

// isBusy diz se há um turno a correr (de quem quer que seja).
func (lv *liveSession) isBusy() bool {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return lv.busy || lv.owner != nil
}

// own reserva o processo para um pedido do COMPILOT.
func (lv *liveSession) own(lc *link.Conn, uuid string, emit func([]byte) error) (*liveOwner, error) {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	if lv.owner != nil {
		return nil, errLiveBusy
	}
	lv.owner = &liveOwner{lc: lc, uuid: uuid, emit: emit, done: make(chan TurnResult, 1)}
	return lv.owner, nil
}

// disown larga o pedido: o resto do turno vai para quem vigia a conversa.
func (lv *liveSession) disown(o *liveOwner) {
	lv.mu.Lock()
	if lv.owner == o {
		lv.owner = nil
	}
	lv.mu.Unlock()
}

// watch regista quem recebe os eventos da conversa numa ligação; um segundo
// watch da mesma ligação substitui o primeiro. O primeiro evento é o estado.
func (lv *liveSession) watch(lc *link.Conn, emit func([]byte) error) *watcher {
	w := &watcher{emit: emit, gone: make(chan struct{})}
	lv.mu.Lock()
	defer lv.mu.Unlock()
	if old := lv.watchers[lc]; old != nil {
		close(old.gone)
	}
	lv.watchers[lc] = w
	// Com o lock na mão: nenhum evento chega a este watcher antes do estado.
	snap, _ := json.Marshal(map[string]any{"type": "compilot_remote", "state": "on", "url": lv.url, "busy": lv.busy || lv.owner != nil})
	emit(snap)
	return w
}

func (lv *liveSession) unwatch(lc *link.Conn, w *watcher) {
	lv.mu.Lock()
	if lv.watchers[lc] == w {
		delete(lv.watchers, lc)
	}
	lv.mu.Unlock()
}

// shutdown fecha o stdin (o Claude acaba o que está a fazer e sai) e, se ele
// não sair, mata-o. Espera pelo fim.
func (lv *liveSession) shutdown() {
	lv.mu.Lock()
	lv.quitting = true
	lv.mu.Unlock()
	lv.wmu.Lock()
	lv.proc.Stdin.Close()
	lv.wmu.Unlock()
	select {
	case <-lv.done:
	case <-time.After(5 * time.Second):
		lv.stop()
		<-lv.done
	}
}

// read lê os eventos do processo até ele acabar.
func (lv *liveSession) read() {
	r := bufio.NewReaderSize(lv.proc.Stdout, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			lv.tools.changes.claude(line, false)
			lv.h.accounts.seeClaude(line)
			lv.event(lightEvent(line))
		}
		if err != nil {
			break
		}
	}
	werr := lv.proc.Wait()
	lv.finish(werr)
}

// liveEvent é o que o hub lê de cada evento do processo vivo.
type liveEvent struct {
	Type      string   `json:"type"`
	Subtype   string   `json:"subtype"`
	UUID      string   `json:"uuid"`
	IsReplay  bool     `json:"isReplay"`
	Tools     []string `json:"tools"`
	Result    string   `json:"result"`
	IsError   bool     `json:"is_error"`
	SessionID string   `json:"session_id"`
	Title     string   `json:"title"`
	Response  struct {
		Subtype   string          `json:"subtype"`
		RequestID string          `json:"request_id"`
		Response  json.RawMessage `json:"response"`
		Error     string          `json:"error"`
	} `json:"response"`
}

func (lv *liveSession) event(line []byte) {
	var ev liveEvent
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	switch ev.Type {
	case "control_response":
		lv.mu.Lock()
		ch := lv.ctl[ev.Response.RequestID]
		delete(lv.ctl, ev.Response.RequestID)
		lv.mu.Unlock()
		if ch != nil {
			if ev.Response.Subtype == "error" {
				ch <- ctlReply{err: errors.New(ev.Response.Error)}
			} else {
				ch <- ctlReply{resp: ev.Response.Response}
			}
		}
		return
	case "control_request", "control_cancel_request":
		return // o hub não responde a pedidos do Claude
	case "system":
		// O nome mudou (no claude.ai ou no telemóvel): o índice acompanha.
		if ev.Subtype == "session_title_changed" && strings.TrimSpace(ev.Title) != "" {
			if s, ok := lv.h.cfg.Store.Session(lv.id); ok && s.Title != ev.Title {
				if _, err := lv.h.cfg.Store.RenameSession(lv.id, ev.Title); err != nil {
					lv.h.cfg.Log.Printf("gravar índice: %v", err)
				}
			}
		}
		// Falha fechado, como num turno normal: ferramentas embutidas que não
		// foram ligadas abortam o processo.
		if ev.Subtype == "init" && lv.proc.Tools != "default" {
			if bad := builtinTools(ev.Tools, lv.proc.Tools); len(bad) > 0 {
				lv.h.cfg.Log.Printf("controlo remoto abortado: sessão=%s: o Claude arrancou com ferramentas embutidas que não foram ligadas (%s)", lv.id, strings.Join(bad, ", "))
				lv.proc.Kill()
				return
			}
		}
	}

	lv.mu.Lock()
	o := lv.owner
	if ev.Type == "user" && ev.IsReplay {
		if !lv.busy {
			lv.stopped = false // um turno novo: um interrupt antigo não conta
		}
		lv.busy = true
		lv.tools.mem.seen(ev.UUID)
		if o != nil && !o.seen && ev.UUID == o.uuid {
			o.seen = true
		}
	}
	toOwner := o != nil && o.seen
	var ws []*watcher
	for lc, w := range lv.watchers {
		if !toOwner || lc != o.lc {
			ws = append(ws, w)
		}
	}
	stopped := false
	if ev.Type == "result" {
		lv.busy = false
		if toOwner {
			lv.owner = nil
		}
		stopped, lv.stopped = lv.stopped, false
		lv.tools.mem.endTurn() // ainda com lv.mu: um turno novo não começa antes
	}
	lv.mu.Unlock()

	// Quem recebe o resultado já pode consultar a nova janela.
	if ev.Type == "result" {
		lv.mu.Lock()
		model := lv.conf.Model // muda com switchModel
		lv.mu.Unlock()
		if err := lv.h.cfg.Store.touchClaude(lv.id, lv.project.ID, "", "", claudeWindow(line, model)); err != nil {
			lv.h.cfg.Log.Printf("gravar índice: %v", err)
		}
		// O pedido acabado vai para as «Concluídas» aqui, e não no chat.send
		// que o fez: quem o pediu pode já se ter ido (a app trocou de empresa,
		// o COMPILOT fechou) ou ter sido o claude.ai.
		if !stopped {
			turn := ev.UUID
			if toOwner {
				turn = o.uuid
			}
			if turn == "" {
				turn = NewSessionID()
			}
			lv.h.noteDone(lv.project.Instance, lv.project.ID, lv.id, turn, "", ev.Result, ev.IsError)
			lv.h.machines.bump()
		}
	}
	if toOwner && o.emit(line) != nil {
		lv.disown(o) // o COMPILOT foi-se: o turno continua, e o resto vai para quem vigia
	}
	for _, w := range ws {
		w.emit(line)
	}
	if ev.Type == "result" && toOwner {
		o.done <- TurnResult{SessionID: lv.id, Text: ev.Result, IsError: ev.IsError}
	}
}

// finish trata do fim do processo: avisa quem vigia e liberta tudo.
func (lv *liveSession) finish(werr error) {
	lv.mu.Lock()
	quitting := lv.quitting
	ws := lv.watchers
	if lv.moved != nil {
		ws = nil // passam para o processo novo (remoteWatch)
	}
	lv.watchers = map[*link.Conn]*watcher{}
	lv.owner = nil
	lv.mu.Unlock()
	lv.tools.endCopies()
	lv.cleanup()
	lv.stop()
	lv.h.dropLive(lv)
	close(lv.done) // quem espera por um pedido de controlo ou pelo resultado deixa de esperar

	off, _ := json.Marshal(map[string]any{"type": "compilot_remote", "state": "off"})
	for _, w := range ws {
		w.emit(off)
	}
	if !quitting {
		// Acabou sozinho: não volta a ser ligado no próximo arranque do hub.
		lv.h.cfg.Store.SetRemote(lv.id, nil)
		msg := lv.proc.Stderr()
		if msg == "" && werr != nil {
			msg = werr.Error()
		}
		lv.h.cfg.Log.Printf("controlo remoto terminou sozinho: projeto=%s sessão=%s: %s", lv.project.Name, lv.id, msg)
	}
}

// RemoteRequest é o pedido remote.set.
type RemoteRequest struct {
	Session string `json:"session"`
	Enabled bool   `json:"enabled"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Mode    string `json:"mode,omitempty"`
	Scope   string `json:"scope,omitempty"`  // bilhete do agent para as ferramentas, válido enquanto estiver ligado
	Memory  string `json:"memory,omitempty"` // "read": a conversa só lê a memória
	// Machine, num pedido de outro dispositivo (a app móvel), é a máquina que
	// empresta as ferramentas, como no chat.send; MachineWrite pede escrita.
	Machine      string `json:"machine,omitempty"`
	MachineWrite bool   `json:"machine_write,omitempty"`
	// WhenDone: com um pedido a correr, em vez de recusar, liga-se quando ele
	// acabar (later.go). A resposta diz então "later": true.
	WhenDone bool `json:"when_done,omitempty"`
}

// remoteSet liga ou desliga o controlo remoto de uma conversa. Ligar uma que
// já está ligada só passa as ferramentas para esta ligação ao COMPILOT, a não
// ser que as ferramentas ou as opções tenham mudado: aí o processo é relançado
// (o link do claude.ai fica o mesmo).
func (h *Hub) remoteSet(lc *link.Conn, pr *peer, data []byte) ([]byte, error) {
	inst := pr.Instance()
	var req RemoteRequest
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	s, ok := h.cfg.Store.Session(req.Session)
	if !ok {
		s, ok = h.freshSession(req.Session, inst)
	}
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	p, ok := h.cfg.Store.Project(s.Project, inst)
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	if req.Enabled && s.Engine == EngineCodex {
		return nil, errors.New("o controlo remoto só existe nas conversas com o Claude")
	}
	defer h.lockLive(s.ID)()
	if !req.Enabled {
		h.mu.Lock()
		delete(h.later, s.ID)
		h.mu.Unlock()
		if lv := h.liveOf(s.ID, inst); lv != nil {
			h.dropLive(lv)
			lv.shutdown()
			h.cfg.Log.Printf("controlo remoto desligado: projeto=%s sessão=%s", p.Name, s.ID)
		}
		// Lê-se de novo: enquanto se esperava pelo cadeado pode ter sido ligado.
		if cur, ok := h.cfg.Store.Session(s.ID); ok && cur.Remote != nil {
			h.cfg.Store.SetRemote(s.ID, nil)
		}
		return reply(map[string]any{"enabled": false})
	}
	// As mesmas validações de um pedido normal.
	if err := (ChatRequest{Session: s.ID, Model: req.Model, Effort: req.Effort, Mode: req.Mode, Scope: req.Scope}).options(&Turn{}); err != nil {
		return nil, err
	}
	if req.Memory != "" && req.Memory != MemoryRead {
		return nil, errors.New("memory inválido: use \"read\" ou nada")
	}
	conf := RemoteConf{Model: req.Model, Effort: req.Effort, Mode: req.Mode, Memory: req.Memory}
	self, kind := pr.Machine()
	if req.Machine != "" && req.Machine != self && req.Machine != MachineHub {
		m, ok := h.cfg.Store.Machine(req.Machine, inst)
		if !ok || m.Kind != KindDesktop {
			return nil, errors.New("máquina desconhecida nesta instância")
		}
		conf.Machine, conf.MachineWrite = m.ID, req.MachineWrite
	}

	h.mu.Lock()
	rt, running := h.running[s.ID]
	lv := h.live[s.ID]
	delete(h.later, s.ID) // manda o último pedido
	wait := running && rt.live == nil && rt.run != nil && req.WhenDone && (conf.Machine != "" || kind == KindMobile)
	if wait {
		h.later[s.ID] = &laterRemote{inst: inst, conf: conf}
	}
	h.mu.Unlock()
	if wait {
		h.cfg.Log.Printf("controlo remoto: liga quando o pedido acabar: projeto=%s sessão=%s", p.Name, s.ID)
		return reply(map[string]any{"enabled": false, "later": true})
	}
	if running && rt.live == nil {
		return nil, errors.New("esta conversa tem um pedido em curso: espera que acabe")
	}
	lc, scope, away := h.liveTools(context.Background(), lc, req.Scope, p, s.ID, conf)
	if lv != nil {
		_, names := agentTools(context.Background(), lc, scope, h.canCopy(modes[req.Mode]))
		same := strings.Join(names, ",") == lv.names && lv.conf.Model == conf.Model && lv.conf.Effort == conf.Effort && lv.conf.Mode == conf.Mode
		if same || lv.isBusy() {
			// O mesmo processo (a meio de um turno não se relança): só muda a
			// ligação por onde vão as ferramentas.
			lv.tools.retarget(lc, scope)
			// O papel na memória muda sem relançar: é conferido em cada chamada.
			lv.tools.mem.setRole(liveMemRole(conf))
			lv.mu.Lock()
			url := lv.url
			changed := lv.conf.Memory != conf.Memory || lv.conf.Machine != conf.Machine || lv.conf.MachineWrite != conf.MachineWrite
			lv.conf.Memory, lv.conf.Machine, lv.conf.MachineWrite = conf.Memory, conf.Machine, conf.MachineWrite
			saved := lv.conf
			lv.mu.Unlock()
			if changed {
				h.cfg.Store.SetRemote(s.ID, &saved)
			}
			return reply(map[string]any{"enabled": true, "url": url})
		}
	}
	lv, err := h.launchLive(lv, lc, scope, away, p, s, conf)
	if err != nil {
		return nil, err
	}
	return reply(map[string]any{"enabled": true, "url": lv.url})
}

// toolCount é o número de ferramentas do agent com que o processo arrancou.
func (lv *liveSession) toolCount() int {
	if lv.names == "" {
		return 0
	}
	return len(strings.Split(lv.names, ","))
}

// remoteWatch envia, enquanto o pedido durar, os eventos da conversa que não
// são de pedidos desta ligação: os turnos feitos no telemóvel ou no claude.ai.
// O primeiro é {"type":"compilot_remote","state":"on",...}; quando o controlo
// remoto acaba vem {"state":"off"} e o pedido termina.
func (h *Hub) remoteWatch(ctx context.Context, lc *link.Conn, inst string, data []byte, stream func([]byte) error) ([]byte, error) {
	var req struct {
		Session string `json:"session"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	lv := h.liveOf(req.Session, inst)
	if lv == nil {
		return reply(map[string]string{"state": "off"})
	}
	for {
		w := lv.watch(lc, stream)
		select {
		case <-w.gone:
			return reply(map[string]string{"state": "replaced"})
		case <-ctx.Done():
			lv.unwatch(lc, w)
			return nil, ctx.Err()
		case <-lv.done:
		}
		// O processo acabou. Se foi relançado, a vigia segue no novo.
		lv.mu.Lock()
		moved := lv.moved
		lv.mu.Unlock()
		if moved == nil {
			return reply(map[string]string{"state": "off"})
		}
		select {
		case <-moved:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if lv = h.liveOf(req.Session, inst); lv == nil {
			off, _ := json.Marshal(map[string]any{"type": "compilot_remote", "state": "off"})
			stream(off)
			return reply(map[string]string{"state": "off"})
		}
	}
}

// liveChat é um chat.send numa conversa em controlo remoto: a mensagem vai
// para o processo vivo e o pedido recebe os eventos até ao resultado dela.
func (h *Hub) liveChat(ctx context.Context, lc *link.Conn, inst string, lv *liveSession, req ChatRequest, stream func([]byte) error) ([]byte, error) {
	// O modo e as ferramentas pertencem ao processo (startLive).
	// Uma mensagem individual não pode trocar o âmbito pelo de leitura.
	if req.guestRO {
		return nil, errLiveGuestMode
	}
	if _, err := attachmentBlocks(req.Attachments); err != nil {
		return nil, err
	}
	stopped := make(chan struct{})
	var once sync.Once
	h.mu.Lock()
	if _, busy := h.running[lv.id]; busy {
		h.mu.Unlock()
		return nil, errLiveBusy
	}
	h.running[lv.id] = runningTurn{cancel: func() { once.Do(func() { close(stopped) }) }, instance: inst, project: lv.project.ID, live: lv}
	h.mu.Unlock()
	h.machines.bump()
	defer func() {
		h.mu.Lock()
		delete(h.running, lv.id)
		h.mu.Unlock()
		h.machines.bump()
	}()

	// Só um pedido do dono atualiza o papel guardado, que vale para o que
	// chegar pelo claude.ai e para quando o hub voltar a ligar o processo.
	lv.mu.Lock()
	if !req.Orchestrator && req.by == "" && lv.conf.Memory != req.Memory {
		lv.conf.Memory = req.Memory
		saved := lv.conf
		lv.mu.Unlock()
		h.cfg.Store.SetRemote(lv.id, &saved)
		lv.mu.Lock()
	}
	conf := lv.conf
	lv.mu.Unlock()
	if err := lv.switchModel(req); err != nil {
		return nil, err
	}
	// O papel base é o do dono; um pedido de convidado restringe-o até o
	// processo acabar esse trabalho (endTurn no resultado), e não até este
	// RPC voltar: um turno cancelado ou largado continua a correr.
	lv.tools.mem.setRole(liveMemRole(conf))

	uuid := NewSessionID()
	o, err := lv.own(lc, uuid, stream)
	if err != nil {
		return nil, err
	}
	if req.Orchestrator {
		lv.tools.mem.restrictOrchestrator(uuid)
	}
	if req.by != "" {
		lv.tools.mem.taint(guestOf(req), uuid)
		h.guestWrote(inst, lv.id, req.guestTrusted)
	}
	first, _ := json.Marshal(map[string]any{"type": "compilot_session", "session_id": lv.id, "remote_tools": lv.toolCount(), "live": true})
	stream(first)
	start := time.Now()
	lv.announce(req.Prompt, req.by)
	if err := lv.send(req.Prompt, req.Attachments, uuid); err != nil {
		lv.disown(o)
		lv.tools.mem.unsent(uuid)
		return nil, err
	}
	select {
	case res := <-o.done:
		h.cfg.Log.Printf("turno (controlo remoto): projeto=%s sessão=%s anexos=%d dur=%s erro=%v", lv.project.Name, lv.id, len(req.Attachments), time.Since(start).Round(time.Millisecond), res.IsError)
		return reply(res)
	case <-lv.done:
		return nil, errors.New("o processo do controlo remoto terminou a meio do pedido")
	case <-ctx.Done():
		lv.disown(o) // o COMPILOT foi-se; o turno continua no hub
		return nil, ctx.Err()
	case <-stopped:
		lv.interrupt()
		select {
		case <-o.done:
		case <-lv.done:
		case <-time.After(15 * time.Second):
			lv.disown(o)
		}
		return nil, errors.New("turno cancelado")
	}
}
