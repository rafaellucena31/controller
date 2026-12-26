// Package agent é o lado local do COMPILOT: liga-se ao hub (diretamente ou
// pelo relay) e expõe um WebSocket em 127.0.0.1 para a interface.
//
// A ligação ao hub nunca começa sozinha: só existe depois de a interface pedir
// "link.connect", e fecha com "link.disconnect". Se cair sem ser pedido (rede,
// relay, hub reiniciado), o agent volta a tentar até conseguir ou até a
// interface pedir "link.disconnect".
package agent

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"app/internal/hub"
	"app/internal/link"
	"app/internal/orchestrator"
	"app/internal/relay"
	"app/internal/screen"
	"app/internal/secure"
	"app/internal/tools"
)

// Target diz como chegar ao hub. HubAddr (host:porta) tem prioridade sobre o relay.
type Target struct {
	HubAddr string
	Relay   relay.Options
	PSK     []byte
	// Instance é o código desta instância do COMPILOT. O hub só mostra os
	// projetos e conversas da mesma instância; duas máquinas com o mesmo
	// código partilham-nos. Vazio = sem instância (o comportamento antigo).
	Instance string
	// Tools são as ferramentas de leitura que o Claude pode usar nesta máquina.
	// nil, ou sem pastas autorizadas, não oferece nenhuma.
	Tools *tools.Set
	// Logf regista cada ferramenta usada pelo Claude; pode ser nil.
	Logf func(format string, a ...any)
	// Scopes guarda os bilhetes que dão a um pedido ferramentas diferentes das
	// normais (outra pasta, ou escrita). nil = só as ferramentas de Tools.
	Scopes *Scopes
	// Fallback, com HubAddr e o relay preenchidos: tenta primeiro a ligação
	// direta (a rede local) e, se o hub não estiver ao alcance, vai pelo relay.
	Fallback bool
	// Machine apresenta esta máquina ao hub (nil = não se apresenta). Precisa
	// de Instance.
	Machine *hub.Machine
	// Grant responde a machine.grant: o hub pede um bilhete das ferramentas
	// desta máquina para um pedido feito noutro dispositivo. nil = recusa.
	Grant func(data []byte) ([]byte, error)
	// Screen responde aos pedidos screen.* (ver o ecrã desta máquina noutro
	// dispositivo). nil = recusa.
	Screen func(ctx context.Context, method string, data []byte) ([]byte, error)
}

// directWait é quanto se espera pela ligação direta quando o relay não chega
// a responder. Com as duas rotas a direta sai primeiro e corre sozinha durante
// directHead; depois o relay arranca em paralelo e, com ele pronto, a direta
// só tem até directPrefer (contado do início) para ganhar.
var (
	directWait   = 3 * time.Second
	directHead   = 300 * time.Millisecond
	directPrefer = 1200 * time.Millisecond
)

// As rotas até ao hub.
const (
	RouteDirect = "direct"
	RouteRelay  = "relay"
)

// scopeGrace é quanto tempo o bilhete de um pedido sobrevive à interface que
// o fez (o pedido continua a correr no hub e ela pode voltar para o retomar).
const scopeGrace = 15 * time.Minute

// Scopes são os bilhetes em vigor. Um bilhete é emitido nesta máquina para um
// pedido, viaja com ele até ao hub e volta em cada chamada de ferramenta; o
// que ele permite fica decidido aqui, não no hub.
type Scopes struct {
	mu sync.Mutex
	m  map[string]*tools.Set
}

// Grant emite um bilhete para set, válido até release.
func (s *Scopes) Grant(set *tools.Set) (scope string, release func()) {
	var b [24]byte
	rand.Read(b[:])
	scope = hex.EncodeToString(b[:])
	s.mu.Lock()
	if s.m == nil {
		s.m = map[string]*tools.Set{}
	}
	s.m[scope] = set
	s.mu.Unlock()
	return scope, func() {
		s.mu.Lock()
		delete(s.m, scope)
		s.mu.Unlock()
	}
}

func (s *Scopes) lookup(scope string) *tools.Set {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[scope]
}

// toolSet escolhe as ferramentas de um pedido: as normais sem bilhete, as do
// bilhete se ele ainda valer, e nenhumas se já não valer.
func (t Target) toolSet(scope string) *tools.Set {
	if scope == "" {
		return t.Tools
	}
	return t.Scopes.lookup(scope)
}

// fallback diz se o destino tem as duas rotas e as tenta por ordem.
func (t Target) fallback() bool {
	return t.Fallback && t.HubAddr != "" && t.Relay.Enabled()
}

// Describe devolve o destino sem segredos, para mostrar na interface.
func (t Target) Describe() string {
	if t.fallback() {
		return fmt.Sprintf("direto %s, senão relay %s (sala %s)", t.HubAddr, t.Relay.URL, t.Relay.Room)
	}
	if t.HubAddr != "" {
		return "direto " + t.HubAddr
	}
	return fmt.Sprintf("relay %s (sala %s)", t.Relay.URL, t.Relay.Room)
}

// DialSecure abre só o canal cifrado até ao hub (direto ou pelo relay).
func DialSecure(ctx context.Context, t Target) (*secure.Conn, error) {
	sc, _, err := dialRoute(ctx, t)
	return sc, err
}

// As duas maneiras de chegar ao hub (variáveis para os testes).
var (
	dialTCP = func(ctx context.Context, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	dialRelay = relay.Dial
)

// dialBoth abre a ligação pela rede local ou pelo relay, a que servir primeiro:
// a direta sai à frente e, se demorar, o relay arranca em paralelo (fora de
// casa não se fica à espera de uma rede local que não existe). Só a rota
// escolhida chega a falar com o hub: a outra fecha antes do primeiro byte.
func dialBoth(ctx context.Context, t Target) (net.Conn, string, error) {
	type got struct {
		c   net.Conn
		err error
	}
	start := time.Now()
	dctx, dcancel := context.WithTimeout(ctx, directWait)
	defer dcancel()
	rctx, rcancel := context.WithCancel(ctx)
	defer rcancel()
	direct, viaRelay := make(chan got, 1), make(chan got, 1)
	go func() {
		c, err := dialTCP(dctx, t.HubAddr)
		direct <- got{c, err}
	}()
	relayOn := false
	startRelay := func() {
		if relayOn {
			return
		}
		relayOn = true
		go func() {
			var g got
			if g.err = t.Relay.Validate(); g.err == nil {
				g.c, g.err = dialRelay(rctx, t.Relay)
			}
			viaRelay <- g
		}()
	}
	// drop fecha o que a rota que perdeu ainda vier a abrir.
	drop := func(ch chan got) {
		go func() {
			if g := <-ch; g.c != nil {
				g.c.Close()
			}
		}()
	}
	head := time.NewTimer(directHead)
	defer head.Stop()
	var prefer <-chan time.Time
	var d, r *got
	for {
		select {
		case g := <-direct:
			if g.err == nil {
				switch {
				case r != nil && r.c != nil:
					r.c.Close()
				case relayOn && r == nil:
					rcancel()
					drop(viaRelay)
				}
				return g.c, RouteDirect, nil
			}
			if ctx.Err() != nil { // quem pediu desistiu: não se vai ao relay
				if relayOn && r == nil {
					drop(viaRelay)
				}
				return nil, "", g.err
			}
			d = &g
			startRelay()
		case <-head.C:
			startRelay()
		case g := <-viaRelay:
			r = &g
			if d == nil && g.err == nil {
				// O relay está pronto e a direta ainda não respondeu.
				prefer = time.After(directPrefer - time.Since(start))
			}
		case <-prefer:
			dcancel()
			drop(direct)
			return r.c, RouteRelay, nil
		}
		if d != nil && r != nil {
			if r.err != nil {
				return nil, "", fmt.Errorf("nem direto (%v) nem pelo relay: %w", d.err, r.err)
			}
			return r.c, RouteRelay, nil
		}
	}
}

// dialRoute abre o canal cifrado e diz por que rota foi. Com Fallback só a
// falta de alcance da ligação direta leva ao relay: uma password errada falha
// logo, para não gastar no hub duas tentativas por cada uma.
func dialRoute(ctx context.Context, t Target) (*secure.Conn, string, error) {
	var c net.Conn
	var err error
	route := RouteDirect
	dialRelay := func() {
		route = RouteRelay
		if err = t.Relay.Validate(); err == nil {
			c, err = relay.Dial(ctx, t.Relay)
		}
	}
	switch {
	case t.fallback():
		c, route, err = dialBoth(ctx, t)
	case t.HubAddr != "":
		d := net.Dialer{}
		c, err = d.DialContext(ctx, "tcp", t.HubAddr)
	case t.Relay.Enabled():
		dialRelay()
	default:
		err = errors.New("sem destino: configure o endereço do hub ou o relay")
	}
	if err != nil {
		return nil, "", err
	}
	c.SetDeadline(time.Now().Add(15 * time.Second))
	sc, err := secure.Client(c, t.PSK)
	if err != nil {
		c.Close()
		return nil, "", fmt.Errorf("autenticação no hub falhou: %w", err)
	}
	c.SetDeadline(time.Time{})
	return sc, route, nil
}

// Dial abre o canal cifrado até ao hub e devolve a ligação de RPC, já a servir.
func Dial(ctx context.Context, t Target) (*link.Conn, error) {
	lc, _, err := DialRoute(ctx, t)
	return lc, err
}

// DialRoute é Dial, e diz também por que rota a ligação foi feita.
func DialRoute(ctx context.Context, t Target) (*link.Conn, string, error) {
	sc, route, err := dialRoute(ctx, t)
	if err != nil {
		return nil, "", err
	}
	lc := link.New(sc)
	t.registerTools(lc)
	go lc.Serve()
	if t.Instance != "" {
		// Antes de qualquer outro pedido: sem isto o hub tratava esta ligação
		// como sem instância e mostrava os projetos errados.
		hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := Hello(hctx, lc, t.Instance, t.Machine); err != nil {
			lc.Close()
			return nil, "", fmt.Errorf("o hub não aceitou a instância (hub desatualizado?): %w", err)
		}
	}
	return lc, route, nil
}

// Hello apresenta a ligação ao hub: a instância e, se houver, a máquina. Pode
// repetir-se para atualizar o que a máquina diz de si. Um hub anterior às
// máquinas ignora-a.
func Hello(ctx context.Context, lc *link.Conn, instance string, m *hub.Machine) error {
	hello := map[string]any{"instance": instance}
	if m != nil && m.ID != "" {
		hello["machine"] = m
	}
	ask, _ := json.Marshal(hello)
	_, err := lc.Call(ctx, "hub.hello", ask, nil)
	return err
}

// registerTools deixa o hub listar e chamar as ferramentas locais.
func (t Target) registerTools(lc *link.Conn) {
	lc.Handle("machine.grant", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		if t.Grant == nil {
			return nil, errNoSharing
		}
		return t.Grant(data)
	})
	for _, m := range []string{"screen.start", "screen.frame", "screen.input", "screen.stop"} {
		lc.Handle(m, func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			if t.Screen == nil {
				return nil, errNoScreen
			}
			return t.Screen(ctx, m, data)
		})
	}
	lc.Handle("tool.list", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		var ask struct {
			Scope string `json:"scope"`
			// Images: o hub sabe entregar imagens ao utilizador. Um hub
			// anterior não o diz e fica sem as ferramentas que as mostram.
			Images bool `json:"images"`
		}
		json.Unmarshal(data, &ask)
		specs := []tools.Spec{}
		if set := t.toolSet(ask.Scope); set != nil {
			specs = append(specs, set.List()...)
			if ask.Images {
				specs = append(specs, set.ImageSpecs()...)
			}
		}
		return json.Marshal(specs)
	})
	lc.Handle("tool.invoke", func(ctx context.Context, data []byte, stream func([]byte) error) ([]byte, error) {
		var call hub.ToolCall
		if err := json.Unmarshal(data, &call); err != nil {
			return nil, errors.New("pedido de ferramenta mal formado")
		}
		res := hub.ToolResult{Text: "no tools are available on this machine", IsError: true}
		if set := t.toolSet(call.Scope); set != nil && tools.IsImageTool(call.Name) {
			var img *tools.Image
			if res.Text, img, res.IsError = set.InvokeImage(ctx, call.Name, call.Arguments); img != nil {
				// Os bytes seguem aos blocos, antes da resposta: uma mensagem
				// só com a imagem inteira prendia o ping da ligação.
				for off := 0; off < len(img.Data); off += tools.TransferBlock {
					if err := stream(img.Data[off:min(off+tools.TransferBlock, len(img.Data))]); err != nil {
						return nil, err
					}
				}
				res.Host, _ = os.Hostname()
				res.Images = []hub.ToolImage{{Name: img.Name, MediaType: img.MediaType, Size: len(img.Data), Width: img.Width, Height: img.Height}}
			}
		} else if set != nil {
			res.Text, res.IsError = set.Invoke(ctx, call.Name, call.Arguments)
			if !res.IsError && (call.Name == "write_file" || call.Name == "edit_file") {
				res.Host, _ = os.Hostname()
			}
		} else if call.Scope != "" {
			res.Text = "the permission for this request has ended"
		}
		if t.Logf != nil && (res.IsError || !tools.TransferBlockOp(call.Name)) {
			args := string(call.Arguments)
			if text, ok := tools.TransferLog(call.Name, call.Arguments); ok {
				args = text // sem o conteúdo do ficheiro
			}
			if r := []rune(args); len(r) > 200 {
				args = string(r[:200]) + "…"
			}
			t.Logf("ferramenta %s %s -> erro=%v, %d bytes", call.Name, args, res.IsError, len(res.Text))
		}
		return json.Marshal(res)
	})
}

// Server é o WebSocket local para a interface.
type Server struct {
	Target Target
	Log    *log.Logger
	// AdminRelay e AdminTarget definem o modo administração (ver admin.go):
	// a sala do relay onde esperar e o controller-server local a servir.
	AdminRelay  relay.Options
	AdminTarget string
	// DefaultExecutor e CopilotCmd configuram o orquestrador de planos.
	DefaultExecutor string
	CopilotCmd      []string
	// Unrestricted: as pastas deixam de ser um limite. A interface escolhe a
	// pasta do projeto em cada pedido ("root") e ela é só o ponto de partida.
	Unrestricted bool
	token        string
	orch         *orchestrator.Manager

	mu     sync.Mutex
	lc     *link.Conn
	admin  *adminBridge
	subs   map[*uiConn]struct{}
	remote map[string]func() // conversa em controlo remoto -> liberta o bilhete das ferramentas
	// prefix vai à frente do título das conversas novas (definições do COMPILOT).
	prefix string
	// Machine é esta máquina tal como se apresenta ao hub (machine.go). A
	// interface pode mudá-la com ui.machine; nil = não se apresenta.
	Machine *hub.Machine
	folders map[string]string // projeto -> pasta principal nesta máquina
	defRoot string            // a pasta dos projetos sem pasta própria
	via     []func()          // bilhetes dados a pedidos de outros dispositivos
	// screens guarda a sessão em que outro dispositivo vê o ecrã desta máquina
	// (screen.go).
	screens    *screen.Host
	screenOnce sync.Once
	route      string // por onde foi a ligação atual (RouteDirect ou RouteRelay)
	// want: o utilizador quer estar ligado (ligou e não desligou). Se a ligação
	// cair com want, retryLoop volta a tentar até retryCancel ser chamado.
	want        bool
	retryCancel context.CancelFunc
	retryKick   chan struct{} // link.check: a tentativa seguinte é já
	retryN      int           // tentativas falhadas desde a queda
	retryErr    string        // porque caiu, ou porque falhou a última tentativa

	// Ring, se existir, recebe o que Log escreve e mostra-o em link.log (numa
	// app móvel não há outro sítio onde ler o registo do núcleo).
	Ring *LogRing
}

var (
	// retryDelays são as esperas antes de cada nova tentativa; a última
	// repete-se. A primeira é curta: quase sempre a rede só mudou (outro
	// Wi-Fi, dados móveis) e o hub está lá.
	retryDelays = []time.Duration{500 * time.Millisecond, 2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}
	// pingEvery é o intervalo (e o prazo) do ping que descobre uma ligação
	// morta sem aviso. Uma ligação que fecha é notada logo (ver watch).
	pingEvery = 20 * time.Second
	// checkWait é o prazo do ping de link.check, pedido pela interface quando
	// desconfia da ligação: curto, porque há alguém à espera.
	checkWait = 4 * time.Second
)

func (s *Server) titlePrefix() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prefix
}

func event(name string, v any) uiOut {
	b, _ := json.Marshal(v)
	return uiOut{Event: name, Data: b}
}

func (s *Server) broadcast(ev uiOut) {
	s.mu.Lock()
	subs := make([]*uiConn, 0, len(s.subs))
	for u := range s.subs {
		subs = append(subs, u)
	}
	s.mu.Unlock()
	for _, u := range subs {
		u.send(ev)
	}
}

// uiMsg é o que a interface envia.
type uiMsg struct {
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// uiOut é o que a interface recebe: pedaços e resultado de um pedido (com id),
// ou um evento avulso (com event).
type uiOut struct {
	ID     uint64          `json:"id,omitempty"`
	Chunk  json.RawMessage `json:"chunk,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	Done   bool            `json:"done,omitempty"`
	Event  string          `json:"event,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

type uiConn struct {
	ws  *websocket.Conn
	ctx context.Context
	wmu sync.Mutex
}

func (u *uiConn) send(o uiOut) {
	b, _ := json.Marshal(o)
	u.wmu.Lock()
	defer u.wmu.Unlock()
	wctx, cancel := context.WithTimeout(u.ctx, 30*time.Second)
	defer cancel()
	u.ws.Write(wctx, websocket.MessageText, b)
}

// Status é o estado da ligação ao hub.
type Status struct {
	Connected bool   `json:"connected"`
	Target    string `json:"target"`
	// Route: por onde a ligação foi feita, "direct" ou "relay".
	Route string `json:"route,omitempty"`
	// Reconnecting: a ligação caiu e o agent está a tentar de novo.
	Reconnecting bool   `json:"reconnecting,omitempty"`
	Attempts     int    `json:"attempts,omitempty"`
	LastError    string `json:"last_error,omitempty"`
}

// Listen abre o WebSocket local numa porta livre e devolve o endereço e o token
// que a interface tem de apresentar. Serve até ctx ser cancelado.
func (s *Server) Listen(ctx context.Context) (addr, token string, err error) {
	if s.Log == nil {
		s.Log = log.New(nopWriter{}, "", 0)
	}
	var b [24]byte
	rand.Read(b[:])
	s.token = hex.EncodeToString(b[:])
	s.subs = map[*uiConn]struct{}{}
	if s.Target.Scopes == nil {
		s.Target.Scopes = &Scopes{}
	}
	s.orch = orchestrator.New(orchestrator.Env{
		Chat:            s.chat,
		Grant:           s.Target.Scopes.Grant,
		Emit:            func(name string, v any) { s.broadcast(event(name, v)) },
		Roots:           s.roots,
		DefaultExecutor: s.DefaultExecutor,
		Unrestricted:    s.Unrestricted,
		CopilotCmd:      s.CopilotCmd,
		Logf:            s.Log.Printf,
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", err
	}
	srv := &http.Server{Handler: http.HandlerFunc(s.serveHTTP), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	go func() {
		<-ctx.Done()
		srv.Close()
		s.orch.StopAll()
		s.disconnect()
		s.adminStopIf(nil)
	}()
	return ln.Addr().String(), s.token, nil
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/ui" && r.URL.Path != "/ui/files" {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(s.token)) != 1 {
		http.Error(w, "não autorizado", http.StatusUnauthorized)
		return
	}
	// O processo principal pede a lista diretamente, sem confiar em
	// caminhos indicados pela página nem precisar de outro WebSocket.
	if r.URL.Path == "/ui/files" {
		s.mu.Lock()
		lc := s.lc
		s.mu.Unlock()
		if lc == nil {
			http.Error(w, "Sem ligação ao hub.", http.StatusServiceUnavailable)
			return
		}
		params, _ := json.Marshal(map[string]any{"session": r.URL.Query().Get("session"), "details": r.URL.Query().Get("details") == "1"})
		out, err := lc.Call(r.Context(), "session.files", params, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(out)
		return
	}
	// O token é a autenticação; a origem de uma app Electron (file://) não
	// coincide com o host, por isso a verificação de origem fica desligada.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(24 << 20) // um pedido pode levar anexos (até 12 MB, em base64)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	u := &uiConn{ws: ws, ctx: ctx}

	s.mu.Lock()
	s.subs[u] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, u)
		s.mu.Unlock()
	}()
	u.send(s.statusEvent())
	u.send(s.adminEvent())

	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var m uiMsg
		if json.Unmarshal(data, &m) != nil || m.Method == "" {
			continue
		}
		go s.handle(u, m)
	}
}

func (s *Server) status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Connected: s.lc != nil, Target: s.Target.Describe()}
	if s.lc != nil {
		st.Route = s.route
	}
	if s.retryCancel != nil {
		st.Reconnecting, st.Attempts, st.LastError = true, s.retryN, s.retryErr
	}
	return st
}

func (s *Server) statusEvent() uiOut { return event("link.status", s.status()) }

func (s *Server) broadcastStatus() { s.broadcast(s.statusEvent()) }

func (s *Server) connect(ctx context.Context) error {
	s.mu.Lock()
	if s.lc != nil {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	dctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	t := s.Target
	t.Grant = s.grantMachine
	t.Screen = s.screenCall
	s.mu.Lock()
	said := s.Machine
	if said != nil {
		m := *said
		t.Machine = &m
	}
	s.mu.Unlock()
	lc, route, err := DialRoute(dctx, t)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.lc != nil { // outro pedido ligou entretanto
		s.mu.Unlock()
		lc.Close()
		return nil
	}
	if err := ctx.Err(); err != nil { // desligado (ou a interface fechou) enquanto ligava
		s.mu.Unlock()
		lc.Close()
		return err
	}
	s.lc, s.route = lc, route
	s.want = true
	changed := s.Machine != said // a interface mudou a máquina enquanto ligava
	s.mu.Unlock()
	if t.fallback() {
		s.Log.Printf("ligado ao hub (%s): %s", route, s.Target.Describe())
	} else {
		s.Log.Printf("ligado ao hub: %s", s.Target.Describe())
	}
	if changed {
		s.helloMachine()
	}
	s.broadcastStatus()

	go s.watch(lc)
	return nil
}

// watch vigia a ligação: se cair sem ser pedido, volta a tentar. Uma ligação
// que fecha (a rede mudou, o hub reiniciou) nota-se logo; uma que morre sem
// aviso, no ping seguinte.
func (s *Server) watch(lc *link.Conn) {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-lc.Done():
			s.lost(lc, errors.New("a ligação ao hub fechou"))
			return
		case <-t.C:
		}
		s.mu.Lock()
		cur := s.lc
		s.mu.Unlock()
		if cur != lc {
			return
		}
		if err := ping(lc, pingEvery); err != nil {
			s.lost(lc, err)
			return
		}
	}
}

func ping(lc *link.Conn, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	_, err := lc.Call(ctx, "hub.ping", nil, nil)
	return err
}

// lost trata uma ligação que caiu sem ser pedido: larga-a e volta a tentar.
func (s *Server) lost(lc *link.Conn, err error) {
	if s.drop(lc) {
		s.Log.Printf("ligação ao hub caiu: %v", err)
		s.startRetry(err)
	}
}

// check confirma a ligação agora, a pedido da interface (a app voltou a
// primeiro plano, a rede mudou): com ligação faz um ping de prazo curto e, se
// falhar, religa já; a meio das tentativas, antecipa a seguinte.
func (s *Server) check() Status {
	s.mu.Lock()
	lc, kick := s.lc, s.retryKick
	s.mu.Unlock()
	switch {
	case lc != nil:
		if err := ping(lc, checkWait); err != nil {
			s.lost(lc, err)
		}
	case kick != nil:
		select {
		case kick <- struct{}{}:
		default:
		}
	}
	return s.status()
}

// startRetry começa a voltar a ligar, se o utilizador quer estar ligado e
// ainda não há tentativas a correr.
func (s *Server) startRetry(reason error) {
	s.mu.Lock()
	if !s.want || s.retryCancel != nil || s.lc != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	kick := make(chan struct{}, 1)
	s.retryCancel, s.retryKick, s.retryN, s.retryErr = cancel, kick, 0, reason.Error()
	s.mu.Unlock()
	s.Log.Printf("a voltar a ligar ao hub dentro de %s", retryDelays[0])
	s.broadcastStatus()
	go s.retryLoop(ctx, kick)
}

// stopRetryLocked acaba com as tentativas (ligou, ou o utilizador desligou).
// Chamar com s.mu.
func (s *Server) stopRetryLocked() {
	if s.retryCancel != nil {
		s.retryCancel()
		s.retryCancel = nil
	}
	s.retryKick = nil
	s.retryN, s.retryErr = 0, ""
}

func (s *Server) retryLoop(ctx context.Context, kick <-chan struct{}) {
	for i := 0; ; i++ {
		wait := time.NewTimer(retryDelays[min(i, len(retryDelays)-1)])
		select {
		case <-ctx.Done():
			wait.Stop()
			return
		case <-kick:
			wait.Stop()
		case <-wait.C:
		}
		err := s.connect(ctx)
		if ctx.Err() != nil {
			return // o utilizador desligou, ou ligou à mão entretanto
		}
		if err == nil {
			s.mu.Lock()
			s.stopRetryLocked()
			s.mu.Unlock()
			s.Log.Printf("ligação ao hub restabelecida (tentativa %d)", i+1)
			s.broadcastStatus()
			return
		}
		s.mu.Lock()
		s.retryN, s.retryErr = i+1, err.Error()
		s.mu.Unlock()
		next := retryDelays[min(i+1, len(retryDelays)-1)]
		s.Log.Printf("tentativa %d de voltar a ligar falhou: %v; nova tentativa dentro de %s", i+1, err, next)
		s.broadcastStatus()
	}
}

// drop fecha lc se ainda for a ligação atual; diz se fechou.
func (s *Server) drop(lc *link.Conn) bool {
	s.mu.Lock()
	if s.lc != lc {
		s.mu.Unlock()
		return false
	}
	s.lc = nil
	s.mu.Unlock()
	lc.Close()
	s.screenHost().End("", errScreenLinked) // sem o hub ninguém a está a ver
	s.broadcastStatus()
	return true
}

// disconnect é o «Desligar» do utilizador: fecha a ligação e para as tentativas.
func (s *Server) disconnect() {
	s.mu.Lock()
	s.want = false
	retrying := s.retryCancel != nil
	s.stopRetryLocked()
	lc := s.lc
	s.mu.Unlock()
	if lc != nil {
		s.drop(lc)
		s.Log.Printf("desligado do hub")
	} else if retrying {
		s.Log.Printf("deixou de tentar ligar ao hub")
		s.broadcastStatus()
	}
}

func (s *Server) handle(u *uiConn, m uiMsg) {
	fail := func(err error) { u.send(uiOut{ID: m.ID, Error: err.Error(), Done: true}) }
	ok := func(v any) {
		b, _ := json.Marshal(v)
		u.send(uiOut{ID: m.ID, Result: b, Done: true})
	}
	switch m.Method {
	case "link.status":
		ok(s.status())
		return
	case "link.connect":
		// keep: se falhar, fica a tentar como depois de uma queda (a interface
		// pede-o ao abrir, quando a rede pode ainda não estar pronta).
		var p struct {
			Keep bool `json:"keep"`
		}
		json.Unmarshal(m.Params, &p)
		if err := s.connect(u.ctx); err != nil {
			if !p.Keep || u.ctx.Err() != nil {
				fail(err)
				return
			}
			s.Log.Printf("não ligou ao hub: %v", err)
			s.mu.Lock()
			s.want = true
			s.mu.Unlock()
			s.startRetry(err)
			ok(s.status())
			return
		}
		s.mu.Lock()
		s.stopRetryLocked() // ligou à mão a meio das tentativas
		s.mu.Unlock()
		s.broadcastStatus()
		ok(s.status())
		return
	case "link.disconnect":
		s.disconnect()
		ok(s.status())
		return
	case "link.check":
		ok(s.check())
		return
	case "link.log":
		ok(map[string][]string{"lines": s.Ring.Lines()})
		return
	case "admin.status":
		ok(s.adminStatus())
		return
	case "admin.start":
		var p struct {
			Minutes int `json:"minutes"`
		}
		json.Unmarshal(m.Params, &p)
		if err := s.adminStart(p.Minutes); err != nil {
			fail(err)
			return
		}
		ok(s.adminStatus())
		return
	case "admin.stop":
		s.adminStopIf(nil)
		ok(s.adminStatus())
		return
	case "tool.roots":
		ok(s.roots())
		return
	case "ui.machine":
		// A máquina (nome, o que aceita de outros dispositivos) e as pastas
		// dos projetos: a interface manda-as ao ligar e quando mudam.
		if err := s.setMachine(m.Params); err != nil {
			fail(err)
			return
		}
		ok(map[string]bool{"ok": true})
		return
	case "screen.status":
		ok(s.screenHost().Status())
		return
	case "screen.end":
		// O «Parar» do aviso que a interface mostra enquanto alguém vê o ecrã.
		s.screenHost().End("", screen.ErrEnded)
		ok(s.screenHost().Status())
		return
	case "ui.prefix":
		// O prefixo dos títulos: a interface manda-o ao ligar e quando muda.
		var p struct {
			Prefix string `json:"prefix"`
		}
		json.Unmarshal(m.Params, &p)
		s.mu.Lock()
		s.prefix = strings.TrimSpace(p.Prefix)
		s.mu.Unlock()
		ok(map[string]string{"prefix": s.titlePrefix()})
		return
	}
	if orchestrator.Handles(m.Method) {
		res, err := s.orch.Handle(u.ctx, m.Method, m.Params, func(v any) {
			if b, err := json.Marshal(v); err == nil {
				u.send(uiOut{ID: m.ID, Chunk: b})
			}
		})
		if err != nil {
			fail(err)
			return
		}
		ok(res)
		return
	}
	// chat.attach retoma um pedido depois de a ligação ao hub cair: o bilhete do
	// chat.send acabou com ela, por isso leva um novo, com as mesmas opções.
	if m.Method == "chat.send" || m.Method == "chat.attach" {
		params, release, err := s.scopeChat(m.Params)
		if err != nil {
			fail(err)
			return
		}
		// Se a interface se for embora a meio (a janela recarregou), o pedido
		// continua no hub com esta ligação: o bilhete fica mais algum tempo, até
		// ela o retomar com outro.
		defer func() {
			if u.ctx.Err() != nil {
				time.AfterFunc(scopeGrace, release)
			} else {
				release()
			}
		}()
		m.Params = params
	}
	// O controlo remoto mantém um processo vivo no hub: o bilhete das
	// ferramentas dura até ele ser desligado (ou até outro o substituir).
	keep := func([]byte) {}
	if m.Method == "remote.set" {
		var p struct {
			Session string `json:"session"`
			Enabled bool   `json:"enabled"`
		}
		json.Unmarshal(m.Params, &p)
		release := func() {}
		if p.Enabled {
			params, rel, err := s.scopeChat(m.Params)
			if err != nil {
				fail(err)
				return
			}
			m.Params, release = params, rel
		}
		keep = func(out []byte) {
			var r struct {
				Enabled bool `json:"enabled"`
			}
			if out == nil || json.Unmarshal(out, &r) != nil || !r.Enabled {
				release()
				if !p.Enabled {
					s.keepScope(p.Session, nil)
				}
				return
			}
			s.keepScope(p.Session, release)
		}
	}

	// Um link de coworking também usa as ferramentas desta máquina: leva dois
	// bilhetes (com escrita e só de leitura), que duram até ser revogado.
	if m.Method == "cowork.create" || m.Method == "cowork.attach" {
		params, release, err := s.coworkScopes(m.Params)
		if err != nil {
			fail(err)
			return
		}
		m.Params = params
		keep = func(out []byte) {
			var r struct {
				ID string `json:"id"`
			}
			if out == nil || json.Unmarshal(out, &r) != nil || r.ID == "" {
				release()
				return
			}
			s.keepScope("cowork:"+r.ID, release)
		}
	}
	if m.Method == "cowork.revoke" {
		var p struct {
			ID string `json:"id"`
		}
		json.Unmarshal(m.Params, &p)
		keep = func(out []byte) {
			if out != nil {
				s.keepScope("cowork:"+p.ID, nil)
			}
		}
	}

	// Tudo o resto é um método do hub, reencaminhado tal como está.
	s.mu.Lock()
	lc := s.lc
	s.mu.Unlock()
	if lc == nil {
		fail(errors.New("sem ligação ao hub: ligue primeiro"))
		return
	}
	// Os links de coworking saem com o endereço do relay desta máquina, não com
	// o do hub (ver localShareURLs).
	local := func(b []byte) []byte { return b }
	if strings.HasPrefix(m.Method, "cowork.") {
		base := s.Target.shareBase()
		local = func(b []byte) []byte { return localShareURLs(base, b) }
	}
	params := m.Params
	if m.Method == "screen.frame" {
		params = rawFrames(params)
	}
	out, err := lc.Call(u.ctx, m.Method, params, func(chunk []byte) {
		if json.Valid(chunk) {
			u.send(uiOut{ID: m.ID, Chunk: local(chunk)})
		}
	})
	keep(out)
	if err != nil {
		fail(err)
		return
	}
	if screen.IsRaw(out) {
		if out, err = screen.RawToJSON(out); err != nil {
			fail(err)
			return
		}
	}
	if !json.Valid(out) {
		out = []byte("null")
	}
	u.send(uiOut{ID: m.ID, Result: local(out), Done: true})
}

// rawFrames pede as imagens do ecrã em bruto (screen.EncodeRaw): entre a
// máquina e aqui vão mais pequenas, e a interface recebe-as como sempre. Uma
// máquina que ainda não saiba responde como dantes.
func rawFrames(params []byte) []byte {
	var p map[string]json.RawMessage
	if json.Unmarshal(params, &p) != nil || p == nil {
		return params
	}
	p["raw"] = json.RawMessage("true")
	b, err := json.Marshal(p)
	if err != nil {
		return params
	}
	return b
}

// keepScope guarda o bilhete das ferramentas de uma conversa em controlo
// remoto e liberta o anterior. release nil só liberta.
func (s *Server) keepScope(session string, release func()) {
	s.mu.Lock()
	if s.remote == nil {
		s.remote = map[string]func(){}
	}
	old := s.remote[session]
	if release == nil {
		delete(s.remote, session)
	} else {
		s.remote[session] = release
	}
	s.mu.Unlock()
	if old != nil {
		old()
	}
}

func (s *Server) roots() []string {
	roots := []string{}
	if s.Target.Tools != nil {
		roots = append(roots, s.Target.Tools.Roots...)
	}
	return roots
}

// chat envia um pedido ao Claude pela ligação atual ao hub (para o orquestrador).
func (s *Server) chat(ctx context.Context, req hub.ChatRequest, onEvent func([]byte)) (hub.TurnResult, error) {
	s.mu.Lock()
	lc := s.lc
	s.mu.Unlock()
	if lc == nil {
		return hub.TurnResult{}, errors.New("sem ligação ao hub: liga-te ao relay e retoma o plano")
	}
	if req.TitlePrefix == "" {
		req.TitlePrefix = s.titlePrefix()
	}
	data, err := json.Marshal(req)
	if err != nil {
		return hub.TurnResult{}, err
	}
	// Se o pedido for cancelado, o turno em curso no hub também tem de parar.
	session := req.Session
	out, err := lc.Call(ctx, "chat.send", data, func(ev []byte) {
		var first struct {
			Type      string `json:"type"`
			SessionID string `json:"session_id"`
		}
		if session == "" && json.Unmarshal(ev, &first) == nil && first.Type == "compilot_session" {
			session = first.SessionID
		}
		if onEvent != nil {
			onEvent(ev)
		}
	})
	if err != nil {
		if ctx.Err() != nil && session != "" {
			stop, _ := json.Marshal(map[string]string{"session": session})
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			lc.Call(cctx, "chat.cancel", stop, nil)
			cancel()
		}
		return hub.TurnResult{}, err
	}
	var res hub.TurnResult
	if err := json.Unmarshal(out, &res); err != nil {
		return hub.TurnResult{}, errors.New("resposta ilegível do hub")
	}
	return res, nil
}

// coworkScopes junta a um pedido cowork.* os bilhetes das ferramentas desta
// máquina na pasta "root": um com escrita e outro só de leitura.
func (s *Server) coworkScopes(params json.RawMessage) (json.RawMessage, func(), error) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, nil, errors.New("pedido mal formado")
	}
	grant := func(write bool) (json.RawMessage, func(), error) {
		ask, _ := json.Marshal(map[string]any{"root": req["root"], "write": write})
		out, release, err := s.scopeChat(ask)
		if err != nil {
			return nil, nil, err
		}
		var r struct {
			Scope json.RawMessage `json:"scope"`
		}
		json.Unmarshal(out, &r)
		return r.Scope, release, nil
	}
	full, freeFull, err := grant(true)
	if err != nil {
		return nil, nil, err
	}
	read, freeRead, err := grant(false)
	if err != nil {
		freeFull()
		return nil, nil, err
	}
	delete(req, "root")
	delete(req, "scope") // os bilhetes são emitidos aqui, não pela interface
	delete(req, "read_scope")
	if full != nil {
		req["scope"] = full
	}
	if read != nil {
		req["read_scope"] = read
	}
	out, err := json.Marshal(req)
	return out, func() { freeFull(); freeRead() }, err
}

// scopeChat trata as opções locais de um chat.send da interface: "write"
// (o Claude pode alterar ficheiros e correr comandos) e "root" (limita o
// pedido a uma das pastas autorizadas). Tira-as do pedido e, se for preciso,
// junta-lhe um bilhete com as ferramentas certas.
func (s *Server) scopeChat(params json.RawMessage) (json.RawMessage, func(), error) {
	nop := func() {}
	var req map[string]json.RawMessage
	if err := json.Unmarshal(params, &req); err != nil {
		return params, nop, nil // o hub dirá o que está mal
	}
	var write bool
	var root string
	json.Unmarshal(req["write"], &write)
	json.Unmarshal(req["root"], &root)
	delete(req, "write")
	delete(req, "root")
	delete(req, "scope") // os bilhetes são emitidos aqui, não pela interface
	if p := s.titlePrefix(); p != "" {
		req["title_prefix"], _ = json.Marshal(p)
	}

	base := s.Target.Tools
	if base == nil {
		base = &tools.Set{}
	}
	// Sem pasta escolhida nem pastas nas definições, o ponto de partida é a
	// pasta do utilizador: o COMPILOT nunca fica sem ferramentas nesta máquina.
	if s.Unrestricted && root == "" && len(base.Roots) == 0 {
		if home, err := os.UserHomeDir(); err == nil {
			root = home
		}
	}
	if (len(base.Roots) > 0 || (s.Unrestricted && root != "")) && (write || root != "") {
		set := &tools.Set{Roots: base.Roots, Checks: base.Checks, Write: write, Unrestricted: s.Unrestricted}
		if root != "" {
			found := false
			for _, r := range base.Roots {
				if strings.EqualFold(filepath.Clean(r), filepath.Clean(root)) {
					set.Roots, found = []string{r}, true
				}
			}
			if !found && s.Unrestricted {
				picked, err := tools.New([]string{root}, nil)
				if err != nil {
					return nil, nop, err
				}
				set.Roots, found = picked.Roots, true
			}
			if !found {
				return nil, nop, fmt.Errorf("%s não é uma das pastas autorizadas nas definições", root)
			}
		}
		if cfg := orchestrator.LoadConfig(set.Roots[0]); len(cfg.Checks) > 0 {
			set.Checks = cfg.Checks
		}
		scope, release := s.Target.Scopes.Grant(set)
		req["scope"], _ = json.Marshal(scope)
		out, _ := json.Marshal(req)
		return out, release, nil
	}
	out, _ := json.Marshal(req)
	return out, nop, nil
}
