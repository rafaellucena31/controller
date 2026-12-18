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

	"app/internal/memory"
)

// «Pedir correção» (fase 1.1): o utilizador diz, no módulo Memória, o que está
// errado numa nota; o hub corre um turno curto do Claude, que só pode ler a
// memória (para conferir noutras notas e conversas), e devolve a nota
// corrigida. A app mostra as diferenças e o utilizador aplica, edita ou
// descarta. Numa conversa marcada a correção segue a opção de aprovação.

// Correction é a resposta de memory.correct.
type Correction struct {
	Action   string      `json:"action"` // update, delete ou none
	Note     memory.Note `json:"note"`   // a nota proposta (em update)
	Reason   string      `json:"reason"`
	Base     string      `json:"base"`               // a versão corrigida: é a que memory.write tem de levar
	Engine   string      `json:"engine"`             // quem corrigiu: claude ou codex
	Proposal string      `json:"proposal,omitempty"` // id em «Por rever», sem ação direta
	Applied  bool        `json:"applied,omitempty"`  // a correção já foi aplicada
}

const correctTimeout = 4 * time.Minute

func (h *Hub) memCorrect(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project     string `json:"project"`
		Session     string `json:"session"`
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
	n, err := h.cfg.Memory.Read(inst, sc, req.Name)
	if err != nil {
		return nil, err
	}
	if req.Version != "" && req.Version != n.Version {
		return nil, memory.ErrConflict
	}
	// A app antiga só identifica a nota. Usar a conversa que gravou esta
	// versão, sem atribuir a correção a uma versão ou nota anterior.
	var session Session
	if req.Session != "" {
		var ok bool
		session, _, ok = h.cfg.Store.SessionIn(req.Session, inst)
		if !ok || (!sc.IsCompany() && session.Project != sc.Project) {
			return nil, errors.New("conversa desconhecida neste âmbito")
		}
	} else {
		entries, err := h.cfg.Memory.Journal(inst, memory.Filter{Scope: &sc, Name: n.Name})
		if err != nil {
			return nil, err
		}
		if len(entries) > 0 && entries[0].Version == n.Version {
			session, _, _ = h.cfg.Store.SessionIn(entries[0].Origin.Session, inst)
		}
	}
	p := Project{Instance: inst}
	if req.Project != "" {
		p, _ = h.cfg.Store.Project(req.Project, inst)
	}
	// O motor, o modelo e o esforço são os da memória automática (Definições).
	cfg, err := h.cfg.Memory.ExtractConfig(inst)
	if err != nil {
		return nil, err
	}
	ask, err := h.askFor(cfg, "", false)
	if err != nil {
		return nil, err
	}
	ask.Project, ask.Timeout = p, correctTimeout
	c, err := h.correctNote(context.Background(), ask, sc, n, req.Instruction)
	if err != nil {
		return nil, err
	}
	h.cfg.Log.Printf("memória: correção pedida para %s (%s, %s)", n.Name, c.Action, c.Engine)
	if session.ID != "" && c.Action != "none" {
		err = h.withConnectorMark(inst, session.ID, func(mark memory.ConnectorMark) error {
			if !h.sameProject(inst, session.ID, session.Project) {
				return errExtractionChanged
			}
			if !mark.Marked() {
				return nil
			}
			p := memory.Proposal{
				Scope: sc, Action: c.Action, Note: c.Note, Base: c.Base, Reason: c.Reason,
				Origin: memory.Origin{Author: c.Engine, Session: session.ID, Why: c.Reason, Sources: mark.SourceText()},
			}
			p.Note.Name = n.Name // delete também precisa do nome
			saved, err := h.proposeConversation(inst, p, h.hadGuest(inst, session))
			if err != nil {
				return err
			}
			// Uma app antiga conhece "none" e não oferece aplicar em duplicado.
			c.Action, c.Note = "none", memory.Note{}
			if saved.Status == memory.Accepted {
				c.Applied = true
				c.Reason = "A correção foi aceite automaticamente. Podes desfazer em «Hoje»."
				return nil
			}
			c.Proposal = saved.ID
			c.Reason = "A conversa leu memória externa. A correção ficou em «Por rever»."
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return reply(c)
}

// correctNote faz o pedido ao motor e lê a resposta (um objeto JSON).
func (h *Hub) correctNote(ctx context.Context, ask askReq, sc memory.Scope, n memory.Note, instruction string) (Correction, error) {
	where := "the company memory (read by every project of this company)"
	if !sc.IsCompany() {
		where = "the memory of the project «" + ask.Project.Name + "»"
	}
	ask.Prompt = "You maintain the notes of the user's COMPILOT memory. The user asks you to correct one note of " + where + ".\n\n" +
		"<note>\nname: " + n.Name + "\ndescription: " + n.Description + "\ntype: " + n.Type + "\n\n" + n.Body + "\n</note>\n\n" +
		"<request>\n" + instruction + "\n</request>\n\n" +
		"Rewrite the note so that it follows the request. You may use the tools of the MCP server `memory` (read-only) to check other notes or earlier conversations when the request refers to them; do not use anything else. " +
		"Do not invent facts beyond the request and what you find. Keep the note's language and style (if it is in Portuguese, European Portuguese), and keep everything the request does not touch. " +
		"The description is one line of at most 150 characters; type is one of user, feedback, project, reference. Never write passwords, tokens or other secrets, only where they are kept.\n\n" +
		"Reply with ONLY one JSON object and no other text:\n" +
		`{"action": "update" | "delete" | "none", "description": "...", "type": "...", "body": "...", "reason": "one or two sentences in European Portuguese saying what you changed and why"}` + "\n" +
		`Use "delete" only if the user asks to remove the note or it is entirely wrong, and "none" if nothing needs to change (then explain why in reason).`
	text, err := h.askModel(ctx, ask)
	if err != nil {
		return Correction{}, err
	}
	c, err := parseCorrection(text, n)
	c.Engine = ask.Engine
	return c, err
}

// readOnlyMemoryArgs liga ao Claude o servidor da memória (só leitura) e mais
// nenhum.
func (h *Hub) readOnlyMemoryArgs(mem *memSession) ([]string, func(), error) {
	if mem == nil {
		return nil, nil, errNoMemory
	}
	if err := h.ensureMCP(); err != nil {
		return nil, nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	token, release := h.mcp.add(&mcpSession{tools: memorySpecs(), mem: mem, memServer: true})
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
// para um turno interno do hub.
func removeClaudeSession(dir, sessionID string) {
	if home, err := os.UserHomeDir(); err == nil {
		os.Remove(filepath.Join(home, ".claude", "projects", encodeDir(dir), sessionID+".jsonl"))
	}
}
