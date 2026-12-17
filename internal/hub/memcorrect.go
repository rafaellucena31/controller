package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rafaellucena31/controller/internal/memory"
)

// «Pedir correção» (fase 1.1): o utilizador diz, no módulo Memória, o que está
// errado numa nota; o hub corre um turno curto do Claude, que só pode ler a
// memória (para conferir noutras notas e conversas), e devolve a nota
// corrigida. Nada é gravado aqui: a app mostra as diferenças e o utilizador
// aplica (memory.write com a versão de base), edita ou descarta.

// Correction é a resposta de memory.correct.
type Correction struct {
	Action string      `json:"action"` // update, delete ou none
	Note   memory.Note `json:"note"`   // a nota proposta (em update)
	Reason string      `json:"reason"`
	Base   string      `json:"base"` // a versão corrigida: é a que memory.write tem de levar
}

const (
	correctModel   = "sonnet"
	correctTimeout = 4 * time.Minute
)

func (h *Hub) memCorrect(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project     string `json:"project"`
		Name        string `json:"name"`
		Version     string `json:"version"`
		Instruction string `json:"instruction"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	req.Instruction = strings.TrimSpace(req.Instruction)
	if req.Instruction == "" {
		return nil, errors.New("diz o que está errado ou o que mudou")
	}
	if len(req.Instruction) > 8<<10 {
		return nil, errors.New("o pedido de correção é demasiado longo (máximo 8 KB)")
	}
	sc, err := h.memScope(inst, req.Project)
	if err != nil {
		return nil, err
	}
	if h.cfg.Backend == nil {
		return nil, errors.New("este hub não tem o Claude")
	}
	n, err := h.cfg.Memory.Read(inst, sc, req.Name)
	if err != nil {
		return nil, err
	}
	if req.Version != "" && req.Version != n.Version {
		return nil, memory.ErrConflict
	}
	p := Project{Instance: inst}
	if req.Project != "" {
		p, _ = h.cfg.Store.Project(req.Project, inst)
	}
	ctx, cancel := context.WithTimeout(context.Background(), correctTimeout)
	defer cancel()
	c, err := h.correctNote(ctx, p, sc, n, req.Instruction)
	if err != nil {
		return nil, err
	}
	h.cfg.Log.Printf("memória: correção pedida para %s (%s)", n.Name, c.Action)
	return reply(c)
}

// correctNote corre o turno do Claude e lê a resposta (um objeto JSON).
func (h *Hub) correctNote(ctx context.Context, p Project, sc memory.Scope, n memory.Note, instruction string) (Correction, error) {
	dir := filepath.Join(os.TempDir(), "compilot-memory-correct")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Correction{}, err
	}
	sessionID := NewSessionID()
	// Só leitura: pode procurar noutras notas e nas conversas, nunca gravar.
	mem := h.newMemSession(p, sessionID, "claude", roleRead, nil)
	args, cleanup, err := h.correctArgs(mem)
	if err != nil {
		return Correction{}, err
	}
	defer cleanup()

	where := "the company memory (read by every project of this company)"
	if !sc.IsCompany() {
		where = "the memory of the project «" + p.Name + "»"
	}
	prompt := "You maintain the notes of the user's COMPILOT memory. The user asks you to correct one note of " + where + ".\n\n" +
		"<note>\nname: " + n.Name + "\ndescription: " + n.Description + "\ntype: " + n.Type + "\n\n" + n.Body + "\n</note>\n\n" +
		"<request>\n" + instruction + "\n</request>\n\n" +
		"Rewrite the note so that it follows the request. You may use the mcp__memory__* tools (read-only) to check other notes or earlier conversations when the request refers to them; do not use anything else. " +
		"Do not invent facts beyond the request and what you find. Keep the note's language and style (if it is in Portuguese, European Portuguese), and keep everything the request does not touch. " +
		"The description is one line of at most 150 characters; type is one of user, feedback, project, reference. Never write passwords, tokens or other secrets, only where they are kept.\n\n" +
		"Reply with ONLY one JSON object and no other text:\n" +
		`{"action": "update" | "delete" | "none", "description": "...", "type": "...", "body": "...", "reason": "one or two sentences in European Portuguese saying what you changed and why"}` + "\n" +
		`Use "delete" only if the user asks to remove the note or it is entirely wrong, and "none" if nothing needs to change (then explain why in reason).`
	t := Turn{
		Dir:            dir,
		SessionID:      sessionID,
		Prompt:         prompt,
		Model:          correctModel,
		PermissionMode: "dontAsk", // o que não está em --allowedTools é recusado
		ExtraArgs:      args,
	}
	res, err := h.cfg.Backend.Run(ctx, t, func([]byte) {})
	// A conversa do turno não interessa a ninguém: sai do histórico do Claude Code.
	removeClaudeSession(dir, sessionID)
	if err != nil {
		return Correction{}, fmt.Errorf("o Claude não respondeu: %w", err)
	}
	if res.IsError {
		return Correction{}, fmt.Errorf("o Claude falhou: %s", clip(res.Text, 300))
	}
	return parseCorrection(res.Text, n)
}

// correctArgs liga o servidor da memória (só leitura) e mais nenhum.
func (h *Hub) correctArgs(mem *memSession) ([]string, func(), error) {
	if mem == nil {
		return nil, nil, errNoMemory
	}
	h.mcpOnce.Do(func() { h.mcp, h.mcpErr = newMCPServer(h.cfg.Log.Printf) })
	if h.mcpErr != nil {
		return nil, nil, fmt.Errorf("servidor MCP indisponível: %w", h.mcpErr)
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	token, release := h.mcp.add(&mcpSession{tools: memorySpecs(), mem: mem})
	cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		MemoryServerName: map[string]any{
			"command":    exe,
			"args":       []string{"--mcp-bridge", h.mcp.ln.Addr().String()},
			"env":        map[string]string{EnvMCPToken: token},
			"alwaysLoad": true,
		},
	}})
	f, err := os.CreateTemp("", "compilot-mcp-*.json")
	if err != nil {
		release()
		return nil, nil, err
	}
	f.Write(cfg)
	f.Close()
	var allowed []string
	for _, n := range []string{"memory_list", "memory_read", "search", "sessions_list", "session_read"} {
		allowed = append(allowed, "mcp__"+MemoryServerName+"__"+n)
	}
	args := []string{"--mcp-config", f.Name(), "--strict-mcp-config", "--allowedTools", strings.Join(allowed, ",")}
	cleanup := func() { mem.close(); release(); os.Remove(f.Name()) }
	return args, cleanup, nil
}

// parseCorrection lê o objeto JSON da resposta (tolera texto ou ``` à volta).
func parseCorrection(text string, cur memory.Note) (Correction, error) {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j < i {
		return Correction{}, fmt.Errorf("o Claude não devolveu a correção: %s", clip(text, 300))
	}
	var out struct {
		Action      string `json:"action"`
		Description string `json:"description"`
		Type        string `json:"type"`
		Body        string `json:"body"`
		Reason      string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(text[i:j+1]), &out); err != nil {
		return Correction{}, fmt.Errorf("resposta ilegível do Claude: %v", err)
	}
	c := Correction{Action: out.Action, Reason: strings.TrimSpace(out.Reason), Base: cur.Version}
	switch out.Action {
	case "none", "delete":
		return c, nil
	case "update":
	default:
		return Correction{}, fmt.Errorf("ação desconhecida na correção: %q", out.Action)
	}
	c.Note = memory.Note{Name: cur.Name, Description: strings.TrimSpace(out.Description), Type: out.Type, Body: out.Body}
	if c.Note.Type == "" {
		c.Note.Type = cur.Type
	}
	if err := c.Note.Validate(); err != nil {
		return Correction{}, fmt.Errorf("a correção não é uma nota válida: %w", err)
	}
	return c, nil
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// removeClaudeSession apaga o ficheiro da conversa que o Claude Code guardou
// para um turno interno do hub (a pasta do projeto segue a regra do Claude
// Code: o caminho com tudo o que não é letra ou dígito trocado por '-').
func removeClaudeSession(dir, sessionID string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	san := strings.Map(func(r rune) rune {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return r
		}
		return '-'
	}, dir)
	os.Remove(filepath.Join(home, ".claude", "projects", san, sessionID+".jsonl"))
}
