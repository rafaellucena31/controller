package relay

import (
	"context"
	"crypto/subtle"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// statusNoListener é o código de fecho enviado a um iniciador quando ninguém
// aparece na sala dentro do prazo.
const statusNoListener websocket.StatusCode = 4404

// HubConfig define os limites do servidor de relay.
type HubConfig struct {
	Token       string        // token exigido a todas as ligações
	MaxConns    int           // ligações simultâneas no total
	MaxWaiting  int           // ligações à espera por sala e por papel
	DialWait    time.Duration // quanto tempo um iniciador espera por alguém à escuta
	MaxFails    int           // tokens errados por IP antes do bloqueio
	FailWindow  time.Duration
	Lockout     time.Duration
	Log         *log.Logger
	Mem         *MemStore     // memória externa (conectores); nil = desligada
	pingEvery   time.Duration // só para testes
	pingTimeout time.Duration
}

func (c *HubConfig) setDefaults() {
	if c.MaxConns <= 0 {
		c.MaxConns = 256
	}
	if c.MaxWaiting <= 0 {
		c.MaxWaiting = 8
	}
	if c.DialWait <= 0 {
		c.DialWait = 15 * time.Second
	}
	if c.MaxFails <= 0 {
		c.MaxFails = 10
	}
	if c.FailWindow <= 0 {
		c.FailWindow = 5 * time.Minute
	}
	if c.Lockout <= 0 {
		c.Lockout = 10 * time.Minute
	}
	if c.Log == nil {
		c.Log = log.New(discard{}, "", 0)
	}
	if c.pingEvery <= 0 {
		c.pingEvery = 30 * time.Second
	}
	if c.pingTimeout <= 0 {
		c.pingTimeout = pingTimeout
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// Hub é o servidor de relay: um http.Handler que emparelha ligações por sala.
// Não interpreta nem guarda o conteúdo que passa.
type Hub struct {
	cfg HubConfig
	sem chan struct{}

	mu    sync.Mutex
	rooms map[string]*room
	fails map[string]*failEntry

	guests guestDoor // convidados dos links de coworking (ver cowork.go)
}

type room struct {
	listeners []*peer
	dialers   []*peer
}

type failEntry struct {
	n           int
	first       time.Time
	lockedUntil time.Time
}

type peer struct {
	ws      *websocket.Conn
	role    string
	room    string
	ctx     context.Context
	cancel  context.CancelFunc
	in      chan []byte   // mensagens recebidas desta ponta
	matched chan struct{} // fechado quando other fica definido
	ready   chan struct{} // fechado depois de "ready" ser enviado a esta ponta
	other   *peer
}

// NewHub cria o servidor de relay.
func NewHub(cfg HubConfig) *Hub {
	cfg.setDefaults()
	return &Hub{
		cfg:   cfg,
		sem:   make(chan struct{}, cfg.MaxConns),
		rooms: map[string]*room{},
		fails: map[string]*failEntry{},
	}
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok\n"))
		return
	}
	if h.serveMem(w, r) {
		return
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if h.servePage(w, r) || h.serveGuest(w, r, ip) {
		return
	}
	name, ok := strings.CutPrefix(r.URL.Path, "/v1/room/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if h.locked(ip) {
		http.Error(w, "bloqueado", http.StatusTooManyRequests)
		return
	}
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(tok), []byte(h.cfg.Token)) != 1 {
		if h.fail(ip) {
			h.cfg.Log.Printf("token errado de %s: IP bloqueado por %s", ip, h.cfg.Lockout)
		} else {
			h.cfg.Log.Printf("token errado de %s", ip)
		}
		time.Sleep(time.Second)
		http.Error(w, "não autorizado", http.StatusUnauthorized)
		return
	}
	role := r.URL.Query().Get("role")
	if !validRoom(name) || (role != roleListen && role != roleDial) {
		http.Error(w, "sala ou papel inválido", http.StatusBadRequest)
		return
	}
	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	default:
		http.Error(w, "limite de ligações atingido", http.StatusTooManyRequests)
		return
	}
	label := name
	if id, ok := strings.CutPrefix(name, shareRoomPrefix); ok && shareIDRe.MatchString(id) {
		label = shareRoomPrefix + id[:8] + "…"
	}
	h.attend(w, r, name, label, role, ip, h.cfg.DialWait)
}

// attend põe uma ligação já autorizada na sala, espera pela outra ponta e
// copia bytes até uma delas sair. label é o nome da sala no log.
func (h *Hub) attend(w http.ResponseWriter, r *http.Request, name, label, role, ip string, dialWait time.Duration) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(maxFrame)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &peer{
		ws: ws, role: role, room: name, ctx: ctx, cancel: cancel,
		in: make(chan []byte, 16), matched: make(chan struct{}), ready: make(chan struct{}),
	}
	go p.readLoop()
	go h.pingLoop(p)

	if !h.join(p) {
		ws.Close(websocket.StatusTryAgainLater, "sala cheia")
		return
	}
	h.cfg.Log.Printf("%s: %s entrou (%s)", label, role, ip)

	var wait <-chan time.Time
	if role == roleDial {
		t := time.NewTimer(dialWait)
		defer t.Stop()
		wait = t.C
	}
	select {
	case <-p.matched:
	case <-wait:
		if h.leave(p) {
			h.cfg.Log.Printf("%s: dial de %s sem ninguém à escuta", label, ip)
			if strings.HasPrefix(name, shareRoomPrefix) {
				// O convidado de um link não consegue ler o código de fecho (ver cmd/cowork-wasm).
				ws.Write(ctx, websocket.MessageText, []byte(guestNoHost))
			}
			ws.Close(statusNoListener, "ninguém à escuta")
			return
		}
		<-p.matched // foi emparelhado mesmo no limite do prazo
	case <-ctx.Done():
		if h.leave(p) {
			h.cfg.Log.Printf("%s: %s saiu antes de emparelhar (%s)", label, role, ip)
			return
		}
		<-p.matched
	}

	// Emparelhado. Avisa esta ponta e só depois deixa a outra escrever-lhe.
	q := p.other
	err = ws.Write(ctx, websocket.MessageText, []byte(readyMsg))
	close(p.ready)
	if err != nil {
		q.cancel()
		return
	}
	if role == roleDial {
		h.cfg.Log.Printf("%s: emparelhado (%s)", label, ip)
	}
	start := time.Now()
	n := p.pumpTo(q)
	q.cancel() // quando uma ponta termina, a outra é fechada
	q.ws.CloseNow()
	if role == roleDial {
		h.cfg.Log.Printf("%s: sessão terminada (%s, %s, %d bytes enviados pelo dial)",
			label, ip, time.Since(start).Round(time.Second), n)
	}
}

// readLoop lê sempre, mesmo antes do emparelhamento, para os pings terem resposta.
func (p *peer) readLoop() {
	defer p.cancel()
	defer close(p.in)
	for {
		typ, data, err := p.ws.Read(p.ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageBinary {
			continue
		}
		select {
		case p.in <- data:
		case <-p.ctx.Done():
			return
		}
	}
}

// pumpTo copia o que esta ponta envia para a outra. Devolve os bytes copiados.
func (p *peer) pumpTo(q *peer) (n int64) {
	select {
	case <-q.ready:
	case <-p.ctx.Done():
		return 0
	case <-q.ctx.Done():
		return 0
	}
	for {
		select {
		case data, ok := <-p.in:
			if !ok {
				return n
			}
			if err := q.ws.Write(q.ctx, websocket.MessageBinary, data); err != nil {
				return n
			}
			n += int64(len(data))
		case <-q.ctx.Done():
			return n
		}
	}
}

func (h *Hub) pingLoop(p *peer) {
	t := time.NewTicker(h.cfg.pingEvery)
	defer t.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-t.C:
			ctx, c := context.WithTimeout(p.ctx, h.cfg.pingTimeout)
			err := p.ws.Ping(ctx)
			c()
			if err != nil {
				p.cancel()
				p.ws.CloseNow()
				return
			}
		}
	}
}

// join põe p na sala, emparelhando-o logo se houver alguém do outro papel.
// Devolve false se a sala estiver cheia.
func (h *Hub) join(p *peer) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[p.room]
	if r == nil {
		r = &room{}
		h.rooms[p.room] = r
	}
	mine, theirs := &r.listeners, &r.dialers
	if p.role == roleDial {
		mine, theirs = &r.dialers, &r.listeners
	}
	for len(*theirs) > 0 {
		q := (*theirs)[0]
		*theirs = (*theirs)[1:]
		if q.ctx.Err() != nil {
			continue // já morreu enquanto esperava
		}
		p.other, q.other = q, p
		close(p.matched)
		close(q.matched)
		return true
	}
	if len(*mine) >= h.cfg.MaxWaiting {
		if len(r.listeners) == 0 && len(r.dialers) == 0 {
			delete(h.rooms, p.room)
		}
		return false
	}
	*mine = append(*mine, p)
	return true
}

// leave tira p da fila de espera. Devolve false se p já foi emparelhado.
func (h *Hub) leave(p *peer) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p.other != nil {
		return false
	}
	r := h.rooms[p.room]
	if r == nil {
		return true
	}
	list := &r.listeners
	if p.role == roleDial {
		list = &r.dialers
	}
	for i, q := range *list {
		if q == p {
			*list = append((*list)[:i], (*list)[i+1:]...)
			break
		}
	}
	if len(r.listeners) == 0 && len(r.dialers) == 0 {
		delete(h.rooms, p.room)
	}
	return true
}

func (h *Hub) locked(ip string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	e := h.fails[ip]
	return e != nil && time.Now().Before(e.lockedUntil)
}

// fail regista um token errado e devolve true se o IP ficou bloqueado agora.
func (h *Hub) fail(ip string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	if len(h.fails) > 4096 {
		for k, e := range h.fails {
			if now.Sub(e.first) > h.cfg.FailWindow && now.After(e.lockedUntil) {
				delete(h.fails, k)
			}
		}
	}
	e := h.fails[ip]
	if e == nil || now.Sub(e.first) > h.cfg.FailWindow {
		e = &failEntry{first: now}
		h.fails[ip] = e
	}
	e.n++
	if e.n >= h.cfg.MaxFails {
		e.lockedUntil = now.Add(h.cfg.Lockout)
		e.n, e.first = 0, now
		return true
	}
	return false
}
