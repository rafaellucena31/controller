// Package hub é o lado "casa" do COMPILOT: recebe pedidos do agent por um
// canal cifrado, corre o Claude Code e mantém o índice de projetos e sessões.
package hub

import (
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
	"strings"
	"sync"
	"time"

	"github.com/rafaellucena31/controller/internal/link"
	"github.com/rafaellucena31/controller/internal/protocol"
	"github.com/rafaellucena31/controller/internal/secure"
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
	running     map[string]runningTurn // sessão -> turno em curso
}

// runningTurn é um turno em curso: como cancelá-lo e de que instância é.
type runningTurn struct {
	cancel   context.CancelFunc
	instance string
	project  string
}

// peer é o que o hub sabe de uma ligação. A instância é dita uma vez, em
// hub.hello, e decide que projetos e conversas a ligação vê; sem hub.hello
// (agents antigos) fica vazia.
type peer struct {
	mu       sync.Mutex
	instance string
	said     bool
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
	return &Hub{cfg: cfg, running: map[string]runningTurn{}}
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

	lg.Printf("agent ligado: %s", from)
	defer lg.Printf("agent desligado: %s", from)

	lc := link.New(sc)
	lc.Handle("hub.ping", func(context.Context, []byte, func([]byte) error) ([]byte, error) { return []byte("{}"), nil })
	lc.Handle("hub.info", h.info)
	pr := &peer{}
	lc.Handle("hub.hello", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		var req struct {
			Instance string `json:"instance"`
		}
		if err := decode(data, &req); err != nil {
			return nil, err
		}
		if !ValidInstance(req.Instance) {
			return nil, errors.New("código de instância inválido (8 a 64 letras, dígitos ou hífenes)")
		}
		pr.mu.Lock()
		defer pr.mu.Unlock()
		if pr.said && pr.instance != req.Instance {
			return nil, errors.New("esta ligação já se apresentou com outra instância")
		}
		pr.instance, pr.said = req.Instance, true
		lg.Printf("agent %s: instância %s", from, shortInstance(req.Instance))
		return []byte("{}"), nil
	})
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
	lc.Handle("session.delete", with(h.sessionDelete))
	lc.Handle("project.delete", with(h.projectDelete))
	lc.Handle("chat.send", func(ctx context.Context, data []byte, stream func([]byte) error) ([]byte, error) {
		return h.chatSend(ctx, lc, pr.Instance(), data, stream)
	})
	lc.Handle("chat.cancel", with(h.chatCancel))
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
	Claude   string `json:"claude"` // versão do Claude Code, ou o erro ao obtê-la
}

func (h *Hub) info(ctx context.Context, _ []byte, _ func([]byte) error) ([]byte, error) {
	hn, _ := os.Hostname()
	inf := Info{Version: protocol.Version, Hostname: hn, Claude: "desconhecido"}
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
	return reply(inf)
}

func (h *Hub) projectList(inst string, _ []byte) ([]byte, error) {
	return reply(h.cfg.Store.Projects(inst))
}

func (h *Hub) projectCreate(inst string, data []byte) ([]byte, error) {
	var req struct {
		Name string `json:"name"`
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
	return reply(h.cfg.Store.Sessions(req.Project))
}

func (h *Hub) sessionHistory(inst string, data []byte) ([]byte, error) {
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
	// Uma conversa de outra instância responde como se não existisse.
	p, ok := h.cfg.Store.Project(s.Project, inst)
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	msgs, err := History(p.Dir, s.ID)
	if err != nil {
		return nil, err
	}
	return reply(msgs)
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
	if err := h.cfg.Store.DeleteSession(s.ID); err != nil {
		return nil, err
	}
	removeTranscript(p.Dir, s.ID)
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
	p, sessions, managed, err := h.cfg.Store.DeleteProject(req.Project, inst)
	if err != nil {
		return nil, err
	}
	for _, s := range sessions {
		removeTranscript(p.Dir, s.ID)
	}
	if managed {
		os.RemoveAll(p.Dir)
		if home, err := os.UserHomeDir(); err == nil {
			os.Remove(filepath.Join(home, ".claude", "projects", encodeDir(p.Dir))) // só sai se ficou vazia
		}
	}
	h.cfg.Log.Printf("projeto removido: %s (%s), %d conversa(s)", p.Name, p.ID, len(sessions))
	return reply(map[string]any{"deleted": true, "sessions": len(sessions)})
}

// removeTranscript apaga o registo de uma conversa no armazenamento do Claude Code.
func removeTranscript(projectDir, sessionID string) {
	if home, err := os.UserHomeDir(); err == nil {
		os.Remove(filepath.Join(home, ".claude", "projects", encodeDir(projectDir), sessionID+".jsonl"))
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
}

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
	if _, err := attachmentBlocks(r.Attachments); err != nil {
		return err
	}
	t.Model, t.Effort, t.PermissionMode, t.Fork, t.Attachments = r.Model, r.Effort, mode, r.Fork, r.Attachments
	return nil
}

// remoteTools pergunta ao agent que ferramentas oferece e prepara o turno para
// as usar. Sem ferramentas (ou com um agent que não as suporta) devolve nil.
func (h *Hub) remoteTools(ctx context.Context, lc *link.Conn, scope string) (args []string, cleanup func(), n int) {
	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var ask []byte
	if scope != "" {
		ask, _ = json.Marshal(map[string]string{"scope": scope})
	}
	list, err := lc.Call(lctx, "tool.list", ask, nil)
	if err != nil {
		return nil, nil, 0
	}
	names := toolNames(list)
	if len(names) == 0 {
		return nil, nil, 0
	}
	h.mcpOnce.Do(func() { h.mcp, h.mcpErr = newMCPServer(h.cfg.Log.Printf) })
	if h.mcpErr != nil {
		h.cfg.Log.Printf("servidor MCP indisponível: %v", h.mcpErr)
		return nil, nil, 0
	}
	args, cleanup, err = h.mcp.mcpArgs(lc, list, names, scope)
	if err != nil {
		h.cfg.Log.Printf("preparar ferramentas remotas: %v", err)
		return nil, nil, 0
	}
	return args, cleanup, len(names)
}

func (h *Hub) chatSend(ctx context.Context, lc *link.Conn, inst string, data []byte, stream func([]byte) error) ([]byte, error) {
	var req ChatRequest
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("pedido vazio")
	}
	p, ok := h.cfg.Store.Project(req.Project, inst)
	if !ok {
		return nil, errors.New("projeto desconhecido")
	}
	t := Turn{Dir: p.Dir, Prompt: req.Prompt}
	if err := req.options(&t); err != nil {
		return nil, err
	}
	if req.Session == "" {
		t.SessionID = NewSessionID()
	} else {
		s, ok := h.cfg.Store.Session(req.Session)
		if !ok || s.Project != p.ID {
			return nil, errors.New("sessão desconhecida neste projeto")
		}
		t.SessionID, t.Resume = s.ID, true
	}

	tctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h.mu.Lock()
	if _, busy := h.running[t.SessionID]; busy {
		h.mu.Unlock()
		return nil, errors.New("esta sessão já tem um pedido em curso")
	}
	h.running[t.SessionID] = runningTurn{cancel: cancel, instance: inst, project: p.ID}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.running, t.SessionID)
		h.mu.Unlock()
	}()

	nTools := 0
	if args, cleanup, n := h.remoteTools(tctx, lc, req.Scope); n > 0 {
		defer cleanup()
		t.ExtraArgs, nTools = args, n
	}

	// O agent precisa do id logo no início, para poder cancelar uma sessão nova.
	first, _ := json.Marshal(map[string]any{"type": "compilot_session", "session_id": t.SessionID, "remote_tools": nTools})
	stream(first)

	start := time.Now()
	res, err := h.cfg.Backend.Run(tctx, t, func(ev []byte) {
		if stream(ev) != nil {
			cancel() // o agent foi-se embora: não vale a pena continuar o turno
		}
	})
	if err != nil {
		h.cfg.Log.Printf("turno falhou: projeto=%s sessão=%s: %v", p.Name, t.SessionID, err)
		return nil, err
	}
	if err := h.cfg.Store.TouchSession(res.SessionID, p.ID, req.Prompt); err != nil {
		h.cfg.Log.Printf("gravar índice: %v", err)
	}
	h.cfg.Log.Printf("turno: projeto=%s sessão=%s modelo=%s esforço=%s modo=%s anexos=%d fork=%v dur=%s erro=%v", p.Name, res.SessionID, orDefault(t.Model), orDefault(t.Effort), t.PermissionMode, len(t.Attachments), t.Fork, time.Since(start).Round(time.Millisecond), res.IsError)
	return reply(res)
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
		return reply(map[string]bool{"cancelled": false})
	}
	rt.cancel()
	return reply(map[string]bool{"cancelled": true})
}
