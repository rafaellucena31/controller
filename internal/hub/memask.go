package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/rafaellucena31/controller/internal/memory"
)

// Os pedidos curtos que o próprio hub faz a um modelo («Pedir correção» e a
// memória automática), ao Claude ou ao Codex, conforme as definições da
// instância. O modelo só pode ler a memória: nunca grava; quem grava é o hub.

// askReq é um pedido curto a um motor.
type askReq struct {
	Engine  string // EngineClaude ou EngineCodex
	Model   string
	Effort  string
	Project Project
	// Session é a conversa cuja memória o modelo vê (projeto, ligados,
	// empresa). Vazio = só a do projeto.
	Session string
	Prompt  string
	Timeout time.Duration
}

// extractStale é a idade a partir da qual o uso de uma conta já não decide
// nada: no modo automático fica o Claude.
const extractStale = 6 * time.Hour

// pickEngine escolhe o motor de um pedido pelas definições da instância.
// convEngine é o motor da conversa lida ("" fora da extração).
func (h *Hub) pickEngine(c memory.ExtractConfig, convEngine string) (string, error) {
	hasCodex, hasClaude := h.cfg.Codex != nil, h.cfg.Backend != nil
	engine := EngineClaude
	switch c.Engine {
	case memory.ExtractCodex:
		engine = EngineCodex
	case memory.ExtractSplit:
		if convEngine == EngineCodex {
			engine = EngineCodex
		}
	case memory.ExtractAuto:
		if hasCodex && h.claudeNearLimit(c.Threshold) {
			engine = EngineCodex
		}
	}
	switch {
	case engine == EngineCodex && !hasCodex:
		return "", errors.New("as definições da memória pedem o Codex, mas este hub não o tem (arranque-o com --codex)")
	case engine == EngineClaude && !hasClaude:
		return "", errors.New("este hub não tem o Claude")
	}
	return engine, nil
}

// claudeNearLimit diz se a conta do Claude passou de threshold % (ou está
// esgotada), segundo o último uso visto, se for recente.
func (h *Hub) claudeNearLimit(threshold int) bool {
	u, ok := h.accounts.get(EngineClaude)
	if !ok || h.accounts.now().Sub(u.Seen) > extractStale {
		return false
	}
	return u.Status == "rejected" || u.Max() >= float64(threshold)
}

// askFor monta o pedido com o motor, o modelo e o esforço das definições
// (past: os de «Processar conversas anteriores», se estiverem escolhidos).
func (h *Hub) askFor(c memory.ExtractConfig, convEngine string, past bool) (askReq, error) {
	engine, err := h.pickEngine(c, convEngine)
	if err != nil {
		return askReq{}, err
	}
	if past {
		c = c.ForPast()
	}
	r := askReq{Engine: engine, Model: c.ClaudeModel, Effort: c.ClaudeEffort}
	if engine == EngineCodex {
		r.Model, r.Effort = c.CodexModel, c.CodexEffort
	} else if r.Model == "" {
		r.Model = extractModel
	}
	return r, nil
}

// askModel corre o pedido e devolve o texto final da resposta.
func (h *Hub) askModel(ctx context.Context, r askReq) (string, error) {
	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	if r.Engine == EngineCodex {
		return h.askCodex(ctx, r)
	}
	return h.askClaude(ctx, r)
}

func (h *Hub) askClaude(ctx context.Context, r askReq) (string, error) {
	if h.cfg.Backend == nil {
		return "", errors.New("este hub não tem o Claude")
	}
	dir := filepath.Join(os.TempDir(), "compilot-memory-ask")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	sessionID := NewSessionID()
	memID := r.Session
	if memID == "" {
		memID = sessionID
	}
	mem := h.newMemSession(r.Project, memID, EngineClaude, roleRead, nil)
	args, cleanup, err := h.readOnlyMemoryArgs(mem)
	if err != nil {
		return "", err
	}
	defer cleanup()
	t := Turn{
		Dir:            dir,
		SessionID:      sessionID,
		Prompt:         r.Prompt,
		Model:          r.Model,
		Effort:         r.Effort,
		PermissionMode: "dontAsk", // o que não está em --allowedTools é recusado
		ExtraArgs:      args,
	}
	res, err := h.cfg.Backend.Run(ctx, t, func(ev []byte) { h.accounts.seeClaude(ev) })
	// A conversa do pedido não interessa a ninguém: sai do histórico do Claude Code.
	removeClaudeSession(dir, sessionID)
	if err != nil {
		return "", fmt.Errorf("o Claude não respondeu: %w", err)
	}
	if res.IsError {
		return "", fmt.Errorf("o Claude falhou: %s", clip(res.Text, 300))
	}
	return res.Text, nil
}

func (h *Hub) askCodex(ctx context.Context, r askReq) (string, error) {
	cli := h.cfg.Codex
	if cli == nil {
		return "", errors.New("este hub não tem o Codex")
	}
	if err := h.ensureMCP(); err != nil {
		return "", err
	}
	memID := r.Session
	if memID == "" {
		memID = "ask-" + NewSessionID()
	}
	mem := h.newMemSession(r.Project, memID, EngineCodex, roleRead, nil)
	if mem == nil {
		return "", errNoMemory
	}
	defer mem.close()
	tmp, err := os.MkdirTemp("", "compilot-memory-codex-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	model := r.Model
	if model == "" {
		model = cli.Model
	}
	// Não é efémero: só assim o Codex grava o uso da conta (rate_limits), que
	// o hub lê no fim; depois a conversa sai do histórico do Codex.
	x := codexExec{Dir: tmp, Model: model, Effort: r.Effort, Memory: mem,
		Prompt: "Do not run shell commands and do not touch files: the local folder is empty. You only need the MCP server `" + MemoryServerName + "` (read-only).\n\n" + r.Prompt}
	st := &codexState{start: time.Now()}
	var thread string
	stderr, err := cli.exec(ctx, h.mcp, x, func(line []byte) {
		st.see(line)
		var ev struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
		}
		if json.Unmarshal(line, &ev) == nil && ev.Type == "thread.started" {
			thread = ev.ThreadID
		}
	})
	if thread != "" {
		h.accounts.seeCodexThread(thread)
		removeCodexThread(thread)
	}
	switch {
	case ctx.Err() != nil:
		return "", fmt.Errorf("o Codex não respondeu: %w", ctx.Err())
	case st.failure != "":
		return "", fmt.Errorf("o Codex falhou: %s", st.failure)
	case st.final == "":
		msg := lastLines(stderr, 300)
		if msg == "" && err != nil {
			msg = err.Error()
		}
		return "", fmt.Errorf("o Codex terminou sem resposta: %s", msg)
	}
	return st.final, nil
}

// ensureMCP arranca o servidor MCP do hub, se ainda não estiver a correr.
func (h *Hub) ensureMCP() error {
	h.mcpOnce.Do(func() { h.mcp, h.mcpErr = newMCPServer(h.cfg.Log.Printf) })
	if h.mcpErr != nil {
		return fmt.Errorf("servidor MCP indisponível: %w", h.mcpErr)
	}
	return nil
}

// removeCodexThread apaga o registo de uma conversa interna do hub no
// histórico do Codex.
func removeCodexThread(thread string) {
	if !codexThreadRe.MatchString(thread) {
		return
	}
	files, _ := filepath.Glob(filepath.Join(codexHome(), "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	for _, f := range files {
		os.Remove(f)
	}
}
