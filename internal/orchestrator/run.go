package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rafaellucena31/controller/internal/hub"
	"github.com/rafaellucena31/controller/internal/tools"
)

// Env é o que o orquestrador precisa de quem o aloja (o agent).
type Env struct {
	// Chat envia um pedido ao Claude pelo hub. Falha se não houver ligação.
	Chat func(ctx context.Context, req hub.ChatRequest, onEvent func([]byte)) (hub.TurnResult, error)
	// Grant emite um bilhete que dá ao Claude as ferramentas de set durante um pedido.
	Grant func(set *tools.Set) (scope string, release func())
	// Emit envia um evento à interface.
	Emit func(event string, v any)
	// Roots são as pastas autorizadas nas definições; só nelas há planos.
	Roots func() []string
	// Unrestricted: qualquer pasta pode ter planos, e o Claude pode ler fora
	// da pasta de trabalho (a escrita dos planos fica sempre na worktree).
	Unrestricted bool
	// DefaultExecutor é o executor das definições ("claude" se vazio).
	DefaultExecutor string
	// CopilotCmd é o comando do Copilot CLI e os seus argumentos fixos; o
	// pedido é acrescentado com -p. Vazio = "copilot --allow-all-tools".
	CopilotCmd []string
	// WorktreeDir é onde ficam as worktrees dos planos; vazio = cache do utilizador.
	WorktreeDir string
	Logf        func(format string, a ...any)
}

// Manager guarda os planos em execução.
type Manager struct {
	env Env

	mu      sync.Mutex
	running map[string]*run // chave: raiz + "|" + id
	logMu   sync.Mutex
}

type run struct {
	plan   *Plan
	cfg    Config
	cancel context.CancelFunc
	done   chan struct{}
	work   string // pasta do projeto dentro da worktree
	top    string // raiz do repositório git
}

// New cria um gestor de planos.
func New(env Env) *Manager {
	if env.Logf == nil {
		env.Logf = func(string, ...any) {}
	}
	if env.Emit == nil {
		env.Emit = func(string, any) {}
	}
	return &Manager{env: env, running: map[string]*run{}}
}

func key(root, id string) string { return strings.ToLower(root) + "|" + id }

// StopAll pára todos os planos em execução (ficam pausados).
func (m *Manager) StopAll() {
	m.mu.Lock()
	runs := make([]*run, 0, len(m.running))
	for _, r := range m.running {
		runs = append(runs, r)
	}
	m.mu.Unlock()
	for _, r := range runs {
		r.cancel()
	}
	for _, r := range runs {
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
		}
	}
}

func (m *Manager) isRunning(root, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running[key(root, id)] != nil
}

// LogEvent é uma linha do registo de um plano.
type LogEvent struct {
	Root string `json:"root"`
	ID   string `json:"id"`
	Line string `json:"line"`
}

// logf acrescenta uma linha ao registo do plano e mostra-a na interface.
func (m *Manager) logf(p *Plan, format string, a ...any) {
	text := strings.TrimRight(fmt.Sprintf(format, a...), "\r\n")
	if text == "" {
		return
	}
	stamp := time.Now().Format("15:04:05")
	m.logMu.Lock()
	f, err := os.OpenFile(logPath(p.Root, p.ID), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	m.logMu.Unlock()
	for _, line := range strings.Split(text, "\n") {
		line = stamp + "  " + strings.TrimRight(line, "\r")
		if err == nil {
			fmt.Fprintln(f, line)
		}
		m.env.Emit("plan.log", LogEvent{Root: p.Root, ID: p.ID, Line: line})
	}
	if err == nil {
		f.Close()
	}
}

// save grava o plano e avisa a interface.
func (m *Manager) save(p *Plan) {
	p.Atualizado = time.Now()
	if err := savePlan(p); err != nil {
		m.env.Logf("gravar plano %s: %v", p.ID, err)
	}
	cp := *p
	cp.Tarefas = append([]Task(nil), p.Tarefas...)
	m.env.Emit("plan.update", &cp)
}

// start lança a execução de um plano (aprovação ou retoma).
func (m *Manager) start(root, id string) (*Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running[key(root, id)] != nil {
		return nil, errors.New("este plano já está a correr")
	}
	p, err := loadPlan(root, id)
	if err != nil {
		return nil, err
	}
	switch p.Estado {
	case PlanDone:
		return nil, errors.New("este plano já está concluído")
	case PlanCancelled:
		return nil, errors.New("este plano foi cancelado")
	}
	cfg := LoadConfig(root)
	if err := p.Validate(cfg.Checks); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &run{plan: p, cfg: cfg, cancel: cancel, done: make(chan struct{})}
	m.running[key(root, id)] = r
	p.Estado, p.Erro = PlanRunning, ""
	m.save(p)
	go func() {
		defer close(r.done)
		defer cancel()
		err := m.execute(ctx, r)
		m.mu.Lock()
		delete(m.running, key(root, id))
		m.mu.Unlock()
		switch {
		case err == nil:
			p.Estado = PlanDone
			m.logf(p, "Plano concluído. O trabalho está no ramo %s; a fusão é contigo.", lastBranch(p))
		case ctx.Err() != nil:
			p.Estado, p.Erro = PlanPaused, "Parado a pedido."
			m.logf(p, "Plano parado.")
		default:
			p.Estado, p.Erro = PlanPaused, err.Error()
			m.logf(p, "Plano em pausa: %v", err)
		}
		// Uma tarefa apanhada a meio volta a pendente (ou fica falhada).
		for i := range p.Tarefas {
			switch p.Tarefas[i].Estado {
			case TaskExecuting, TaskChecking, TaskAuditing:
				p.Tarefas[i].Estado = TaskPending
			}
		}
		m.save(p)
	}()
	return p, nil
}

func lastBranch(p *Plan) string {
	order, err := p.order()
	if err != nil || len(order) == 0 {
		return ""
	}
	return p.Tarefas[order[len(order)-1]].Branch
}

func (m *Manager) stop(root, id string) bool {
	m.mu.Lock()
	r := m.running[key(root, id)]
	m.mu.Unlock()
	if r == nil {
		return false
	}
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(15 * time.Second):
	}
	return true
}

// ---------------------------------------------------------------- git

func git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	full := append([]string{"-c", "core.fsmonitor=false", "-c", "core.quotepath=false"}, args...)
	out, code, err := tools.Exec(ctx, dir, "git", full...)
	if err != nil {
		return "", fmt.Errorf("git %s: %v", args[0], err)
	}
	if code != 0 {
		return "", fmt.Errorf("git %s falhou (código %d): %s", strings.Join(args, " "), code, clip(strings.TrimSpace(out), 600))
	}
	return strings.TrimSpace(out), nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// tail devolve o fim de s, que é onde os erros de build e de teste costumam estar.
func tail(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return "…" + string(r[len(r)-n:])
	}
	return s
}

func (m *Manager) worktreeBase() string {
	if m.env.WorktreeDir != "" {
		return m.env.WorktreeDir
	}
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "compilot", "worktrees")
}

// prepare garante a worktree do plano e calcula a pasta de trabalho.
func (m *Manager) prepare(ctx context.Context, r *run) error {
	p := r.plan
	top, err := git(ctx, p.Root, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("a pasta %s não é um repositório git: o orquestrador precisa do git para isolar o trabalho", p.Root)
	}
	if real, err := filepath.EvalSymlinks(filepath.FromSlash(top)); err == nil {
		top = real
	}
	root := p.Root
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	rel, err := filepath.Rel(top, root)
	if err != nil || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("não consigo situar %s dentro do repositório %s", root, top)
	}
	r.top = top
	excludeStateDir(ctx, top, rel)

	if p.BaseCommit == "" {
		if p.BaseCommit, err = git(ctx, top, "rev-parse", "HEAD"); err != nil {
			return fmt.Errorf("o repositório ainda não tem commits: %v", err)
		}
		p.BaseBranch, _ = git(ctx, top, "rev-parse", "--abbrev-ref", "HEAD")
		if dirty, _ := git(ctx, top, "status", "--porcelain"); dirty != "" {
			m.logf(p, "Aviso: a tua pasta tem alterações por commitar. O plano parte do último commit (%s) e não as inclui.", clip(p.BaseCommit, 10))
		}
	}
	if p.Worktree == "" {
		p.Worktree = filepath.Join(m.worktreeBase(), filepath.Base(top)+"-"+p.ID)
	}
	if st, err := os.Stat(filepath.Join(p.Worktree, ".git")); err != nil || st == nil {
		git(ctx, top, "worktree", "prune")
		if err := os.MkdirAll(filepath.Dir(p.Worktree), 0o755); err != nil {
			return err
		}
		if _, err := git(ctx, top, "worktree", "add", "--detach", p.Worktree, p.BaseCommit); err != nil {
			return err
		}
		m.logf(p, "Worktree criada em %s (a tua pasta de trabalho não é tocada).", p.Worktree)
	}
	r.work = filepath.Join(p.Worktree, rel)
	if st, err := os.Stat(r.work); err != nil || !st.IsDir() {
		return fmt.Errorf("a pasta do projeto não existe na worktree (%s)", r.work)
	}
	m.save(p)
	return nil
}

// excludeStateDir junta .controller/ às exclusões locais do repositório, para
// o estado dos planos não aparecer no git status nem ir parar a commits.
func excludeStateDir(ctx context.Context, top, rel string) {
	common, err := git(ctx, top, "rev-parse", "--git-common-dir")
	if err != nil {
		return
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(top, common)
	}
	file := filepath.Join(common, "info", "exclude")
	line := stateDir + "/"
	if b, err := os.ReadFile(file); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(l) == line {
				return
			}
		}
	}
	os.MkdirAll(filepath.Dir(file), 0o755)
	if f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintf(f, "\n# COMPILOT: estado dos planos\n%s\n", line)
		f.Close()
	}
}

// ---------------------------------------------------------------- execução

func (m *Manager) execute(ctx context.Context, r *run) error {
	p := r.plan
	if err := m.prepare(ctx, r); err != nil {
		return err
	}
	order, err := p.order()
	if err != nil {
		return err
	}
	prev := p.BaseCommit
	for _, i := range order {
		t := &p.Tarefas[i]
		if t.Estado == TaskDone && t.Commit != "" {
			prev = t.Commit
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := m.runTask(ctx, r, t, prev); err != nil {
			return err
		}
		prev = t.Commit
	}
	m.report(ctx, r)
	return nil
}

func (m *Manager) executorFor(r *run, t *Task) string {
	for _, e := range []string{t.Executor, r.plan.Executor, r.cfg.Executor, m.env.DefaultExecutor} {
		if e != "" {
			return e
		}
	}
	return ExecClaude
}

const taskFile = ".compilot-task.md"

func (m *Manager) runTask(ctx context.Context, r *run, t *Task, prev string) error {
	p := r.plan
	wt := p.Worktree
	if t.Branch == "" {
		branch := "ctl/" + p.ID + "/" + t.ID
		if _, err := git(ctx, wt, "checkout", "-B", branch, prev); err != nil {
			return err
		}
		t.Branch, t.Base = branch, prev
	} else if _, err := git(ctx, wt, "checkout", t.Branch); err != nil {
		return err
	}
	if t.Estado == TaskFailed || t.Tentativas >= MaxAttempts {
		t.Tentativas = 0 // retomado pelo utilizador: novo ciclo de tentativas
	}
	executor := m.executorFor(r, t)
	m.logf(p, "── Tarefa %s (%s) no ramo %s", t.ID, execLabel(executor), t.Branch)

	for t.Tentativas < MaxAttempts {
		t.Tentativas++
		t.Estado = TaskExecuting
		m.save(p)
		m.logf(p, "Tentativa %d de %d: a implementar…", t.Tentativas, MaxAttempts)

		var err error
		if executor == ExecCopilot {
			err = m.runCopilot(ctx, r, t)
		} else {
			err = m.runClaude(ctx, r, t)
		}
		os.Remove(filepath.Join(r.work, taskFile))
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("tarefa %s: o executor %s falhou: %v", t.ID, execLabel(executor), err)
		}

		// Um temporário de uma cópia interrompida não entra no commit.
		if _, err := git(ctx, wt, "add", "-A", "--", ".", ":(exclude,glob)**/"+tools.TransferTempGlob); err != nil {
			return err
		}
		stat, err := git(ctx, wt, "diff", "--cached", "--stat", t.Base)
		if err != nil {
			return err
		}
		if stat == "" {
			t.Nota = "No files were changed. Implement the task by actually changing files in the working folder."
			m.logf(p, "O executor não alterou nenhum ficheiro.")
			continue
		}
		m.logf(p, "Alterações:\n%s", stat)

		t.Estado = TaskChecking
		m.save(p)
		checkOut, failed, err := m.runChecks(ctx, r, t)
		if err != nil {
			return err
		}
		if failed != "" {
			t.Nota = failed
			continue
		}

		t.Estado = TaskAuditing
		m.save(p)
		m.logf(p, "A auditar com o COMPILOT (conversa nova, só de leitura)…")
		v, err := m.audit(ctx, r, t, checkOut)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("tarefa %s: a auditoria falhou: %v", t.ID, err)
		}
		t.Resumo = v.Resumo
		if v.Veredicto == "aprovado" {
			msg := fmt.Sprintf("%s: %s\n\nPlano: %s\nExecutor: %s; auditado pelo COMPILOT", t.ID, clip(firstLine(t.Descricao), 60), p.Titulo, executor)
			if _, err := git(ctx, wt, "commit", "-m", msg); err != nil {
				return fmt.Errorf("tarefa %s aprovada, mas o commit falhou: %v", t.ID, err)
			}
			if t.Commit, err = git(ctx, wt, "rev-parse", "HEAD"); err != nil {
				return err
			}
			t.Estado, t.Nota = TaskDone, ""
			m.save(p)
			m.logf(p, "Tarefa %s aprovada: %s", t.ID, v.Resumo)
			return nil
		}
		t.Nota = v.Instrucoes
		m.logf(p, "Auditoria pede correções: %s", v.Instrucoes)
	}
	t.Estado = TaskFailed
	m.save(p)
	return fmt.Errorf("a tarefa %s não passou ao fim de %d tentativas. Último motivo: %s", t.ID, MaxAttempts, clip(t.Nota, 400))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// runChecks corre as verificações da tarefa. failed traz as instruções de
// correção se alguma falhar; out é a saída de todas, para a auditoria.
func (m *Manager) runChecks(ctx context.Context, r *run, t *Task) (out, failed string, err error) {
	var b strings.Builder
	for _, name := range t.Checks {
		command := r.cfg.Checks[name]
		m.logf(r.plan, "Verificação %s: %s", name, command)
		text, code, err := tools.RunCheck(ctx, r.work, command)
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if err != nil {
			return "", "", fmt.Errorf("não consegui correr a verificação %s: %v", name, err)
		}
		fmt.Fprintf(&b, "### check %s (`%s`) — exit code %d\n%s\n\n", name, command, code, tail(text, 6000))
		if code != 0 {
			m.logf(r.plan, "Verificação %s falhou (código %d):\n%s", name, code, tail(text, 1500))
			return b.String(), fmt.Sprintf("The check %q (`%s`) failed with exit code %d. Fix the code so it passes. Output (end):\n%s", name, command, code, tail(text, 6000)), nil
		}
		m.logf(r.plan, "Verificação %s passou.", name)
	}
	return b.String(), "", nil
}

// ---------------------------------------------------------------- Claude

// chat faz um pedido ao Claude com as ferramentas de set e regista o que ele
// vai dizendo e fazendo.
func (m *Manager) chat(ctx context.Context, p *Plan, set *tools.Set, session, prompt, who string) (hub.TurnResult, error) {
	scope, release := m.env.Grant(set)
	defer release()
	req := hub.ChatRequest{Project: p.Project, Session: session, Prompt: prompt, Model: p.Model, Effort: p.Effort, Scope: scope, Memory: hub.MemoryRead}
	lg := &eventLog{emit: func(line string) { m.logf(p, "%s %s", who, line) }}
	res, err := m.env.Chat(ctx, req, lg.event)
	lg.flush()
	if err != nil {
		return res, err
	}
	if res.IsError {
		return res, fmt.Errorf("o COMPILOT terminou com erro: %s", clip(res.Text, 300))
	}
	return res, nil
}

// eventLog transforma os eventos do Claude Code em linhas de registo.
type eventLog struct {
	emit func(line string)
	buf  strings.Builder
}

func (l *eventLog) flush() {
	if s := strings.TrimSpace(l.buf.String()); s != "" {
		l.emit(s)
	}
	l.buf.Reset()
}

func (l *eventLog) event(ev []byte) {
	var e struct {
		Type  string `json:"type"`
		Event struct {
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		} `json:"event"`
		Message struct {
			Content []struct {
				Type  string          `json:"type"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(ev, &e) != nil {
		return
	}
	switch e.Type {
	case "stream_event":
		if e.Event.Delta.Type != "text_delta" {
			return
		}
		l.buf.WriteString(e.Event.Delta.Text)
		for {
			s := l.buf.String()
			i := strings.IndexByte(s, '\n')
			if i < 0 {
				break
			}
			if line := strings.TrimSpace(s[:i]); line != "" {
				l.emit(line)
			}
			l.buf.Reset()
			l.buf.WriteString(s[i+1:])
		}
	case "assistant":
		for _, c := range e.Message.Content {
			if c.Type == "tool_use" {
				l.flush()
				name := c.Name
				if i := strings.LastIndex(name, "__"); i >= 0 {
					name = name[i+2:]
				}
				l.emit("⚙ " + name + " " + clip(toolSummary(c.Input), 160))
			}
		}
	}
}

func toolSummary(input json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	var bits []string
	for _, k := range []string{"command", "path", "pattern", "name", "args"} {
		switch v := in[k].(type) {
		case string:
			if v != "" {
				bits = append(bits, firstLine(v))
			}
		case []any:
			parts := make([]string, len(v))
			for i, x := range v {
				parts[i] = fmt.Sprint(x)
			}
			bits = append(bits, strings.Join(parts, " "))
		}
	}
	return strings.Join(bits, " · ")
}

func bullets(items []string) string {
	if len(items) == 0 {
		return "(none)\n"
	}
	var b strings.Builder
	for _, it := range items {
		fmt.Fprintf(&b, "- %s\n", strings.TrimSpace(it))
	}
	return b.String()
}

func (m *Manager) taskBrief(r *run, t *Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Plan: %s\nTask id: %s\n\nTask:\n%s\n\n", r.plan.Titulo, t.ID, t.Descricao)
	fmt.Fprintf(&b, "Files expected to be involved:\n%s\n", bullets(t.Ficheiros))
	fmt.Fprintf(&b, "Acceptance criteria:\n%s\n", bullets(t.Criterios))
	if len(t.Checks) > 0 {
		b.WriteString("Checks that are run automatically after you finish (they must pass):\n")
		for _, c := range t.Checks {
			fmt.Fprintf(&b, "- %s: `%s`\n", c, r.cfg.Checks[c])
		}
		b.WriteString("\n")
	}
	return b.String()
}

const execRules = `Rules:
- Implement only this task. Keep the change as small as the task allows and follow the conventions of the surrounding code.
- Do not run git commit, do not switch or create branches, and do not touch the .git folder: the orchestrator commits your work after it is reviewed.
- When you are done, reply with a short summary of what you changed.`

func (m *Manager) runClaude(ctx context.Context, r *run, t *Task) error {
	set := &tools.Set{Roots: []string{r.work}, Checks: r.cfg.Checks, Write: true, ReadAnywhere: m.env.Unrestricted}
	var prompt string
	if t.Sessao != "" && t.Nota != "" {
		prompt = "Your work on this task was checked and is not accepted yet. Fix it in the same working folder, then reply with a short summary.\n\nWhat has to be fixed:\n" + t.Nota
	} else {
		t.Sessao = ""
		prompt = "You are the implementer of one task of an approved plan. The code is on the remote machine, in the working folder " + r.work +
			" (an isolated git worktree). Use the mcp__remote__ tools to read and change files and to run commands there.\n\n" +
			m.taskBrief(r, t) + execRules
		if t.Nota != "" {
			prompt += "\n\nA previous attempt was not accepted. What has to be fixed:\n" + t.Nota
		}
	}
	res, err := m.chat(ctx, r.plan, set, t.Sessao, prompt, "[compilot]")
	if res.SessionID != "" && err == nil {
		t.Sessao = res.SessionID
	}
	return err
}

func (m *Manager) audit(ctx context.Context, r *run, t *Task, checkOut string) (Verdict, error) {
	diff, err := git(ctx, r.plan.Worktree, "diff", "--cached", t.Base)
	if err != nil {
		return Verdict{}, err
	}
	if checkOut == "" {
		checkOut = "(this task has no automatic checks)\n"
	}
	prompt := "You are the reviewer of one task of an approved plan. Someone else implemented it; you have not seen their reasoning, only the result. " +
		"The result is in the working folder " + r.work + " on the remote machine, which you can inspect with the read-only mcp__remote__ tools. Be strict: approve only if every acceptance criterion is met and the change does not break or damage anything else.\n\n" +
		m.taskBrief(r, t) +
		"Output of the automatic checks:\n" + checkOut + "\n" +
		"Diff of the task (git diff against the commit the task started from):\n```diff\n" + clip(diff, 120000) + "\n```\n\n" +
		"Answer with ONLY a JSON object, no other text:\n" +
		`{"veredicto": "aprovado" | "corrigir", "resumo": "one or two sentences in Portuguese (pt-PT) on what was done and your assessment", "instrucoes": "if corrigir: precise instructions in English for the implementer on what to fix; otherwise empty"}`
	set := &tools.Set{Roots: []string{r.work}, Checks: r.cfg.Checks, ReadAnywhere: m.env.Unrestricted}
	res, err := m.chat(ctx, r.plan, set, "", prompt, "[auditoria]")
	if err != nil {
		return Verdict{}, err
	}
	v, perr := parseVerdict(res.Text)
	if perr != nil {
		res, err = m.chat(ctx, r.plan, set, res.SessionID, "Your answer could not be used: "+perr.Error()+". Answer again with ONLY the JSON object in the requested format.", "[auditoria]")
		if err != nil {
			return Verdict{}, err
		}
		if v, perr = parseVerdict(res.Text); perr != nil {
			return Verdict{}, fmt.Errorf("resposta de auditoria ilegível: %v", perr)
		}
	}
	return v, nil
}

// report pede ao Claude o relatório final. Se falhar, o plano fica concluído
// na mesma, com um relatório feito a partir dos resumos das auditorias.
func (m *Manager) report(ctx context.Context, r *run) {
	p := r.plan
	var b strings.Builder
	for _, i := range mustOrder(p) {
		t := p.Tarefas[i]
		fmt.Fprintf(&b, "- **%s** (%s, %d tentativa(s), ramo `%s`): %s\n", t.ID, m.executorFor(r, &t), t.Tentativas, t.Branch, t.Resumo)
	}
	fallback := fmt.Sprintf("## %s\n\n%s\n\nO trabalho está no ramo `%s` (worktree `%s`), a partir de `%s`. Nada foi fundido.", p.Titulo, b.String(), lastBranch(p), p.Worktree, p.BaseBranch)
	p.Relatorio = fallback
	m.save(p)

	stat, _ := git(ctx, p.Worktree, "diff", "--stat", p.BaseCommit, "HEAD")
	prompt := "All tasks of the plan below were implemented and approved. Write the final report for the user in Portuguese (pt-PT), in Markdown, short: what was done, anything they should check by hand, and how to get the work " +
		"(it is on branch `" + lastBranch(p) + "`, started from `" + p.BaseBranch + "`; nothing was merged — merging is their decision). Do not invent facts; you may inspect the working folder " + r.work + " with the read-only tools.\n\n" +
		"Plan: " + p.Titulo + "\n" + p.Resumo + "\n\nTasks and review summaries:\n" + b.String() + "\nChanged files:\n" + stat
	m.logf(p, "A pedir o relatório final ao COMPILOT…")
	rctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	res, err := m.chat(rctx, p, &tools.Set{Roots: []string{r.work}, ReadAnywhere: m.env.Unrestricted}, "", prompt, "[relatório]")
	if err != nil || strings.TrimSpace(res.Text) == "" {
		m.logf(p, "Não consegui o relatório do COMPILOT (%v); fica o resumo das auditorias.", err)
		return
	}
	p.Relatorio = strings.TrimSpace(res.Text)
	m.save(p)
}

func mustOrder(p *Plan) []int {
	order, err := p.order()
	if err != nil {
		order = make([]int, len(p.Tarefas))
		for i := range order {
			order[i] = i
		}
	}
	return order
}

// ---------------------------------------------------------------- Copilot

// runCopilot lança o GitHub Copilot CLI na pasta de trabalho. As instruções
// vão num ficheiro, para o pedido na linha de comandos ser uma frase simples
// (o Copilot instalado por npm é um .cmd, e o cmd.exe estraga argumentos com
// várias linhas ou aspas).
func (m *Manager) runCopilot(ctx context.Context, r *run, t *Task) error {
	argv := m.env.CopilotCmd
	if len(argv) == 0 {
		argv = []string{"copilot", "--allow-all-tools"}
	}
	bin, err := exec.LookPath(argv[0])
	if err != nil {
		return fmt.Errorf("o GitHub Copilot CLI (%s) não está instalado nesta máquina; instala-o ou muda o executor para COMPILOT", argv[0])
	}
	brief := "# Task for this run\n\nYou are the implementer of one task of an approved plan. Work only inside the current folder.\n\n" + m.taskBrief(r, t) + execRules + "\n- Do not commit or delete this file (" + taskFile + ").\n"
	if t.Nota != "" {
		brief += "\n## Corrections required\n\nA previous attempt was not accepted. What has to be fixed:\n\n" + t.Nota + "\n"
	}
	file := filepath.Join(r.work, taskFile)
	if err := os.WriteFile(file, []byte(brief), 0o644); err != nil {
		return err
	}
	defer os.Remove(file)

	cctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
	defer cancel()
	args := append(append([]string{}, argv[1:]...), "-p", "Read the file "+taskFile+" in the current folder and carry out the task it describes, following its rules exactly.")
	cmd := exec.CommandContext(cctx, bin, args...)
	cmd.Dir = r.work
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "CI=1")
	tools.HideWindow(cmd)
	cmd.WaitDelay = 5 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("não consegui lançar o Copilot: %v", err)
	}
	done := make(chan struct{})
	var last []string
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := strings.TrimRight(strings.ToValidUTF8(sc.Text(), "?"), " \t\r")
			if strings.TrimSpace(line) == "" {
				continue
			}
			m.logf(r.plan, "[copilot] %s", clip(line, 500))
			if last = append(last, line); len(last) > 8 {
				last = last[1:]
			}
		}
		io.Copy(io.Discard, pr)
	}()
	werr := cmd.Wait()
	pw.Close()
	<-done
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case cctx.Err() != nil:
		return errors.New("o Copilot excedeu o tempo limite (45 min)")
	case werr != nil:
		return fmt.Errorf("o Copilot terminou com erro (%v): %s", werr, clip(strings.Join(last, " | "), 500))
	}
	return nil
}

// CopilotAvailable diz se o comando do Copilot existe nesta máquina.
func (m *Manager) CopilotAvailable() bool {
	name := "copilot"
	if len(m.env.CopilotCmd) > 0 {
		name = m.env.CopilotCmd[0]
	}
	_, err := exec.LookPath(name)
	return err == nil
}

// execLabel é o nome do executor como a interface o mostra.
func execLabel(e string) string {
	if e == ExecCopilot {
		return "Copilot"
	}
	return "COMPILOT"
}
