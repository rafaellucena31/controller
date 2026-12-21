package hub

// A área «Concluídas» da app móvel: os pedidos que acabaram há pouco, com o
// princípio da resposta, para quem trabalha em duas empresas ao mesmo tempo
// saber o que acabou na outra sem trocar de ligação.
//
//	endRun / resultado do processo vivo ─► h.done.add ─► h.machines.bump ─► turn.watch volta a enviar a lista
//
// No controlo remoto conta o resultado que o processo dá, e não o fim do
// chat.send: quem fez o pedido pode já se ter ido (a app trocou de empresa).
//
// O hub guarda-os só em memória: no máximo doneMax, durante doneKeep, e só o
// último de cada conversa. O título, o projeto e a máquina vêm do índice na
// hora de enviar (uma conversa apagada sai da lista).
//
// Os de outra instância só vão para uma app móvel que também se apresentou
// nessa instância (o mesmo aparelho, nas duas empresas): o título e o
// princípio da resposta de uma empresa não chegam ao computador da outra.
// Pela mesma regra, chat.send com "instance" responde a uma conversa da outra
// instância sem trocar de ligação (chatSend).

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	doneKeep     = 24 * time.Hour
	doneMax      = 200
	doneSummary  = 280 // caracteres do princípio da resposta
	doneQuestion = 200 // e da pergunta com que ela acaba
)

// FinishedTurn é um pedido que acabou, como turn.watch o envia.
type FinishedTurn struct {
	Instance string `json:"instance"`
	Project  string `json:"project"`
	Session  string `json:"session"`
	// Turn distingue este pedido do seguinte na mesma conversa.
	Turn    string `json:"turn"`
	Machine string `json:"machine,omitempty"` // a máquina da conversa
	Title   string `json:"title,omitempty"`
	// ProjectName: a app só conhece os projetos da instância em que está.
	ProjectName string    `json:"project_name,omitempty"`
	Engine      string    `json:"engine,omitempty"`
	Ended       time.Time `json:"ended"`
	Error       bool      `json:"error,omitempty"`
	// Summary é o princípio da resposta, sem a marcação; Question, a pergunta
	// com que ela acaba (se acabar numa e não couber já no princípio).
	Summary  string `json:"summary,omitempty"`
	Question string `json:"question,omitempty"`
}

// doneLog guarda os pedidos acabados, do mais antigo para o mais recente.
type doneLog struct {
	mu   sync.Mutex
	list []FinishedTurn
}

func (d *doneLog) add(e FinishedTurn) {
	d.mu.Lock()
	defer d.mu.Unlock()
	keep := make([]FinishedTurn, 0, len(d.list)+1)
	for _, x := range d.list {
		if (x.Session == e.Session && x.Instance == e.Instance) || e.Ended.Sub(x.Ended) > doneKeep {
			continue
		}
		keep = append(keep, x)
	}
	keep = append(keep, e)
	if len(keep) > doneMax {
		keep = keep[len(keep)-doneMax:]
	}
	d.list = keep
}

// recent devolve os que ainda contam, do mais recente para o mais antigo.
func (d *doneLog) recent(now time.Time) []FinishedTurn {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []FinishedTurn
	for i := len(d.list) - 1; i >= 0; i-- {
		if now.Sub(d.list[i].Ended) <= doneKeep {
			out = append(out, d.list[i])
		}
	}
	return out
}

// noteDone guarda um pedido que acabou. text é a resposta (ou o erro).
func (h *Hub) noteDone(inst, project, session, turn, home string, text string, failed bool) {
	if inst == "" || session == "" {
		return
	}
	e := FinishedTurn{Instance: inst, Project: project, Session: session, Turn: turn, Machine: home, Ended: time.Now().UTC(), Error: failed}
	e.Summary, e.Question = summarize(text)
	h.done.add(e)
}

// noteRunDone guarda o fim de um pedido de chat.send (endRun). Um pedido
// cancelado não conta: quem o parou já sabe.
func (h *Hub) noteRunDone(r *turnRun, res []byte, err error) {
	if r.cancelled.Load() {
		return
	}
	var out struct {
		SessionID string `json:"session_id"`
		Text      string `json:"text"`
		IsError   bool   `json:"is_error"`
	}
	json.Unmarshal(res, &out)
	session, text := r.session, out.Text
	if out.SessionID != "" {
		session = out.SessionID
	}
	if err != nil {
		text = err.Error()
	}
	h.noteDone(r.instance, r.project, session, r.id, r.home, text, err != nil || out.IsError)
}

// sameDevice: a ligação é uma app móvel que também se apresentou na
// instância inst (o mesmo aparelho, com o mesmo id, nas duas).
func (h *Hub) sameDevice(pr *peer, inst string) bool {
	self, kind := pr.Machine()
	if kind != KindMobile || self == "" || inst == "" {
		return false
	}
	m, ok := h.cfg.Store.Machine(self, inst)
	return ok && m.Kind == KindMobile
}

// doneListing é o que turn.watch envia a uma ligação: os pedidos acabados da
// instância dela e, a uma app móvel, os das outras instâncias em que ela está.
func (h *Hub) doneListing(pr *peer) []FinishedTurn {
	inst := pr.Instance()
	out := []FinishedTurn{}
	other := map[string]bool{}
	for _, e := range h.done.recent(time.Now()) {
		if e.Instance != inst {
			ok, seen := other[e.Instance]
			if !seen {
				ok = h.sameDevice(pr, e.Instance)
				other[e.Instance] = ok
			}
			if !ok {
				continue
			}
		}
		s, ok := h.cfg.Store.Session(e.Session)
		if !ok {
			continue // apagada, ou um pedido que falhou antes de a conversa existir
		}
		e.Project, e.Title, e.Engine = s.Project, s.Title, s.Engine
		if p, ok := h.cfg.Store.Project(s.Project, e.Instance); ok {
			e.ProjectName = p.Name
		}
		if s.Machine != "" {
			e.Machine = s.Machine
		}
		out = append(out, e)
	}
	return out
}

// turnWatch envia os pedidos acabados agora e de cada vez que a lista muda.
func (h *Hub) turnWatch(ctx context.Context, pr *peer, stream func([]byte) error) ([]byte, error) {
	var last string
	for {
		ch := h.machines.wait()
		b, _ := json.Marshal(h.doneListing(pr))
		if string(b) != last {
			last = string(b)
			if err := stream(b); err != nil {
				return nil, err
			}
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

var (
	mdLink    = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	mdLead    = regexp.MustCompile(`^(#{1,6}\s+|>\s*|[-*+]\s+(\[[ xX]\]\s+)?)`)
	mdRule    = regexp.MustCompile(`^([-*_]\s*){3,}$|^\|?[\s:|-]+\|[\s:|-]*$`)
	mdMarks   = strings.NewReplacer("**", "", "__", "", "`", "", "|", " ")
	sentences = regexp.MustCompile(`[.!:;]\s+`)
)

// summarize tira da resposta o que cabe num cartão: o princípio, em texto
// corrido (sem a marcação do markdown nem os blocos de código) e, se a
// resposta acabar numa pergunta que não caiba já no princípio, essa pergunta.
func summarize(text string) (summary, question string) {
	var lines []string
	fence := false
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "```") || strings.HasPrefix(l, "~~~") {
			fence = !fence
			continue
		}
		if fence || l == "" || mdRule.MatchString(l) {
			continue
		}
		l = mdLead.ReplaceAllString(l, "")
		l = mdLink.ReplaceAllString(l, "$1")
		l = strings.Join(strings.Fields(mdMarks.Replace(l)), " ")
		if l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return "", ""
	}
	all := strings.Join(lines, " ")
	summary = clipWords(all, doneSummary)
	last := lines[len(lines)-1]
	if !strings.HasSuffix(last, "?") || summary == all {
		return summary, ""
	}
	// A pergunta é a última frase da última linha.
	q := last
	if idx := sentences.FindAllStringIndex(last, -1); len(idx) > 0 {
		q = last[idx[len(idx)-1][1]:]
	}
	if r := []rune(q); len(r) > doneQuestion {
		q = "…" + strings.TrimSpace(string(r[len(r)-doneQuestion:]))
	}
	if strings.Contains(summary, strings.TrimSuffix(q, "?")) {
		return summary, ""
	}
	return summary, q
}

// clipWords corta s em n caracteres, de preferência num espaço, com reticências.
func clipWords(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)[:n]
	cut := string(r)
	if i := strings.LastIndex(cut, " "); i > 0 && utf8.RuneCountInString(cut[i:]) <= 24 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.") + "…"
}
