package hub

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"app/internal/memory"
)

// Fase 2 da memória: ler as conversas paradas e tirar delas o que o modelo se
// esqueceu de guardar. Este ficheiro tem as definições por instância, o
// estado de leitura de cada conversa e a linha de base.

var errNoExtract = errors.New("este hub não permite a memória automática (arranque-o com --memory-extract)")

// conversationText lê as mensagens de texto (utilizador e assistente) de uma
// conversa, do Claude Code ou do Codex.
func (h *Hub) conversationText(s Session, p Project) ([]Message, error) {
	if s.Engine == EngineCodex {
		return h.codexHistory(s.ID)
	}
	return History(p.Dir, s.ID)
}

// cursorAt é o cursor depois das primeiras n mensagens.
func cursorAt(msgs []Message, n int) memory.Cursor {
	n = min(n, len(msgs))
	parts := make([][2]string, n)
	for i := range n {
		parts[i] = [2]string{msgs[i].Role, msgs[i].Text}
	}
	return memory.Cursor{Messages: n, Hash: memory.HashMessages(parts)}
}

// baseline marca o fim de cada conversa da instância que ainda não tem
// estado: o que já lá está é passado (só o botão o lê); a extração
// automática só lê o que vier depois.
func (h *Hub) baseline(inst string) (int, error) {
	n := 0
	for _, p := range h.cfg.Store.Projects(inst) {
		for _, s := range h.cfg.Store.Sessions(p.ID) {
			if _, ok, err := h.cfg.Memory.SessionState(inst, s.ID); err != nil || ok {
				continue
			}
			msgs, err := h.conversationText(s, p)
			if err != nil {
				h.cfg.Log.Printf("memória: ler a conversa %s para a linha de base: %v", s.ID, err)
				continue
			}
			c := cursorAt(msgs, len(msgs))
			st := memory.SessionState{Session: s.ID, Project: p.ID, Cursor: c, Baseline: &c}
			unlock := h.lockConversation(inst, s.ID)
			if !h.sameProject(inst, s.ID, p.ID) {
				unlock()
				continue
			}
			err = h.cfg.Memory.PutSessionState(inst, st)
			unlock()
			if err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// guestWrote regista que um convidado escreveu na conversa: a memória
// automática não grava sozinha nada que tire dela. Um convidado com «pode
// corrigir a memória» conta como o dono.
func (h *Hub) guestWrote(inst, session string, trusted bool) {
	if trusted || h.cfg.Memory == nil || inst == "" || session == "" {
		return
	}
	if err := h.cfg.Memory.MarkGuest(inst, session); err != nil {
		// Sem a marca no disco, fica em memória até o hub reiniciar: a
		// memória automática não grava sozinha entretanto.
		h.guestRAM.Store(inst+"/"+session, true)
		h.cfg.Log.Printf("memória: marcar o convidado em %s: %v", session, err)
	}
}

// forgetGuest esquece a marca de uma conversa apagada.
func (h *Hub) forgetGuest(inst, session string) {
	if h.cfg.Memory != nil && inst != "" {
		h.cfg.Memory.ForgetGuest(inst, session)
		h.guestRAM.Delete(inst + "/" + session)
	}
}

// hadGuest diz se um convidado escreveu na conversa ou numa de onde ela
// nasceu por fork.
func (h *Hub) hadGuest(inst string, s Session) bool {
	for i := 0; i < 20; i++ {
		if h.cfg.Memory.HasGuest(inst, s.ID) {
			return true
		}
		if _, ok := h.guestRAM.Load(inst + "/" + s.ID); ok {
			return true
		}
		if s.ForkOf == "" {
			return false
		}
		next, ok := h.cfg.Store.Session(s.ForkOf)
		if !ok {
			return false
		}
		s = next
	}
	return true
}

// forgetReading apaga o estado de leitura de uma conversa que foi apagada.
func (h *Hub) forgetReading(inst, session string) {
	if h.cfg.Memory == nil || inst == "" {
		return
	}
	if err := h.cfg.Memory.DeleteSessionState(inst, session); err != nil {
		h.cfg.Log.Printf("memória: esquecer a leitura de %s: %v", session, err)
	}
}

// extractInfo é a resposta de memory.config.get e memory.config.set.
type extractInfo struct {
	Allowed  bool                 `json:"allowed"` // o hub arrancou com --memory-extract
	Config   memory.ExtractConfig `json:"config"`
	Today    memory.DayUsage      `json:"today"`
	Accounts []AccountUsage       `json:"accounts"`
	Codex    bool                 `json:"codex"` // o hub tem o Codex
}

func (h *Hub) extractInfo(inst string, c memory.ExtractConfig) ([]byte, error) {
	today, err := h.cfg.Memory.UsageToday(inst)
	if err != nil {
		return nil, err
	}
	return reply(extractInfo{Allowed: h.cfg.MemoryExtract, Config: c, Today: today, Accounts: h.accounts.list(), Codex: h.cfg.Codex != nil})
}

func (h *Hub) memConfigGet(inst string, _ []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	c, err := h.cfg.Memory.ExtractConfig(inst)
	if err != nil {
		return nil, err
	}
	return h.extractInfo(inst, c)
}

func (h *Hub) memConfigSet(inst string, data []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	prev, err := h.cfg.Memory.ExtractConfig(inst)
	if err != nil {
		return nil, err
	}
	// O pedido substitui a configuração toda (um campo em falta fica vazio:
	// é assim que a app limpa um modelo). Só as opções de aprovação
	// automática se mantêm quando faltam: uma app antiga não as conhece.
	var c memory.ExtractConfig
	if err := decode(data, &c); err != nil {
		return nil, err
	}
	var sent map[string]json.RawMessage
	if err := decode(data, &sent); err != nil {
		return nil, err
	}
	if _, ok := sent["auto_accept_connector"]; !ok {
		c.AutoAcceptConnector = prev.AutoAcceptConnector
	}
	if _, ok := sent["auto_accept_extract"]; !ok {
		c.AutoAcceptExtract = prev.AutoAcceptExtract
	}
	if !h.cfg.MemoryExtract && (c.Enabled && !prev.Enabled || c.AutoAcceptExtract && !prev.AutoAcceptExtract) {
		return nil, errNoExtract
	}
	if err := h.checkExtractEngines(c); err != nil {
		return nil, err
	}
	c, turnedOn, err := h.cfg.Memory.SetExtractConfig(inst, c)
	if err != nil {
		return nil, err
	}
	if turnedOn {
		n, err := h.baseline(inst)
		if err != nil {
			return nil, err
		}
		h.cfg.Log.Printf("memória automática ligada na instância %s: linha de base em %d conversa(s)", shortInstance(inst), n)
	}
	return h.extractInfo(inst, c)
}

// checkExtractEngines confere os modelos e os esforços escolhidos (os da
// leitura do dia a dia e os das conversas anteriores).
func (h *Hub) checkExtractEngines(c memory.ExtractConfig) error {
	usesCodex := c.Engine != memory.ExtractClaude
	if usesCodex && h.cfg.Codex == nil {
		return errors.New("este hub não tem o Codex (arranque-o com --codex)")
	}
	var models []CodexModel
	for _, set := range []struct {
		what                                       string
		claudeModel, claudeEffort, codexModel, eff string
	}{
		{"", c.ClaudeModel, c.ClaudeEffort, c.CodexModel, c.CodexEffort},
		{" (conversas anteriores)", c.PastClaudeModel, c.PastClaudeEffort, c.PastCodexModel, c.PastCodexEffort},
	} {
		if set.claudeModel != "" && !modelRe.MatchString(set.claudeModel) {
			return errors.New("modelo do Claude inválido" + set.what)
		}
		if set.claudeEffort != "" && !efforts[set.claudeEffort] {
			return errors.New("esforço do Claude inválido" + set.what + ": use low, medium, high, xhigh ou max")
		}
		if set.codexModel != "" && !codexModelRe.MatchString(set.codexModel) {
			return errors.New("modelo do Codex inválido" + set.what)
		}
		if set.eff != "" && !codexEffortRe.MatchString(set.eff) {
			return errors.New("esforço do Codex inválido" + set.what)
		}
		if !usesCodex || (set.codexModel == "" && set.eff == "") {
			continue
		}
		cli := h.cfg.Codex
		if models == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			models = cli.Models(ctx)
			cancel()
		}
		model := set.codexModel
		if model == "" {
			model = c.CodexModel
		}
		if model == "" {
			model = cli.Model
		}
		if msg := (&codexRunner{cli: *cli, models: models}).check(codexCall{Model: model, Effort: set.eff}); msg != "" {
			return errors.New(codexCheckPT(msg) + set.what)
		}
	}
	return nil
}

// summaries são os resumos das conversas da instância (id → resumo).
func (h *Hub) summaries(inst string) map[string]string {
	out := map[string]string{}
	if h.cfg.Memory == nil {
		return out
	}
	states, err := h.cfg.Memory.SessionStates(inst)
	if err != nil {
		return out
	}
	for _, st := range states {
		if st.Summary != "" {
			out[st.Session] = st.Summary
		}
	}
	return out
}

// memSessionState é uma conversa vista pela memória automática: o resumo e
// até onde foi lida (para «Por conversa» no módulo Memória).
type memSessionState struct {
	Session   string    `json:"session"`
	Project   string    `json:"project"`
	Title     string    `json:"title"`
	Engine    string    `json:"engine"` // o motor da conversa
	Updated   time.Time `json:"updated"`
	Summary   string    `json:"summary,omitempty"`
	Read      int       `json:"read"`               // mensagens lidas (cursor)
	Baseline  int       `json:"baseline,omitempty"` // mensagens que já lá estavam ao ligar
	ReadBy    string    `json:"read_by,omitempty"`  // o motor que a leu da última vez
	LastRun   time.Time `json:"last_run,omitzero"`
	Failures  int       `json:"failures,omitempty"`
	NextTry   time.Time `json:"next_try,omitzero"`
	LastError string    `json:"last_error,omitempty"`
}

// memSessionStates lista as conversas da instância (ou de um projeto) com o
// estado de leitura, das mais recentes para as mais antigas.
func (h *Hub) memSessionStates(inst, project string) ([]memSessionState, error) {
	states, err := h.cfg.Memory.SessionStates(inst)
	if err != nil {
		return nil, err
	}
	byID := map[string]memory.SessionState{}
	for _, st := range states {
		byID[st.Session] = st
	}
	out := []memSessionState{}
	for _, p := range h.cfg.Store.Projects(inst) {
		if project != "" && p.ID != project {
			continue
		}
		for _, s := range h.cfg.Store.Sessions(p.ID) {
			engine := s.Engine
			if engine == "" {
				engine = EngineClaude
			}
			v := memSessionState{Session: s.ID, Project: p.ID, Title: s.Title, Engine: engine, Updated: s.Updated}
			if st, ok := byID[s.ID]; ok {
				v.Summary, v.Read, v.ReadBy = st.Summary, st.Cursor.Messages, st.Engine
				v.LastRun, v.Failures, v.NextTry, v.LastError = st.LastRun, st.Failures, st.NextTry, st.LastError
				if st.Baseline != nil {
					v.Baseline = st.Baseline.Messages
				}
			}
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	return out, nil
}

// memSessions é memory.sessions {project?}: as conversas com o resumo e o
// estado de leitura.
func (h *Hub) memSessions(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project string `json:"project"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, err := h.memScope(inst, req.Project); err != nil {
		return nil, err
	}
	out, err := h.memSessionStates(inst, req.Project)
	if err != nil {
		return nil, err
	}
	return reply(out)
}
