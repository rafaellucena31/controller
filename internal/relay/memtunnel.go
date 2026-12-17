package relay

// Túnel cifrado da memória externa. Por fora só se vê o upgrade de um
// WebSocket para um caminho fixo (TunnelPath), sem token, sem id e sem
// cabeçalhos com segredos. Por dentro corre o canal secure (Noise NNpsk0,
// com segredo para a frente), com a chave derivada do token do relay: só
// quem tem o token completa o handshake. Cada pedido da memória (o método,
// o caminho, os tokens e o corpo) vai num pacote cifrado; o relay decifra-o,
// trata-o com o mesmo código das rotas /v1/mem e responde noutro pacote.
//
// Pacote: 4 bytes (big endian) com o tamanho do cabeçalho, o cabeçalho em
// JSON (tunnelHead) e o corpo em bruto. Os pedidos levam um id, e as
// respostas o mesmo id: vários pedidos podem estar no ar na mesma ligação.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/rafaellucena31/controller/internal/memshare"
	"github.com/rafaellucena31/controller/internal/secure"
)

// TunnelPath é o único caminho do túnel. Fixo e sem nada que identifique
// quem liga ou o que vai fazer.
const TunnelPath = "/v1/ws"

const (
	tunnelHandshake = 15 * time.Second // prazo do handshake
	tunnelIdle      = 3 * time.Minute  // o relay fecha um túnel parado há tanto tempo
	tunnelParallel  = 4                // pedidos tratados ao mesmo tempo, por túnel
	tunnelMaxHead   = 16 << 10         // cabeçalho de um pacote
	tunnelSlack     = 1 << 20          // folga do pacote sobre o maior corpo
)

// tunnelInfo separa a chave do túnel de qualquer outro uso do token.
var tunnelInfo = "controller/mem-tunnel/v1"

// tunnelKey é a chave do túnel: HKDF-SHA256 do token do relay.
func tunnelKey(token string) []byte {
	k, err := hkdf.Key(sha256.New, []byte(token), nil, tunnelInfo, 32)
	if err != nil {
		panic(err) // só com um tamanho impossível
	}
	return k
}

// tunnelHead é o cabeçalho de um pacote. Um pedido tem Method e Path; uma
// resposta tem Status. Header só leva os cabeçalhos que a memória usa.
type tunnelHead struct {
	ID     uint64            `json:"id"`
	Method string            `json:"m,omitempty"`
	Path   string            `json:"p,omitempty"`
	Status int               `json:"s,omitempty"`
	Header map[string]string `json:"h,omitempty"`
}

// Os cabeçalhos que passam no túnel, num sentido e no outro.
var (
	tunnelReqHeaders  = []string{"Authorization", memWriteHeader, "If-None-Match"}
	tunnelRespHeaders = []string{memshare.HeaderMem, "Content-Type", "ETag", "Retry-After"}
)

func encodePacket(h tunnelHead, body []byte) ([]byte, error) {
	head, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	if len(head) > tunnelMaxHead {
		return nil, errors.New("relay: cabeçalho do pacote grande demais")
	}
	out := make([]byte, 4, 4+len(head)+len(body))
	binary.BigEndian.PutUint32(out, uint32(len(head)))
	return append(append(out, head...), body...), nil
}

func decodePacket(p []byte) (tunnelHead, []byte, error) {
	var h tunnelHead
	if len(p) < 4 {
		return h, nil, errors.New("relay: pacote curto")
	}
	n := binary.BigEndian.Uint32(p)
	if n > tunnelMaxHead || int(n) > len(p)-4 {
		return h, nil, errors.New("relay: cabeçalho do pacote inválido")
	}
	dec := json.NewDecoder(bytes.NewReader(p[4 : 4+n]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return h, nil, errors.New("relay: cabeçalho do pacote inválido")
	}
	return h, p[4+n:], nil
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

// serveTunnel aceita um túnel: upgrade, handshake e depois os pacotes. Um
// handshake falhado (outra chave, lixo) conta no limitador do IP.
func (h *Hub) serveTunnel(w http.ResponseWriter, r *http.Request, ip string) {
	if h.fails.locked(ip) {
		http.Error(w, "bloqueado", http.StatusTooManyRequests)
		return
	}
	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	default:
		http.Error(w, "limite de ligações atingido", http.StatusTooManyRequests)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(maxFrame)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newConn(ctx, cancel, ws, "túnel")
	defer c.Close()

	c.SetDeadline(time.Now().Add(tunnelHandshake))
	sc, err := secure.Server(c, tunnelKey(h.cfg.Token))
	if err != nil {
		if errors.Is(err, secure.ErrAuth) {
			if h.fails.fail(ip) {
				h.cfg.Log.Printf("túnel: chave errada de %s: IP bloqueado por %s", ip, h.cfg.Lockout)
			} else {
				h.cfg.Log.Printf("túnel: chave errada de %s", ip)
			}
		}
		return
	}
	c.SetDeadline(time.Time{})
	sc.MaxMessage = h.tunnelMaxMessage()
	h.tunnelLoop(ctx, sc, r)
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

// tunnelLoop lê os pacotes e trata até tunnelParallel ao mesmo tempo. Um
// pacote estragado, de quem já provou ter a chave, fecha o túnel.
func (h *Hub) tunnelLoop(ctx context.Context, sc *secure.Conn, up *http.Request) {
	var wg sync.WaitGroup
	defer wg.Wait()
	defer sc.Close()
	slots := make(chan struct{}, tunnelParallel)
	for {
		sc.SetReadDeadline(time.Now().Add(tunnelIdle))
		msg, err := sc.ReadMessage()
		if err != nil {
			return
		}
		head, body, err := decodePacket(msg)
		if err != nil || head.Method == "" || head.Status != 0 {
			h.cfg.Log.Printf("túnel: pacote inválido; a fechar")
			return
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			out, ok := h.tunnelServe(ctx, up, head, body)
			if !ok {
				sc.Close() // a resposta perde-se: corta o túnel inteiro
				return
			}
			if sc.WriteMessage(out) != nil {
				sc.Close()
			}
		}()
	}
}

// tunnelServe trata um pedido do túnel como se viesse do upgrade: o mesmo IP
// (e o X-Forwarded-For, para o limitador atrás de um proxy de confiança).
// ok falso: a resposta perde-se (só os testes o pedem, com Hijack).
func (h *Hub) tunnelServe(ctx context.Context, up *http.Request, head tunnelHead, body []byte) ([]byte, bool) {
	timeout := time.Minute
	if s := h.cfg.Mem; s != nil {
		timeout = s.cfg.RequestTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	w := &tunnelWriter{header: http.Header{}}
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
		return nil, false
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	rh := tunnelHead{ID: head.ID, Status: w.status, Header: map[string]string{}}
	for _, k := range tunnelRespHeaders {
		if v := w.header.Get(k); v != "" {
			rh.Header[k] = v
		}
	}
	out, err := encodePacket(rh, w.body.Bytes())
	if err != nil {
		return nil, false
	}
	return out, true
}

// tunnelWriter guarda a resposta de um pedido do túnel. Hijack corta a
// resposta (como uma ligação que cai): os testes usam-no para perder
// respostas.
type tunnelWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
	cut    bool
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
	return w.body.Write(p)
}

// Flush não faz nada: a resposta vai inteira, num pacote.
func (w *tunnelWriter) Flush() {}

func (w *tunnelWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.cut = true
	a, b := net.Pipe()
	b.Close()
	return a, nil, nil
}
