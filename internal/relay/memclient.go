package relay

// Cliente da memória externa do relay (lado do hub). Os pedidos vão em
// pacotes cifrados pelo túnel (memtunnel.go): por fora só se vê o upgrade
// do WebSocket. Ver mem.go (o servidor) e o plano «memória externa por
// conectores», secções 5 e 24.
//
// Uma resposta só conta como do relay se tiver X-Compilot-Mem e o estado que
// mem.go dá a essa operação; tudo o resto é ErrForeign, que nunca leva a
// congelar um espelho nem a registar de novo um conector.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"app/internal/memshare"
	"app/internal/secure"
)

var (
	// ErrNoMem: o relay não tem memória externa (sem --mem-store, ou antigo).
	// Nunca leva a um registo.
	ErrNoMem = errors.New("relay: este relay não tem memória externa (falta --mem-store, ou é uma versão antiga)")
	// ErrForeign: a resposta não é uma resposta válida da memória externa do
	// relay (sem o cabeçalho X-Compilot-Mem, ou com um estado ou um corpo que
	// o relay não dá): um proxy, uma página de erro, outra coisa. Não diz nada
	// sobre o conector: quem consome mantém o espelho.
	ErrForeign = errors.New("relay: resposta de fora da memória externa do relay (proxy?)")
	// ErrRedirect: o relay (ou alguém no caminho) respondeu com um redirecionamento.
	ErrRedirect = errors.New("relay: redirecionamento recusado")
	// ErrTooLarge: a resposta passa do limite.
	ErrTooLarge = errors.New("relay: resposta maior do que o limite")
	// ErrBadBlob: o blob recebido não tem o SHA-256 do nome pedido.
	ErrBadBlob = errors.New("relay: o blob recebido não confere com o nome")
	// ErrAddress: o endereço do relay não serve para a memória externa.
	ErrAddress = errors.New("relay: endereço inválido para a memória externa (é preciso https://host ou wss://host)")
)

// memTimeout é o prazo de cada pedido. Para menos, o chamador passa um
// contexto com prazo.
const memTimeout = time.Minute

// memTunIdle: o cliente fecha um túnel sem pedidos há tanto tempo (antes do
// relay, que espera tunnelIdle).
const memTunIdle = time.Minute

// memAllowHTTP deixa usar http:// e ws:// para localhost. Só os testes o
// ligam: em produção os tokens nunca vão em claro.
var memAllowHTTP = false

// MemClient fala com a memória externa de um relay, pelo túnel cifrado (ver
// memtunnel.go): um WebSocket para TunnelPath, com o canal secure por cima e
// a chave derivada do token do relay. Reaproveita o túnel entre pedidos e
// abre outro se cair. É seguro usar o mesmo em várias goroutines, e
// MemClientFor devolve sempre o mesmo para o mesmo relay, pin e token.
type MemClient struct {
	base string // https://host[:porta]
	ws   string // wss://host[:porta]/
	psk  []byte
	hc   *http.Client // só para o upgrade: o pin

	grace, pingEvery time.Duration // só para testes
	idle             time.Duration // fecha o túnel parado há tanto tempo
	wto              time.Duration // prazo de uma escrita no túnel
	pin              string        // a porta das recusas é procurada a cada abertura (gateFor)
	relay            string        // base e pin: os clientes do mesmo relay com outro token saem

	mu      sync.Mutex
	tun     *memTun
	dialing *memDialWait // a abertura em curso
	retired bool         // saiu da lista (ver retire)
}

var (
	memClientsMu sync.Mutex
	// memClients: os clientes, pelo hash do relay, do pin e da chave (a
	// chave não fica guardada noutra forma). Só fica um por relay e pin: um
	// token novo tira o cliente do antigo.
	memClients = map[[sha256.Size]byte]*MemClient{}
)

// memDialTimeout limita uma abertura partilhada (o upgrade e o handshake).
const memDialTimeout = 45 * time.Second

// ErrTunnelAuth: o relay fechou a ligação no handshake do túnel. Quase
// sempre é o token do relay a não conferir.
var ErrTunnelAuth = errors.New("relay: o relay recusou a ligação cifrada (o token do relay não confere?)")

// MemClientFor devolve o cliente de um relay. relay é o endereço do link
// (https://host) ou o do hub (wss://host). pin é o SHA-256 do certificado,
// para relays autoassinados; um pin que não o seja é recusado (nunca fica
// sem pin por engano). token é o token do relay, de onde sai a chave do
// túnel: o relay só aceita quem o tem.
func MemClientFor(relay, pin, token string) (*MemClient, error) {
	base, err := memBase(relay)
	if err != nil {
		return nil, err
	}
	if pin != "" && !validPin(pin) {
		return nil, errPin
	}
	if token == "" {
		return nil, errors.New("relay: falta o token do relay (a memória externa só passa pelo túnel cifrado)")
	}
	pin = normalizePin(pin)
	psk := tunnelKey(token)
	ws := "wss" + strings.TrimPrefix(base, "https")
	if strings.HasPrefix(base, "http://") {
		ws = "ws" + strings.TrimPrefix(base, "http")
	}
	ws += TunnelPath
	key := sha256.Sum256([]byte(base + "\x00" + pin + "\x00" + string(psk)))
	memClientsMu.Lock()
	if c := memClients[key]; c != nil {
		memClientsMu.Unlock()
		return c, nil
	}
	relayID := base + "#" + pin
	var old []*MemClient
	for k, o := range memClients {
		if o.relay == relayID {
			delete(memClients, k) // outro token do mesmo relay: já não serve
			old = append(old, o)
		}
	}
	tr := pinnedTransport(pin)
	tr.ResponseHeaderTimeout = 30 * time.Second
	c := &MemClient{base: base, ws: ws, psk: psk, hc: &http.Client{Transport: tr}, idle: memTunIdle,
		wto: memTunWriteTimeout, pin: pin, relay: relayID}
	memClients[key] = c
	memClientsMu.Unlock()
	for _, o := range old {
		o.retire() // fora do mutex da lista: fechar pode demorar
	}
	return c, nil
}

// errClientRetired: o cliente saiu da lista (o token do relay mudou).
var errClientRetired = errors.New("a configuração do relay mudou; tente outra vez")

// retire tira o cliente de serviço: fecha o túnel, e uma abertura em curso
// não o instala (fecha-o). Os pedidos seguintes dão errClientRetired.
func (c *MemClient) retire() {
	c.mu.Lock()
	c.retired = true
	t := c.tun
	c.tun = nil
	if d := c.dialing; d != nil {
		d.cancel() // a abertura em curso desiste (também à espera da vez)
	}
	c.mu.Unlock()
	if t != nil {
		t.closeIdle()
	}
}

// CheckMemAddr confere o endereço e o pin de um relay como MemClientFor,
// sem criar o cliente.
func CheckMemAddr(relay, pin string) error {
	if _, err := memBase(relay); err != nil {
		return err
	}
	if pin != "" && !validPin(pin) {
		return errPin
	}
	return nil
}

// SameRelay diz se os dois endereços e pins são do mesmo relay (como
// MemClientFor os compara). Endereços inválidos nunca são o mesmo.
func SameRelay(a, pinA, b, pinB string) bool {
	ba, errA := memBase(a)
	bb, errB := memBase(b)
	return errA == nil && errB == nil && ba == bb && normalizePin(pinA) == normalizePin(pinB)
}

// Base é o endereço do relay (https://host[:porta]), para o link.
func (c *MemClient) Base() string { return c.base }

// memBase reduz o endereço de um relay a https://host[:porta]. Os erros não
// repetem o endereço: pode trazer um segredo (o fragmento de um link).
func memBase(relay string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(relay))
	if err != nil || u.Host == "" || u.User != nil {
		return "", ErrAddress
	}
	u.Host = strings.ToLower(u.Host)
	switch u.Scheme {
	case "https", "wss":
		u.Host = strings.TrimSuffix(u.Host, ":443")
		u.Scheme = "https"
	case "http", "ws":
		if h := u.Hostname(); !memAllowHTTP || (h != "localhost" && h != "127.0.0.1" && h != "::1") {
			return "", ErrAddress
		}
		u.Scheme = "http"
		u.Host = strings.TrimSuffix(u.Host, ":80")
	default:
		return "", ErrAddress
	}
	return u.Scheme + "://" + u.Host, nil
}

// memReq é um pedido: o corpo, os cabeçalhos, os estados de sucesso e quanto
// se aceita ler.
type memReq struct {
	method, path string
	body         []byte
	bearer       string // token em hex (leitura) ou do relay
	write        []byte // token de escrita
	etag         string // If-None-Match (aceita-se então o 304 com esse ETag)
	ok           int    // o estado de sucesso desta operação
	max          int64  // limite ao corpo da resposta
}

// memTunMax é o maior pacote que o cliente aceita: o maior corpo (um blob),
// mais a folga do cabeçalho.
const memTunMax = memshare.MaxBlob + tunnelSlack

// do faz um pedido pelo túnel. Só aceita o estado q.ok (ou o 304 de um
// pedido condicional) com X-Compilot-Mem; um erro do protocolo vem como
// *memshare.Error. Qualquer outro estado é recusado.
func (c *MemClient) do(ctx context.Context, q memReq) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, memTimeout)
	defer cancel()
	if q.max == 0 {
		q.max = 64 << 10
	}
	head := tunnelHead{Method: q.method, Path: q.path, Header: map[string]string{}, Max: q.max}
	if q.bearer != "" {
		head.Header["Authorization"] = "Bearer " + q.bearer
	}
	if q.write != nil {
		head.Header[memWriteHeader] = hex.EncodeToString(q.write)
	}
	if q.etag != "" {
		head.Header["If-None-Match"] = q.etag
	}
	if len(q.body) > memTunMax-tunnelMaxHead {
		return nil, nil, fmt.Errorf("%w: o pedido tem %d bytes", memshare.ErrTooLarge, len(q.body))
	}
	t, err := c.tunnel(ctx)
	if err != nil {
		return nil, nil, err
	}
	rh, raw, err := t.roundTrip(ctx, head, q.body)
	if err != nil {
		return nil, nil, c.netErr(err)
	}
	if rh.Big {
		return nil, nil, ErrTooLarge
	}
	resp := &http.Response{StatusCode: rh.Status, Header: http.Header{}, ContentLength: int64(len(raw)),
		Body: io.NopCloser(bytes.NewReader(raw))}
	for k, v := range rh.Header {
		resp.Header.Set(k, v)
	}
	marked := resp.Header.Get(memshare.HeaderMem) == "1"
	notModified := q.etag != "" && resp.StatusCode == http.StatusNotModified && resp.Header.Get("ETag") == q.etag
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.StatusCode != http.StatusNotModified:
		return nil, nil, fmt.Errorf("%w (HTTP %d)", ErrRedirect, resp.StatusCode)
	case resp.StatusCode >= 400:
		if pe := memshare.ReadError(resp); pe != nil {
			return resp, nil, pe
		}
		return resp, nil, fmt.Errorf("%w: HTTP %d", ErrForeign, resp.StatusCode)
	case !marked || (resp.StatusCode != q.ok && !notModified):
		return resp, nil, fmt.Errorf("%w: HTTP %d", ErrForeign, resp.StatusCode) // 1xx, outro 2xx, …
	case notModified:
		return resp, nil, nil
	}
	if int64(len(raw)) > q.max {
		return resp, nil, ErrTooLarge
	}
	return resp, raw, nil
}

// netErr dá um erro de rede só com categorias (ver tunnelErr); um prazo
// passado é context.DeadlineExceeded.
func (c *MemClient) netErr(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("relay %s: %w", c.base, context.DeadlineExceeded)
	}
	err = tunnelErr(err)
	if errors.Is(err, errTunnelTimeout) {
		err = context.DeadlineExceeded
	}
	return fmt.Errorf("relay %s: %w", c.base, err)
}

// memDialWait é a vez de quem abre um túnel: os outros esperam pelo
// resultado e ficam com ele.
type memDialWait struct {
	done   chan struct{}
	cancel context.CancelFunc // retire desiste da abertura
	t      *memTun
	err    error
}

// tunnel devolve um túnel aberto, já com o pedido contado (inflight). Só
// uma abertura de cada vez, com o seu próprio prazo (memDialTimeout): quem
// espera por ela, quem a começou incluído, desiste só pelo seu ctx, e fica
// com o resultado. Depois de o relay recusar a chave, não volta a tentar
// antes de passar a espera (ver authGate).
func (c *MemClient) tunnel(ctx context.Context) (*memTun, error) {
	for {
		c.mu.Lock()
		if c.retired {
			c.mu.Unlock()
			return nil, errClientRetired
		}
		if t := c.tun; t != nil {
			if t.acquire() {
				c.mu.Unlock()
				return t, nil
			}
			c.tun = nil // fechado: não o guardar (nem o que ficou na fila dele)
		}
		d := c.dialing
		if d == nil {
			dctx, cancel := context.WithTimeout(context.Background(), memDialTimeout)
			d = &memDialWait{done: make(chan struct{}), cancel: cancel}
			c.dialing = d
			go c.dialShared(dctx, d)
		}
		c.mu.Unlock()
		select {
		case <-d.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if d.err != nil {
			return nil, d.err
		}
		// O túnel novo: apanha-o em acquire (se entretanto caiu, abre outro).
	}
}

// dialShared abre o túnel de uma abertura partilhada, na vez da porta do
// relay (ver authGate).
func (c *MemClient) dialShared(ctx context.Context, d *memDialWait) {
	defer d.cancel()
	var t *memTun
	end, err := beginGate(ctx, c.ws, c.pin, c.psk)
	if err == nil {
		t, err = c.dial(ctx)
		switch {
		case err == nil:
			end(gateOK)
		case errors.Is(err, ErrTunnelAuth):
			end(gateRefused)
		default:
			end(gateOther)
		}
	} else if !errors.Is(err, ErrTunnelAuth) && err != errGateFull {
		err = c.netErr(err)
	}
	c.finishDial(d, t, err)
}

func (c *MemClient) finishDial(d *memDialWait, t *memTun, err error) {
	c.mu.Lock()
	c.dialing = nil
	var stale *memTun
	if c.retired {
		// O cliente saiu da lista durante a abertura (que retire cancelou):
		// o túnel, se abriu, não fica, e o resultado é sempre este.
		stale, t, err = t, nil, errClientRetired
	}
	if err == nil {
		c.tun = t
	}
	d.t, d.err = t, err
	c.mu.Unlock()
	close(d.done)
	if stale != nil {
		stale.closeIdle() // fora do mutex: fechar pode demorar
	}
}

// dial abre um túnel (sem pedidos contados).
func (c *MemClient) dial(ctx context.Context) (*memTun, error) {
	sc, raw, err := openTunnel(ctx, c.ws, c.hc, c.psk, c.grace, c.pingEvery)
	if err != nil {
		var se *tunnelStatusError
		switch {
		case errors.As(err, &se) && se.status >= 300 && se.status < 400:
			return nil, fmt.Errorf("%w (HTTP %d)", ErrRedirect, se.status) // sem o Location: pode trazer um token
		case errors.As(err, &se) && se.status == http.StatusTooManyRequests:
			return nil, fmt.Errorf("relay %s: demasiadas tentativas ou ligações; tente mais tarde", c.base)
		case errors.As(err, &se):
			return nil, fmt.Errorf("%w: HTTP %d no túnel", ErrForeign, se.status)
		case errors.Is(err, ErrTunnelAuth):
			return nil, err
		case ctx.Err() != nil:
			return nil, c.netErr(ctx.Err()) // nunca o erro de fora (pode ter texto de quem está no caminho)
		}
		return nil, c.netErr(err)
	}
	sc.MaxMessage = memTunMax
	t := &memTun{sc: sc, raw: raw, idleAfter: c.idle, wto: c.wto, pending: map[uint64]chan memTunResp{},
		queue: make(chan memTunWrite, memTunQueue), slots: make(chan struct{}, memTunQueue),
		done: make(chan struct{})}
	t.mu.Lock()
	t.armIdle()
	t.mu.Unlock()
	go t.read()
	go t.write()
	return t, nil
}

// memTun é um túnel aberto. Os pedidos esperam pela resposta com o seu id;
// as escritas saem por uma só goroutine, pela ordem da fila.
type memTun struct {
	sc        *secure.Conn
	raw       net.Conn
	idleAfter time.Duration
	wto       time.Duration                            // prazo de uma escrita
	encode    func(tunnelHead, []byte) ([]byte, error) // só para testes
	queue     chan memTunWrite
	slots     chan struct{} // vagas de pacotes montados (na fila ou a sair)

	mu        sync.Mutex
	next      uint64
	pending   map[uint64]chan memTunResp
	inflight  int
	idleTimer *time.Timer
	err       error // o motivo do fecho; não nil = fechado
	done      chan struct{}
}

type memTunResp struct {
	head tunnelHead
	body []byte
}

type memTunWrite struct {
	ctx context.Context
	pkt []byte
}

// memTunQueue é o máximo de pacotes montados por túnel (à espera da vez de
// sair, ou a sair): quem vem a seguir espera antes de montar o seu.
const memTunQueue = tunnelParallel * 4

var errTunnelIdle = errors.New("túnel parado")

// Uma escrita que não acaba neste prazo fecha o túnel.
const memTunWriteTimeout = 30 * time.Second

// acquire conta mais um pedido, se o túnel ainda estiver aberto.
func (t *memTun) acquire() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return false
	}
	t.stopIdle()
	t.inflight++
	return true
}

// fail fecha o túnel com err. O fecho e a entrega das respostas (em read)
// acontecem com o mesmo mutex: uma resposta entregue antes do fecho fica no
// canal do pedido (e roundTrip apanha-a); depois do fecho, nenhuma é
// entregue. Cada pedido tem um só resultado.
func (t *memTun) fail(err error) {
	t.mu.Lock()
	if t.err != nil {
		t.mu.Unlock()
		return
	}
	t.stopIdle()
	t.err = err
	close(t.done)
	t.mu.Unlock()
	if err == errTunnelIdle {
		t.sc.Close() // fecho limpo
	} else {
		abortConn(t.raw) // a ligação já não serve: corta
	}
}

// closeIdle fecha o túnel como parado (quem o tem abre outro).
func (t *memTun) closeIdle() { t.fail(errTunnelIdle) }

// read entrega as respostas a quem as espera; a de um pedido que já desistiu
// vai fora. Qualquer erro fecha o túnel.
func (t *memTun) read() {
	for {
		msg, err := t.sc.ReadMessage()
		if err != nil {
			t.fail(err)
			return
		}
		head, body, err := decodePacket(msg)
		if err != nil || head.Status == 0 || head.Method != "" {
			t.fail(errTunnelNet)
			return
		}
		t.deliver(head, body)
	}
}

// deliver entrega uma resposta ao seu pedido, se o túnel ainda estiver
// aberto (ver fail). O canal tem lugar para ela: nunca bloqueia.
func (t *memTun) deliver(head tunnelHead, body []byte) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ch := t.pending[head.ID]; ch != nil && t.err == nil {
		delete(t.pending, head.ID)
		ch <- memTunResp{head, body}
		return true
	}
	return false
}

// write manda os pacotes da fila. Um pedido que desistiu antes de a sua vez
// chegar não sai (nada dele foi enviado); uma escrita começada vai até ao
// fim ou até ao prazo, que fecha o túnel.
func (t *memTun) write() {
	defer t.drain()
	for {
		var w memTunWrite
		select {
		case <-t.done:
			return
		case w = <-t.queue:
		}
		var err error
		if w.ctx.Err() == nil {
			t.raw.SetWriteDeadline(time.Now().Add(t.wto))
			err = t.sc.WriteMessage(w.pkt)
			t.raw.SetWriteDeadline(time.Time{})
		}
		<-t.slots
		if err != nil {
			t.fail(err)
			return
		}
	}
}

// drain larga os pacotes que ficaram na fila de um túnel fechado.
func (t *memTun) drain() {
	for {
		select {
		case <-t.queue:
			<-t.slots
		default:
			return
		}
	}
}

// Com mu tomado. A própria identidade do temporizador distingue as
// gerações: um disparo atrasado não pode cortar uma ligação retomada.
func (t *memTun) stopIdle() {
	if t.idleTimer != nil {
		t.idleTimer.Stop()
		t.idleTimer = nil
	}
}

func (t *memTun) armIdle() {
	var timer *time.Timer
	timer = time.AfterFunc(t.idleAfter, func() {
		t.mu.Lock()
		if t.idleTimer != timer {
			t.mu.Unlock()
			return
		}
		t.idleTimer = nil
		t.err = errTunnelIdle
		close(t.done)
		t.mu.Unlock()
		abortConn(t.raw)
	})
	t.idleTimer = timer
}

// roundTrip manda um pedido (já contado em inflight) e espera pela
// resposta. Desistir não fecha o túnel: o pedido sai da fila se ainda lá
// estiver, e a resposta, se vier, vai fora. Uma resposta que chegou antes
// de o túnel fechar é entregue.
func (t *memTun) roundTrip(ctx context.Context, head tunnelHead, body []byte) (tunnelHead, []byte, error) {
	ch := make(chan memTunResp, 1)
	t.mu.Lock()
	t.next++
	id := t.next
	t.pending[id] = ch
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.pending, id)
		t.inflight--
		if t.inflight == 0 && t.err == nil {
			t.armIdle()
		}
		t.mu.Unlock()
	}()
	head.ID = id
	// A vaga antes de montar o pacote: os pedidos à espera não guardam cópias.
	select {
	case t.slots <- struct{}{}:
	case <-t.done:
		return tunnelHead{}, nil, t.closedErr()
	case <-ctx.Done():
		return tunnelHead{}, nil, ctx.Err()
	}
	encode := t.encode
	if encode == nil {
		encode = encodePacket
	}
	pkt, err := encode(head, body)
	if err != nil {
		<-t.slots
		return tunnelHead{}, nil, err
	}
	select {
	case t.queue <- memTunWrite{ctx, pkt}: // a vaga sai com o pacote (no escritor)
		select {
		case <-t.done:
			t.drain() // o escritor já pode ter escoado a fila: não deixar o pacote lá
		default:
		}
	case <-t.done:
		<-t.slots
		return tunnelHead{}, nil, t.closedErr()
	case <-ctx.Done():
		<-t.slots
		return tunnelHead{}, nil, ctx.Err()
	}
	select {
	case r := <-ch:
		return r.head, r.body, nil
	case <-t.done:
		select {
		case r := <-ch:
			return r.head, r.body, nil
		default:
			return tunnelHead{}, nil, t.closedErr()
		}
	case <-ctx.Done():
		return tunnelHead{}, nil, ctx.Err()
	}
}

func (t *memTun) closedErr() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

// doJSON faz um pedido e lê a resposta JSON em out.
func (c *MemClient) doJSON(ctx context.Context, q memReq, out any) error {
	if q.max == 0 {
		q.max = 64 << 10
	}
	_, raw, err := c.do(ctx, q)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w: resposta inválida", ErrForeign)
	}
	return nil
}

func checkID(id string) error {
	if !memshare.ValidID(id) {
		return errors.New("relay: id de conector inválido")
	}
	return nil
}

func checkToken(t []byte) error {
	if len(t) != memshare.TokenSize {
		return errors.New("relay: token de conector inválido")
	}
	return nil
}

// MemCaps são as capacidades e os limites da memória externa de um relay.
type MemCaps struct {
	V               int   `json:"v"`
	MaxBlob         int64 `json:"max_blob"`
	MaxManifest     int64 `json:"max_manifest"`
	MaxKeep         int   `json:"max_keep"`
	MaxConnBytes    int64 `json:"max_conn_bytes"`
	MaxPendingBytes int64 `json:"max_pending_bytes"`
	MaxPendingBlobs int   `json:"max_pending_blobs"`
}

// Caps pergunta se o relay tem memória externa. Uma resposta de fora do
// relay dá ErrNoMem; um erro do protocolo (busy) ou de rede vem como está.
func (c *MemClient) Caps(ctx context.Context) (MemCaps, error) {
	var caps MemCaps
	err := c.doJSON(ctx, memReq{method: http.MethodGet, path: "/v1/mem", ok: http.StatusOK}, &caps)
	switch {
	case errors.Is(err, ErrForeign):
		return caps, ErrNoMem
	case err != nil:
		return caps, err
	case caps.V != memProtocol:
		return caps, fmt.Errorf("relay %s: versão %d da memória externa, esperada %d", c.base, caps.V, memProtocol)
	case caps.MaxBlob <= 0 || caps.MaxManifest <= 0 || caps.MaxKeep <= 0 || caps.MaxConnBytes <= 0:
		return caps, ErrNoMem
	}
	return caps, nil
}

// Register regista um conector, com o token do relay. Só cria: um id que já
// existe dá memshare.CodeExists (o hub confirma pelo State se era o dele).
func (c *MemClient) Register(ctx context.Context, relayToken, id string, read, write []byte) error {
	if err := checkToken(read); err != nil {
		return err
	}
	return c.RegisterHashed(ctx, relayToken, id, memshare.TokenHash(read), write)
}

// RegisterHashed é o Register com o hash do token de leitura, que é o que o
// hub guarda (para repetir um registo por confirmar sem o token).
func (c *MemClient) RegisterHashed(ctx context.Context, relayToken, id, readHash string, write []byte) error {
	if err := checkID(id); err != nil {
		return err
	}
	if err := checkToken(write); err != nil {
		return err
	}
	if !memshare.ValidHash(readHash) || readHash == memshare.TokenHash(write) {
		return errors.New("relay: hash de leitura inválido")
	}
	body, _ := json.Marshal(map[string]string{
		"id": id, "read": readHash, "write": memshare.TokenHash(write)})
	var out struct {
		ID string `json:"id"`
	}
	err := c.doJSON(ctx, memReq{method: http.MethodPost, path: "/v1/mem", body: body, bearer: relayToken, ok: http.StatusCreated}, &out)
	if err == nil && out.ID != id {
		return fmt.Errorf("%w: registo confirmado com outro id", ErrForeign)
	}
	return err
}

// Upload envia um blob; o nome é o SHA-256 dele.
func (c *MemClient) Upload(ctx context.Context, id string, write, blob []byte) error {
	if err := errors.Join(checkID(id), checkToken(write)); err != nil {
		return err
	}
	if blob == nil {
		blob = []byte{}
	}
	_, _, err := c.do(ctx, memReq{method: http.MethodPost, path: "/v1/mem/" + id + "/o/" + memshare.BlobName(blob),
		body: blob, write: write, ok: http.StatusNoContent, max: 4 << 10})
	return err
}

// MemCommitResult é a geração em vigor depois de um commit.
type MemCommitResult struct {
	Seq uint64 `json:"seq"`
	Sum string `json:"sum"` // SHA-256 do manifesto cifrado
}

// Commit passa a geração em vigor para {seq, manifesto, keep}. keep nil é
// uma geração vazia (vai como []). A confirmação tem de trazer a mesma
// sequência e o SHA-256 do manifesto enviado.
func (c *MemClient) Commit(ctx context.Context, id string, write []byte, seq uint64, manifest []byte, keep []string) (MemCommitResult, error) {
	var out MemCommitResult
	if err := errors.Join(checkID(id), checkToken(write)); err != nil {
		return out, err
	}
	if keep == nil {
		keep = []string{}
	}
	body, _ := json.Marshal(map[string]any{"seq": seq, "manifest": manifest, "keep": keep})
	err := c.doJSON(ctx, memReq{method: http.MethodPost, path: "/v1/mem/" + id + "/commit", body: body, write: write, ok: http.StatusOK}, &out)
	if err == nil && (out.Seq != seq || out.Sum != sum256(manifest)) {
		return out, fmt.Errorf("%w: commit confirmado com outra geração", ErrForeign)
	}
	return out, err
}

// MemState é o que o relay tem em vigor de um conector.
type MemState struct {
	Seq          uint64   `json:"seq"`
	Sum          string   `json:"sum"`
	Blobs        []string `json:"blobs"`
	Bytes        int64    `json:"bytes"`
	PendingBytes int64    `json:"pending_bytes"`
	PendingBlobs int      `json:"pending_blobs"`
}

// State pede o estado do conector (token de escrita).
func (c *MemClient) State(ctx context.Context, id string, write []byte) (MemState, error) {
	var st MemState
	if err := errors.Join(checkID(id), checkToken(write)); err != nil {
		return st, err
	}
	if err := c.doJSON(ctx, memReq{method: http.MethodGet, path: "/v1/mem/" + id + "/state", write: write, ok: http.StatusOK, max: 256 << 10}, &st); err != nil {
		return st, err
	}
	bad := st.Blobs == nil || st.Bytes < 0 || st.PendingBytes < 0 || st.PendingBlobs < 0 ||
		(st.Seq == 0) != (st.Sum == "") || (st.Seq > 0 && !memshare.ValidHash(st.Sum)) ||
		slices.ContainsFunc(st.Blobs, func(b string) bool { return !memshare.ValidHash(b) })
	if bad {
		return st, fmt.Errorf("%w: estado incompleto", ErrForeign)
	}
	return st, nil
}

// Revoke revoga o conector, para sempre. Só dá sucesso com a confirmação do
// relay ({"revoked":true}) ou com o erro revoked (já estava revogado).
func (c *MemClient) Revoke(ctx context.Context, id string, write []byte) error {
	if err := errors.Join(checkID(id), checkToken(write)); err != nil {
		return err
	}
	var out struct {
		Revoked bool `json:"revoked"`
	}
	err := c.doJSON(ctx, memReq{method: http.MethodPost, path: "/v1/mem/" + id + "/revoke", write: write, ok: http.StatusOK}, &out)
	var pe *memshare.Error
	switch {
	case errors.As(err, &pe) && pe.Code == memshare.CodeRevoked:
		return nil
	case err != nil:
		return err
	case !out.Revoked:
		return fmt.Errorf("%w: revogação sem confirmação", ErrForeign)
	}
	return nil
}

// Manifest descarrega o manifesto cifrado (token de leitura). Com etag igual
// ao em vigor, devolve notModified e nenhum corpo; sem etag, um 304 é recusado.
func (c *MemClient) Manifest(ctx context.Context, id string, read []byte, etag string) (manifest []byte, newETag string, notModified bool, err error) {
	if err := errors.Join(checkID(id), checkToken(read)); err != nil {
		return nil, "", false, err
	}
	resp, raw, err := c.do(ctx, memReq{method: http.MethodGet, path: "/v1/mem/" + id + "/manifest",
		bearer: hex.EncodeToString(read), etag: etag, ok: http.StatusOK, max: memshare.MaxManifest})
	if err != nil {
		return nil, "", false, err
	}
	if resp.StatusCode == http.StatusNotModified {
		return nil, etag, true, nil
	}
	// O ETag é o SHA-256 do manifesto cifrado: um ETag de outro manifesto
	// daria mais tarde um 304 para um manifesto que não é este.
	if len(raw) == 0 || resp.Header.Get("ETag") != `"`+memshare.Sum(raw)+`"` {
		return nil, "", false, fmt.Errorf("%w: manifesto vazio ou com o ETag errado", ErrForeign)
	}
	return raw, resp.Header.Get("ETag"), false, nil
}

// Blob descarrega um blob da geração em vigor e confere que tem o SHA-256 do
// nome (o relay não é de confiança; a cifra confere o resto).
func (c *MemClient) Blob(ctx context.Context, id string, read []byte, name string) ([]byte, error) {
	if err := errors.Join(checkID(id), checkToken(read)); err != nil {
		return nil, err
	}
	if !memshare.ValidHash(name) {
		return nil, errors.New("relay: nome de blob inválido")
	}
	_, raw, err := c.do(ctx, memReq{method: http.MethodGet, path: "/v1/mem/" + id + "/o/" + name,
		bearer: hex.EncodeToString(read), ok: http.StatusOK, max: memshare.MaxBlob})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != name {
		return nil, ErrBadBlob
	}
	return raw, nil
}
