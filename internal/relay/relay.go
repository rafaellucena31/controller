// Package relay liga duas máquinas que só conseguem fazer ligações de saída.
//
// Cada ponta abre um túnel WebSocket em / e indica uma sala e um papel,
// "listen" ou "dial". Para os convidados de coworking, a chave do túnel
// identifica a sala e o papel é sempre "dial". O relay avisa as duas pontas
// quando as emparelha e passa os dados entre elas. O canal Noise de ponta
// a ponta (internal/secure) mantém o conteúdo cifrado para o relay.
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
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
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
	Pin      string
	GuestKey []byte // só em Listen de coworking: tunnelwire.GuestKey(segredo)

	openTimeout time.Duration // prazo da abertura do túnel (testes; 0: roomOpenTimeout)
}

// Enabled diz se o relay foi configurado.
func (o Options) Enabled() bool { return o.URL != "" }

// Validate verifica os campos obrigatórios e o formato.
func (o Options) Validate() error {
	if _, err := o.tunnelURL(); err != nil {
		return err
	}
	// A escuta aceita todas as opções. Dial restringe-as ao seu papel.
	return o.validateRoom(roleListen)
}

func (o Options) validateRoom(role string) error {
	if !validRoom(o.Room) {
		return errors.New("sala do relay inválida: use 1 a 64 caracteres entre letras, dígitos, '-', '_' e '.'")
	}
	if o.Token == "" {
		return errors.New("token do relay não definido")
	}
	if o.GuestKey != nil && (role != roleListen || !strings.HasPrefix(o.Room, shareRoomPrefix) || len(o.GuestKey) != sha256.Size) {
		return errGuestKey
	}
	return nil
}

var errGuestKey = errors.New("relay: a chave de convidado tem de ter 32 bytes e só é válida na escuta de uma sala cw-")

// tunnelURL é o endereço do túnel: só o esquema e o anfitrião do endereço
// do relay, mais TunnelPath. O endereço não pode ter mais nada (utilizador,
// caminho, consulta, fragmento): iria no upgrade, à vista de quem está no
// caminho. Os erros não repetem o endereço.
func (o Options) tunnelURL() (string, error) {
	if runtime.GOOS == "js" && o.Pin != "" {
		return "", errors.New("o browser não suporta o pin do relay")
	}
	if o.Pin != "" && !validPin(o.Pin) {
		return "", errPin
	}
	u, err := url.Parse(o.URL)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return "", errors.New("endereço do relay inválido (ex.: wss://203.0.113.10:443)")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", errors.New("endereço do relay inválido: só wss://anfitrião[:porta], sem utilizador, caminho, consulta ou fragmento")
	}
	switch u.Scheme {
	case "wss", "https":
		return "wss://" + u.Host + TunnelPath, nil
	case "ws", "http":
		// Sem TLS, só para a própria máquina (testes, ou um relay atrás de
		// um proxy local); e nunca com pin, que é do certificado.
		switch h := u.Hostname(); {
		case o.Pin != "":
			return "", errors.New("endereço do relay: o pin só faz sentido com wss://")
		case h != "localhost" && h != "127.0.0.1" && h != "::1":
			return "", errors.New("endereço do relay tem de começar por wss:// (ws:// só para localhost)")
		}
		return "ws://" + u.Host + TunnelPath, nil
	}
	return "", errors.New("endereço do relay tem de começar por wss://")
}

// errPinMismatch: o certificado do relay não tem o SHA-256 do pin.
var errPinMismatch = errors.New("relay: o certificado não confere com o pin (pode haver inspeção TLS no caminho)")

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

// WeakToken diz se o token parece fraco para chave do túnel: menos de 32
// caracteres ou poucos caracteres diferentes. A chave sai do token por HKDF,
// que não acrescenta entropia: o token deve ser aleatório (32 bytes).
func WeakToken(tok string) bool {
	seen := map[rune]bool{}
	for _, r := range tok {
		seen[r] = true
	}
	return len(tok) < 32 || len(seen) < 10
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
					return errPinMismatch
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

// pinger mantém a ligação viva através de NAT e proxies, e deteta a morte da
// outra ponta. Precisa de haver sempre uma leitura em curso para ver os pongs.
func pinger(ctx context.Context, ws *websocket.Conn, cut func(), every time.Duration) {
	if every <= 0 {
		every = pingEvery
	}
	t := time.NewTicker(every)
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
				cut() // corta por baixo: um fecho da biblioteca a meio também se solta
				return
			}
		}
	}
}

type addr string

func (a addr) Network() string { return "relay" }
func (a addr) String() string  { return "relay:" + string(a) }

// Listener espera por ligações na sala. Cada Accept estaciona uma ligação no
// relay até aparecer um iniciador, e religa sozinho quando a rede falha.
type Listener struct {
	first  atomic.Pointer[pendingRoom]
	o      Options
	logf   func(format string, a ...any)
	ctx    context.Context
	cancel context.CancelFunc
}

// Listen só devolve a escuta depois da confirmação cifrada do registo.
func Listen(o Options, logf func(format string, a ...any)) (*Listener, error) {
	return ListenContext(context.Background(), o, logf)
}

// ListenContext associa o registo e a escuta ao tempo de vida do link.
func ListenContext(ctx context.Context, o Options, logf func(string, ...any)) (*Listener, error) {
	l, err := newListener(ctx, o, logf)
	if err != nil {
		return nil, err
	}
	r, err := requestRoom(l.ctx, l.o, roleListen, nil)
	if err != nil {
		l.Close()
		return nil, err
	}
	l.first.Store(r)
	return l, nil
}

// NewListener adia o primeiro registo até Accept. Serve os processos
// permanentes que têm de arrancar e religar mesmo sem rede.
func NewListener(o Options, logf func(format string, a ...any)) (*Listener, error) {
	return newListener(context.Background(), o, logf)
}

func newListener(parent context.Context, o Options, logf func(string, ...any)) (*Listener, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ctx, cancel := context.WithCancel(parent)
	o.GuestKey = slices.Clone(o.GuestKey)
	return &Listener{o: o, logf: logf, ctx: ctx, cancel: cancel}, nil
}

// Accept bloqueia até um iniciador ser emparelhado ou até Close.
func (l *Listener) Accept() (net.Conn, error) {
	backoff := time.Second
	failing := false
	for {
		start := time.Now()
		var c net.Conn
		var err error
		if first := l.first.Swap(nil); first != nil {
			c, err = first.pair()
		} else {
			c, err = connect(l.ctx, l.o, roleListen)
		}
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
				l.logf("%v; a tentar de novo", err) // os erros de connect já dizem «relay:»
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
