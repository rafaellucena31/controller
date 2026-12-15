package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/hub"
	"github.com/rafaellucena31/controller/internal/tools"
)

// TestHelperCopilot faz de Copilot CLI quando o teste se lança a si próprio:
// lê o ficheiro de instruções e cria um ficheiro na pasta de trabalho.
func TestHelperCopilot(t *testing.T) {
	if os.Getenv("ORCH_FAKE_COPILOT") != "1" {
		t.Skip("só corre como processo auxiliar")
	}
	brief, err := os.ReadFile(taskFile)
	if err != nil {
		fmt.Println("sem instruções:", err)
		os.Exit(3)
	}
	fmt.Println("a trabalhar na tarefa")
	if err := os.WriteFile("copilot.txt", []byte(fmt.Sprintf("feito pelo copilot (%d bytes de instruções)\n", len(brief))), 0o644); err != nil {
		os.Exit(4)
	}
	os.Exit(0)
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("sem git")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "init", "-q", "-b", "main")
	gitT(t, dir, "config", "user.email", "teste@exemplo.invalid")
	gitT(t, dir, "config", "user.name", "Teste")
	gitT(t, dir, "config", "commit.gpgsign", "false")
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("ola\n"), 0o644)
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", "inicial")
	return dir
}

// fakeClaude responde aos pedidos do orquestrador como o Claude responderia,
// usando as ferramentas do bilhete para mexer nos ficheiros.
type fakeClaude struct {
	t  *testing.T
	mu sync.Mutex

	scopes   map[string]*tools.Set
	audits   int
	rejectN  int // quantas auditorias reprovar antes de aprovar
	prompts  []string
	wroteRO  bool // conseguiu escrever com um bilhete só de leitura?
	sessions int
}

func (f *fakeClaude) grant(set *tools.Set) (string, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprintf("scope-%d", len(f.scopes)+1)
	f.scopes[id] = set
	return id, func() {}
}

func (f *fakeClaude) chat(ctx context.Context, req hub.ChatRequest, onEvent func([]byte)) (hub.TurnResult, error) {
	f.mu.Lock()
	set := f.scopes[req.Scope]
	f.prompts = append(f.prompts, req.Prompt)
	f.sessions++
	sid := req.Session
	if sid == "" {
		sid = fmt.Sprintf("sessao-%d", f.sessions)
	}
	f.mu.Unlock()
	if set == nil {
		f.t.Errorf("pedido sem bilhete válido: %q", req.Scope)
	}
	res := hub.TurnResult{SessionID: sid}
	switch {
	case strings.Contains(req.Prompt, "execution plan"):
		res.Text = "Aqui está:\n```json\n" + `{"titulo":"Ficheiro de saudação","resumo":"Cria um ficheiro.","tarefas":[
			{"id":"saudacao","descricao":"Create hello.txt with a greeting","ficheiros":["hello.txt"],"criterios_de_aceitacao":["hello.txt exists"],"checks":["existe"]},
			{"id":"extra","descricao":"Create copilot.txt","criterios_de_aceitacao":["copilot.txt exists"],"depende_de":["saudacao"],"executor":"copilot"}]}` + "\n```"
	case strings.Contains(req.Prompt, "You are the reviewer"):
		if _, isErr := set.Invoke(ctx, "write_file", json.RawMessage(`{"path":"auditor.txt","content":"x"}`)); !isErr {
			f.mu.Lock()
			f.wroteRO = true
			f.mu.Unlock()
		}
		f.mu.Lock()
		f.audits++
		reject := f.audits <= f.rejectN
		f.mu.Unlock()
		if reject {
			res.Text = `{"veredicto":"corrigir","resumo":"Falta a pontuação.","instrucoes":"Add an exclamation mark."}`
		} else {
			res.Text = `{"veredicto":"aprovado","resumo":"Está conforme.","instrucoes":""}`
		}
	case strings.Contains(req.Prompt, "final report"):
		res.Text = "## Relatório\nTudo feito."
	default: // implementação ou correção
		content := "ola"
		if strings.Contains(req.Prompt, "exclamation mark") {
			content = "ola!"
		}
		args, _ := json.Marshal(map[string]string{"path": "hello.txt", "content": content + "\n"})
		if out, isErr := set.Invoke(ctx, "write_file", args); isErr {
			f.t.Errorf("write_file falhou: %s", out)
		}
		// O que sobra de uma cópia interrompida.
		for _, dir := range []string{"", "sub"} {
			os.MkdirAll(filepath.Join(set.Roots[0], dir), 0o755)
			os.WriteFile(filepath.Join(set.Roots[0], dir, ".compilot-0011-22.part"), []byte("meio"), 0o644)
		}
		onEvent([]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__remote__write_file","input":{"path":"hello.txt"}}]}}`))
		res.Text = "Feito."
	}
	return res, nil
}

func waitPlan(t *testing.T, m *Manager, root, id string) *Plan {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if !m.isRunning(root, id) {
			p, err := loadPlan(root, id)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("o plano não terminou a tempo")
	return nil
}

func TestPlanRun(t *testing.T) {
	root := newRepo(t)
	wtBase := t.TempDir()
	fc := &fakeClaude{t: t, scopes: map[string]*tools.Set{}, rejectN: 1}
	t.Setenv("ORCH_FAKE_COPILOT", "1")
	var events []string
	var emu sync.Mutex
	m := New(Env{
		Chat:  fc.chat,
		Grant: fc.grant,
		Emit: func(name string, v any) {
			emu.Lock()
			events = append(events, name)
			emu.Unlock()
		},
		Roots:       func() []string { return []string{root} },
		CopilotCmd:  []string{os.Args[0], "-test.run=TestHelperCopilot", "--"},
		WorktreeDir: wtBase,
	})
	ctx := context.Background()
	call := func(method string, params any) (any, error) {
		b, _ := json.Marshal(params)
		return m.Handle(ctx, method, b, nil)
	}

	// Fora das pastas autorizadas não há planos.
	if _, err := call("orch.plan.list", map[string]string{"root": t.TempDir()}); err == nil {
		t.Fatal("aceitou uma pasta não autorizada")
	}

	check := "if (Test-Path hello.txt) { exit 0 } else { exit 1 }"
	if _, err := exec.LookPath("powershell.exe"); err != nil {
		check = "test -f hello.txt"
	}
	if _, err := call("orch.config.set", map[string]any{"root": root, "config": Config{Checks: map[string]string{"existe": check}}}); err != nil {
		t.Fatal(err)
	}

	res, err := call("orch.plan.create", map[string]string{"root": root, "project": "proj", "request": "cria uma saudação"})
	if err != nil {
		t.Fatal(err)
	}
	p := res.(*Plan)
	if p.Estado != PlanDraft || len(p.Tarefas) != 2 {
		t.Fatalf("plano inesperado: %+v", p)
	}
	if st := gitT(t, root, "status", "--porcelain"); st != "" {
		t.Fatalf("o estado dos planos aparece no git status:\n%s", st)
	}

	if _, err := call("orch.plan.start", map[string]string{"root": root, "id": p.ID}); err != nil {
		t.Fatal(err)
	}
	p = waitPlan(t, m, root, p.ID)
	if p.Estado != PlanDone {
		log, _ := readLog(root, p.ID)
		t.Fatalf("estado %s, erro %q\n%s", p.Estado, p.Erro, strings.Join(log, "\n"))
	}
	t1, t2 := p.Tarefas[0], p.Tarefas[1]
	if t1.Tentativas != 2 || t1.Estado != TaskDone || t1.Commit == "" {
		t.Errorf("tarefa 1: %+v", t1)
	}
	if t2.Tentativas != 1 || t2.Estado != TaskDone || t2.Branch != "ctl/"+p.ID+"/extra" {
		t.Errorf("tarefa 2: %+v", t2)
	}
	if fc.wroteRO {
		t.Error("a auditoria conseguiu escrever com ferramentas só de leitura")
	}
	if !strings.Contains(p.Relatorio, "Relatório") {
		t.Errorf("relatório: %q", p.Relatorio)
	}

	// O resultado está nos ramos; a pasta do utilizador ficou como estava.
	if got := gitT(t, root, "show", t2.Branch+":hello.txt"); got != "ola!" {
		t.Errorf("hello.txt no ramo final = %q", got)
	}
	if got := gitT(t, root, "show", t2.Branch+":copilot.txt"); !strings.Contains(got, "feito pelo copilot") {
		t.Errorf("copilot.txt = %q", got)
	}
	if files := gitT(t, root, "ls-tree", "-r", "--name-only", t2.Branch); strings.Contains(files, taskFile) || strings.Contains(files, ".part") || strings.Contains(files, ".controller") {
		t.Errorf("ficheiros internos foram para o commit:\n%s", files)
	}
	if _, err := os.Stat(filepath.Join(root, "hello.txt")); err == nil {
		t.Error("a pasta de trabalho do utilizador foi alterada")
	}
	if b := gitT(t, root, "rev-parse", "--abbrev-ref", "HEAD"); b != "main" {
		t.Errorf("o ramo do utilizador mudou para %s", b)
	}

	d, err := call("orch.plan.diff", map[string]string{"root": root, "id": p.ID, "task": "saudacao"})
	if err != nil || !strings.Contains(d.(*Diff).Text, "+ola!") {
		t.Errorf("diff: %v %+v", err, d)
	}
	if _, err := call("orch.plan.start", map[string]string{"root": root, "id": p.ID}); err == nil {
		t.Error("deixou recomeçar um plano concluído")
	}
	if _, err := call("orch.plan.delete", map[string]string{"root": root, "id": p.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Worktree); err == nil {
		t.Error("a worktree ficou depois de eliminar o plano")
	}
	gitT(t, root, "rev-parse", t2.Branch) // os ramos ficam
}

func TestPlanPausesAfterThreeAttempts(t *testing.T) {
	root := newRepo(t)
	fc := &fakeClaude{t: t, scopes: map[string]*tools.Set{}, rejectN: 99}
	m := New(Env{Chat: fc.chat, Grant: fc.grant, Roots: func() []string { return []string{root} }, WorktreeDir: t.TempDir()})
	p := &Plan{ID: "p1", Titulo: "x", Root: root, Project: "proj", Estado: PlanDraft, Criado: time.Now(),
		Tarefas: []Task{{ID: "a", Descricao: "d", Criterios: []string{"c"}, Estado: TaskPending}}}
	if err := savePlan(p); err != nil {
		t.Fatal(err)
	}
	if _, err := m.start(root, "p1"); err != nil {
		t.Fatal(err)
	}
	p = waitPlan(t, m, root, "p1")
	if p.Estado != PlanPaused || p.Tarefas[0].Estado != TaskFailed || p.Tarefas[0].Tentativas != MaxAttempts || fc.audits != MaxAttempts {
		t.Fatalf("estado %s, tarefa %+v, auditorias %d", p.Estado, p.Tarefas[0], fc.audits)
	}
	// Retomar dá um novo ciclo de tentativas, no mesmo ramo.
	fc.mu.Lock()
	fc.rejectN = 0
	fc.mu.Unlock()
	if _, err := m.start(root, "p1"); err != nil {
		t.Fatal(err)
	}
	if p = waitPlan(t, m, root, "p1"); p.Estado != PlanDone || p.Tarefas[0].Tentativas != 1 {
		t.Fatalf("depois de retomar: estado %s (%s), tarefa %+v", p.Estado, p.Erro, p.Tarefas[0])
	}
}

func TestValidate(t *testing.T) {
	task := func(id string, deps ...string) Task {
		return Task{ID: id, Descricao: "d", Criterios: []string{"c"}, DependeDe: deps}
	}
	cases := []struct {
		name string
		p    Plan
		ok   bool
	}{
		{"simples", Plan{Titulo: "t", Tarefas: []Task{task("a"), task("b", "a")}}, true},
		{"ordem trocada", Plan{Titulo: "t", Tarefas: []Task{task("b", "a"), task("a")}}, true},
		{"ciclo", Plan{Titulo: "t", Tarefas: []Task{task("a", "b"), task("b", "a")}}, false},
		{"dependência inexistente", Plan{Titulo: "t", Tarefas: []Task{task("a", "z")}}, false},
		{"id repetido", Plan{Titulo: "t", Tarefas: []Task{task("a"), task("a")}}, false},
		{"id com barra", Plan{Titulo: "t", Tarefas: []Task{task("a/b")}}, false},
		{"sem tarefas", Plan{Titulo: "t"}, false},
		{"check desconhecido", Plan{Titulo: "t", Tarefas: []Task{{ID: "a", Descricao: "d", Criterios: []string{"c"}, Checks: []string{"nope"}}}}, false},
		{"executor inválido", Plan{Titulo: "t", Tarefas: []Task{{ID: "a", Descricao: "d", Criterios: []string{"c"}, Executor: "gpt"}}}, false},
	}
	for _, c := range cases {
		if err := c.p.Validate(map[string]string{"build": "x"}); (err == nil) != c.ok {
			t.Errorf("%s: err = %v", c.name, err)
		}
	}
	p := Plan{Titulo: "t", Tarefas: []Task{task("b", "a"), task("a")}}
	if order, _ := p.order(); len(order) != 2 || order[0] != 1 {
		t.Errorf("ordem = %v", order)
	}
	if _, err := parseVerdict(`texto {"veredicto":"corrigir","instrucoes":""}`); err == nil {
		t.Error("aceitou corrigir sem instruções")
	}
}
