// Package relay liga duas máquinas que só conseguem fazer ligações de saída.
//
// Cada ponta abre um WebSocket para o relay e indica uma sala e um papel:
// "listen" (quem espera, por exemplo o controller-server) ou "dial" (quem
// inicia). O relay emparelha um listen com um dial, envia "ready" às duas
// pontas e a partir daí só copia bytes. O conteúdo vai cifrado ponta a ponta
// pelo canal Noise (internal/secure), por isso o relay nunca vê texto em claro.
package relay

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	roleListen = "listen"
	roleDial   = "dial"
	readyMsg   = "ready"

	// maxFrame limita cada mensagem WebSocket. As pontas enviam blocos de até
	// 32 KiB; a folga cobre implementações futuras.
	maxFrame = 1 << 20

	pingEvery   = 25 * time.Second
	pingTimeout = 20 * time.Second
)

// Variáveis de ambiente lidas por FromEnv.
const (
	EnvURL   = "CONTROLLER_RELAY"
	EnvRoom  = "CONTROLLER_RELAY_ROOM"
	EnvToken = "CONTROLLER_RELAY_TOKEN"
	EnvPin   = "CONTROLLER_RELAY_PIN"
)

// ErrNoListener indica que ninguém está à espera na sala.
var ErrNoListener = errors.New("relay: ninguém à escuta nessa sala (a outra máquina está ligada ao relay?)")

// Options identifica o relay e a sala. Nada disto é fixo no código.
type Options struct {
	URL   string // wss://host-ou-ip[:porta]; ws:// só para testes
	Room  string // nome da sala, igual nas duas pontas
	Token string // token de acesso ao relay
	// Pin é o SHA-256 (hex) do certificado do relay. Quando definido, substitui
	// a validação normal: serve para certificados autoassinados, por exemplo
	// quando o relay só tem IP.
	Pin string
}

// Enabled diz se o relay foi configurado.
func (o Options) Enabled() bool { return o.URL != "" }

// Validate verifica os campos obrigatórios e o formato.
func (o Options) Validate() error {
	u, err := url.Parse(o.URL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("endereço do relay inválido: %q (ex.: wss://203.0.113.10:443)", o.URL)
	}
	switch u.Scheme {
	case "wss", "ws", "https", "http":
	default:
		return fmt.Errorf("endereço do relay tem de começar por wss:// (recebido %q)", o.URL)
	}
	if !validRoom(o.Room) {
		return errors.New("sala do relay inválida: use 1 a 64 caracteres entre letras, dígitos, '-', '_' e '.'")
	}
	if o.Token == "" {
		return errors.New("token do relay não definido")
	}
	if o.Pin != "" && !validPin(o.Pin) {
		return errPin
	}
	return nil
}

var errPin = errors.New("pin do relay inválido: tem de ser o SHA-256 do certificado em hexadecimal")

// validPin diz se p (não vazio) é um SHA-256 em hex, com ou sem ':' e espaços.
func validPin(p string) bool {
	b, err := hex.DecodeString(normalizePin(p))
	return err == nil && len(b) == sha256.Size
}

// LoadToken lê o token de um ficheiro ou, se file for vazio, de CONTROLLER_RELAY_TOKEN.
// A variável é removida do ambiente para não passar aos comandos executados.
func LoadToken(file string) (string, error) {
	tok := os.Getenv(EnvToken)
	os.Unsetenv(EnvToken)
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("ler ficheiro do token do relay: %w", err)
		}
		tok = strings.TrimSpace(string(b))
	}
	return tok, nil
}

func validRoom(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

func normalizePin(p string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(p))
}

func (o Options) endpoint(role string) string {
	return strings.TrimRight(o.URL, "/") + "/v1/room/" + url.PathEscape(o.Room) + "?role=" + role
}

func (o Options) httpClient() *http.Client {
	return &http.Client{Transport: pinnedTransport(o.Pin)}
}

// pinnedTransport é o transporte HTTP para um relay. Com pin, o certificado
// tem de ter esse SHA-256 (substitui a validação normal: serve para
// certificados autoassinados); sem pin, a validação é a normal.
func pinnedTransport(pin string) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if pin != "" {
		want := normalizePin(pin)
		tr.TLSClientConfig = &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, // a verificação é feita abaixo, contra o pin
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 {
					return errors.New("relay: o servidor não apresentou certificado")
				}
				sum := sha256.Sum256(raw[0])
				if hex.EncodeToString(sum[:]) != want {
					return fmt.Errorf("relay: o certificado não confere com o pin (recebido %s); "+
						"pode haver inspeção TLS no caminho", hex.EncodeToString(sum[:]))
				}
				return nil
			},
		}
	}
	return tr
}

// Dial liga-se à sala como iniciador e espera pelo emparelhamento.
// O ctx só limita a ligação e o emparelhamento, não a vida da ligação.
func Dial(ctx context.Context, o Options) (net.Conn, error) {
	return connect(ctx, o, roleDial)
}

func connect(ctx context.Context, o Options, role string) (net.Conn, error) {
	ws, resp, err := websocket.Dial(ctx, o.endpoint(role), &websocket.DialOptions{
		HTTPClient: o.httpClient(),
		HTTPHeader: http.Header{"Authorization": {"Bearer " + o.Token}},
	})
	if err != nil {
		if resp != nil {
			switch resp.StatusCode {
			case http.StatusUnauthorized:
				return nil, errors.New("relay: token recusado")
			case http.StatusTooManyRequests:
				return nil, errors.New("relay: demasiadas tentativas ou sala cheia; tente mais tarde")
			}
		}
		return nil, fmt.Errorf("relay: ligação a %s falhou: %w", o.URL, err)
	}
	ws.SetReadLimit(maxFrame)

	// A vida da ligação não depende do ctx de quem chamou.
	life, cancel := context.WithCancel(context.Background())
	go pinger(life, ws, cancel)

	// Espera pelo "ready". O ctx de quem chamou pode interromper a espera, mas
	// só a espera: quem chama costuma cancelá-lo mal recebe a ligação, e isso
	// não a pode fechar. stop diz se o cancelamento ainda foi a tempo de ser
	// travado; se não foi, a ligação já está a ser fechada e não serve.
	stop := context.AfterFunc(ctx, cancel)
	typ, data, err := ws.Read(life)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		cancel()
		ws.CloseNow()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if websocket.CloseStatus(err) == statusNoListener {
			return nil, ErrNoListener
		}
		return nil, fmt.Errorf("relay: à espera do emparelhamento: %w", err)
	}
	if typ != websocket.MessageText || string(data) != readyMsg {
		cancel()
		ws.CloseNow()
		return nil, errors.New("relay: resposta inesperada do relay")
	}
	return newConn(life, cancel, ws, o.Room), nil
}

// pinger mantém a ligação viva através de NAT e proxies, e deteta a morte da
// outra ponta. Precisa de haver sempre uma leitura em curso para ver os pongs.
func pinger(ctx context.Context, ws *websocket.Conn, cancel context.CancelFunc) {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, c := context.WithTimeout(ctx, pingTimeout)
			err := ws.Ping(pctx)
			c()
			if err != nil {
				cancel()
				ws.CloseNow()
				return
			}
		}
	}
}

// conn adapta o WebSocket a net.Conn. Usa um net.Pipe para herdar a semântica
// de prazos (SetDeadline), que o servidor e o cliente usam.
type conn struct {
	net.Conn // ponta local do pipe
	ws       *websocket.Conn
	cancel   context.CancelFunc
	addr     addr
	once     sync.Once
}

type addr string

func (a addr) Network() string { return "relay" }
func (a addr) String() string  { return "relay:" + string(a) }

func newConn(ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn, room string) net.Conn {
	local, inner := net.Pipe()
	c := &conn{Conn: local, ws: ws, cancel: cancel, addr: addr(room)}

	// WebSocket -> pipe. Corre sempre, para os pings serem respondidos.
	go func() {
		defer inner.Close()
		defer cancel()
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary {
				continue
			}
			if _, err := inner.Write(data); err != nil {
				return
			}
		}
	}()
	// pipe -> WebSocket.
	go func() {
		defer cancel()
		buf := make([]byte, 32<<10)
		for {
			n, err := inner.Read(buf)
			if n > 0 {
				if werr := ws.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					inner.Close()
					return
				}
			}
			if err != nil {
				ws.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}()
	return c
}

func (c *conn) RemoteAddr() net.Addr { return c.addr }

func (c *conn) Close() error {
	err := c.Conn.Close()
	// Dá tempo ao fecho limpo do WebSocket; depois corta.
	c.once.Do(func() {
		go func() {
			time.Sleep(2 * time.Second)
			c.cancel()
			c.ws.CloseNow()
		}()
	})
	return err
}

// Listener espera por ligações na sala. Cada Accept estaciona uma ligação no
// relay até aparecer um iniciador, e religa sozinho quando a rede falha.
type Listener struct {
	o      Options
	logf   func(format string, a ...any)
	ctx    context.Context
	cancel context.CancelFunc
}

// Listen cria um Listener. logf pode ser nil.
func Listen(o Options, logf func(format string, a ...any)) (*Listener, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Listener{o: o, logf: logf, ctx: ctx, cancel: cancel}, nil
}

// Accept bloqueia até um iniciador ser emparelhado ou até Close.
func (l *Listener) Accept() (net.Conn, error) {
	backoff := time.Second
	failing := false
	for {
		start := time.Now()
		c, err := connect(l.ctx, l.o, roleListen)
		if err == nil {
			if failing {
				l.logf("relay: ligação restabelecida")
			}
			return c, nil
		}
		if l.ctx.Err() != nil {
			return nil, net.ErrClosed
		}
		// Uma ligação que esteve estacionada muito tempo e caiu é normal
		// (proxies cortam ligações longas): religa sem alarme.
		if time.Since(start) > time.Minute {
			backoff = time.Second
		} else {
			if !failing {
				l.logf("relay: %v; a tentar de novo", err)
			}
			failing = true
		}
		select {
		case <-time.After(backoff):
		case <-l.ctx.Done():
			return nil, net.ErrClosed
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// Close interrompe o Accept em curso.
func (l *Listener) Close() error { l.cancel(); return nil }

// Addr devolve a sala.
func (l *Listener) Addr() net.Addr { return addr(l.o.Room) }
