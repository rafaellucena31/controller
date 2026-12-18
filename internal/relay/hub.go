package relay

import (
	"context"
	"crypto/subtle"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// statusNoListener é o código de fecho enviado a um iniciador quando ninguém
// aparece na sala dentro do prazo.
const statusNoListener websocket.StatusCode = 4404

// statusPeerDropped só existe no caminho antigo. No túnel, a queda
// segue cifrada numa mensagem de controlo.
const statusPeerDropped websocket.StatusCode = 4502

// HubConfig define os limites do servidor de relay.
type HubConfig struct {
	Token      string        // token das ligações que não são de convidados
	MaxConns   int           // ligações simultâneas no total
	MaxWaiting int           // ligações à espera por sala e por papel
	DialWait   time.Duration // quanto tempo um iniciador espera por alguém à escuta
	MaxFails   int           // tokens errados por IP antes do bloqueio
	FailWindow time.Duration
	Lockout    time.Duration
	Log        *log.Logger
	Mem        *MemStore // memória externa (conectores); nil = desligada
	// MemWrap envolve o tratamento dos pedidos da memória que chegam pelo
	// túnel (só para testes: contar pedidos, perder respostas).
	MemWrap func(http.Handler) http.Handler
	// LegacyRooms ainda aceita as salas pelo caminho antigo (/v1/room, com o
	// token à vista no cabeçalho), para os clientes por atualizar. Os novos
	// usam sempre o túnel.
	LegacyRooms bool
	// TunnelMemory é a memória (bytes) para os pacotes da memória externa em
	// todos os túneis juntos: pedidos a chegar e respostas por enviar.
	TunnelMemory int64
	// TrustedProxies são os proxies (IPs ou redes) à frente do relay: atrás
	// deles, o IP de quem liga (para o limitador) sai do X-Forwarded-For.
	// Validar antes com CheckProxies.
	TrustedProxies []string
	pingEvery      time.Duration // só para testes
	pingTimeout    time.Duration
	tunnelWrite    time.Duration    // prazo de uma escrita no túnel
	budgetWait     time.Duration    // quanto o início de um pacote espera por memória
	grace          time.Duration    // margem do fecho (testes)
	handshake      time.Duration    // prazo do handshake do túnel (0: tunnelHandshake)
	guestNow       func() time.Time // relógio do registo de chaves (testes)
}

func (c *HubConfig) setDefaults() {
	if c.guestNow == nil {
		c.guestNow = time.Now
	}
	if c.TunnelMemory <= 0 {
		c.TunnelMemory = 256 << 20
	}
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
	if c.tunnelWrite <= 0 {
		c.tunnelWrite = 30 * time.Second
	}
	if c.budgetWait <= 0 {
		c.budgetWait = 20 * time.Second
	}
	if c.handshake <= 0 {
		c.handshake = tunnelHandshake
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// Hub é o servidor de relay: um http.Handler que emparelha ligações por sala.
// Não interpreta nem guarda o conteúdo que passa.
type Hub struct {
	cfg HubConfig
	sem chan struct{}

	mu        sync.Mutex
	rooms     map[string]*room
	guestKeys map[guestKey]*guestRegistration
	fails     *failTable

	page   *webPage
	guests guestDoor // convidados dos links de coworking (ver cowork.go)

	mem       http.Handler // os pedidos da memória, já decifrados (ver memtunnel.go)
	tunBudget *tunBudget   // a memória dos pacotes da memória, em todos os túneis
	proxies   proxyList    // os proxies de confiança (HubConfig.TrustedProxies)
}

type room struct {
	listeners []*peer
	dialers   []*peer
}

type peer struct {
	key      *guestKey
	link     peerLink
	role     string
	room     string
	ctx      context.Context
	cancel   context.CancelFunc
	in       chan []byte   // mensagens recebidas desta ponta
	matched  chan struct{} // fechado quando other fica definido
	ready    chan struct{} // fechado depois de "ready" ser enviado a esta ponta
	readyErr error         // publicado antes de fechar ready
	drained  chan struct{} // fechado quando a outra ponta acabou de lhe escrever e a fechou
	other    *peer
	ended    atomic.Bool // a leitura acabou com o fecho limpo da ponta (escrito antes de fechar in)
}

// NewHub cria o servidor de relay.
func NewHub(cfg HubConfig) *Hub {
	cfg.setDefaults()
	h := &Hub{
		page:      loadWeb(),
		cfg:       cfg,
		sem:       make(chan struct{}, cfg.MaxConns),
		rooms:     map[string]*room{},
		guestKeys: make(map[guestKey]*guestRegistration),
		fails:     newFailTable(cfg.MaxFails, cfg.FailWindow, cfg.Lockout),
	}
	h.mem = http.HandlerFunc(h.memInner)
	h.tunBudget = newTunBudget(cfg.TunnelMemory, cfg.budgetWait)
	h.proxies, _ = parseProxies(cfg.TrustedProxies) // já validados (CheckProxies)
	if cfg.MemWrap != nil {
		h.mem = cfg.MemWrap(h.mem)
	}
	return h
}

// HTTPServer limita também os pedidos tratados pelo próprio net/http e a
// espera entre pedidos. O Hijack retira os prazos ao entregar a ligação.
func HTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Abrange também as recusas anteriores ao upgrade. Hijack retira
	// estes prazos quando o WebSocket toma a ligação.
	rc := http.NewResponseController(w)
	dl := time.Now().Add(30 * time.Second)
	rc.SetReadDeadline(dl)
	rc.SetWriteDeadline(dl)
	if r.URL.Path == "/healthz" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok\n"))
		return
	}
	ip := h.clientIP(r)
	if r.URL.Path == TunnelPath && r.Method == http.MethodGet &&
		hasToken(r.Header, "Upgrade", "websocket") && hasToken(r.Header, "Connection", "upgrade") {
		h.serveTunnel(w, r)
		return
	}
	if h.servePage(w, r) || h.serveGuest(w, r, ip) {
		return
	}
	name, ok := strings.CutPrefix(r.URL.Path, "/v1/room/")
	if !ok || !h.cfg.LegacyRooms {
		http.NotFound(w, r)
		return
	}
	if h.fails.locked(ip) {
		http.Error(w, "bloqueado", http.StatusTooManyRequests)
		return
	}
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(tok), []byte(h.cfg.Token)) != 1 {
		if h.fails.fail(ip) {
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
	label := h.roomLabel(name)
	h.cfg.Log.Printf("%s: %s pelo caminho antigo, com o token à vista (%s): atualiza esse cliente", label, role, ip)
	h.attend(w, r, name, label, role, ip, h.cfg.DialWait)
}

func hasToken(h http.Header, name, want string) bool {
	for _, v := range h.Values(name) {
		for token := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(token), want) {
				return true
			}
		}
	}
	return false
}

// attend põe uma ligação já autorizada na sala, espera pela outra ponta e
// copia bytes até uma delas sair. label é o nome da sala no log.
func (h *Hub) attend(w http.ResponseWriter, r *http.Request, name, label, role, ip string, dialWait time.Duration) {
	if !beforeUpgrade(w, r, 30*time.Second) {
		return
	}
	end, err := acceptWS(w, r)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); end.closeNow() }()
	h.meet(ctx, cancel, wsLink{end: end, ws: end.ws, guest: strings.HasPrefix(name, shareRoomPrefix)}, name, label, role, ip, dialWait)
}

// peerLink é o transporte de uma ponta: o WebSocket do caminho antigo
// (wsLink), ou o túnel cifrado (tunLink, em roomtunnel.go).
type peerLink interface {
	read(ctx context.Context) ([]byte, error)  // a próxima mensagem de dados; io.EOF só no fecho limpo da ponta
	write(ctx context.Context, b []byte) error // uma mensagem de dados
	ready(ctx context.Context) error           // diz à ponta que foi emparelhada
	refuse(ctx context.Context, status int)    // recusa antes do emparelhamento
	ping(ctx context.Context) error
	close()    // fecho limpo: o que já foi escrito chega lá (com prazo)
	drop()     // como close, mas diz à ponta que a outra caiu (não acabou)
	closeNow() // corta já
}

// wsLink é uma ponta pelo caminho antigo (/v1/room, /v1/guest).
type wsLink struct {
	end   wsEnd
	ws    *websocket.Conn
	guest bool // o convidado de um link não lê o código de fecho (ver cmd/cowork-wasm)
}

func (l wsLink) read(ctx context.Context) ([]byte, error) {
	for {
		typ, data, err := l.ws.Read(ctx)
		if err != nil {
			if s := websocket.CloseStatus(err); s == websocket.StatusNormalClosure || s == websocket.StatusGoingAway {
				return nil, io.EOF
			}
			return nil, err
		}
		if typ == websocket.MessageBinary {
			return data, nil
		}
	}
}

func (l wsLink) write(ctx context.Context, b []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second) // uma escrita que não acaba corta a ligação
	defer cancel()
	return l.ws.Write(ctx, websocket.MessageBinary, b)
}

func (l wsLink) ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return l.ws.Write(ctx, websocket.MessageText, []byte(readyMsg))
}

func (l wsLink) refuse(ctx context.Context, status int) {
	if status == http.StatusTooManyRequests {
		l.end.close(websocket.StatusTryAgainLater)
		return
	}
	if l.guest {
		wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		l.ws.Write(wctx, websocket.MessageText, []byte(guestNoHost))
		cancel()
	}
	l.end.close(statusNoListener)
}

func (l wsLink) ping(ctx context.Context) error { return l.ws.Ping(ctx) }
func (l wsLink) close()                         { l.end.close(websocket.StatusNormalClosure) }
func (l wsLink) drop()                          { l.end.close(statusPeerDropped) }
func (l wsLink) closeNow()                      { l.end.closeNow() }

// meet põe uma ponta já autorizada na sala, espera pela outra e copia as
// mensagens até uma delas sair. ctx é a vida desta ponta (cancel fecha-a).
func (h *Hub) meet(ctx context.Context, cancel context.CancelFunc, l peerLink, name, label, role, ip string, dialWait time.Duration) {
	p := &peer{
		link: l, role: role, room: name, ctx: ctx, cancel: cancel,
		in: make(chan []byte, 4), matched: make(chan struct{}), ready: make(chan struct{}),
		drained: make(chan struct{}),
	}
	if tl, ok := l.(*tunLink); ok {
		p.key = tl.key
	}
	go p.readLoop()
	go h.pingLoop(p)

	if status := h.join(p); status != http.StatusOK {
		l.refuse(ctx, status)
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
			l.refuse(ctx, http.StatusNotFound)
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
	p.readyErr = l.ready(ctx)
	close(p.ready)
	<-q.ready // nem o fim pode sair antes do aviso ao destino
	start := time.Now()
	var n int64
	var drained bool
	if p.readyErr == nil && q.readyErr == nil {
		if role == roleDial {
			h.cfg.Log.Printf("%s: emparelhado (%s)", label, ip)
		}
		n, drained = p.pumpTo(q)
	}
	// Quando uma ponta termina, a outra é fechada: com o fecho limpo, para
	// o que já lhe foi escrito (as escritas são síncronas) lá chegar. Se esta
	// ponta não acabou com o seu fecho limpo (caiu, mandou lixo, não recebeu
	// o aviso), a outra fica a saber que a sessão não acabou bem.
	if drained && p.ended.Load() {
		q.link.close()
	} else {
		q.link.drop()
	}
	q.cancel()
	close(q.drained)
	if p.readyErr == nil && role == roleDial {
		h.cfg.Log.Printf("%s: sessão terminada (%s, %s, %d bytes enviados pelo dial)",
			label, ip, time.Since(start).Round(time.Second), n)
	}
	// Esta ponta só sai (e é cortada por quem a chamou) depois de a outra
	// lhe ter escrito tudo e a ter fechado.
	<-p.drained
}

// readLoop lê sempre, mesmo antes do emparelhamento, para os pings terem resposta.
func (p *peer) readLoop() {
	defer p.cancel()
	defer close(p.in)
	for {
		data, err := p.link.read(p.ctx)
		if err != nil {
			p.ended.Store(err == io.EOF) // um ctx cancelado dá outro erro, nunca io.EOF
			return
		}
		select {
		case p.in <- data:
		case <-p.ctx.Done():
			return
		}
	}
}

// pumpTo entrega a fila até ao fim, mesmo se a origem já terminou.
// Uma falha de escrita ou a saída do destino interrompe o escoamento.
func (p *peer) pumpTo(q *peer) (n int64, drained bool) {
	for {
		select {
		case data, ok := <-p.in:
			if !ok {
				return n, q.ctx.Err() == nil
			}
			if q.ctx.Err() != nil || q.link.write(q.ctx, data) != nil {
				return n, false
			}
			n += int64(len(data))
		case <-q.ctx.Done():
			return n, false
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
			err := p.link.ping(ctx)
			c()
			if err != nil {
				p.cancel()
				p.link.closeNow()
				return
			}
		}
	}
}

// join põe p na sala, emparelhando-o logo se houver alguém do outro papel.
// Devolve o código da admissão ou da recusa.
func (h *Hub) join(p *peer) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[p.room]
	if r == nil {
		r = &room{}
	}
	mine, theirs := &r.listeners, &r.dialers
	if p.role == roleDial {
		mine, theirs = &r.dialers, &r.listeners
	}
	defer func() {
		if len(r.listeners) == 0 && len(r.dialers) == 0 {
			delete(h.rooms, p.room)
		}
	}()
	match := -1
	for i := 0; i < len(*theirs); {
		q := (*theirs)[i]
		if q.ctx.Err() != nil {
			*theirs = slices.Delete(*theirs, i, i+1)
			h.unparkKey(q)
			continue // já morreu enquanto esperava
		}
		dial, listener := p, q
		if p.role == roleListen {
			dial, listener = q, p
		}
		if compatible(dial, listener) {
			match = i
			break
		}
		i++
	}
	if match < 0 && len(*mine) >= h.cfg.MaxWaiting {
		return http.StatusTooManyRequests
	}
	if p.key != nil {
		if status := h.admitKey(p); status != http.StatusOK {
			return status
		}
	}
	if match >= 0 {
		q := (*theirs)[match]
		*theirs = slices.Delete(*theirs, match, match+1)
		h.unparkKey(q)
		h.unparkKey(p)
		p.other, q.other = q, p
		close(p.matched)
		close(q.matched)
		return http.StatusOK
	}
	*mine = append(*mine, p)
	h.rooms[p.room] = r
	return http.StatusOK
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
			*list = slices.Delete(*list, i, i+1) // limpa a última posição
			h.unparkKey(p)
			break
		}
	}
	if len(r.listeners) == 0 && len(r.dialers) == 0 {
		delete(h.rooms, p.room)
	}
	return true
}
