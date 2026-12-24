// Package hub é o lado "casa" do COMPILOT: recebe pedidos do agent por um
// canal cifrado, corre o Claude Code e mantém o índice de projetos e sessões.
package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"app/internal/link"
	"app/internal/memory"
	"app/internal/protocol"
	"app/internal/screen"
	"app/internal/secure"
	"app/internal/tunnel"
)

// Config define o hub.
type Config struct {
	PSK     []byte // chave derivada da password do link (diferente da do controller)
	Store   *Store
	Backend Backend
	Log     *log.Logger
	// MaxFails/Lockout: depois de MaxFails passwords erradas seguidas, o hub
	// recusa ligações durante Lockout. Pelo relay não há IP de origem, por isso
	// a contagem é global.
	MaxFails int
	Lockout  time.Duration
	// Artifacts deixa o Claude criar e ler artefactos do claude.ai da conta do
	// dono do hub. O Backend tem de ter as ferramentas ArtifactTools ligadas.
	Artifacts bool
	// Connectors deixa o Claude usar os conectores do claude.ai dessa conta.
	Connectors bool
	// LocalTools diz que o Backend tem as ferramentas embutidas ligadas.
	LocalTools bool
	// ArtifactBackend corre os turnos curtos que trazem um artefacto do
	// claude.ai para a cache (artifact.fetch). nil = só há o que foi publicado
	// pelos turnos do hub.
	ArtifactBackend Backend
	// Tunnel liga o túnel do browser do COMPILOT, com estas regras. nil = desligado.
	Tunnel *tunnel.Policy
	// Codex deixa o Claude lançar agentes do Codex (OpenAI), que correm nesta
	// máquina com a conta do dono do hub. nil = desligado.
	Codex *CodexCLI
	// ShareListen espera por quem abre um link de coworking (recebe o id e
	// o segredo do link), e ShareURL é o endereço do relay que serve a página (ver
	// cowork.go). nil = não se podem criar links.
	ShareListen func(ctx context.Context, id, secret string) (net.Listener, error)
	ShareURL    string
	// Memory é a memória entre conversas (notas da empresa e dos projetos).
	// nil = desligada (o hub sem --memory).
	Memory *memory.Store
	// MemoryExtract permite a memória automática (fase 2), que cada instância
	// liga nas suas definições.
	MemoryExtract bool
	// Screen mostra o ecrã desta máquina, a do hub, aos dispositivos ligados
	// (screen.go). nil = desligado (o hub sem --screen).
	Screen *screen.Host
	// MemRelay é o relay das salas, usado na ausência de configuração própria.
	MemRelay *MemRelay
}

// Hub serve ligações de agents.
type Hub struct {
	cfg Config

	mu      sync.Mutex
	mcp     *mcpServer // criado na primeira vez que um agent oferece ferramentas
	mcpOnce sync.Once
	mcpErr  error

	fails       int
	lockedUntil time.Time
	running     map[string]runningTurn  // sessão -> turno em curso
	finished    map[string]*turnRun     // sessão -> pedido acabado há pouco, à espera de quem o retome
	live        map[string]*liveSession // sessão -> processo vivo (controlo remoto)
	later       map[string]*laterRemote // sessão -> controlo remoto a ligar quando o pedido acabar (later.go)
	arts        *artifactCache
	usage       usageCache
	accounts    *accounts               // o último uso visto das contas do Claude e do Codex
	extract     *extractor              // a memória automática (memsched.go)
	conns       *connSyncer             // a publicação dos conectores (memsync.go)
	exts        *extSyncer              // o espelho das memórias externas (memext.go)
	secrets     secretBook              // os achados do assessment de segredos (memsecrets.go)
	cowork      *cowork                 // links de coworking
	machines    *machineSet             // as máquinas ligadas agora (machines.go)
	fileScopes  map[fileScopeKey]string // bilhetes de leitura para ver ficheiros (fileview.go)
	turns       *turnLog                // o diário dos pedidos (turnlog.go)
	done        doneLog                 // os pedidos acabados há pouco, para a app móvel (done.go)
	screens     *machineSet             // os controller-server que mostram o ecrã da sua máquina (screen.go)
	desk        deskScreens             // a sessão do ecrã desta máquina aberta por um COMPILOT (screen.go)
	exists      existCache              // se os ficheiros das listas ainda existem (fileexists.go)
	liveLocks   sync.Map                // sessão -> *sync.Mutex: quem liga ou relança o processo vivo (livetools.go)
	guestRAM    sync.Map                // marcas de convidado que não se conseguiram gravar (inst/sessão)

	conversations  map[conversationKey]*conversationLock
	projectChanges sync.Mutex // não mover conversas enquanto se apaga o projeto

	relayMu   sync.RWMutex // uma mudança exclui pedidos de conectores e visitas
	memRelays memoryRelays
	relayErr  error
}

// runningTurn é um turno em curso: como cancelá-lo e de que instância é.
type runningTurn struct {
	fork     bool // pode partir de uma conversa viva sem escrever no seu registo
	cancel   context.CancelFunc
	instance string
	project  string
	inbox    *Inbox       // mensagens enviadas a meio do turno
	live     *liveSession // o turno corre no processo vivo da conversa
	run      *turnRun     // o pedido e os seus eventos (chat.send fora do controlo remoto)
}

// peer é o que o hub sabe de uma ligação. A instância é dita uma vez, em
// hub.hello, e decide que projetos e conversas a ligação vê; sem hub.hello
// (agents antigos) fica vazia.
type peer struct {
	mu       sync.Mutex
	instance string
	said     bool
	machine  string // o id da máquina desta ligação (machines.go); vazio = não disse
	kind     string
}

func (p *peer) Instance() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.instance
}

// New cria um hub.
func New(cfg Config) *Hub {
	if cfg.Log == nil {
		cfg.Log = log.New(io.Discard, "", 0)
	}
	if cfg.MaxFails <= 0 {
		cfg.MaxFails = 5
	}
	if cfg.Lockout <= 0 {
		cfg.Lockout = 10 * time.Minute
	}
	h := &Hub{cfg: cfg, running: map[string]runningTurn{}, finished: map[string]*turnRun{}, live: map[string]*liveSession{}, later: map[string]*laterRemote{}, cowork: newCowork(), machines: newMachineSet(), screens: newMachineSet(), arts: newArtifactCache(filepath.Join(cfg.Store.dir, "artifacts")), accounts: newAccounts(filepath.Join(cfg.Store.dir, "usage-accounts.json")), extract: &extractor{now: time.Now}, conns: newConnSyncer(), exts: newExtSyncer()}
	h.conversations = make(map[conversationKey]*conversationLock)
	h.turns = openTurnLog(filepath.Join(cfg.Store.dir, "turns.json"), cfg.Log.Printf)
	h.reconcileConnectorMarks()
	h.loadMemoryRelay()
	h.sweepOrphanNotes()
	return h
}

// sweepOrphanNotes manda para o lixo as notas de projetos que já não existem
// (apagados antes de o hub o fazer sozinho). Ficam no diário e recuperáveis.
func (h *Hub) sweepOrphanNotes() {
	if h.cfg.Memory == nil {
		return
	}
	for _, inst := range h.cfg.Store.Instances() {
		ids, err := h.cfg.Memory.ProjectScopes(inst)
		if err != nil {
			continue
		}
		for _, id := range ids {
			if _, ok := h.cfg.Store.Project(id, inst); ok {
				continue
			}
			if n, err := h.cfg.Memory.DeleteScope(inst, memory.ProjectScope(id), memory.Origin{Author: "user", Why: "o projeto foi apagado"}); err != nil {
				h.cfg.Log.Printf("memória: notas do projeto apagado %s: %v", id, err)
			} else if n > 0 {
				h.cfg.Log.Printf("memória: %d nota(s) do projeto apagado %s foram para o lixo", n, id)
			}
		}
	}
}

// Serve aceita ligações de ln até ele fechar.
func (h *Hub) Serve(ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go h.ServeConn(c)
	}
}

// ServeConn autentica uma ligação e serve os pedidos até ela fechar.
func (h *Hub) ServeConn(c net.Conn) {
	defer c.Close()
	lg := h.cfg.Log
	from := c.RemoteAddr().String()

	h.mu.Lock()
	locked := time.Now().Before(h.lockedUntil)
	h.mu.Unlock()
	if locked {
		lg.Printf("recusado %s: bloqueado por passwords erradas", from)
		return
	}

	c.SetDeadline(time.Now().Add(10 * time.Second))
	sc, err := secure.Server(c, h.cfg.PSK)
	if err != nil {
		if errors.Is(err, secure.ErrAuth) {
			h.mu.Lock()
			h.fails++
			if h.fails >= h.cfg.MaxFails {
				h.fails = 0
				h.lockedUntil = time.Now().Add(h.cfg.Lockout)
				lg.Printf("password errada de %s: hub bloqueado por %s", from, h.cfg.Lockout)
			} else {
				lg.Printf("password errada de %s", from)
			}
			h.mu.Unlock()
			time.Sleep(time.Second)
		}
		return
	}
	c.SetDeadline(time.Time{})
	h.mu.Lock()
	h.fails = 0
	h.mu.Unlock()

	// A primeira mensagem diz se é uma ligação de túnel (browser) ou de chat.
	first, err := sc.ReadMessage()
	if err != nil {
		return
	}
	if bytes.Equal(first, tunnel.Magic) {
		if h.cfg.Tunnel == nil {
			lg.Printf("túnel recusado de %s: o hub não está a correr com --tunnel", from)
			return
		}
		lg.Printf("túnel aberto: %s", from)
		start := time.Now()
		st, err := tunnel.Serve(context.Background(), sc, *h.cfg.Tunnel, lg.Printf)
		if st != nil {
			lg.Printf("túnel fechado: %s, %s, %d ligações (%d recusadas), %d KB para o browser, %d KB do browser, erro=%v",
				from, time.Since(start).Round(time.Second), st.Streams.Load(), st.Refused.Load(), st.Down.Load()>>10, st.Up.Load()>>10, err)
		}
		return
	}
	sc.Unread(first)

	lg.Printf("agent ligado: %s", from)
	defer lg.Printf("agent desligado: %s", from)

	lc := link.New(sc)
	defer h.ownerGone(lc)
	lc.Handle("hub.ping", func(context.Context, []byte, func([]byte) error) ([]byte, error) { return []byte("{}"), nil })
	lc.Handle("hub.info", h.info)
	pr := &peer{}
	defer h.machineGone(lc, pr)
	defer h.screenGone(lc)
	lc.Handle("screen.offer", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		return h.screenOffer(lc, pr, data)
	})
	lc.Handle("hub.hello", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		var req struct {
			Instance string `json:"instance"`
			// Machine: a máquina desta ligação. Pode repetir-se, com a mesma
			// instância e o mesmo id, para atualizar o nome e o que aceita.
			Machine *Machine `json:"machine"`
		}
		if err := decode(data, &req); err != nil {
			return nil, err
		}
		if !ValidInstance(req.Instance) {
			return nil, errors.New("código de instância inválido (8 a 64 letras, dígitos ou hífenes)")
		}
		pr.mu.Lock()
		if pr.said && pr.instance != req.Instance {
			pr.mu.Unlock()
			return nil, errors.New("esta ligação já se apresentou com outra instância")
		}
		first := !pr.said
		pr.instance, pr.said = req.Instance, true
		pr.mu.Unlock()
		if first {
			lg.Printf("agent %s: instância %s", from, shortInstance(req.Instance))
		}
		if req.Machine != nil {
			if err := h.machineHello(lc, pr, req.Instance, *req.Machine); err != nil {
				return nil, err
			}
		}
		return []byte("{}"), nil
	})
	lc.Handle("machine.list", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		return h.machineList(pr, data)
	})
	lc.Handle("machine.watch", func(ctx context.Context, data []byte, stream func([]byte) error) ([]byte, error) {
		return h.machineWatch(ctx, pr, data, stream)
	})
	lc.Handle("turn.watch", func(ctx context.Context, _ []byte, stream func([]byte) error) ([]byte, error) {
		return h.turnWatch(ctx, pr, stream)
	})
	for _, m := range []string{"screen.start", "screen.frame", "screen.input", "screen.stop"} {
		lc.Handle(m, func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			return h.screenCall(ctx, pr, m, data)
		})
	}
	// with dá a cada pedido a instância da ligação.
	with := func(fn func(string, []byte) ([]byte, error)) link.Handler {
		return func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			return fn(pr.Instance(), data)
		}
	}
	lc.Handle("project.list", with(h.projectList))
	lc.Handle("project.create", with(h.projectCreate))
	lc.Handle("session.list", with(h.sessionList))
	lc.Handle("session.history", with(h.sessionHistory))
	lc.Handle("session.files", with(h.sessionFiles))
	lc.Handle("session.file", func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		return h.sessionFile(ctx, pr.Instance(), data)
	})
	lc.Handle("image.get", with(h.imageGet))
	lc.Handle("session.usage", with(h.sessionUsage))
	lc.Handle("session.delete", with(h.sessionDelete))
	lc.Handle("session.rename", with(h.sessionRename))
	lc.Handle("session.move", with(h.sessionMove))
	lc.Handle("project.rename", with(h.projectRename))
	lc.Handle("project.delete", with(h.projectDelete))
	lc.Handle("project.setMemory", with(h.projectSetMemory))
	lc.Handle("session.setMemory", with(h.sessionSetMemory))
	lc.Handle("machine.forget", with(h.machineForget))
	h.registerMemory(lc, with)
	lc.Handle("chat.send", func(ctx context.Context, data []byte, stream func([]byte) error) ([]byte, error) {
		return h.chatSend(ctx, lc, pr, data, stream)
	})
	lc.Handle("chat.attach", func(ctx context.Context, data []byte, stream func([]byte) error) ([]byte, error) {
		return h.chatAttach(ctx, lc, pr.Instance(), data, stream)
	})
	lc.Handle("chat.lookup", with(h.chatLookup))
	lc.Handle("chat.cancel", with(h.chatCancel))
	lc.Handle("chat.inject", with(h.chatInject))
	lc.Handle("remote.set", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		return h.remoteSet(lc, pr, data)
	})
	lc.Handle("remote.watch", func(ctx context.Context, data []byte, stream func([]byte) error) ([]byte, error) {
		return h.remoteWatch(ctx, lc, pr.Instance(), data, stream)
	})
	lc.Handle("cowork.list", with(func(inst string, _ []byte) ([]byte, error) { return reply(h.coworkListing(inst)) }))
	lc.Handle("cowork.create", with(func(inst string, data []byte) ([]byte, error) { return h.coworkCreate(lc, inst, data) }))
	lc.Handle("cowork.attach", with(func(inst string, data []byte) ([]byte, error) { return h.coworkAttach(lc, inst, data) }))
	lc.Handle("cowork.revoke", with(h.coworkRevoke))
	lc.Handle("cowork.setMemory", with(h.coworkSetMemory))
	lc.Handle("cowork.watch", func(ctx context.Context, _ []byte, stream func([]byte) error) ([]byte, error) {
		return h.coworkWatch(ctx, pr.Instance(), stream)
	})
	lc.Handle("codex.info", func(ctx context.Context, _ []byte, _ func([]byte) error) ([]byte, error) {
		return h.codexInfo(ctx)
	})
	lc.Handle("artifact.list", with(h.artifactList))
	lc.Handle("artifact.files", with(h.artifactFiles))
	lc.Handle("artifact.file", with(h.artifactFile))
	lc.Handle("artifact.fetch", func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		return h.artifactFetch(ctx, data)
	})
	lc.Serve()
}

// shortInstance abrevia o código para o log: chega para distinguir instâncias
// sem deixar o código inteiro escrito.
func shortInstance(s string) string {
	if len(s) > 8 {
		return s[:8] + "…"
	}
	return s
}

// reply serializa v como resultado de um pedido.
func reply(v any) ([]byte, error) { return json.Marshal(v) }

func decode(data []byte, v any) error {
	if len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("pedido mal formado: %w", err)
	}
	return nil
}

// Info descreve o hub.
type Info struct {
	Version  string `json:"version"`
	Hostname string `json:"hostname"`
	Claude   string `json:"claude"`          // versão do Claude Code, ou o erro ao obtê-la
	Codex    string `json:"codex,omitempty"` // versão do Codex CLI; vazio = desligado
	// Features são capacidades que um cliente tem de confirmar antes de usar,
	// porque um hub anterior ignora o campo e faz outra coisa.
	Features []string `json:"features,omitempty"`
}

// hubFeatures: "attach.watch" = chat.attach aceita watch (só acompanhar);
// "machines" = o hub conhece as máquinas (machine.list, machine.watch) e
// chat.send aceita "machine" (ver machines.go); "files.read" = session.file dá
// o conteúdo de um ficheiro da lista da conversa (ver fileview.go) e
// "files.raw" = também os bytes de um que não é de texto, para abrir noutra
// app; "turn.lookup" = chat.send aceita "key", chat.lookup diz o que foi feito
// de um pedido e chat.attach diz "last" (ver turnlog.go); "memory.over" =
// memory.review.accept aceita "over" (a nota mudou depois da proposta);
// "images" = as ferramentas show_image e screenshot mostram imagens na
// conversa: evento compilot_image, "images" nas mensagens de session.history
// e image.get para os bytes (ver images.go); "turn.done" = turn.watch dá os
// pedidos acabados há pouco e chat.send aceita "instance" (ver done.go).
// "screen.offer" = o controller-server de uma máquina pode oferecer o ecrã dela
// (screen.offer) e machine.list diz "screen_server" (ver screen.go).
// "remote.later" = remote.set aceita "when_done" (ver later.go).
// Só com --screen: "screen.hub" = screen.* aceita "machine": "hub", o ecrã da
// máquina do próprio hub (ver screen.go).
var hubFeatures = []string{"attach.watch", "machines", "files.read", "files.raw", "turn.lookup", "memory.over", "images", "screen", "screen.offer", "turn.done", "remote.later"}

func (h *Hub) info(ctx context.Context, _ []byte, _ func([]byte) error) ([]byte, error) {
	hn, _ := os.Hostname()
	inf := Info{Version: protocol.Version, Hostname: hn, Claude: "desconhecido", Features: hubFeatures}
	if h.cfg.Screen != nil {
		inf.Features = append(append([]string{}, hubFeatures...), "screen.hub")
	}
	if cli, ok := h.cfg.Backend.(ClaudeCLI); ok {
		bin := cli.Bin
		if bin == "" {
			bin = "claude"
		}
		vctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(vctx, resolveBin(bin), "--version")
		hideWindow(cmd)
		if out, err := cmd.Output(); err != nil {
			inf.Claude = "indisponível: " + err.Error()
		} else {
			inf.Claude = strings.TrimSpace(string(out))
		}
	}
	if h.cfg.Codex != nil {
		if v, err := h.cfg.Codex.Version(ctx); err != nil {
			inf.Codex = "indisponível: " + err.Error()
		} else {
			inf.Codex = v
		}
	}
	return reply(inf)
}

func (h *Hub) projectList(inst string, _ []byte) ([]byte, error) {
	return reply(h.cfg.Store.Projects(inst))
}

func (h *Hub) projectCreate(inst string, data []byte) ([]byte, error) {
	var req struct {
		Name       string   `json:"name"`
		MemoryFrom []string `json:"memory_from"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	// A pasta é sempre criada dentro do estado do hub: quem vem de fora não
	// escolhe caminhos na máquina do hub.
	p, err := h.cfg.Store.CreateProject(req.Name, "", inst)
	if err != nil {
		return nil, err
	}
	if len(req.MemoryFrom) > 0 {
		if p.MemoryFrom, err = h.cfg.Store.SetProjectMemory(p.ID, inst, req.MemoryFrom); err != nil {
			if _, _, managed, derr := h.cfg.Store.DeleteProject(p.ID, inst); derr == nil && managed {
				os.RemoveAll(p.Dir)
			}
			return nil, err
		}
	}
	h.cfg.Log.Printf("projeto criado: %s (%s)", p.Name, p.ID)
	return reply(p)
}

func (h *Hub) sessionList(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project string `json:"project"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, ok := h.cfg.Store.Project(req.Project, inst); !ok {
		return nil, errors.New("projeto desconhecido")
	}
	list := h.cfg.Store.Sessions(req.Project)
	// O controlo remoto só aparece ligado se o processo estiver mesmo a correr.
	h.mu.Lock()
	listed := map[string]bool{}
	for i := range list {
		listed[list[i].ID] = true
		list[i].Remote, list[i].Running, list[i].RemoteLater = nil, nil, h.laterInfo(list[i].ID)
		if lv := h.live[list[i].ID]; lv != nil {
			lv.mu.Lock()
			if lv.url != "" {
				list[i].Remote = &RemoteConf{URL: lv.url, Model: lv.conf.Model, Effort: lv.conf.Effort, Mode: lv.conf.Mode, Memory: lv.conf.Memory}
			}
			lv.mu.Unlock()
		}
		if r := h.running[list[i].ID].run; r != nil && r.keep && r.instance == inst {
			list[i].Running = r.info()
		}
	}
	// Uma conversa nova só entra no índice quando o primeiro pedido acaba:
	// enquanto ele corre aparece aqui, para poder ser retomada.
	var fresh []Session
	for id, rt := range h.running {
		if r := rt.run; r != nil && r.keep && !listed[id] && r.project == req.Project && r.instance == inst {
			fresh = append(fresh, Session{ID: id, Project: r.project, Title: title(r.prompt), Created: r.started, Updated: r.started, Engine: r.engine, Running: r.info(), RemoteLater: h.laterInfo(id)})
		}
	}
	h.mu.Unlock()
	sort.Slice(fresh, func(i, j int) bool { return fresh[i].Updated.After(fresh[j].Updated) })
	return reply(append(fresh, list...))
}

func (h *Hub) sessionHistory(inst string, data []byte) ([]byte, error) {
	var req struct {
		Session string `json:"session"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	run := h.runOf(req.Session, inst, false)
	s, ok := h.cfg.Store.Session(req.Session)
	if !ok {
		if run != nil { // conversa nova, com o primeiro pedido ainda a correr
			return reply([]Message{})
		}
		return nil, errors.New("sessão desconhecida")
	}
	// Uma conversa de outra instância responde como se não existisse.
	p, ok := h.cfg.Store.Project(s.Project, inst)
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	msgs, err := h.messages(s, p)
	if err != nil {
		return nil, err
	}
	// Com um pedido retomável a correr, o histórico acaba antes dele: o que o
	// pedido já fez chega por chat.attach, e assim não aparece duas vezes.
	if run != nil && run.base >= 0 && len(msgs) > run.base {
		msgs = msgs[:run.base]
	}
	if msgs == nil {
		msgs = []Message{}
	}
	return reply(withImages(msgs, h.sessionImages(s.ID), run != nil))
}

// messages lê o que já foi dito numa conversa.
func (h *Hub) messages(s Session, p Project) ([]Message, error) {
	if s.Engine == EngineCodex {
		return h.codexHistory(s.ID)
	}
	return History(p.Dir, s.ID)
}

// sessionRename muda o título de uma conversa. Em controlo remoto o nome muda
// também no claude.ai e na app do telemóvel.
func (h *Hub) sessionRename(inst string, data []byte) ([]byte, error) {
	var req struct {
		Session string `json:"session"`
		Title   string `json:"title"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	s, ok := h.cfg.Store.Session(req.Session)
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	if _, ok := h.cfg.Store.Project(s.Project, inst); !ok {
		return nil, errors.New("sessão desconhecida")
	}
	t, err := h.cfg.Store.RenameSession(s.ID, req.Title)
	if err != nil {
		return nil, err
	}
	if lv := h.liveOf(s.ID, inst); lv != nil {
		lv.rename(t)
	}
	h.cfg.Log.Printf("conversa renomeada: sessão=%s", s.ID)
	h.cowork.bump()
	return reply(map[string]string{"title": t})
}

// sessionMove passa uma conversa para outro projeto da mesma instância. O
// registo do Claude Code muda para a pasta do projeto novo, por isso a conversa
// continua lá como antes (os ficheiros que criou na pasta antiga ficam onde
// estão).
func (h *Hub) sessionMove(inst string, data []byte) ([]byte, error) {
	var req struct {
		Session string `json:"session"`
		Project string `json:"project"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	h.projectChanges.Lock()
	defer h.projectChanges.Unlock()
	defer h.lockConversation(inst, req.Session)()
	s, ok := h.cfg.Store.Session(req.Session)
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	from, ok := h.cfg.Store.Project(s.Project, inst)
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	to, ok := h.cfg.Store.Project(req.Project, inst)
	if !ok {
		return nil, errors.New("projeto desconhecido")
	}
	if from.ID == to.ID {
		return reply(map[string]string{"project": to.ID})
	}
	if lv := h.liveOf(s.ID, inst); lv != nil {
		return nil, errors.New("esta conversa tem o controlo remoto ligado: desliga-o primeiro")
	}
	// Enquanto muda, a conversa fica ocupada: nenhum pedido começa a meio.
	h.mu.Lock()
	if _, busy := h.running[s.ID]; busy {
		h.mu.Unlock()
		return nil, errors.New("esta conversa tem um pedido em curso: espera que acabe ou cancela-o")
	}
	h.running[s.ID] = runningTurn{cancel: func() {}, instance: inst, project: from.ID}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.running, s.ID)
		h.mu.Unlock()
	}()
	if err := moveTranscript(from.Dir, to.Dir, s.ID); err != nil {
		return nil, fmt.Errorf("não consegui mudar o registo da conversa: %w", err)
	}
	if err := h.cfg.Store.MoveSession(s.ID, to.ID); err != nil {
		moveTranscript(to.Dir, from.Dir, s.ID) // volta para onde estava
		return nil, err
	}
	h.cfg.Log.Printf("conversa movida: sessão=%s de %s para %s", s.ID, from.Name, to.Name)
	return reply(map[string]string{"project": to.ID})
}

// projectRename muda o nome de um projeto. A pasta e as conversas ficam.
func (h *Hub) projectRename(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project string `json:"project"`
		Name    string `json:"name"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	old, ok := h.cfg.Store.Project(req.Project, inst)
	if !ok {
		return nil, errors.New("projeto desconhecido")
	}
	name, err := h.cfg.Store.RenameProject(req.Project, inst, req.Name)
	if err != nil {
		return nil, err
	}
	if name != old.Name {
		h.cfg.Log.Printf("projeto renomeado: %s → %s (%s)", old.Name, name, old.ID)
	}
	return reply(map[string]string{"name": name})
}

// sessionDelete remove uma conversa: sai do índice e o registo no armazenamento
// do Claude Code é apagado. Não tem volta.
func (h *Hub) sessionDelete(inst string, data []byte) ([]byte, error) {
	var req struct {
		Session string `json:"session"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	s, ok := h.cfg.Store.Session(req.Session)
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	p, ok := h.cfg.Store.Project(s.Project, inst)
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	h.mu.Lock()
	_, busy := h.running[s.ID]
	h.mu.Unlock()
	if busy {
		return nil, errors.New("esta conversa tem um pedido em curso: cancela-o primeiro")
	}
	if lv := h.liveOf(s.ID, inst); lv != nil {
		h.dropLive(lv)
		lv.shutdown()
	}
	defer h.lockConversation(inst, s.ID)()
	if h.sessionBusy(s.ID) {
		return nil, errors.New("esta conversa tem um pedido em curso: cancela-o primeiro")
	}
	if err := h.cfg.Store.DeleteSession(s.ID); err != nil {
		return nil, err
	}
	h.mu.Lock()
	delete(h.finished, s.ID)
	delete(h.later, s.ID)
	h.mu.Unlock()
	h.forgetFiles(s.ID)
	h.dropShares(s.ID)
	removeTranscript(p.Dir, s.ID)
	if s.Engine == EngineCodex {
		h.codexForget(s)
	}
	h.forgetReading(inst, s.ID)
	h.forgetGuest(inst, s.ID)
	h.forgetConnector(inst, s.ID)
	h.cfg.Log.Printf("conversa removida: projeto=%s sessão=%s", p.Name, s.ID)
	return reply(map[string]bool{"deleted": true})
}

// projectDelete remove um projeto com todas as suas conversas. A pasta do
// projeto só é apagada se tiver sido criada pelo hub; uma pasta registada com
// --add-project fica como está, e só as conversas do índice são apagadas.
func (h *Hub) projectDelete(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project string `json:"project"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, ok := h.cfg.Store.Project(req.Project, inst); !ok {
		return nil, errors.New("projeto desconhecido")
	}
	h.mu.Lock()
	busy := false
	for _, rt := range h.running {
		if rt.project == req.Project {
			busy = true
		}
	}
	h.mu.Unlock()
	if busy {
		return nil, errors.New("este projeto tem um pedido em curso: cancela-o primeiro")
	}
	h.mu.Lock()
	var lives []*liveSession
	for _, lv := range h.live {
		if lv.project.ID == req.Project {
			lives = append(lives, lv)
		}
	}
	h.mu.Unlock()
	for _, lv := range lives {
		h.dropLive(lv)
		lv.shutdown()
	}
	// O extrator pode estar a aplicar uma leitura. Espera por ele antes
	// de tirar as conversas do índice e apagar as marcas e os cursores.
	h.projectChanges.Lock()
	defer h.projectChanges.Unlock()
	for _, s := range h.cfg.Store.Sessions(req.Project) {
		defer h.lockConversation(inst, s.ID)()
	}
	p, sessions, managed, err := h.cfg.Store.DeleteProject(req.Project, inst)
	if err != nil {
		return nil, err
	}
	for _, s := range sessions {
		h.forgetFiles(s.ID)
		h.dropShares(s.ID)
		removeTranscript(p.Dir, s.ID)
		if s.Engine == EngineCodex {
			h.codexForget(s)
		}
		h.forgetReading(inst, s.ID)
		h.forgetGuest(inst, s.ID)
		h.forgetConnector(inst, s.ID)
	}
	if managed {
		os.RemoveAll(p.Dir)
		if home, err := os.UserHomeDir(); err == nil {
			os.Remove(filepath.Join(home, ".claude", "projects", encodeDir(p.Dir))) // só sai se ficou vazia
		}
	}
	notes := 0
	if h.cfg.Memory != nil {
		// As notas do projeto vão para o lixo (ficam no diário, recuperáveis).
		if notes, err = h.cfg.Memory.DeleteScope(inst, memory.ProjectScope(p.ID), memory.Origin{Author: "user", Why: "o projeto «" + p.Name + "» foi apagado"}); err != nil {
			h.cfg.Log.Printf("memória: notas do projeto %s: %v", p.ID, err)
		}
	}
	h.connKickInstance(inst) // os conectores deixam de o publicar já
	h.cfg.Log.Printf("projeto removido: %s (%s), %d conversa(s), %d nota(s) para o lixo", p.Name, p.ID, len(sessions), notes)
	return reply(map[string]any{"deleted": true, "sessions": len(sessions)})
}

// removeTranscript apaga o registo de uma conversa no armazenamento do Claude
// Code: o ficheiro da conversa e a pasta com o mesmo nome, onde o Claude Code
// guarda os resultados grandes das ferramentas (as imagens que o modelo viu,
// por exemplo) e as conversas dos agentes.
func removeTranscript(projectDir, sessionID string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	dir := filepath.Join(home, ".claude", "projects", encodeDir(projectDir))
	os.Remove(filepath.Join(dir, sessionID+".jsonl"))
	// Só com um id em forma de UUID: um nome vazio ou com pontos apagava a pasta errada.
	if codexThreadRe.MatchString(sessionID) {
		os.RemoveAll(filepath.Join(dir, sessionID))
	}
}

// ChatRequest é o pedido de chat.send. Session vazio começa uma conversa nova.
type ChatRequest struct {
	Project string `json:"project"`
	Session string `json:"session,omitempty"`
	Prompt  string `json:"prompt"`
	// Fork, com Session, continua numa conversa nova a partir daquela.
	Fork        bool         `json:"fork,omitempty"`
	Model       string       `json:"model,omitempty"`
	Effort      string       `json:"effort,omitempty"`
	Mode        string       `json:"mode,omitempty"` // "bypassPermissions" (omissão) ou "plan"
	Attachments []Attachment `json:"attachments,omitempty"`
	// Scope é um bilhete emitido pelo agent para este pedido: o hub devolve-o
	// em tool.list e tool.invoke, e é o agent que decide o que ele permite
	// (que pastas, e se há escrita). Vazio = as ferramentas de leitura normais.
	Scope string `json:"scope,omitempty"`
	// Key identifica o pedido para quem o fez: com ela, chat.lookup diz se o
	// hub o recebeu e o que foi feito dele, e um pedido repetido é recusado.
	Key string `json:"key,omitempty"`
	// TitlePrefix vai à frente do título de uma conversa nova (escolhido nas
	// definições do COMPILOT, para distinguir as conversas de cada máquina).
	TitlePrefix string `json:"title_prefix,omitempty"`
	// Engine escolhe o motor de uma conversa nova: vazio ou "claude" = Claude
	// Code, "codex" = Codex CLI. Numa conversa que já existe manda o motor dela.
	Engine string `json:"engine,omitempty"`
	// Detach: o pedido não morre com a ligação de quem o fez. Continua a correr
	// no hub e pode ser retomado com chat.attach (ver detach.go). Não se aplica
	// às conversas em controlo remoto, que já têm um processo vivo.
	Detach bool `json:"detach,omitempty"`
	// Memory "read": o pedido só pode ler a memória (modo Só leitura da app,
	// e os pedidos do orquestrador). Vazio = pode escrever.
	Memory       string `json:"memory,omitempty"`
	Orchestrator bool   `json:"orchestrator,omitempty"` // só a memória própria, mesmo em controlo remoto
	// MemoryFrom, numa conversa nova, são os projetos cuja memória ela lê
	// (substitui a lista do projeto). nil = segue o projeto.
	MemoryFrom *[]string `json:"memory_from,omitempty"`
	// Machine: o pedido é feito noutro dispositivo (a app móvel) «a partir de»
	// esta máquina da instância: usa as ferramentas dela, se estiver ligada e
	// o aceitar, e sem elas se não. MachineWrite pede escrita e comandos (a
	// máquina decide se os dá). "hub" = uma conversa só do hub, que não é de
	// máquina nenhuma. Ver machines.go.
	Machine      string `json:"machine,omitempty"`
	MachineWrite bool   `json:"machine_write,omitempty"`
	// Instance: a conversa é de outra instância. Só a app móvel que também se
	// apresentou nessa instância o pode pedir, e só numa conversa que já
	// existe (ver done.go).
	Instance string `json:"instance,omitempty"`

	// via e home só o hub os preenche: a máquina de Machine, e a máquina que
	// fica na conversa (a de Machine ou a do COMPILOT que fez o pedido).
	via  *viaMachine
	home string

	// Só o hub os preenche, nos pedidos feitos por um link de coworking: o
	// dispositivo que o fez e quanto as ferramentas esperam pela máquina.
	by   string
	wait time.Duration
	// guestRO: o convidado pediu em «Só leitura» ou «Plan mode».
	guestRO bool
	// guestTrusted: o link do convidado tem «pode corrigir a memória».
	guestTrusted bool
	guestLink    *share // esse link: a opção é conferida em cada escrita
}

// maxPrefix é o tamanho máximo do prefixo dos títulos, em caracteres.
const maxPrefix = 40

var (
	modelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._\[\]-]{0,63}$`)
	efforts = map[string]bool{"low": true, "medium": true, "high": true, "xhigh": true, "max": true}
	// O Claude do hub só tem as ferramentas remotas que o agent oferece (as
	// embutidas estão desligadas), por isso não há a quem pedir autorização:
	// por omissão corre sem perguntas.
	modes = map[string]string{"": "bypassPermissions", "bypassPermissions": "bypassPermissions", "plan": "plan"}
)

// options valida as opções do pedido e passa-as para o turno.
func (r ChatRequest) options(t *Turn) error {
	if r.Model != "" && !modelRe.MatchString(r.Model) {
		return errors.New("modelo inválido")
	}
	if r.Effort != "" && !efforts[r.Effort] {
		return errors.New("esforço inválido: use low, medium, high, xhigh ou max")
	}
	mode, ok := modes[r.Mode]
	if !ok {
		return errors.New("modo inválido: use bypassPermissions ou plan")
	}
	if len(r.Scope) > 128 {
		return errors.New("scope inválido")
	}
	if r.Fork && r.Session == "" {
		return errors.New("fork precisa de uma conversa de origem")
	}
	if utf8.RuneCountInString(r.TitlePrefix) > maxPrefix {
		return fmt.Errorf("prefixo do título demasiado longo (máximo %d caracteres)", maxPrefix)
	}
	if _, err := attachmentBlocks(r.Attachments); err != nil {
		return err
	}
	t.Model, t.Effort, t.PermissionMode, t.Fork, t.Attachments = r.Model, r.Effort, mode, r.Fork, r.Attachments
	return nil
}

// agentTools pergunta ao agent que ferramentas oferece. Sem copies, as de
// cópia de ficheiros ficam de fora (o pedido não tem acesso a ficheiros do
// hub). Sem ferramentas (ou com um agent que não as suporta) devolve nil.
func agentTools(ctx context.Context, lc *link.Conn, scope string, copies bool) (list json.RawMessage, names []string) {
	if lc == nil {
		return nil, nil
	}
	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// "images": este hub sabe entregar imagens ao utilizador (ver images.go).
	q := map[string]any{"images": true}
	if scope != "" {
		q["scope"] = scope
	}
	ask, _ := json.Marshal(q)
	out, err := lc.Call(lctx, "tool.list", ask, nil)
	if err != nil {
		return nil, nil
	}
	// share_file vem antes de se tirarem as cópias: só usa a máquina remota.
	out = withShare(out)
	if !copies {
		out = dropCopyTools(out)
	}
	if names = toolNames(out); len(names) == 0 {
		return nil, nil
	}
	return out, names
}

// turnArgs prepara os argumentos do Claude para um turno: as ferramentas do
// agent e, com os artefactos ligados, a pasta de artefactos do projeto. sess,
// se existir, fica com as ferramentas do agent (o controlo remoto redirige-a
// quando o COMPILOT volta a ligar-se). Sem lc o turno não tem ferramentas do agent.
// emit recebe os eventos dos agentes do Codex lançados no turno, e mode é o
// modo de permissões do turno (decide o que esses agentes podem fazer no hub).
func (h *Hub) turnArgs(ctx context.Context, lc *link.Conn, scope, projectDir string, sess *mcpSession, emit func([]byte), mode string) (args []string, cleanup func(), names []string, err error) {
	tt := turnTools{lc: lc, scope: scope, connectors: h.cfg.Connectors, local: h.cfg.LocalTools, session: sess, codex: h.cfg.Codex, emit: emit}
	tt.skills = h.cfg.LocalTools && mode == "bypassPermissions" && (sess == nil || !sess.guest)
	if tt.files, err = h.hubFiles(projectDir, mode); err != nil {
		return nil, nil, nil, err
	}
	tt.remote, tt.names = agentTools(ctx, lc, scope, tt.files != nil)
	if tt.codex != nil {
		tt.codexModels = tt.codex.Models(ctx)
		// O Codex nunca pode mais do que o Claude do mesmo turno: só age no hub
		// se o Claude também puder (ferramentas embutidas ligadas, sem perguntas).
		tt.codexOpen, tt.codexDir = h.cfg.LocalTools && mode == "bypassPermissions", projectDir
	}
	if h.cfg.Artifacts {
		tt.artifacts = filepath.Join(projectDir, "artifacts")
		if err := os.MkdirAll(tt.artifacts, 0o700); err != nil {
			return nil, nil, nil, err
		}
	}
	h.mcpOnce.Do(func() { h.mcp, h.mcpErr = newMCPServer(h.cfg.Log.Printf) })
	if h.mcpErr != nil {
		return nil, nil, nil, fmt.Errorf("servidor MCP indisponível: %w", h.mcpErr)
	}
	args, cleanup, err = h.mcp.mcpArgs(tt)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("preparar as ferramentas: %w", err)
	}
	return args, cleanup, tt.names, nil
}

func (h *Hub) chatSend(ctx context.Context, lc *link.Conn, pr *peer, data []byte, stream func([]byte) error) ([]byte, error) {
	var req ChatRequest
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	inst := pr.Instance()
	// Uma resposta a uma conversa de outra instância, vinda da app móvel que
	// também lá está (a área «Concluídas»): corre nessa instância.
	if req.Instance != "" && req.Instance != inst {
		if req.Session == "" || !h.sameDevice(pr, req.Instance) {
			return nil, errors.New("esta ligação não pode fazer pedidos nessa instância")
		}
		inst = req.Instance
	}
	self, kind := pr.Machine()
	switch {
	case req.Machine == MachineHub:
		req.home = MachineHub
	case req.Machine != "" && req.Machine != self:
		m, ok := h.cfg.Store.Machine(req.Machine, inst)
		if !ok || m.Kind != KindDesktop {
			return nil, errors.New("máquina desconhecida nesta instância")
		}
		req.via, req.home = &viaMachine{m: m, write: req.MachineWrite}, m.ID
	case kind == KindDesktop:
		req.home = self
	}
	return h.chat(ctx, lc, inst, req, stream)
}

func (h *Hub) chat(ctx context.Context, lc *link.Conn, inst string, req ChatRequest, stream func([]byte) error) ([]byte, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("pedido vazio")
	}
	if req.Memory != "" && req.Memory != MemoryRead {
		return nil, errors.New("memory inválido: use \"read\" ou nada")
	}
	p, ok := h.cfg.Store.Project(req.Project, inst)
	if !ok {
		return nil, errors.New("projeto desconhecido")
	}
	if err := h.checkTurnKey(inst, req.Key); err != nil {
		return nil, err
	}
	// O motor: o da conversa, se ela já existe; senão o que o pedido escolhe.
	var existing *Session
	engine := req.Engine
	if req.Session != "" {
		s, ok := h.cfg.Store.Session(req.Session)
		if !ok || s.Project != p.ID {
			return nil, errors.New("sessão desconhecida neste projeto")
		}
		existing, engine = &s, s.Engine
	}
	switch engine {
	case "", "claude":
	case EngineCodex:
		if existing != nil {
			h.tagMachine(existing.ID, req.home)
		}
		return h.codexChat(ctx, h.toolsLink(ctx, lc, inst, p.ID, &req), inst, p, existing, req, stream)
	default:
		return nil, errors.New("motor inválido: use claude ou codex")
	}
	t := Turn{Dir: p.Dir, Prompt: req.Prompt}
	if err := req.options(&t); err != nil {
		return nil, err
	}
	if existing != nil {
		h.tagMachine(existing.ID, req.home)
		if req.Fork && req.home == "" {
			req.home = existing.Machine // o fork fica na máquina da original
		}
	}
	if existing == nil {
		t.SessionID = NewSessionID()
	} else {
		s := *existing
		t.SessionID, t.Resume = s.ID, true
		if !req.Fork {
			h.remoteNow(s.ID)
		}
		// Em controlo remoto a conversa já tem um processo vivo: o pedido vai
		// para ele (um fork, que cria outra conversa, segue o caminho normal).
		if lv := h.liveOf(s.ID, inst); lv != nil && !req.Fork {
			lv = h.healLive(ctx, inst, lv, req)
			return h.liveChat(ctx, lc, inst, lv, req, stream)
		}
	}
	// A partir daqui lc é a ligação das ferramentas: a de quem pede ou a da
	// máquina escolhida no pedido.
	lc = h.toolsLink(ctx, lc, inst, p.ID, &req)

	// O pedido corre à parte de quem o fez. Com "detach" sobrevive à ligação;
	// sem ele acaba com ela, como sempre.
	run := newTurnRun(t.SessionID, inst, p.ID, "", req.Prompt, req.Detach)
	run.key = req.Key
	run.by = req.by
	if req.via != nil {
		run.via = req.via.m.ID
	}
	run.home = homeOf(existing, req.home)
	tctx, cancel := h.turnContext(ctx, req.Detach)
	t.Inbox = &Inbox{}
	if err := h.startRun(run, runningTurn{cancel: cancel, inbox: t.Inbox, fork: req.Fork}); err != nil {
		cancel()
		return nil, err
	}
	if existing != nil && !req.Fork && req.Detach {
		if before, err := History(p.Dir, t.SessionID); err == nil {
			run.base = len(before)
		}
	}
	sess := &mcpSession{patient: req.Detach, wait: req.wait, away: req.via.away(), guest: req.by != ""}
	// A memória do turno. Um fork só sabe o seu id no fim: até lá usa um
	// provisório, que depois fica ligado ao definitivo no diário.
	newSession := existing == nil || req.Fork
	memID, initial := t.SessionID, req.MemoryFrom
	forkAt := 0
	if req.Fork {
		memID = "fork-" + run.id
		if err := h.inheritConnector(inst, *existing, memID); err != nil {
			cancel()
			h.endRun(run, nil, err)
			return nil, err
		}
		if initial == nil {
			initial = existing.MemoryFrom
		}
		if before, err := History(p.Dir, existing.ID); err == nil {
			forkAt = len(before)
		}
	}
	sess.changes = h.trackFiles(p, t.SessionID, EngineClaude, req.Fork)
	sess.changes.watch(run.emit)
	sess.mem = h.chatMemory(p, memID, EngineClaude, req, t.PermissionMode, initial)
	if req.by != "" {
		sess.mem.taint(guestOf(req), "")
		h.guestWrote(p.Instance, req.Session, req.guestTrusted)
	}
	run.setMem(sess.mem)
	args, cleanup, names, err := h.turnArgs(tctx, lc, req.Scope, p.Dir, sess, run.emit, t.PermissionMode)
	if err != nil {
		if req.Fork {
			h.forgetConnector(inst, memID)
		}
		cancel()
		h.endRun(run, nil, err)
		return nil, err
	}
	t.ExtraArgs = args
	h.permissionMode(&t)
	run.write.Store(hasName(names, "write_file"))
	run.tools = sess

	// O agent precisa do id logo no início, para poder cancelar uma sessão nova;
	// "turn" identifica este pedido, para o retomar com chat.attach.
	first := map[string]any{"type": "compilot_session", "session_id": t.SessionID, "remote_tools": len(names)}
	if run.keep {
		first["turn"] = run.id
	}
	if req.via != nil {
		first["machine"] = req.via.info()
	}
	ev, _ := json.Marshal(first)
	run.emit(ev)

	go func() {
		defer cancel()
		defer cleanup()
		start := time.Now()
		watch := &artifactWatcher{cache: h.arts, dir: t.Dir, log: h.cfg.Log.Printf}
		res, err := h.cfg.Backend.Run(tctx, t, func(ev []byte) {
			sess.changes.claude(ev, false)
			watch.see(ev)
			h.accounts.seeClaude(ev)
			if window := claudeWindow(ev, t.Model); window > 0 {
				run.window.Store(int64(window))
			}
			run.emit(lightEvent(ev))
		})
		sess.endCopies()
		sess.mem.close()
		if err != nil {
			if req.Fork {
				h.forgetConnector(inst, memID)
			}
			h.cfg.Log.Printf("turno falhou: projeto=%s sessão=%s: %v", p.Name, t.SessionID, err)
			h.endRun(run, nil, err)
			return
		}
		if newSession && memID != res.SessionID {
			if err := h.finishFork(inst, memID, res.SessionID); err != nil {
				h.endRun(run, nil, err)
				return
			}
		}
		// O fork leva a marca de convidado da original antes de entrar no
		// índice: não a perde se a original for apagada nem se o hub cair a
		// meio destes passos.
		if req.Fork && res.SessionID != existing.ID && h.cfg.Memory != nil && h.hadGuest(inst, *existing) {
			h.guestWrote(inst, res.SessionID, false)
		}
		sess.changes.finish(res.SessionID)
		if err := h.cfg.Store.touchClaude(res.SessionID, p.ID, req.Prompt, req.TitlePrefix, int(run.window.Load())); err != nil {
			h.cfg.Log.Printf("gravar índice: %v", err)
		} else if newSession && memID != res.SessionID {
			h.forgetConnector(inst, memID)
		}
		h.tagMachine(res.SessionID, req.home)
		if newSession {
			h.settleMemory(inst, res.SessionID, initial)
		}
		if req.Fork && res.SessionID != existing.ID {
			if err := h.cfg.Store.SetSessionFork(res.SessionID, inst, existing.ID, forkAt); err != nil {
				h.cfg.Log.Printf("gravar o fork: %v", err)
			}
		}
		h.cfg.Log.Printf("turno: projeto=%s sessão=%s modelo=%s esforço=%s modo=%s anexos=%d fork=%v dur=%s erro=%v", p.Name, res.SessionID, orDefault(t.Model), orDefault(t.Effort), t.PermissionMode, len(t.Attachments), t.Fork, time.Since(start).Round(time.Millisecond), res.IsError)
		out, err := reply(res)
		h.endRun(run, out, err)
	}()
	return h.followRun(ctx, run, stream)
}

// turnContext é o contexto de um pedido: o da ligação (o pedido acaba com
// ela) ou, com detach, um que só o cancelamento fecha.
func (h *Hub) turnContext(ctx context.Context, detach bool) (context.Context, context.CancelFunc) {
	if detach {
		ctx = context.Background()
	}
	return context.WithCancel(ctx)
}

// followRun acompanha, na ligação que fez o chat.send, o pedido desde o
// início. Se a ligação cair, um pedido com detach continua sozinho; os outros
// são cancelados com ela, e só se devolve depois de terem mesmo acabado.
func (h *Hub) followRun(ctx context.Context, run *turnRun, stream func([]byte) error) ([]byte, error) {
	// Um pedido feito por um link não tem aqui ninguém à espera dos eventos: não
	// pode ficar no lugar do COMPILOT, que entretanto já o pode estar a seguir.
	var who any
	if run.by != "" {
		who = run
	}
	out, err := run.followAs(ctx, who, 0, stream)
	if ctx.Err() != nil {
		if run.keep {
			h.cfg.Log.Printf("a ligação caiu a meio do pedido: sessão=%s continua a correr no hub", run.session)
		} else {
			<-run.done
		}
	}
	return out, err
}

func hasName(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

// permissionMode: com os artefactos o Claude tem o Read embutido. Em vez de
// correr sem perguntas, corre em dontAsk, que nega tudo o que não está na
// lista de ferramentas autorizadas do turno (onde o Read só entra para a pasta
// de artefactos).
func (h *Hub) permissionMode(t *Turn) {
	if h.cfg.Artifacts && t.PermissionMode == "bypassPermissions" {
		t.PermissionMode = "dontAsk"
	}
}

func orDefault(s string) string {
	if s == "" {
		return "omissão"
	}
	return s
}

func (h *Hub) chatCancel(inst string, data []byte) ([]byte, error) {
	var req struct {
		Session string `json:"session"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	h.mu.Lock()
	rt, ok := h.running[req.Session]
	h.mu.Unlock()
	if !ok || rt.instance != inst {
		// Um pedido feito no telemóvel não passa por aqui: para-o no processo vivo.
		if lv := h.liveOf(req.Session, inst); lv != nil && lv.isBusy() {
			lv.interrupt()
			return reply(map[string]bool{"cancelled": true})
		}
		return reply(map[string]bool{"cancelled": false})
	}
	if rt.run != nil {
		rt.run.cancelled.Store(true)
	}
	rt.cancel()
	return reply(map[string]bool{"cancelled": true})
}

// InjectRequest é uma mensagem para o turno em curso numa conversa.
type InjectRequest struct {
	Session     string       `json:"session"`
	Prompt      string       `json:"prompt"`
	Attachments []Attachment `json:"attachments,omitempty"`

	by       string // o dispositivo, se veio por um link de coworking
	trusted  bool   // e o link tem «pode corrigir a memória»
	link     *share // esse link
	readonly bool   // o convidado escreveu em «Só leitura» ou «Plan mode»
}

// guestMark é a marca de quem enviou esta mensagem a meio do turno.
func (r InjectRequest) guestMark() guestMark {
	g := guestMark{by: r.by, readonly: r.readonly, trusted: r.trusted}
	if g.trusted && r.link != nil {
		g.links = []*share{r.link}
	}
	return g
}

// chatInject entrega uma mensagem ao turno em curso, como na CLI interativa:
// o Claude lê-a na pausa seguinte. accepted=false (sem erro) quando o turno já
// não a aceita; a interface põe-na então na fila para o pedido seguinte.
func (h *Hub) chatInject(inst string, data []byte) ([]byte, error) {
	var req InjectRequest
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	return h.injectTurn(inst, req)
}

func (h *Hub) injectTurn(inst string, req InjectRequest) ([]byte, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("pedido vazio")
	}
	// Em controlo remoto o stdin está sempre aberto: a mensagem segue sempre.
	if lv := h.liveOf(req.Session, inst); lv != nil {
		if req.readonly {
			return nil, errLiveGuestMode
		}
		lv.announce(req.Prompt, req.by)
		uuid := NewSessionID()
		if req.by != "" {
			lv.tools.mem.taint(req.guestMark(), uuid)
			h.guestWrote(inst, req.Session, req.trusted)
		}
		if err := lv.send(req.Prompt, req.Attachments, uuid); err != nil {
			lv.tools.mem.unsent(uuid)
			return nil, err
		}
		h.cfg.Log.Printf("mensagem a meio do turno (controlo remoto): sessão=%s anexos=%d", req.Session, len(req.Attachments))
		return reply(map[string]bool{"accepted": true})
	}
	h.mu.Lock()
	rt, ok := h.running[req.Session]
	h.mu.Unlock()
	if !ok || rt.instance != inst || rt.inbox == nil {
		return reply(map[string]bool{"accepted": false})
	}
	if req.by != "" && rt.run != nil {
		// A mensagem do convidado entra no turno do dono: a memória fica
		// restringida até esse turno acabar.
		rt.run.taintGuest(req.guestMark())
		h.guestWrote(inst, req.Session, req.trusted)
	}
	if err := rt.inbox.Send(req.Prompt, req.Attachments); err != nil {
		if errors.Is(err, ErrInboxClosed) {
			return reply(map[string]bool{"accepted": false})
		}
		return nil, err // anexo inválido, por exemplo
	}
	if rt.run != nil { // para quem mais acompanha o pedido a ver
		ev, _ := json.Marshal(injectEvent{"compilot_inject", req.Prompt, req.by})
		rt.run.emit(ev)
	}
	h.cfg.Log.Printf("mensagem a meio do turno: sessão=%s anexos=%d", req.Session, len(req.Attachments))
	return reply(map[string]bool{"accepted": true})
}
