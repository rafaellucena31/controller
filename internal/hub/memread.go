package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"app/internal/memory"
)

// O leitor da memória automática: um turno curto do Claude lê um bocado de
// uma conversa (com o resumo do que veio antes e o índice das notas) e
// devolve um resumo novo e as notas candidatas. O que fazer com cada
// candidata é do hub, não do modelo (applyExtraction).

// AuthorExtract é o autor das notas e propostas da memória automática.
const AuthorExtract = "extract"

const (
	extractModel    = "sonnet"
	extractTimeout  = 10 * time.Minute
	extractSummary  = 2 << 10 // tamanho máximo do resumo de uma conversa
	extractMaxCands = 10      // candidatas por bocado (as outras são ignoradas)
	extractQuote    = 500     // tamanho máximo da citação
)

// extraction é a resposta do leitor.
type extraction struct {
	Summary    string                `json:"summary"`
	Candidates []candidate           `json:"candidates"`
	mark       *memory.ConnectorMark // só o hub a preenche, depois de revalidar
}

// candidate é uma nota que o leitor acha que devia existir.
type candidate struct {
	Scope       string `json:"scope"`  // project ou company
	Action      string `json:"action"` // create ou update
	Name        string `json:"name"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Body        string `json:"body"`
	Base        string `json:"base"` // a versão lida (update)
	Quote       string `json:"quote"`
	Confidence  string `json:"confidence"` // high, medium, low
	Reason      string `json:"reason"`
}

func (c candidate) note() memory.Note {
	return memory.Note{Name: c.Name, Description: c.Description, Type: c.Type, Body: c.Body}
}

// readChunk é o leitor verdadeiro (extractor.run): corre o Claude sobre o
// bocado, grava o resultado e só então avança o cursor.
func (h *Hub) readChunk(ctx context.Context, job extractJob) error {
	c, err := h.cfg.Memory.ExtractConfig(job.Inst)
	if err != nil {
		return err
	}
	ask, err := h.askFor(c, job.Session.Engine, job.Past)
	if err != nil {
		return err
	}
	ask.Project, ask.Session, ask.Timeout = job.Project, job.Session.ID, extractTimeout
	// A memória vista é a da conversa lida (projeto, ligados, empresa), só de
	// leitura: o modelo pode ler o corpo de uma nota antes de propor alterá-la.
	mem := h.newMemSession(job.Project, job.Session.ID, ask.Engine, roleRead, nil)
	if mem == nil {
		return errNoMemory
	}
	ask.Prompt = extractPrompt(job, mem.snapshot())
	before := h.cfg.Memory.ConnectorMark(job.Inst, job.Session.ID)
	text, err := h.askModel(ctx, ask)
	if err != nil {
		return err
	}
	ex, err := parseExtraction(text)
	if err != nil {
		return fmt.Errorf("%s: %w", ask.Engine, err)
	}
	// O modelo corre sem o lock. Até ele responder, a conversa pode ter
	// mudado de projeto ou desaparecido. Candidatas e cursor são inseparáveis.
	return h.withConnectorMark(job.Inst, job.Session.ID, func(mark memory.ConnectorMark) error {
		if !h.sameProject(job.Inst, job.Session.ID, job.Project.ID) ||
			mark.Unknown != before.Unknown || !slices.Equal(mark.Sources, before.Sources) {
			return errExtractionChanged
		}
		ex.mark = &mark
		return h.saveExtraction(job, ex, ask.Engine)
	})
}

var errExtractionChanged = errors.New("a conversa foi apagada ou mudou de projeto ou de fontes durante a leitura")

func (h *Hub) sameProject(inst, session, project string) bool {
	_, p, ok := h.cfg.Store.SessionIn(session, inst)
	return ok && p.ID == project
}

func (h *Hub) saveExtraction(job extractJob, ex extraction, engine string) error {
	if err := h.applyExtraction(job, ex); err != nil {
		return err
	}
	st := job.State
	st.Session, st.Project, st.Engine = job.Session.ID, job.Project.ID, engine
	if job.Past {
		// O passado tem cursor e resumo próprios; o da extração automática
		// (e as falhas dela) fica como está.
		st.Past = cursorAt(job.Msgs, job.To)
		if ex.Summary != "" {
			st.PastSummary = ex.Summary
		}
		return h.cfg.Memory.PutSessionState(job.Inst, st)
	}
	if ex.Summary != "" {
		st.Summary = ex.Summary
	}
	st.Cursor = cursorAt(job.Msgs, job.To)
	st.LastRun = h.extract.now()
	st.Failures, st.NextTry, st.LastError = 0, time.Time{}, ""
	return h.cfg.Memory.PutSessionState(job.Inst, st)
}

// extractPrompt é o pedido ao leitor (o mesmo para o Claude e o Codex).
func extractPrompt(job extractJob, index string) string {
	var b strings.Builder
	b.WriteString("You read a conversation between the user and an AI assistant in COMPILOT, after it ended, and keep the COMPILOT memory up to date: notes that later conversations of this project read when they start. ")
	b.WriteString("The assistant of the conversation could save notes while it ran, but it often forgets. Your job is to find what it should have saved and did not.\n\n")
	fmt.Fprintf(&b, "Project: «%s». Conversation: «%s».\n", job.Project.Name, job.Session.Title)
	// As datas relativas («ontem», «na sexta») só se convertem sabendo o dia
	// de cada mensagem; nos registos antigos, sem hora, vale a da conversa.
	fmt.Fprintf(&b, "Today is %s. The conversation was last active on %s.\n\n", extractDay(time.Now()), extractDay(job.Session.Updated))
	b.WriteString(index)
	b.WriteString("\n<summary-so-far>\n")
	if sum := job.prior(); sum != "" {
		b.WriteString(sum)
	} else if job.From > 0 {
		b.WriteString("(no summary of the earlier messages)")
	} else {
		b.WriteString("(this is the start of the conversation)")
	}
	b.WriteString("\n</summary-so-far>\n\n")
	fmt.Fprintf(&b, "<messages from=\"%d\" to=\"%d\" total=\"%d\">\n", job.From+1, job.To, len(job.Msgs))
	for i := job.From; i < job.To; i++ {
		m := job.Msgs[i]
		text := m.Text
		if len(text) > extractChunk {
			text = clip(text, extractChunk/2) + "\n[… message cut …]"
		}
		when := ""
		if !m.Time.IsZero() {
			when = fmt.Sprintf(" date=\"%s\"", extractDay(m.Time))
		}
		fmt.Fprintf(&b, "<message n=\"%d\" role=\"%s\"%s>\n%s\n</message>\n", i+1, m.Role, when, text)
	}
	b.WriteString("</messages>\n\n")
	b.WriteString(`What to keep: durable facts that are not obvious and will help a future conversation — decisions and their reasons, the user's preferences and corrections about how to work, where things are (paths, machines, services, documents), problems and how they were solved, conventions of the project.
What not to keep: anything already in a note (then propose an update instead: read the note with memory_read, keep what is still true, and give its version as base), the state of a task that is over, what can be read in the code or in git, small talk, guesses that were not confirmed.
Never write passwords, tokens, keys or other secrets in a note: only where they are kept (for example the name of an environment variable).
Scope: "project" by default; "company" only for a fact that holds for every project of this company (a machine, a service, a rule of the company).
Each candidate needs a quote: a sentence copied exactly, character by character, from one of the messages above (not from the summary), at most 300 characters, that shows the fact.
Confidence: "high" only when the user said or confirmed the fact and it will stay true; "medium" when it is likely but not confirmed; "low" otherwise.
Write the notes in the language of the conversation (Portuguese means European Portuguese). The name is kebab-case (lowercase letters, digits, hyphens, at most 64). The description is one line of at most 150 characters, used to decide when the note is relevant. Type is one of user, feedback, project, reference. For feedback and project notes, follow the fact with a "**Porquê:**" line and a "**Como aplicar:**" line.
The "**Porquê:**" line gives only a reason that was said in the conversation by the user, or stated by the assistant and accepted by the user. Never infer one, and never use the assistant's general explanations of a topic as the reason for a decision: with no reason given, leave the "**Porquê:**" line out.
Turn every relative date into an absolute one (YYYY-MM-DD), counted from the date of the message that says it (or the day the conversation was last active, when a message has no date): "fechado ontem" in a message of 2026-12-17 becomes "decidido em 2026-12-16". Keep the date of a decision in the note.
Most stretches of a conversation have nothing worth keeping: an empty list is a good answer. At most 5 candidates.
Use only the tools of the MCP server "memory" (memory_list, memory_read, search, sessions_list, session_read; read-only), and only when you need them.

Reply with ONLY one JSON object and no other text:
{"summary": "summary of the whole conversation so far (the summary above plus these messages), at most 1500 characters, in the language of the conversation: what was asked, what was decided (with absolute dates), what is still open; leave out how the user wanted the answer formatted and other details of the exchange itself",
 "candidates": [{"scope": "project" | "company", "action": "create" | "update", "name": "...", "description": "...", "type": "...", "body": "...", "base": "version read (update only)", "quote": "...", "confidence": "high" | "medium" | "low", "reason": "one sentence in European Portuguese: why this is worth keeping"}]}
`)
	return b.String()
}

// extractDay é o dia de t na hora local do hub, como o leitor o vê.
func extractDay(t time.Time) string {
	if t.IsZero() {
		return "an unknown day"
	}
	return t.Local().Format("2006-01-02 (Monday)")
}

// parseExtraction lê o objeto JSON da resposta (tolera texto ou ``` à volta).
// Uma resposta ilegível ou com uma candidata inválida é um erro: o cursor não
// avança e o bocado é lido de novo mais tarde.
func parseExtraction(text string) (extraction, error) {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j < i {
		return extraction{}, fmt.Errorf("o leitor não devolveu JSON: %s", clip(text, 300))
	}
	var ex extraction
	if err := json.Unmarshal([]byte(text[i:j+1]), &ex); err != nil {
		return extraction{}, fmt.Errorf("resposta ilegível do leitor: %v", err)
	}
	ex.Summary = clipBytes(strings.TrimSpace(ex.Summary), extractSummary)
	if len(ex.Candidates) > extractMaxCands {
		ex.Candidates = ex.Candidates[:extractMaxCands]
	}
	for k := range ex.Candidates {
		c := &ex.Candidates[k]
		c.Scope = strings.ToLower(strings.TrimSpace(c.Scope))
		switch c.Scope {
		case "", "project", "projeto":
			c.Scope = "project"
		case "company", "empresa":
			c.Scope = "company"
		default:
			return extraction{}, fmt.Errorf("candidata %d: scope desconhecido %q", k+1, c.Scope)
		}
		c.Action = strings.ToLower(strings.TrimSpace(c.Action))
		if c.Action == "" {
			c.Action = memory.ActCreate
		}
		if c.Action != memory.ActCreate && c.Action != memory.ActUpdate {
			return extraction{}, fmt.Errorf("candidata %d: ação desconhecida %q", k+1, c.Action)
		}
		c.Name = strings.TrimSpace(c.Name)
		c.Description = clip(strings.Join(strings.Fields(c.Description), " "), memory.MaxDescription-1)
		c.Type = strings.ToLower(strings.TrimSpace(c.Type))
		c.Body = strings.TrimSpace(c.Body)
		c.Quote = clip(strings.TrimSpace(c.Quote), extractQuote)
		c.Reason = strings.TrimSpace(c.Reason)
		switch c.Confidence = strings.ToLower(strings.TrimSpace(c.Confidence)); c.Confidence {
		case "high", "medium", "low":
		default:
			c.Confidence = "low"
		}
		if err := c.note().Validate(); err != nil {
			return extraction{}, fmt.Errorf("candidata %d (%s): %w", k+1, c.Name, err)
		}
	}
	return ex, nil
}

// clipBytes corta s a n bytes sem partir um carácter.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// applyExtraction guarda as candidatas sob o lock da conversa de readChunk.
// Quem decide é o hub, não o modelo:
// só uma nota nova do projeto, com confiança alta e citação confirmada na
// conversa, é gravada logo (no máximo extractMaxAuto por bocado); tudo o
// resto é proposto, com aprovação automática opcional. Uma candidata igual a
// uma nota ou proposta pendente é ignorada: ler de novo o mesmo bocado (depois de
// uma falha) não duplica nada.
func (h *Hub) applyExtraction(job extractJob, ex extraction) error {
	pending, err := h.cfg.Memory.Proposals(job.Inst, memory.Pending)
	if err != nil {
		return err
	}
	auto := 0
	guest := h.hadGuest(job.Inst, job.Session)
	mark := ex.mark
	if mark == nil {
		current := h.cfg.Memory.ConnectorMark(job.Inst, job.Session.ID)
		mark = &current
	}
	sources := mark.SourceText()
	for _, c := range ex.Candidates {
		p, cur, err := h.proposalFor(job, c)
		if err != nil {
			return err
		}
		p.Origin.Sources = sources
		flagConversation(&p, guest)
		if cur != nil && sameNote(*cur, p.Note) {
			continue // a memória já diz isto
		}
		if slices.ContainsFunc(pending, func(q memory.Proposal) bool {
			return sameProposal(q, p)
		}) {
			continue // já está à espera de revisão
		}
		quoted := quoteIn(job, c.Quote)
		if !quoted {
			p.Flags = append(p.Flags, memory.FlagNoQuote)
		}
		// Se o nome estava ocupado ou a nota desapareceu, proposalFor
		// adaptou a ação para revisão. Só o dono pode confirmar essa troca.
		// A base preenchida pelo hub também só vale para revisão manual.
		manual := (c.Action != "" && p.Action != c.Action) || (p.Action == memory.ActUpdate && c.Base == "")
		if !manual && auto < extractMaxAuto && quoted && autoSave(job, c, p) {
			n, err := h.cfg.Memory.Create(job.Inst, p.Scope, p.Note, p.Origin)
			if err != nil {
				return fmt.Errorf("gravar %s: %w", p.Note.Name, err)
			}
			auto++
			h.cfg.Log.Printf("memória automática: nota %s gravada no projeto %s (conversa %s)", n.Name, job.Project.Name, job.Session.ID)
			continue
		}
		var q memory.Proposal
		if h.cfg.MemoryExtract && !manual {
			q, err = h.cfg.Memory.ProposeWithApproval(job.Inst, p)
		} else {
			q, err = h.cfg.Memory.Propose(job.Inst, p)
		}
		if err != nil {
			return fmt.Errorf("propor %s: %w", c.Name, err)
		}
		if q.Status == memory.Pending {
			pending = append(pending, q)
		}
	}
	return nil
}

// extractMaxAuto é quantas notas um bocado pode gravar sem revisão.
const extractMaxAuto = 3

// autoSave diz se a candidata (com a citação já confirmada) pode ser gravada
// sem revisão.
func autoSave(job extractJob, c candidate, p memory.Proposal) bool {
	return !job.Reread && !job.Past &&
		!p.Scope.IsCompany() && p.Action == memory.ActCreate &&
		c.Confidence == "high" && len(p.Flags) == 0 && p.Note.Validate() == nil
}

func sameProposal(a, b memory.Proposal) bool {
	return a.Scope == b.Scope && a.Action == b.Action && a.Origin.Sources == b.Origin.Sources &&
		(a.Action == memory.ActCreate || a.Base == b.Base) && sameNote(a.Note, b.Note)
}

// sameNote compara o conteúdo de duas notas (sem a versão).
func sameNote(a, b memory.Note) bool {
	return a.Name == b.Name && a.Description == b.Description && a.Type == b.Type &&
		strings.TrimSpace(a.Body) == strings.TrimSpace(b.Body)
}

// quoteIn diz se a citação está, tal e qual (com os espaços normalizados),
// numa das mensagens do bocado. Uma citação curta demais não prova nada.
func quoteIn(job extractJob, quote string) bool {
	q := strings.Join(strings.Fields(quote), " ")
	if utf8.RuneCountInString(q) < 12 {
		return false
	}
	for _, m := range job.Msgs[job.From:job.To] {
		if strings.Contains(strings.Join(strings.Fields(m.Text), " "), q) {
			return true
		}
	}
	return false
}

// proposalFor transforma uma candidata numa proposta coerente com a memória
// de agora: criar um nome ocupado passa a alterar essa nota, e alterar uma
// nota que não existe passa a criá-la. Devolve também a nota atual, se houver.
func (h *Hub) proposalFor(job extractJob, c candidate) (memory.Proposal, *memory.Note, error) {
	sc := memory.ProjectScope(job.Project.ID)
	if c.Scope == "company" {
		sc = memory.Company()
	}
	why := c.Reason
	if c.Quote != "" {
		why = strings.TrimSpace(why + " — «" + c.Quote + "»")
	}
	p := memory.Proposal{
		Scope:      sc,
		Action:     c.Action,
		Note:       c.note(),
		Base:       c.Base,
		Origin:     memory.Origin{Session: job.Session.ID, Author: AuthorExtract, Why: why},
		Reason:     c.Reason,
		Quote:      c.Quote,
		Confidence: c.Confidence,
	}
	var curp *memory.Note
	cur, err := h.cfg.Memory.Read(job.Inst, sc, c.Name)
	switch {
	case errors.Is(err, memory.ErrNotFound):
		p.Action, p.Base = memory.ActCreate, ""
	case err != nil:
		return p, nil, err
	default:
		curp = &cur
		p.Action = memory.ActUpdate
		if p.Base == "" {
			p.Base = cur.Version
		}
	}
	if memory.LooksSecret(c.Description + "\n" + c.Body) {
		p.Flags = append(p.Flags, memory.FlagSecret)
	}
	if job.Reread {
		p.Flags = append(p.Flags, memory.FlagReread)
	}
	if job.Past {
		p.Flags = append(p.Flags, memory.FlagPast)
	}
	return p, curp, nil
}
