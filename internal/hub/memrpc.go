package hub

import (
	"errors"
	"sort"
	"strings"
	"time"

	"app/internal/link"
	"app/internal/memory"
)

// Métodos memory.* do módulo Memória da app. Quem os chama é o utilizador:
// escreve diretamente, também na memória da empresa (é ele quem aprova).

var errNoMemory = errors.New("este hub não tem a memória ligada (--memory)")

// memUser é a origem das alterações feitas na app.
var memUser = memory.Origin{Author: "user"}

func (h *Hub) registerMemory(lc *link.Conn, with func(fn func(string, []byte) ([]byte, error)) link.Handler) {
	lc.Handle("memory.info", with(h.memInfo))
	lc.Handle("memory.list", with(h.memList))
	lc.Handle("memory.read", with(h.memRead))
	lc.Handle("memory.write", with(h.memWrite))
	lc.Handle("memory.delete", with(h.memDelete))
	lc.Handle("memory.journal", with(h.memJournal))
	lc.Handle("memory.trash", with(h.memTrash))
	lc.Handle("memory.restore", with(h.memRestore))
	lc.Handle("memory.search", with(h.memSearch))
	lc.Handle("memory.envrefs", with(h.memEnvRefs))
	lc.Handle("memory.secrets.scan", with(h.memSecretsScan))
	lc.Handle("memory.secrets.list", with(h.memSecretsList))
	lc.Handle("memory.secrets.take", with(h.memSecretsTake))
	lc.Handle("memory.secrets.apply", with(h.memSecretsApply))
	lc.Handle("memory.sessions", with(h.memSessions))
	lc.Handle("memory.extract.run", with(h.memExtractRun))
	lc.Handle("memory.backfill.estimate", with(h.memBackfillEstimate))
	lc.Handle("memory.backfill.start", with(h.memBackfillStart))
	lc.Handle("memory.backfill.status", with(h.memBackfillStatus))
	lc.Handle("memory.backfill.stop", with(h.memBackfillStop))
	lc.Handle("memory.review.list", with(h.memReviewList))
	lc.Handle("memory.review.edit", with(h.memReviewEdit))
	lc.Handle("memory.review.accept", with(h.memReviewAccept))
	lc.Handle("memory.review.acceptAll", with(h.memReviewAcceptAll))
	lc.Handle("memory.review.reject", with(h.memReviewReject))
	lc.Handle("memory.correct", with(h.memCorrect))
	lc.Handle("memory.config.get", with(h.memConfigGet))
	lc.Handle("memory.config.set", with(h.memConfigSet))
	lc.Handle("memory.relay.get", with(h.memRelayGet))
	lc.Handle("memory.relay.set", with(h.memRelaySet))
	conn := func(fn func(string, []byte) ([]byte, error)) link.Handler {
		return with(func(inst string, data []byte) ([]byte, error) {
			h.relayMu.RLock()
			defer h.relayMu.RUnlock()
			if err := h.relayReadyLocked(); err != nil {
				return nil, err
			}
			return fn(inst, data)
		})
	}
	lc.Handle("memory.conn.list", conn(h.memConnList))
	lc.Handle("memory.conn.preview", conn(h.memConnPreview))
	lc.Handle("memory.conn.create", conn(h.memConnCreate))
	lc.Handle("memory.conn.sync", conn(h.memConnSync))
	lc.Handle("memory.conn.revoke", conn(h.memConnRevoke))
	lc.Handle("memory.conn.delete", with(h.memConnDelete))
	lc.Handle("memory.conn.held", conn(h.memConnHeld))
	lc.Handle("memory.conn.allow", conn(h.memConnAllow))
	lc.Handle("memory.ext.probe", with(h.memExtProbe))
	lc.Handle("memory.ext.add", with(h.memExtAdd))
	lc.Handle("memory.ext.list", with(h.memExtList))
	lc.Handle("memory.ext.notes", with(h.memExtNotes))
	lc.Handle("memory.ext.read", with(h.memExtRead))
	lc.Handle("memory.ext.sync", with(h.memExtSync))
	lc.Handle("memory.ext.remove", with(h.memExtRemove))
	lc.Handle("memory.ext.setLinks", with(h.memExtSetLinks))
}

// memScope traduz o projeto pedido ("" = empresa), só se for da instância.
func (h *Hub) memScope(inst, project string) (memory.Scope, error) {
	if h.cfg.Memory == nil {
		return memory.Scope{}, errNoMemory
	}
	if inst == "" {
		return memory.Scope{}, memory.ErrNoInstance
	}
	if project == "" {
		return memory.Company(), nil
	}
	if _, ok := h.cfg.Store.Project(project, inst); !ok {
		return memory.Scope{}, errors.New("projeto desconhecido")
	}
	return memory.ProjectScope(project), nil
}

func (h *Hub) memInfo(inst string, _ []byte) ([]byte, error) {
	enabled := h.cfg.Memory != nil && inst != ""
	// A app já faz este pedido ao ligar, mesmo sem memória e sem conversa.
	return reply(map[string]any{"enabled": enabled, "external": enabled, "accounts": h.chatAccounts()})
}

func (h *Hub) memList(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project string `json:"project"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	sc, err := h.memScope(inst, req.Project)
	if err != nil {
		return nil, err
	}
	notes, err := h.cfg.Memory.List(inst, sc)
	if notes == nil {
		notes = []memory.Note{}
	}
	if err != nil {
		return nil, err
	}
	return reply(notes)
}

func (h *Hub) memRead(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project string `json:"project"`
		Name    string `json:"name"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	sc, err := h.memScope(inst, req.Project)
	if err != nil {
		return nil, err
	}
	n, err := h.cfg.Memory.Read(inst, sc, req.Name)
	if err != nil {
		return nil, err
	}
	return reply(n)
}

// memWrite cria (version vazio) ou altera uma nota.
func (h *Hub) memWrite(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project string      `json:"project"`
		Note    memory.Note `json:"note"`
		Version string      `json:"version"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	sc, err := h.memScope(inst, req.Project)
	if err != nil {
		return nil, err
	}
	var n memory.Note
	if req.Version == "" {
		n, err = h.cfg.Memory.Create(inst, sc, req.Note, memUser)
	} else {
		n, err = h.cfg.Memory.Update(inst, sc, req.Note, req.Version, memUser)
	}
	if err != nil {
		return nil, err
	}
	return reply(n)
}

func (h *Hub) memDelete(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project string `json:"project"`
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	sc, err := h.memScope(inst, req.Project)
	if err != nil {
		return nil, err
	}
	if _, err := h.cfg.Memory.Delete(inst, sc, req.Name, req.Version, memUser); err != nil {
		return nil, err
	}
	return reply(map[string]any{"deleted": req.Name})
}

// memJournal devolve o diário filtrado: o histórico de uma nota (project +
// name), o que mudou numa conversa (session) ou desde uma hora (since, por
// exemplo a meia-noite local da app, para o "Hoje").
func (h *Hub) memJournal(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project *string   `json:"project"`
		Name    string    `json:"name"`
		Session string    `json:"session"`
		Since   time.Time `json:"since"`
		Limit   int       `json:"limit"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	f := memory.Filter{Name: req.Name, Session: req.Session, Since: req.Since}
	if req.Project != nil {
		sc, err := h.memScope(inst, *req.Project)
		if err != nil {
			return nil, err
		}
		f.Scope = &sc
	} else if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	entries, err := h.cfg.Memory.Journal(inst, f)
	if err != nil {
		return nil, err
	}
	if req.Limit > 0 && len(entries) > req.Limit {
		entries = entries[:req.Limit]
	}
	if entries == nil {
		entries = []memory.Entry{}
	}
	return reply(entries)
}

func (h *Hub) memTrash(inst string, _ []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	entries, err := h.cfg.Memory.Trash(inst)
	if entries == nil {
		entries = []memory.Entry{}
	}
	if err != nil {
		return nil, err
	}
	return reply(entries)
}

func (h *Hub) memRestore(inst string, data []byte) ([]byte, error) {
	var req struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	n, err := h.cfg.Memory.Restore(inst, req.ID, req.Name, memUser)
	if err != nil {
		return nil, err
	}
	return reply(n)
}

// memHit é um resultado da procura: uma nota (com o projeto, "" = empresa)
// ou, com sessions, uma conversa (pelo título ou pelo resumo).
type memHit struct {
	Project           string           `json:"project"`
	Note              memory.Note      `json:"note"`
	Session           *memSessionState `json:"session,omitempty"`
	External          *extNoteSource   `json:"external,omitempty"`
	ExternalTruncated bool             `json:"external_truncated,omitempty"` // no último resultado externo
}

const maxExternalHits = 50

// memSearch procura palavras (todas) nas notas da empresa e de todos os
// projetos da instância. Só a app que sabe abrir notas externas pede o espelho.
func (h *Hub) memSearch(inst string, data []byte) ([]byte, error) {
	var req struct {
		Query    string `json:"query"`
		Sessions bool   `json:"sessions"` // procurar também nas conversas
		External bool   `json:"external"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	words := strings.Fields(strings.ToLower(req.Query))
	out := []memHit{}
	if len(words) == 0 {
		return reply(out)
	}
	matches := func(text string) bool {
		text = strings.ToLower(text)
		for _, w := range words {
			if !strings.Contains(text, w) {
				return false
			}
		}
		return true
	}
	matchesNote := func(n memory.Note) bool {
		return matches(n.Name + "\n" + n.Description + "\n" + n.Body)
	}
	scopes := []string{""}
	for _, p := range h.cfg.Store.Projects(inst) {
		scopes = append(scopes, p.ID)
	}
	for _, project := range scopes {
		sc, _ := h.memScope(inst, project)
		notes, err := h.cfg.Memory.List(inst, sc)
		if err != nil {
			return nil, err
		}
		for _, meta := range notes {
			n, err := h.cfg.Memory.Read(inst, sc, meta.Name)
			if err != nil {
				continue
			}
			if matchesNote(n) {
				out = append(out, memHit{Project: project, Note: n})
			}
		}
	}
	if req.Sessions {
		states, err := h.memSessionStates(inst, "")
		if err != nil {
			return nil, err
		}
		for _, st := range states {
			if matches(st.Title + "\n" + st.Summary) {
				out = append(out, memHit{Project: st.Project, Session: &st})
			}
		}
	}
	if !req.External {
		return reply(out)
	}
	// O painel consulta toda a cópia local, sem passar por uma conversa.
	conns, err := h.cfg.Memory.Externals(inst)
	if err != nil {
		return nil, err
	}
	local := len(out)
	for _, e := range conns {
		for _, p := range e.Mirror {
			// Uma cópia a ser trocada neste instante fica de fora desta
			// procura: não estraga os resultados das notas próprias.
			notes, err := h.cfg.Memory.ExternalViewNotes(e, p.ID)
			if err != nil {
				continue
			}
			source := extSourceOf(e, p.ID)
			for _, n := range notes {
				if !matchesNote(n) {
					continue
				}
				if len(out)-local == maxExternalHits {
					out[len(out)-1].ExternalTruncated = true
					return reply(out)
				}
				// O corpo só segue quando o utilizador abre a nota.
				n.Body = ""
				out = append(out, memHit{Project: p.ID, Note: n, External: &source})
			}
		}
	}
	return reply(out)
}

func (h *Hub) memReviewList(inst string, data []byte) ([]byte, error) {
	var req struct {
		Status string `json:"status"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	props, err := h.cfg.Memory.Proposals(inst, req.Status)
	if err != nil {
		return nil, err
	}
	if props == nil {
		props = []memory.Proposal{}
	}
	// As mais recentes primeiro.
	sort.Slice(props, func(i, j int) bool { return props[i].Created.After(props[j].Created) })
	return reply(props)
}

func (h *Hub) memReviewEdit(inst string, data []byte) ([]byte, error) {
	var req struct {
		ID      string      `json:"id"`
		Project string      `json:"project"`
		Note    memory.Note `json:"note"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	sc, err := h.memScope(inst, req.Project)
	if err != nil {
		return nil, err
	}
	p, err := h.cfg.Memory.EditProposal(inst, req.ID, req.Note, sc)
	if err != nil {
		return nil, err
	}
	return reply(p)
}

func (h *Hub) memReviewAccept(inst string, data []byte) ([]byte, error) {
	var req struct {
		ID string `json:"id"`
		// Over: a nota mudou depois da proposta e quem aceita viu a versão
		// atual (esta): a proposta substitui-a.
		Over string `json:"over"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var p memory.Proposal
	var err error
	if req.Over != "" {
		p, err = h.cfg.Memory.AcceptOver(inst, req.ID, req.Over)
	} else {
		p, err = h.cfg.Memory.Accept(inst, req.ID)
	}
	if err != nil {
		return nil, err
	}
	return reply(p)
}

func (h *Hub) memReviewAcceptAll(inst string, _ []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	acc, failed, err := h.cfg.Memory.AcceptAll(inst)
	if err != nil {
		return nil, err
	}
	msgs := map[string]string{}
	for id, e := range failed {
		msgs[id] = e.Error()
	}
	return reply(map[string]any{"accepted": len(acc), "failed": msgs})
}

func (h *Hub) memReviewReject(inst string, data []byte) ([]byte, error) {
	var req struct {
		ID  string `json:"id"`
		Why string `json:"why"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	p, err := h.cfg.Memory.Reject(inst, req.ID, req.Why)
	if err != nil {
		return nil, err
	}
	return reply(p)
}
