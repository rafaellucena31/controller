package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	"app/internal/link"
	"app/internal/tools"
)

// O lado de quem entra por um link de coworking (ver cowork.go). Um convidado
// só chama os métodos guest.*, e nenhum deles recebe um projeto ou uma
// conversa: são sempre os do link.

var (
	// guestWait é quanto tempo as ferramentas de um pedido feito pelo link
	// esperam pela máquina do dono: só o bastante para uma falha de rede.
	guestWait = 90 * time.Second
	// maxGuestQueue é quanto pode estar por entregar a um convidado. Passado
	// isso a ligação dele fecha (ele volta e retoma): nunca atrasa o pedido.
	maxGuestQueue = 64 << 20
)

// guest é um browser ligado por um link.
type guest struct {
	h   *Hub
	s   *share
	raw net.Conn
	lc  *link.Conn

	// Com o mutex do cowork.
	in       bool // já se apresentou
	device   string
	watching bool
}

func (g *guest) register() {
	plain := func(fn func([]byte) ([]byte, error)) link.Handler {
		return func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) { return fn(data) }
	}
	g.lc.Handle("guest.hello", func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		return g.hello(ctx, data)
	})
	// Para a página saber se a ligação ainda está viva (ver app/src/cowork/conn.ts).
	g.lc.Handle("guest.ping", plain(func([]byte) ([]byte, error) { return []byte("{}"), nil }))
	g.lc.Handle("guest.watch", g.watch)
	g.lc.Handle("guest.send", plain(g.send))
	g.lc.Handle("guest.inject", plain(g.inject))
	g.lc.Handle("guest.cancel", plain(g.cancel))
	g.lc.Handle("guest.file", func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) { return g.file(ctx, data) })
	g.lc.Handle("guest.image", plain(g.image))
}

var (
	errShareGone    = errors.New("esta conversa já não existe")
	errShareOffline = errors.New("a máquina está desligada: pede ao dono que volte a ligar o assistente ao relay")
	errShareView    = errors.New("este link só deixa ver a conversa")
)

// place devolve a conversa do link e o projeto dela.
func (g *guest) place() (Session, Project, error) {
	s, ok := g.h.cfg.Store.Session(g.s.Session)
	if !ok {
		return Session{}, Project{}, errShareGone
	}
	p, ok := g.h.cfg.Store.Project(s.Project, g.s.Instance)
	if !ok {
		return Session{}, Project{}, errShareGone
	}
	return s, p, nil
}

// act devolve a máquina do dono a quem lhe pode pedir coisas.
func (g *guest) act() (*link.Conn, ShareOwner, error) {
	if g.s.Level != ShareFull {
		return nil, ShareOwner{}, errShareView
	}
	lc, give, ok := g.h.cowork.gate(g.s)
	if !ok {
		return nil, ShareOwner{}, errShareOffline
	}
	return lc, give, nil
}

// cleanDevice deixa só texto simples no nome que o browser dá de si.
func cleanDevice(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if rs := []rune(s); len(rs) > 40 {
		s = string(rs[:40])
	}
	if s == "" {
		return "browser"
	}
	return s
}

func (g *guest) hello(ctx context.Context, data []byte) ([]byte, error) {
	var req struct {
		Device string `json:"device"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	s, _, err := g.place()
	if err != nil {
		return nil, err
	}
	g.h.cowork.mu.Lock()
	first := !g.in
	if first {
		g.device, g.in = cleanDevice(req.Device), true
	}
	g.h.cowork.mu.Unlock()
	if first {
		g.h.cfg.Log.Printf("coworking: %s entrou pelo link %s (%s): sessão=%s", g.device, shortInstance(g.s.ID), g.s.Level, g.s.Session)
		g.h.cowork.bump()
	}
	engine := s.Engine
	if engine == "" {
		engine = "claude"
	}
	out := map[string]any{"engine": engine, "level": g.s.Level}
	if s.Engine == EngineCodex {
		if b, err := g.h.codexInfo(ctx); err == nil {
			out["codex"] = json.RawMessage(b)
		}
	}
	return reply(out)
}

// guestState é o que o convidado sabe da conversa em cada momento.
type guestState struct {
	Type   string `json:"type"` // "cowork_state"
	Title  string `json:"title"`
	Online bool   `json:"online"` // a máquina do dono está ligada
	Live   bool   `json:"live"`   // a conversa está em controlo remoto
	Guests int    `json:"guests"`
	Model  string `json:"model,omitempty"` // os do dono, quando o convidado não escolhe
	Effort string `json:"effort,omitempty"`
}

func (g *guest) state() []byte {
	st := guestState{Type: "cowork_state"}
	if s, _, err := g.place(); err == nil {
		st.Title = s.Title
	}
	var give ShareOwner
	_, give, st.Online = g.h.cowork.gate(g.s)
	st.Model, st.Effort = give.Model, give.Effort
	st.Live = g.h.liveOf(g.s.Session, g.s.Instance) != nil
	g.h.cowork.mu.Lock()
	st.Guests = len(g.s.guests)
	g.h.cowork.mu.Unlock()
	b, _ := json.Marshal(st)
	return b
}

// outbox guarda o que falta entregar a um convidado, para uma rede lenta do
// lado dele não atrasar o pedido nem os outros.
type outbox struct {
	mu   sync.Mutex
	q    [][]byte
	size int
	over bool
	wake chan struct{}
}

var errGuestSlow = errors.New("o convidado não está a acompanhar")

func newOutbox() *outbox { return &outbox{wake: make(chan struct{}, 1)} }

func (o *outbox) push(b []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.over {
		return errGuestSlow
	}
	if o.size+len(b) > maxGuestQueue {
		o.over, o.q, o.size = true, nil, 0
	} else {
		o.q = append(o.q, b)
		o.size += len(b)
	}
	select {
	case o.wake <- struct{}{}:
	default:
	}
	if o.over {
		return errGuestSlow
	}
	return nil
}

func (o *outbox) pushJSON(v any) error {
	b, _ := json.Marshal(v)
	return o.push(b)
}

// take espera pelo que houver para entregar.
func (o *outbox) take(ctx context.Context) ([][]byte, error) {
	for {
		o.mu.Lock()
		q, over := o.q, o.over
		o.q, o.size = nil, 0
		o.mu.Unlock()
		if over {
			return nil, errGuestSlow
		}
		if len(q) > 0 {
			return q, nil
		}
		select {
		case <-o.wake:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// watch envia ao convidado a conversa inteira e o que for acontecendo nela,
// venha o pedido de onde vier: o estado (cowork_state), o histórico
// (cowork_history), o início e o fim de cada pedido (cowork_turn, cowork_end)
// e, pelo meio, os eventos dele com o prefixo do canal dos convidados.
//
// Quem perdeu a ligação a meio de um pedido volta com turn e from (quantos
// eventos dele já tem) e continua daí, sem receber outra vez o histórico.
func (g *guest) watch(ctx context.Context, data []byte, stream func([]byte) error) ([]byte, error) {
	var req struct {
		Turn string `json:"turn"`
		From int    `json:"from"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	g.h.cowork.mu.Lock()
	ok := g.in && !g.watching
	if ok {
		g.watching = true
	}
	g.h.cowork.mu.Unlock()
	if !ok {
		return nil, errors.New("pedido fora de ordem")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := newOutbox()
	go func() { // o estado muda a qualquer altura, também a meio de um pedido
		last := ""
		for {
			ch := g.h.cowork.wait()
			if b := g.state(); string(b) != last {
				last = string(b)
				if out.push(b) != nil {
					return
				}
			}
			select {
			case <-ch:
			case <-ctx.Done():
				return
			}
		}
	}()
	go g.pump(ctx, out, req.Turn, req.From)
	for {
		q, err := out.take(ctx)
		if err != nil {
			if errors.Is(err, errGuestSlow) {
				g.h.cfg.Log.Printf("coworking: %s não acompanha a conversa: ligação cortada", g.device)
				g.raw.Close()
			}
			return nil, err
		}
		for _, b := range q {
			if err := stream(guestEvent(b)); err != nil {
				return nil, err
			}
		}
	}
}

// guestEvent troca só o type de topo, à saída, também na retoma. O original
// pode estar guardado no pedido e a ser lido ao mesmo tempo pelo dono.
func guestEvent(b []byte) []byte {
	const prefix = "compilot_"
	if !bytes.Contains(b, []byte(prefix)) {
		return b
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return b
	}
	for d.More() {
		key, err := d.Token()
		var value json.RawMessage
		if err != nil || d.Decode(&value) != nil {
			return b
		}
		if key != "type" {
			continue
		}
		if bytes.HasPrefix(value, []byte(`"`+prefix)) {
			start := int(d.InputOffset()) - len(value) + 1
			out := make([]byte, 0, len(b))
			out = append(out, b[:start]...)
			out = append(out, "hub_"...)
			return append(out, b[start+len(prefix):]...)
		}
		break
	}
	return b
}

// history envia a conversa até ao pedido em curso (se houver) e devolve o
// último pedido que já está nela.
func (g *guest) history(out *outbox) (last string, err error) {
	for try := 0; ; try++ {
		s, p, err := g.place()
		if err != nil {
			return "", err
		}
		run := g.h.runOf(s.ID, g.s.Instance, true)
		ended := run != nil && !run.running()
		msgs, err := g.h.messages(s, p)
		if err != nil {
			return "", err
		}
		now := g.h.runOf(s.ID, g.s.Instance, true)
		if (now != run || (run != nil && ended == run.running())) && try < 5 {
			continue // começou ou acabou um pedido enquanto se lia
		}
		switch {
		case run == nil:
		case ended:
			last = run.id
		case run.base >= 0 && len(msgs) > run.base:
			msgs = msgs[:run.base]
		}
		if msgs == nil {
			msgs = []Message{}
		}
		// As imagens que o modelo mostrou vêm nas respostas, como no COMPILOT; as
		// do pedido em curso chegam com os eventos dele.
		msgs = withImages(msgs, g.h.sessionImages(s.ID), run != nil && !ended)
		return last, out.pushJSON(map[string]any{"type": "cowork_history", "messages": msgs})
	}
}

// pump segue a conversa: cada pedido, um a seguir ao outro, e o processo vivo
// enquanto ela estiver em controlo remoto.
func (g *guest) pump(ctx context.Context, out *outbox, turn string, from int) {
	h, sid, inst := g.h, g.s.Session, g.s.Instance
	last := ""
	if r := h.runOf(sid, inst, true); turn == "" || r == nil || r.id != turn {
		turn = ""
		var err error
		if last, err = g.history(out); err != nil {
			out.pushJSON(map[string]any{"type": "cowork_error", "error": err.Error()})
		}
	}
	for ctx.Err() == nil {
		ch := h.cowork.wait()
		if lv := h.liveOf(sid, inst); lv != nil {
			w := lv.watch(g.lc, out.push)
			select {
			case <-lv.done:
			case <-ctx.Done():
			}
			lv.unwatch(g.lc, w)
			if r := h.runOf(sid, inst, true); r != nil && !r.running() {
				last = r.id
			}
			continue
		}
		r := h.runOf(sid, inst, true)
		if r == nil || r.id == last {
			select {
			case <-ch:
			case <-ctx.Done():
			}
			continue
		}
		last = r.id
		if r.id != turn {
			from = 0
			out.pushJSON(map[string]any{"type": "cowork_turn", "turn": r.id, "prompt": r.prompt, "started": r.started, "by": r.by})
		}
		turn = ""
		res, err := r.followAs(ctx, g, from, out.push)
		if ctx.Err() != nil {
			return
		}
		end := map[string]any{"type": "cowork_end", "turn": r.id}
		if err != nil {
			end["error"] = err.Error()
		} else {
			end["result"] = json.RawMessage(res)
		}
		out.pushJSON(end)
	}
}

// send faz um pedido na conversa do link. Responde assim que ele começa: o
// resto chega por guest.watch, como a toda a gente.
func (g *guest) send(data []byte) ([]byte, error) {
	var in struct {
		Prompt      string       `json:"prompt"`
		Model       string       `json:"model"`
		Effort      string       `json:"effort"`
		Mode        string       `json:"mode"` // "bypassPermissions" (omissão), "readonly" ou "plan"
		Attachments []Attachment `json:"attachments"`
	}
	if err := decode(data, &in); err != nil {
		return nil, err
	}
	lc, give, err := g.act()
	if err != nil {
		return nil, err
	}
	s, p, err := g.place()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return nil, errors.New("pedido vazio")
	}
	req := ChatRequest{
		Project: p.ID, Session: s.ID, Prompt: in.Prompt, Model: orElse(in.Model, give.Model), Effort: orElse(in.Effort, give.Effort),
		Attachments: in.Attachments, Detach: true, by: g.device, wait: guestWait,
		guestTrusted: g.h.trusted(g.s), guestLink: g.s,
	}
	switch in.Mode {
	case "", "bypassPermissions":
		req.Scope = give.Scope
	case "readonly":
		req.Scope, req.guestRO = give.ReadScope, true
	case "plan":
		req.Scope, req.Mode, req.guestRO = give.ReadScope, "plan", true
	default:
		return nil, errors.New("modo inválido")
	}
	g.h.cfg.Log.Printf("coworking: pedido de %s pelo link %s: sessão=%s", g.device, shortInstance(g.s.ID), s.ID)

	// O pedido corre sem ninguém à espera dele aqui: só se quer saber se começou.
	started := make(chan struct{})
	var once sync.Once
	first := func([]byte) error { once.Do(func() { close(started) }); return nil }
	failed := make(chan error, 1)
	go func() {
		var err error
		if lv := g.h.liveOf(s.ID, g.s.Instance); lv != nil {
			_, err = g.h.liveChat(context.Background(), nil, g.s.Instance, lv, req, first)
		} else {
			_, err = g.h.chat(context.Background(), lc, g.s.Instance, req, first)
		}
		failed <- err
	}()
	select {
	case <-started:
	case err := <-failed:
		if err != nil {
			return nil, err
		}
	}
	return reply(map[string]bool{"started": true})
}

func orElse(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

// inject entrega uma mensagem ao pedido em curso (ver chatInject).
func (g *guest) inject(data []byte) ([]byte, error) {
	if _, _, err := g.act(); err != nil {
		return nil, err
	}
	var in InjectRequest
	if err := decode(data, &in); err != nil {
		return nil, err
	}
	var m struct {
		Mode string `json:"mode"`
	}
	if err := decode(data, &m); err != nil {
		return nil, err
	}
	switch m.Mode {
	case "", "bypassPermissions":
	case "readonly", "plan":
		in.readonly = true // a memória fica só de leitura até esse turno acabar
	default:
		return nil, errors.New("modo inválido")
	}
	in.Session, in.by, in.trusted, in.link = g.s.Session, g.device, g.h.trusted(g.s), g.s
	return g.h.injectTurn(g.s.Instance, in)
}

func (g *guest) cancel([]byte) ([]byte, error) {
	if g.s.Level != ShareFull {
		return nil, errShareView
	}
	data, _ := json.Marshal(map[string]string{"session": g.s.Session})
	return g.h.chatCancel(g.s.Instance, data)
}

// guestFileOps são as operações do agent que o convidado pode usar para trazer
// e levar ficheiros. Correm com o bilhete do link, na máquina do dono.
var guestFileOps = map[string]string{
	"list": "list_dir", "stat": tools.TransferPrefix + "stat", "read": tools.TransferPrefix + "read",
	"begin": tools.TransferPrefix + "begin", "write": tools.TransferPrefix + "write",
	"commit": tools.TransferPrefix + "commit", "abort": tools.TransferPrefix + "abort",
}

// image dá um bloco de uma imagem que o modelo mostrou na conversa do link
// (como image.get). Só as desta conversa: o link não abre as outras do dono.
func (g *guest) image(data []byte) ([]byte, error) {
	var req struct {
		ID string `json:"id"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	s, _, err := g.place()
	if err != nil {
		return nil, err
	}
	for _, img := range g.h.sessionImages(s.ID) {
		if img.ID == req.ID {
			return g.h.imageGet(g.s.Instance, data)
		}
	}
	return nil, errors.New("imagem desconhecida")
}

func (g *guest) file(ctx context.Context, data []byte) ([]byte, error) {
	var in struct {
		Op   string          `json:"op"`
		Args json.RawMessage `json:"args"`
	}
	if err := decode(data, &in); err != nil {
		return nil, err
	}
	name := guestFileOps[in.Op]
	if name == "" {
		return nil, errors.New("operação desconhecida")
	}
	lc, give, err := g.act()
	if err != nil {
		return nil, err
	}
	text, isErr := callAgentTool(ctx, lc, give.Scope, name, in.Args)
	if isErr {
		return nil, errors.New(strings.TrimPrefix(text, "error: "))
	}
	if what := map[string]string{"stat": "leu", "commit": "gravou"}[in.Op]; what != "" {
		var a tools.TransferArgs
		json.Unmarshal(in.Args, &a)
		g.h.cfg.Log.Printf("coworking: %s %s pelo link %s o ficheiro %s", g.device, what, shortInstance(g.s.ID), a.Path)
	}
	if in.Op == "list" {
		return reply(map[string]string{"text": text})
	}
	return []byte(text), nil
}
