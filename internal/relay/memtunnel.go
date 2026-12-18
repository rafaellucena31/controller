package relay

// Túnel cifrado do relay. Por fora só se vê o upgrade de um WebSocket para
// um caminho fixo (TunnelPath), sem token, sem id e sem cabeçalhos com
// segredos. Por dentro corre o canal secure (Noise NNpsk0, com segredo para
// a frente). Com a chave de um convidado, entra logo na sala do link.
// Com a chave do token, o primeiro pacote diz o que é o túnel: uma sala
// (roomtunnel.go) ou pedidos da memória externa, cada um num pacote cifrado
// (o método, o caminho, os tokens e o corpo), tratados com o mesmo código
// das rotas /v1/mem e respondidos noutro pacote, com o mesmo id: vários
// pedidos podem estar no ar na mesma ligação. O formato dos pacotes está em
// internal/tunnelwire.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"app/internal/memshare"
	"app/internal/secure"
	"app/internal/tunnelwire"
	"github.com/coder/websocket"
)

// TunnelPath é o único caminho do túnel. Fixo e sem nada que identifique
// quem liga ou o que vai fazer.
const TunnelPath = tunnelwire.Path

const (
	tunnelHandshake = 15 * time.Second   // prazo do handshake
	tunnelIdle      = 3 * time.Minute    // prazo de cada pacote, e o de um túnel parado
	tunnelParallel  = 4                  // pedidos tratados ao mesmo tempo, por túnel
	tunnelMaxHead   = tunnelwire.MaxHead // cabeçalho de um pacote
	// tunnelSmallAnswer é o maior corpo de resposta de um pedido que muda o
	// estado (POST, PUT, DELETE): fica fora do orçamento.
	tunnelSmallAnswer = 64 << 10
	tunnelSlack       = 1 << 20 // folga do pacote sobre o maior corpo
)

type tunnelHead = tunnelwire.Head

func tunnelKey(token string) []byte { return tunnelwire.Key(token) }

func encodePacket(h tunnelHead, body []byte) ([]byte, error) { return tunnelwire.Encode(h, body) }

func decodePacket(p []byte) (tunnelHead, []byte, error) { return tunnelwire.Decode(p) }

// Os cabeçalhos que passam no túnel, num sentido e no outro.
var (
	tunnelReqHeaders  = []string{"Authorization", memWriteHeader, "If-None-Match"}
	tunnelRespHeaders = []string{memshare.HeaderMem, "Content-Type", "ETag", "Retry-After"}
)

// memMethod diz se o método é de um pedido da memória.
func memMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

// MemHandler é o tratamento dos pedidos da memória, sem o túnel (com o
// HubConfig.MemWrap, se houver). O ServeHTTP público nunca o serve: só o
// túnel e os testes o chamam.
func (h *Hub) MemHandler() http.Handler { return h.mem }

func (h *Hub) memInner(w http.ResponseWriter, r *http.Request) {
	if !h.serveMem(w, r) {
		http.NotFound(w, r)
	}
}

var errTunnelBudget = errors.New("relay: sem memória para o pacote")

// tunBudget limita a memória dos pacotes da memória externa em todos os
// túneis juntos: os pedidos que se leem e as respostas por enviar.
//
// Só espera quem não guarda nada: o início de um pacote. Quem já guarda
// memória (o resto de um pacote a meio, a resposta de um pedido) nunca
// espera: ou há, ou falha logo (o túnel fecha; a resposta vira «ocupado»).
// Assim nunca ficam uns à espera dos outros.
type tunBudget struct {
	mu        sync.Mutex
	used, max int64
	peak      int64         // o máximo que chegou a estar em uso (testes)
	wait      time.Duration // quanto se espera pelo início de um pacote
	wake      chan struct{} // fechado (e trocado) a cada libertação
}

func newTunBudget(max int64, wait time.Duration) *tunBudget {
	return &tunBudget{max: max, wait: wait, wake: make(chan struct{})}
}

// take reserva n bytes; espera até b.wait por eles.
func (b *tunBudget) take(ctx context.Context, n int64) error {
	if n > b.max {
		return errTunnelBudget
	}
	var timeout <-chan time.Time
	for {
		b.mu.Lock()
		if b.used+n <= b.max {
			b.used += n
			b.peak = max(b.peak, b.used)
			b.mu.Unlock()
			return nil
		}
		wake := b.wake
		b.mu.Unlock()
		if timeout == nil {
			t := time.NewTimer(b.wait)
			defer t.Stop()
			timeout = t.C
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout:
			return errTunnelBudget
		}
	}
}

// tryTake reserva n bytes se os houver, sem esperar.
func (b *tunBudget) tryTake(n int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used+n > b.max {
		return false
	}
	b.used += n
	b.peak = max(b.peak, b.used)
	return true
}

func (b *tunBudget) give(n int64) {
	if n == 0 {
		return
	}
	b.mu.Lock()
	b.used -= n
	close(b.wake)
	b.wake = make(chan struct{})
	b.mu.Unlock()
}

func (b *tunBudget) peakUse() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.peak
}

func (b *tunBudget) inUse() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// serveTunnel aceita um túnel: upgrade, handshake e depois os pacotes. Um
// handshake falhado pela chave conta no limitador do IP (o mesmo das salas).
//
// As escritas são síncronas (só acabam quando o WebSocket as escreveu), e o
// fim normal fecha o WebSocket com o fecho limpo: o que foi escrito chega à
// outra ponta antes do fecho.
func (h *Hub) serveTunnel(w http.ResponseWriter, r *http.Request) {
	// Sem TLS local a origem externa pode ser HTTPS. Nesse caso fica
	// a verificação de autoridade do websocket.Accept.
	if r.TLS != nil {
		origins := r.Header.Values("Origin")
		if len(origins) > 1 || len(origins) == 1 && !strings.EqualFold(origins[0], "https://"+r.Host) {
			http.Error(w, "origem inválida", http.StatusForbidden)
			return
		}
	}
	if !beforeUpgrade(w, r, h.cfg.handshake) {
		return
	}
	ip := h.clientIP(r)
	if h.fails.locked(ip) {
		http.Error(w, "bloqueado", http.StatusTooManyRequests)
		return
	}
	general := true
	select {
	case h.sem <- struct{}{}:
		defer func() {
			if general {
				<-h.sem
			}
		}()
	default:
		http.Error(w, "limite de ligações atingido", http.StatusTooManyRequests)
		return
	}
	end, err := acceptWS(w, r)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	end.grace = h.cfg.grace
	raw := end.hard(websocket.NetConn(ctx, end.ws, websocket.MessageBinary))
	end.ws.SetReadLimit(maxFrame) // depois do NetConn, que o tira
	// No fim, tudo o que tinha de sair já saiu (e com o fecho limpo).
	defer func() { cancel(); end.closeNow() }()

	dl := time.Now().Add(h.cfg.handshake)
	raw.SetWriteDeadline(dl)
	raw.limitRead(dl)
	keys, rooms := h.tunnelKeys()
	sc, which, err := secure.ServerAny(raw, keys)
	if err != nil {
		if errors.Is(err, secure.ErrAuth) {
			if h.fails.fail(ip) {
				h.cfg.Log.Printf("túnel: chave errada de %s: IP bloqueado por %s", ip, h.cfg.Lockout)
			} else {
				h.cfg.Log.Printf("túnel: chave errada de %s", ip)
			}
			end.close(websocket.StatusNormalClosure)
		}
		return
	}
	// O prazo do handshake acaba aqui; o primeiro pacote tem o de qualquer
	// pacote (um primeiro pedido grande numa rede lenta pode demorar).
	raw.SetDeadline(time.Time{})
	if which != 0 {
		key := guestKey(keys[which])
		l := &tunLink{key: &key, end: end, raw: raw, sc: sc, wto: h.cfg.tunnelWrite}
		leave, ok := h.guests.enter(ip)
		if !ok {
			l.finish(http.StatusTooManyRequests)
			return
		}
		defer leave()
		<-h.sem
		general = false
		// Não há pedido inicial: desde o primeiro byte só se lê a sala.
		sc.MaxMessage = roomChunk + 1
		name := rooms[which]
		h.meet(ctx, cancel, l, name, h.roomLabel(name), roleDial, ip)
		return
	}
	sc.MaxMessage = h.tunnelMaxMessage()
	t := &tunServer{h: h, ctx: ctx, cancel: cancel, end: end, sc: sc, raw: raw, up: r}
	first, charged, err := t.read(true)
	if err != nil {
		return
	}
	head, body, err := decodePacket(first)
	if err != nil {
		h.tunBudget.give(charged)
		h.cfg.Log.Printf("túnel: pacote inválido de %s; a fechar", ip)
		return
	}
	switch {
	case head.Method == tunnelRoomMethod:
		h.tunBudget.give(charged)
		h.tunnelRoom(ctx, cancel, end, raw, sc, head, body, ip)
	case memMethod(head.Method) && head.Status == 0:
		t.loop(head, body, charged)
	default:
		// Um pedido que este relay não conhece (de um cliente mais novo).
		h.tunBudget.give(charged)
		t.write(mustHead(tunnelHead{ID: head.ID, Status: http.StatusNotImplemented}))
		t.close()
	}
}

func mustHead(h tunnelHead) []byte {
	b, err := tunnelwire.EncodeHead(h)
	if err != nil {
		panic(err) // só com cabeçalhos que o relay não faz
	}
	return b
}

// tunnelMaxMessage é o maior pacote que o relay aceita: o maior corpo que a
// memória aceita, mais a folga do cabeçalho.
func (h *Hub) tunnelMaxMessage() int {
	n := int64(64 << 10)
	if s := h.cfg.Mem; s != nil {
		n = max(s.cfg.MaxBlob, s.cfg.MaxManifest)
	}
	return int(n) + tunnelSlack
}

// tunServer é o lado do relay de um túnel da memória.
type tunServer struct {
	h      *Hub
	ctx    context.Context
	cancel context.CancelFunc
	end    wsEnd
	sc     *secure.Conn
	raw    *hardConn
	up     *http.Request // o upgrade: o IP e o X-Forwarded-For de cada pedido
	wmu    sync.Mutex
	once   sync.Once
}

// read lê um pacote, descontando-o do orçamento à medida que cresce. Só o
// início espera por memória; o resto, se não houver, fecha o túnel. O
// início do primeiro pacote não conta: é pequeno (um registo) e já está
// contado na vaga da ligação, e assim uma sala abre sempre.
func (t *tunServer) read(first bool) ([]byte, int64, error) {
	t.raw.limitRead(time.Now().Add(tunnelIdle))
	defer t.raw.SetReadDeadline(time.Time{})
	var charged int64
	start := true
	msg, err := t.sc.ReadMessageCharged(func(n int) error {
		defer func() { start = false }()
		switch {
		case start && first:
			return nil
		case start:
			if err := t.h.tunBudget.take(t.ctx, int64(n)); err != nil {
				return err
			}
		case !t.h.tunBudget.tryTake(int64(n)):
			return errTunnelBudget
		}
		charged += int64(n)
		return nil
	})
	if err != nil {
		t.h.tunBudget.give(charged)
		if errors.Is(err, errTunnelBudget) {
			t.h.cfg.Log.Printf("túnel: sem memória para mais pedidos; a fechar um túnel")
		}
		return nil, 0, err
	}
	return msg, charged, nil
}

// write envia um pacote (o cabeçalho e as partes do corpo) com prazo. Uma
// escrita que não acaba fecha o túnel: as que esperam a vez e a leitura
// soltam-se.
func (t *tunServer) write(head []byte, body ...[]byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	t.raw.SetWriteDeadline(time.Now().Add(t.h.cfg.tunnelWrite))
	err := t.sc.WriteMessageV(append([][]byte{head}, body...)...)
	t.raw.SetWriteDeadline(time.Time{})
	if err != nil {
		t.close()
	}
	return err
}

// close fecha o túnel com o fecho limpo (o que já foi escrito chega lá; se
// a ligação já caiu, é imediato) e só depois corta.
func (t *tunServer) close() {
	t.once.Do(func() {
		t.end.close(websocket.StatusNormalClosure)
		t.cancel()
	})
}

// loop trata o primeiro pedido e os seguintes, até tunnelParallel ao mesmo
// tempo. A vaga é reservada antes de ler o pacote seguinte. Um pacote
// estragado, de quem já provou ter a chave, fecha o túnel.
func (t *tunServer) loop(head tunnelHead, body []byte, charged int64) {
	var wg sync.WaitGroup
	defer wg.Wait()
	defer t.close()
	slots := make(chan struct{}, tunnelParallel)
	slots <- struct{}{} // a vaga do primeiro pedido
	for {
		if head.Method == "" || head.Status != 0 {
			t.h.tunBudget.give(charged)
			t.h.cfg.Log.Printf("túnel: pacote inválido; a fechar")
			return
		}
		wg.Add(1) // fica com a vaga reservada antes de ler o pacote
		go func(head tunnelHead, body []byte, charged int64) {
			defer wg.Done()
			defer func() { <-slots }()
			t.serveOne(head, body, charged)
		}(head, body, charged)

		// A vaga do pacote seguinte, antes de o ler.
		select {
		case slots <- struct{}{}:
		case <-t.ctx.Done():
			return
		}
		msg, n, err := t.read(false)
		if err != nil {
			return
		}
		var derr error
		head, body, derr = decodePacket(msg)
		charged = n
		if derr != nil {
			head = tunnelHead{}
		}
	}
}

// serveOne trata um pedido e responde. O pedido conta no orçamento até ser
// tratado; a resposta conta desde que é escrita pelo tratamento até sair.
// Se a resposta se perder (só os testes, com Hijack), o túnel fecha.
func (t *tunServer) serveOne(head tunnelHead, body []byte, charged int64) {
	rh, parts, resv, ok := t.h.tunnelServe(t.ctx, t.up, head, body)
	t.h.tunBudget.give(charged) // o pedido já foi tratado
	defer t.h.tunBudget.give(resv)
	if !ok {
		t.close()
		return
	}
	t.write(rh, parts...)
}

// tunnelServe trata um pedido do túnel como se viesse do upgrade: o mesmo IP
// (e o X-Forwarded-For, para o limitador atrás de um proxy de confiança).
// Devolve o cabeçalho do pacote da resposta e o corpo em partes, já
// descontado do orçamento (resv bytes, a devolver depois de enviado). ok
// falso: a resposta perde-se (só os testes o pedem, com Hijack).
func (h *Hub) tunnelServe(ctx context.Context, up *http.Request, head tunnelHead, body []byte) (rh []byte, parts [][]byte, resv int64, ok bool) {
	timeout := time.Minute
	if s := h.cfg.Mem; s != nil {
		timeout = s.cfg.RequestTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	limit := int64(h.tunnelMaxMessage() - tunnelSlack)
	if head.Max > 0 && head.Max < limit {
		limit = head.Max
	}
	// Só as respostas dos pedidos de leitura (GET, HEAD) contam no orçamento
	// e podem virar «ocupado»: as dos outros são pequenas, e o pedido já
	// pode ter mudado o estado (um registo, um commit) quando a resposta é
	// escrita; trocá-la por «ocupado» diria ao hub que nada aconteceu.
	// Essas respostas ficam fora do orçamento, mas com um limite próprio e
	// pequeno (são confirmações em JSON).
	var budget *tunBudget
	if head.Method == http.MethodGet || head.Method == http.MethodHead {
		budget = h.tunBudget
	} else {
		limit = min(limit, tunnelSmallAnswer)
	}
	w := &tunnelWriter{header: http.Header{}, limit: limit, budget: budget}
	if !strings.HasPrefix(head.Path, "/") {
		w.WriteHeader(http.StatusNotFound)
	} else if req, err := http.NewRequestWithContext(ctx, head.Method, head.Path, bytes.NewReader(body)); err != nil || req.URL.Path != head.Path {
		w.WriteHeader(http.StatusNotFound) // caminho com consulta, escapes ou estragado
	} else {
		req.RemoteAddr = up.RemoteAddr
		req.Host = up.Host
		if v := up.Header.Values("X-Forwarded-For"); len(v) > 0 {
			req.Header["X-Forwarded-For"] = v
		}
		for _, k := range tunnelReqHeaders {
			if v, ok := head.Header[k]; ok {
				req.Header.Set(k, v)
			}
		}
		h.mem.ServeHTTP(w, req)
	}
	if w.cut {
		w.drop()
		return nil, nil, 0, false
	}
	if w.busy {
		// Sem memória para a resposta: «ocupado», para tentar mais tarde.
		w = &tunnelWriter{header: http.Header{}, limit: 4 << 10}
		w.Header().Set("Retry-After", "5")
		memshare.WriteError(w, memshare.CodeBusy)
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	out := tunnelHead{ID: head.ID, Status: w.status, Header: map[string]string{}, Big: w.big}
	for _, k := range tunnelRespHeaders {
		if v := w.header.Get(k); v != "" {
			out.Header[k] = v
		}
	}
	hb, err := tunnelwire.EncodeHead(out)
	if err != nil {
		w.drop()
		return nil, nil, 0, false
	}
	return hb, w.chunks, w.charged, true
}

// tunnelWriter guarda a resposta de um pedido do túnel, até ao limite que
// o cliente aceita (o resto marca a resposta como grande demais e vai
// fora). Cada bocado é descontado do orçamento antes de ser guardado; sem
// memória, a resposta é deitada fora e marcada como ocupada. Hijack corta
// a resposta (como uma ligação que cai): os testes usam-no para perder
// respostas.
type tunnelWriter struct {
	header  http.Header
	status  int
	chunks  [][]byte
	size    int64
	limit   int64
	budget  *tunBudget // nil: não conta (as respostas pequenas do próprio túnel)
	charged int64
	big     bool
	busy    bool
	cut     bool
}

func (w *tunnelWriter) Header() http.Header { return w.header }

func (w *tunnelWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *tunnelWriter) Write(p []byte) (int, error) {
	if w.cut {
		return 0, net.ErrClosed
	}
	w.WriteHeader(http.StatusOK)
	switch {
	case w.big:
		return 0, errTunnelBig
	case w.busy:
		return 0, errTunnelBudget
	case len(p) == 0:
		return 0, nil
	case w.size+int64(len(p)) > w.limit:
		w.big = true
		w.drop()
		return 0, errTunnelBig
	case w.budget != nil && !w.budget.tryTake(int64(len(p))):
		w.busy = true
		w.drop()
		return 0, errTunnelBudget
	}
	if w.budget != nil {
		w.charged += int64(len(p))
	}
	w.chunks = append(w.chunks, bytes.Clone(p))
	w.size += int64(len(p))
	return len(p), nil
}

// drop deita fora o corpo guardado e devolve-o ao orçamento.
func (w *tunnelWriter) drop() {
	if w.budget != nil {
		w.budget.give(w.charged)
	}
	w.charged, w.chunks, w.size = 0, nil, 0
}

var errTunnelBig = errors.New("relay: resposta maior do que o cliente aceita")

// Flush não faz nada: a resposta vai inteira, num pacote.
func (w *tunnelWriter) Flush() {}

func (w *tunnelWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.cut = true
	a, b := net.Pipe()
	b.Close()
	return a, nil, nil
}
