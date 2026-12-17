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
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/rafaellucena31/controller/internal/memshare"
	"github.com/rafaellucena31/controller/internal/secure"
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
var memTunIdle = time.Minute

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
	ws   string // wss://host[:porta]/v1/ws
	psk  []byte
	hc   *http.Client // só para o upgrade: pin, sem redirecionamentos

	mu      sync.Mutex
	tun     *memTun
	dialing chan struct{} // fechado quando acaba a abertura em curso
}

var (
	memClientsMu sync.Mutex
	memClients   = map[string]*MemClient{}
)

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
	key := base + "#" + pin + "#" + hex.EncodeToString(psk)
	memClientsMu.Lock()
	defer memClientsMu.Unlock()
	if c := memClients[key]; c != nil {
		return c, nil
	}
	tr := pinnedTransport(pin)
	tr.ResponseHeaderTimeout = 30 * time.Second
	ws := "wss" + strings.TrimPrefix(base, "https")
	if strings.HasPrefix(base, "http://") {
		ws = "ws" + strings.TrimPrefix(base, "http")
	}
	c := &MemClient{base: base, ws: ws + TunnelPath, psk: psk, hc: &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // o 3xx chega a dial, que o recusa
		},
	}}
	memClients[key] = c
	return c, nil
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
	switch u.Scheme {
	case "https", "wss":
		u.Scheme = "https"
	case "http", "ws":
		if h := u.Hostname(); !memAllowHTTP || (h != "localhost" && h != "127.0.0.1" && h != "::1") {
			return "", ErrAddress
		}
		u.Scheme = "http"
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
	head := tunnelHead{Method: q.method, Path: q.path, Header: map[string]string{}}
	if q.bearer != "" {
		head.Header["Authorization"] = "Bearer " + q.bearer
	}
	if q.write != nil {
		head.Header[memWriteHeader] = hex.EncodeToString(q.write)
	}
	if q.etag != "" {
		head.Header["If-None-Match"] = q.etag
	}
	t, err := c.tunnel(ctx)
	if err != nil {
		return nil, nil, err
	}
	rh, raw, err := t.roundTrip(ctx, head, q.body)
	if err != nil {
		return nil, nil, c.netErr(err)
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

// netErr dá um erro de rede sem o URL e sem o que o servidor tenha posto
// num Location estragado; mantém os prazos e os cancelamentos reconhecíveis.
func (c *MemClient) netErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if strings.Contains(err.Error(), "Location") {
		return fmt.Errorf("%w (Location inválido)", ErrRedirect)
	}
	return fmt.Errorf("relay %s: %w", c.base, err)
}

// tunnel devolve um túnel aberto, já com o pedido contado (inflight). Só
// uma abertura de cada vez; quem espera por ela pode desistir pelo ctx.
func (c *MemClient) tunnel(ctx context.Context) (*memTun, error) {
	for {
		c.mu.Lock()
		if t := c.tun; t != nil && t.acquire() {
			c.mu.Unlock()
			return t, nil
		}
		if d := c.dialing; d != nil {
			c.mu.Unlock()
			select {
			case <-d:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		d := make(chan struct{})
		c.dialing = d
		c.mu.Unlock()
		t, err := c.dial(ctx)
		c.mu.Lock()
		c.dialing = nil
		if err == nil {
			c.tun = t
			t.acquire()
		}
		c.mu.Unlock()
		close(d)
		return t, err
	}
}

// dial abre um túnel: upgrade (com o pin), handshake e o leitor.
func (c *MemClient) dial(ctx context.Context) (*memTun, error) {
	ws, resp, err := websocket.Dial(ctx, c.ws, &websocket.DialOptions{HTTPClient: c.hc})
	if err != nil {
		if resp != nil {
			switch s := resp.StatusCode; {
			case s >= 300 && s < 400:
				return nil, fmt.Errorf("%w (HTTP %d)", ErrRedirect, s) // sem o Location: pode trazer um token
			case s == http.StatusTooManyRequests:
				return nil, fmt.Errorf("relay %s: demasiadas tentativas ou ligações; tente mais tarde", c.base)
			case s != http.StatusSwitchingProtocols:
				return nil, fmt.Errorf("%w: HTTP %d no túnel", ErrForeign, s)
			}
		}
		return nil, c.netErr(err)
	}
	ws.SetReadLimit(maxFrame)
	life, cancel := context.WithCancel(context.Background())
	go pinger(life, ws, cancel)
	raw := newConn(life, cancel, ws, "memória")
	if dl, ok := ctx.Deadline(); ok {
		raw.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	sc, err := secure.Client(raw, c.psk)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		raw.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, secure.ErrRejected) || errors.Is(err, secure.ErrAuth) {
			return nil, ErrTunnelAuth
		}
		return nil, c.netErr(err)
	}
	raw.SetDeadline(time.Time{})
	sc.MaxMessage = memTunMax
	t := &memTun{sc: sc, pending: map[uint64]chan memTunResp{}, done: make(chan struct{}), last: time.Now()}
	go t.read()
	go t.idle()
	return t, nil
}

// memTun é um túnel aberto. Os pedidos esperam pela resposta com o seu id.
type memTun struct {
	sc *secure.Conn

	mu       sync.Mutex
	next     uint64
	pending  map[uint64]chan memTunResp
	inflight int
	last     time.Time
	err      error // o motivo do fecho; não nil = fechado
	done     chan struct{}
}

type memTunResp struct {
	head tunnelHead
	body []byte
}

var errTunIdle = errors.New("túnel parado")

// acquire conta mais um pedido, se o túnel ainda estiver aberto.
func (t *memTun) acquire() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return false
	}
	t.inflight++
	return true
}

func (t *memTun) fail(err error) {
	t.mu.Lock()
	if t.err != nil {
		t.mu.Unlock()
		return
	}
	t.err = err
	t.mu.Unlock()
	close(t.done)
	t.sc.Close()
}

// read entrega as respostas a quem as espera; a de um pedido que já desistiu
// vai fora. Qualquer erro fecha o túnel.
func (t *memTun) read() {
	for {
		msg, err := t.sc.ReadMessage()
		if err != nil {
			t.fail(fmt.Errorf("a ligação ao relay caiu: %w", err))
			return
		}
		head, body, err := decodePacket(msg)
		if err != nil || head.Status == 0 || head.Method != "" {
			t.fail(errors.New("resposta inválida no túnel"))
			return
		}
		t.mu.Lock()
		ch := t.pending[head.ID]
		delete(t.pending, head.ID)
		t.mu.Unlock()
		if ch != nil {
			ch <- memTunResp{head, body}
		}
	}
}

// idle fecha o túnel quando fica sem pedidos memTunIdle.
func (t *memTun) idle() {
	tick := time.NewTicker(memTunIdle / 4)
	defer tick.Stop()
	for {
		select {
		case <-t.done:
			return
		case <-tick.C:
		}
		t.mu.Lock()
		quiet := t.inflight == 0 && time.Since(t.last) >= memTunIdle && t.err == nil
		if quiet {
			t.err = errTunIdle // já ninguém o apanha em acquire
		}
		t.mu.Unlock()
		if quiet {
			close(t.done)
			t.sc.Close()
			return
		}
	}
}

// roundTrip manda um pedido e espera pela resposta. Desistir a meio da
// escrita fecha o túnel (uma mensagem partida estraga as seguintes).
func (t *memTun) roundTrip(ctx context.Context, head tunnelHead, body []byte) (tunnelHead, []byte, error) {
	ch := make(chan memTunResp, 1)
	t.mu.Lock()
	t.next++
	head.ID = t.next
	t.pending[head.ID] = ch
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.pending, head.ID)
		t.inflight--
		t.last = time.Now()
		t.mu.Unlock()
	}()
	pkt, err := encodePacket(head, body)
	if err != nil {
		return tunnelHead{}, nil, err
	}
	wrote := make(chan error, 1)
	go func() { wrote <- t.sc.WriteMessage(pkt) }()
	select {
	case err := <-wrote:
		if err != nil {
			t.fail(fmt.Errorf("a ligação ao relay caiu: %w", err))
			return tunnelHead{}, nil, t.closedErr()
		}
	case <-ctx.Done():
		t.fail(ctx.Err())
		return tunnelHead{}, nil, ctx.Err()
	}
	select {
	case r := <-ch:
		return r.head, r.body, nil
	case <-t.done:
		return tunnelHead{}, nil, t.closedErr()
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
