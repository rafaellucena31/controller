package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rafaellucena31/controller/internal/hub"
	"github.com/rafaellucena31/controller/internal/tools"
)

// Handles diz se method é um pedido da interface para o orquestrador.
func Handles(method string) bool { return strings.HasPrefix(method, "orch.") }

// root valida que a pasta pedida é uma das autorizadas nas definições.
func (m *Manager) root(asked string) (string, error) {
	if strings.TrimSpace(asked) == "" {
		return "", errors.New("falta a pasta do projeto")
	}
	real, err := filepath.EvalSymlinks(asked)
	if err != nil {
		return "", fmt.Errorf("pasta %q: %v", asked, err)
	}
	if m.env.Unrestricted {
		if st, err := os.Stat(real); err != nil || !st.IsDir() {
			return "", fmt.Errorf("%s não é uma pasta", asked)
		}
		return real, nil
	}
	for _, r := range m.env.Roots() {
		if r == real || (runtime.GOOS == "windows" && strings.EqualFold(r, real)) {
			return r, nil
		}
	}
	return "", fmt.Errorf("%s não é uma das pastas autorizadas nas definições", asked)
}

// Handle trata um pedido "orch.*" da interface. stream envia pedaços enquanto
// o pedido decorre (só orch.plan.create os usa).
func (m *Manager) Handle(ctx context.Context, method string, params json.RawMessage, stream func(v any)) (any, error) {
	var req struct {
		Root     string          `json:"root"`
		ID       string          `json:"id"`
		Task     string          `json:"task"`
		Config   *Config         `json:"config"`
		Plan     json.RawMessage `json:"plan"`
		Project  string          `json:"project"`
		Session  string          `json:"session"`
		Request  string          `json:"request"`
		Model    string          `json:"model"`
		Effort   string          `json:"effort"`
		Executor string          `json:"executor"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, errors.New("pedido mal formado")
		}
	}
	root, err := m.root(req.Root)
	if err != nil {
		return nil, err
	}

	switch method {
	case "orch.config.get":
		return LoadConfig(root), nil
	case "orch.config.set":
		if req.Config == nil {
			return nil, errors.New("falta a configuração")
		}
		if err := saveConfig(root, *req.Config); err != nil {
			return nil, err
		}
		excludeStateDirOf(ctx, root)
		return LoadConfig(root), nil

	case "orch.plan.list":
		plans, err := listPlans(root)
		if err != nil {
			return nil, err
		}
		for _, p := range plans {
			m.fixStale(p)
		}
		return plans, nil
	case "orch.plan.get":
		p, err := loadPlan(root, req.ID)
		if err != nil {
			return nil, err
		}
		m.fixStale(p)
		return p, nil
	case "orch.plan.log":
		return readLog(root, req.ID)

	case "orch.plan.create":
		return m.create(ctx, root, req.Project, req.Session, req.Request, req.Model, req.Effort, req.Executor, stream)
	case "orch.plan.save":
		return m.edit(root, req.ID, req.Plan)
	case "orch.plan.start":
		return m.start(root, req.ID)
	case "orch.plan.stop":
		m.stop(root, req.ID)
		return loadPlan(root, req.ID)
	case "orch.plan.cancel":
		m.stop(root, req.ID)
		p, err := loadPlan(root, req.ID)
		if err != nil {
			return nil, err
		}
		if p.Estado != PlanDone {
			p.Estado, p.Erro = PlanCancelled, ""
			m.save(p)
		}
		return p, nil
	case "orch.plan.delete":
		return nil, m.remove(ctx, root, req.ID)
	case "orch.plan.diff":
		return m.diff(ctx, root, req.ID, req.Task)
	}
	return nil, fmt.Errorf("método desconhecido: %q", method)
}

// fixStale corrige um plano que ficou "a correr" num agent que já não existe.
func (m *Manager) fixStale(p *Plan) {
	if p.Estado == PlanRunning && !m.isRunning(p.Root, p.ID) {
		p.Estado = PlanPaused
		if p.Erro == "" {
			p.Erro = "Interrompido: a aplicação fechou a meio. Podes retomar."
		}
	}
}

func excludeStateDirOf(ctx context.Context, root string) {
	if top, err := git(ctx, root, "rev-parse", "--show-toplevel"); err == nil {
		excludeStateDir(ctx, filepath.FromSlash(top), "")
	}
}

func readLog(root, id string) ([]string, error) {
	if !planIDRe.MatchString(id) {
		return nil, errors.New("id de plano inválido")
	}
	b, err := os.ReadFile(logPath(root, id))
	if err != nil {
		return []string{}, nil
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > 600 {
		lines = lines[len(lines)-600:]
	}
	return lines, nil
}

const planFormat = `{
  "titulo": "short title in Portuguese",
  "resumo": "two or three sentences in Portuguese on the approach",
  "tarefas": [
    {
      "id": "short-kebab-id",
      "descricao": "what to do, precise enough for an implementer who has not seen this conversation (English or Portuguese)",
      "ficheiros": ["relative/path/expected/to/change"],
      "criterios_de_aceitacao": ["a verifiable statement"],
      "checks": ["name of a predefined check to run after the task"],
      "depende_de": ["id of a task that must be done first"]
    }
  ]
}`

func planPrompt(root, request string, cfg Config, resumed bool) string {
	var b strings.Builder
	if resumed {
		b.WriteString("Turn what we discussed into an execution plan.")
	} else {
		b.WriteString("Write an execution plan for the request below.")
	}
	b.WriteString(" The code is on the remote machine in the folder " + root + "; inspect it with the read-only mcp__remote__ tools before planning, so the tasks name real files and follow the existing structure.\n\n")
	if strings.TrimSpace(request) != "" {
		b.WriteString("Request:\n" + strings.TrimSpace(request) + "\n\n")
	}
	b.WriteString("How the plan is used: after the user approves it, each task is implemented by a separate implementer (an AI coding agent) on its own git branch, the task's checks are run, and a reviewer compares the diff with the acceptance criteria. " +
		"So each task must be self-contained, small enough to review, and its acceptance criteria must be verifiable from the diff and the checks. Order tasks so each builds on the previous ones. Use as few tasks as the work needs (often 1 to 5).\n\n")
	if len(cfg.Checks) > 0 {
		b.WriteString("Predefined checks you may reference by name in \"checks\" (use only these names):\n")
		for name, command := range cfg.Checks {
			fmt.Fprintf(&b, "- %s: `%s`\n", name, command)
		}
	} else {
		b.WriteString("This project has no predefined checks: leave \"checks\" empty.\n")
	}
	b.WriteString("\nAnswer with ONLY a JSON object in this format, no other text:\n" + planFormat)
	return b.String()
}

// create pede um plano ao Claude e guarda-o como rascunho.
func (m *Manager) create(ctx context.Context, root, project, session, request, model, effort, executor string, stream func(any)) (*Plan, error) {
	if project == "" {
		return nil, errors.New("falta o projeto")
	}
	if !validExecutor(executor) {
		return nil, fmt.Errorf("executor inválido: %q", executor)
	}
	if session == "" && strings.TrimSpace(request) == "" {
		return nil, errors.New("descreve o que queres fazer")
	}
	cfg := LoadConfig(root)
	set := &tools.Set{Roots: []string{root}, Checks: cfg.Checks, ReadAnywhere: m.env.Unrestricted}
	ask := func(session, prompt string) (hub.TurnResult, error) {
		scope, release := m.env.Grant(set)
		defer release()
		req := hub.ChatRequest{Project: project, Session: session, Prompt: prompt, Model: model, Effort: effort, Scope: scope, Memory: hub.MemoryRead}
		res, err := m.env.Chat(ctx, req, func(ev []byte) {
			if stream != nil && json.Valid(ev) {
				stream(json.RawMessage(ev))
			}
		})
		if err == nil && res.IsError {
			err = fmt.Errorf("o COMPILOT terminou com erro: %s", clip(res.Text, 300))
		}
		return res, err
	}

	res, err := ask(session, planPrompt(root, request, cfg, session != ""))
	if err != nil {
		return nil, err
	}
	p, perr := parsePlan(res.Text)
	if perr == nil {
		perr = p.Validate(cfg.Checks)
	}
	if perr != nil {
		res, err = ask(res.SessionID, "Your plan could not be used: "+perr.Error()+". Answer again with ONLY the corrected JSON object in the requested format.")
		if err != nil {
			return nil, err
		}
		if p, perr = parsePlan(res.Text); perr == nil {
			perr = p.Validate(cfg.Checks)
		}
		if perr != nil {
			return nil, fmt.Errorf("o COMPILOT não devolveu um plano utilizável: %v", perr)
		}
	}
	now := time.Now()
	p.ID = newPlanID(p.Titulo, now)
	for i := 2; ; i++ {
		if _, err := os.Stat(planPath(root, p.ID)); err != nil {
			break
		}
		p.ID = fmt.Sprintf("%s-%d", newPlanID(p.Titulo, now), i)
	}
	p.Root, p.Project, p.Sessao, p.Pedido = root, project, res.SessionID, strings.TrimSpace(request)
	p.Model, p.Effort, p.Executor = model, effort, executor
	p.Estado, p.Criado = PlanDraft, now
	excludeStateDirOf(ctx, root)
	m.save(p)
	m.logf(p, "Plano criado pelo COMPILOT: %s (%d tarefa(s)). À espera de aprovação.", p.Titulo, len(p.Tarefas))
	return p, nil
}

// edit aplica as alterações do utilizador a um plano ainda não começado.
func (m *Manager) edit(root, id string, raw json.RawMessage) (*Plan, error) {
	if m.isRunning(root, id) {
		return nil, errors.New("o plano está a correr: pára-o antes de o alterar")
	}
	p, err := loadPlan(root, id)
	if err != nil {
		return nil, err
	}
	var in struct {
		Titulo   *string `json:"titulo"`
		Resumo   *string `json:"resumo"`
		Executor *string `json:"executor"`
		Tarefas  []Task  `json:"tarefas"`
		// Executores muda o executor de tarefas ainda por concluir: {"id": "copilot"}.
		Executores map[string]string `json:"executores"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("plano mal formado: %v", err)
	}
	if in.Titulo != nil || in.Resumo != nil || in.Tarefas != nil {
		if p.Estado != PlanDraft {
			return nil, errors.New("só um plano em rascunho pode mudar de tarefas; o executor pode mudar sempre")
		}
		if in.Titulo != nil {
			p.Titulo = strings.TrimSpace(*in.Titulo)
		}
		if in.Resumo != nil {
			p.Resumo = strings.TrimSpace(*in.Resumo)
		}
		if in.Tarefas != nil {
			p.Tarefas = nil
			for _, t := range in.Tarefas {
				// Só a definição vem de fora; o estado começa do zero.
				p.Tarefas = append(p.Tarefas, Task{ID: t.ID, Descricao: strings.TrimSpace(t.Descricao), Ficheiros: t.Ficheiros,
					Criterios: t.Criterios, Checks: t.Checks, DependeDe: t.DependeDe, Executor: t.Executor, Estado: TaskPending})
			}
		}
	}
	if in.Executor != nil {
		p.Executor = *in.Executor
	}
	for i := range p.Tarefas {
		if e, ok := in.Executores[p.Tarefas[i].ID]; ok && p.Tarefas[i].Estado != TaskDone {
			p.Tarefas[i].Executor = e
		}
	}
	if err := p.Validate(LoadConfig(root).Checks); err != nil {
		return nil, err
	}
	m.save(p)
	return p, nil
}

// remove apaga o plano e a sua worktree. Os ramos ficam: são do utilizador.
func (m *Manager) remove(ctx context.Context, root, id string) error {
	if m.isRunning(root, id) {
		return errors.New("o plano está a correr: pára-o antes de o eliminar")
	}
	p, err := loadPlan(root, id)
	if err != nil {
		return err
	}
	if p.Worktree != "" && within(m.worktreeBase(), p.Worktree) {
		if _, err := os.Stat(p.Worktree); err == nil {
			if _, err := git(ctx, root, "worktree", "remove", "--force", p.Worktree); err != nil {
				return fmt.Errorf("não consegui remover a worktree: %v", err)
			}
		}
	}
	os.Remove(logPath(root, id))
	return os.Remove(planPath(root, id))
}

func within(base, p string) bool {
	rel, err := filepath.Rel(base, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
}

// Diff é o resultado de orch.plan.diff.
type Diff struct {
	Task   string `json:"task"`
	Branch string `json:"branch"`
	Text   string `json:"text"`
}

// diff devolve as alterações de uma tarefa (ou do plano todo, sem tarefa).
func (m *Manager) diff(ctx context.Context, root, id, task string) (*Diff, error) {
	p, err := loadPlan(root, id)
	if err != nil {
		return nil, err
	}
	if p.BaseCommit == "" {
		return nil, errors.New("o plano ainda não começou: não há alterações")
	}
	d := &Diff{Task: task}
	var args []string
	dir := root
	if task == "" {
		tip := ""
		for _, i := range mustOrder(p) {
			if c := p.Tarefas[i].Commit; c != "" {
				tip, d.Branch = c, p.Tarefas[i].Branch
			}
		}
		if tip == "" {
			return nil, errors.New("ainda nenhuma tarefa foi aprovada")
		}
		args = []string{"diff", p.BaseCommit, tip}
	} else {
		var t *Task
		for i := range p.Tarefas {
			if p.Tarefas[i].ID == task {
				t = &p.Tarefas[i]
			}
		}
		switch {
		case t == nil:
			return nil, errors.New("tarefa desconhecida")
		case t.Base == "":
			return nil, errors.New("esta tarefa ainda não começou")
		case t.Commit != "":
			args = []string{"diff", t.Base, t.Commit}
		default:
			// A meio: o que está na worktree (o que já foi posto no índice).
			if _, err := os.Stat(p.Worktree); err != nil {
				return nil, errors.New("a worktree do plano já não existe")
			}
			dir = p.Worktree
			args = []string{"diff", "--cached", t.Base}
		}
		d.Branch = t.Branch
	}
	out, err := git(ctx, dir, args...)
	if err != nil {
		return nil, err
	}
	d.Text = clip(out, 400000)
	return d, nil
}
