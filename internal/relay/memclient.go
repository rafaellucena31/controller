package relay

// Cliente da memória externa do relay (lado do hub). Fala HTTPS simples, no
// mesmo nome e porta do WSS. Ver mem.go (o servidor) e o plano «memória
// externa por conectores», secção 5.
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

	"github.com/rafaellucena31/controller/internal/memshare"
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

// memAllowHTTP deixa usar http:// e ws:// para localhost. Só os testes o
// ligam: em produção os tokens nunca vão em claro.
var memAllowHTTP = false

// MemClient fala com a memória externa de um relay. Não tem estado mutável:
// é seguro usar o mesmo em várias goroutines, e MemClientFor devolve sempre o
// mesmo para o mesmo relay e pin, para reaproveitar as ligações.
type MemClient struct {
	base string // https://host[:porta]
	hc   *http.Client
}

var (
	memClientsMu sync.Mutex
	memClients   = map[string]*MemClient{}
)

// MemClientFor devolve o cliente de um relay. relay é o endereço do link
// (https://host) ou o do hub (wss://host). pin é o SHA-256 do certificado,
// para relays autoassinados; um pin que não o seja é recusado (nunca fica
// sem pin por engano).
func MemClientFor(relay, pin string) (*MemClient, error) {
	base, err := memBase(relay)
	if err != nil {
		return nil, err
	}
	if pin != "" && !validPin(pin) {
		return nil, errPin
	}
	pin = normalizePin(pin)
	key := base + "#" + pin
	memClientsMu.Lock()
	defer memClientsMu.Unlock()
	if c := memClients[key]; c != nil {
		return c, nil
	}
	tr := pinnedTransport(pin)
	tr.MaxIdleConnsPerHost = 4
	tr.ResponseHeaderTimeout = 30 * time.Second
	c := &MemClient{base: base, hc: &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // o 3xx chega a do, que o recusa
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

// do faz um pedido. Só aceita o estado q.ok (ou o 304 de um pedido
// condicional) com X-Compilot-Mem; um erro do protocolo vem como
// *memshare.Error. Qualquer outro estado é recusado antes de ler o corpo.
func (c *MemClient) do(ctx context.Context, q memReq) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, memTimeout)
	defer cancel()
	var body io.Reader
	if q.body != nil {
		body = bytes.NewReader(q.body)
	}
	req, err := http.NewRequestWithContext(ctx, q.method, c.base+q.path, body)
	if err != nil {
		return nil, nil, err
	}
	if q.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+q.bearer)
	}
	if q.write != nil {
		req.Header.Set(memWriteHeader, hex.EncodeToString(q.write))
	}
	if q.etag != "" {
		req.Header.Set("If-None-Match", q.etag)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, nil, c.netErr(err)
	}
	defer resp.Body.Close()
	marked := resp.Header.Get(memshare.HeaderMem) == "1"
	notModified := q.etag != "" && resp.StatusCode == http.StatusNotModified && resp.Header.Get("ETag") == q.etag
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.StatusCode != http.StatusNotModified:
		return nil, nil, fmt.Errorf("%w (HTTP %d)", ErrRedirect, resp.StatusCode) // sem o Location: pode trazer um token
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
	if resp.ContentLength > q.max {
		return resp, nil, ErrTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, q.max+1))
	if err != nil {
		return resp, nil, c.netErr(err)
	}
	if int64(len(raw)) > q.max {
		return resp, nil, ErrTooLarge
	}
	return resp, raw, nil
}

// netErr dá um erro de rede sem o URL (tem o id do conector) e sem o que o
// servidor tenha posto num Location estragado; mantém os prazos e os
// cancelamentos reconhecíveis.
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
