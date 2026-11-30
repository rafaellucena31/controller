// Package orchestrator executa planos no lado local do COMPILOT: o Claude (em
// casa) planeia e audita; quem escreve o código é o executor escolhido — o
// próprio Claude, com ferramentas de escrita nesta máquina, ou o GitHub
// Copilot CLI local.
//
// Cada plano corre numa worktree do git à parte, num ramo por tarefa
// (ctl/<plano>/<tarefa>, encadeados). A pasta de trabalho do utilizador nunca
// é tocada e a fusão é sempre decisão dele.
package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Estados de um plano.
const (
	PlanDraft     = "rascunho"
	PlanRunning   = "a_correr"
	PlanPaused    = "pausado"
	PlanDone      = "concluido"
	PlanCancelled = "cancelado"
)

// Estados de uma tarefa.
const (
	TaskPending   = "pendente"
	TaskExecuting = "a_executar"
	TaskChecking  = "a_verificar"
	TaskAuditing  = "a_auditar"
	TaskDone      = "concluida"
	TaskFailed    = "falhada"
)

// Executores.
const (
	ExecClaude  = "claude"
	ExecCopilot = "copilot"
)

// MaxAttempts é o número de tentativas por tarefa antes de pausar o plano.
const MaxAttempts = 3

// Task é uma tarefa do plano. Os primeiros campos são o formato que o Claude
// devolve ao planear; os restantes são o estado da execução.
type Task struct {
	ID        string   `json:"id"`
	Descricao string   `json:"descricao"`
	Ficheiros []string `json:"ficheiros,omitempty"`
	Criterios []string `json:"criterios_de_aceitacao"`
	Checks    []string `json:"checks,omitempty"`
	DependeDe []string `json:"depende_de,omitempty"`
	Executor  string   `json:"executor,omitempty"` // vazio = o do plano

	Estado     string `json:"estado,omitempty"`
	Tentativas int    `json:"tentativas,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Base       string `json:"base,omitempty"`   // commit de onde o ramo partiu
	Commit     string `json:"commit,omitempty"` // commit da tarefa aprovada
	Sessao     string `json:"sessao,omitempty"` // conversa do executor Claude
	Resumo     string `json:"resumo,omitempty"` // da última auditoria
	Nota       string `json:"nota,omitempty"`   // correções pedidas ou motivo da falha
}

// Plan é um plano e o estado da sua execução.
type Plan struct {
	ID       string `json:"id"`
	Titulo   string `json:"titulo"`
	Resumo   string `json:"resumo,omitempty"`
	Pedido   string `json:"pedido,omitempty"`
	Project  string `json:"project"`            // projeto no hub onde ficam as conversas
	Root     string `json:"root"`               // pasta do projeto nesta máquina
	Executor string `json:"executor,omitempty"` // omissão das tarefas; vazio = o do projeto
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Sessao   string `json:"sessao,omitempty"` // conversa onde o plano foi feito

	Estado     string    `json:"estado"`
	Erro       string    `json:"erro,omitempty"`
	Worktree   string    `json:"worktree,omitempty"`
	BaseBranch string    `json:"base_branch,omitempty"`
	BaseCommit string    `json:"base_commit,omitempty"`
	Relatorio  string    `json:"relatorio,omitempty"`
	Criado     time.Time `json:"criado"`
	Atualizado time.Time `json:"atualizado"`

	Tarefas []Task `json:"tarefas"`
}

// Config é a configuração de um projeto local (<raiz>/.controller/project.json).
type Config struct {
	Executor string            `json:"executor,omitempty"` // vazio = o das definições
	Checks   map[string]string `json:"checks,omitempty"`   // nome -> comando de build/teste
}

var (
	idRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	checkRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,39}$`)
)

func validExecutor(e string) bool { return e == "" || e == ExecClaude || e == ExecCopilot }

// Validate verifica a forma do plano. checks são os nomes definidos no projeto.
func (p *Plan) Validate(checks map[string]string) error {
	if strings.TrimSpace(p.Titulo) == "" {
		return errors.New("o plano não tem título")
	}
	if !validExecutor(p.Executor) {
		return fmt.Errorf("executor inválido no plano: %q", p.Executor)
	}
	if n := len(p.Tarefas); n == 0 || n > 20 {
		return fmt.Errorf("o plano tem de ter entre 1 e 20 tarefas (tem %d)", n)
	}
	seen := map[string]bool{}
	for i := range p.Tarefas {
		t := &p.Tarefas[i]
		t.ID = strings.ToLower(strings.TrimSpace(t.ID))
		if !idRe.MatchString(t.ID) {
			return fmt.Errorf("id de tarefa inválido %q: use letras minúsculas, dígitos e hífenes (até 40)", t.ID)
		}
		if seen[t.ID] {
			return fmt.Errorf("id de tarefa repetido: %s", t.ID)
		}
		seen[t.ID] = true
		if strings.TrimSpace(t.Descricao) == "" {
			return fmt.Errorf("a tarefa %s não tem descrição", t.ID)
		}
		if len(t.Criterios) == 0 {
			return fmt.Errorf("a tarefa %s não tem critérios de aceitação", t.ID)
		}
		if !validExecutor(t.Executor) {
			return fmt.Errorf("executor inválido na tarefa %s: %q (use claude ou copilot)", t.ID, t.Executor)
		}
		for _, c := range t.Checks {
			if _, ok := checks[c]; !ok {
				return fmt.Errorf("a tarefa %s usa a verificação %q, que não está definida no projeto (definidas: %s)", t.ID, c, checkNames(checks))
			}
		}
	}
	for _, t := range p.Tarefas {
		for _, d := range t.DependeDe {
			if !seen[d] {
				return fmt.Errorf("a tarefa %s depende de %q, que não existe", t.ID, d)
			}
		}
	}
	_, err := p.order()
	return err
}

func checkNames(checks map[string]string) string {
	if len(checks) == 0 {
		return "nenhuma"
	}
	names := make([]string, 0, len(checks))
	for n := range checks {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// order devolve os índices das tarefas por ordem de execução: respeita
// depende_de e, fora isso, a ordem em que o plano as lista.
func (p *Plan) order() ([]int, error) {
	done := map[string]bool{}
	var out []int
	for len(out) < len(p.Tarefas) {
		progressed := false
		for i, t := range p.Tarefas {
			if done[t.ID] {
				continue
			}
			ready := true
			for _, d := range t.DependeDe {
				if !done[d] {
					ready = false
					break
				}
			}
			if ready {
				done[t.ID] = true
				out = append(out, i)
				progressed = true
			}
		}
		if !progressed {
			return nil, errors.New("as dependências entre tarefas formam um ciclo")
		}
	}
	return out, nil
}

// extractJSON encontra o objeto JSON numa resposta do Claude: num bloco
// ```json, ou entre a primeira '{' e a última '}'.
func extractJSON(text string) (string, error) {
	if i := strings.Index(text, "```json"); i >= 0 {
		rest := text[i+len("```json"):]
		if j := strings.Index(rest, "```"); j >= 0 {
			if s := strings.TrimSpace(rest[:j]); json.Valid([]byte(s)) {
				return s, nil
			}
		}
	}
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j <= i {
		return "", errors.New("a resposta não contém um objeto JSON")
	}
	s := text[i : j+1]
	if !json.Valid([]byte(s)) {
		return "", errors.New("o JSON da resposta não é válido")
	}
	return s, nil
}

// parsePlan lê o plano devolvido pelo Claude (só os campos de definição).
func parsePlan(text string) (*Plan, error) {
	raw, err := extractJSON(text)
	if err != nil {
		return nil, err
	}
	var in struct {
		Titulo  string `json:"titulo"`
		Resumo  string `json:"resumo"`
		Tarefas []struct {
			ID        string   `json:"id"`
			Descricao string   `json:"descricao"`
			Ficheiros []string `json:"ficheiros"`
			Criterios []string `json:"criterios_de_aceitacao"`
			Checks    []string `json:"checks"`
			DependeDe []string `json:"depende_de"`
			Executor  string   `json:"executor"`
		} `json:"tarefas"`
	}
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return nil, fmt.Errorf("o JSON do plano não tem a forma esperada: %v", err)
	}
	p := &Plan{Titulo: strings.TrimSpace(in.Titulo), Resumo: strings.TrimSpace(in.Resumo)}
	for _, t := range in.Tarefas {
		p.Tarefas = append(p.Tarefas, Task{
			ID: t.ID, Descricao: strings.TrimSpace(t.Descricao), Ficheiros: t.Ficheiros, Criterios: t.Criterios,
			Checks: t.Checks, DependeDe: t.DependeDe, Executor: strings.ToLower(strings.TrimSpace(t.Executor)),
			Estado: TaskPending,
		})
	}
	return p, nil
}

// Verdict é a resposta de uma auditoria.
type Verdict struct {
	Veredicto  string `json:"veredicto"` // "aprovado" ou "corrigir"
	Resumo     string `json:"resumo"`
	Instrucoes string `json:"instrucoes"`
}

func parseVerdict(text string) (Verdict, error) {
	raw, err := extractJSON(text)
	if err != nil {
		return Verdict{}, err
	}
	var v Verdict
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return Verdict{}, fmt.Errorf("o JSON do veredicto não tem a forma esperada: %v", err)
	}
	v.Veredicto = strings.ToLower(strings.TrimSpace(v.Veredicto))
	switch v.Veredicto {
	case "aprovado":
	case "corrigir":
		if strings.TrimSpace(v.Instrucoes) == "" {
			return Verdict{}, errors.New(`o veredicto "corrigir" tem de trazer instrucoes`)
		}
	default:
		return Verdict{}, fmt.Errorf(`veredicto inválido %q: use "aprovado" ou "corrigir"`, v.Veredicto)
	}
	return v, nil
}

// ---------------------------------------------------------------- armazenamento

const stateDir = ".controller"

func plansDir(root string) string { return filepath.Join(root, stateDir, "plans") }

func planPath(root, id string) string { return filepath.Join(plansDir(root), id+".json") }

func logPath(root, id string) string { return filepath.Join(plansDir(root), id+".log") }

var planIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,59}$`)

func newPlanID(title string, now time.Time) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 24 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	id := now.Format("0102-1504")
	if slug != "" {
		id += "-" + slug
	}
	return id
}

func savePlan(p *Plan) error {
	if !planIDRe.MatchString(p.ID) {
		return fmt.Errorf("id de plano inválido: %q", p.ID)
	}
	if err := os.MkdirAll(plansDir(p.Root), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := planPath(p.Root, p.ID) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, planPath(p.Root, p.ID))
}

func loadPlan(root, id string) (*Plan, error) {
	if !planIDRe.MatchString(id) {
		return nil, errors.New("id de plano inválido")
	}
	b, err := os.ReadFile(planPath(root, id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("plano desconhecido")
		}
		return nil, err
	}
	var p Plan
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("plano ilegível (%s): %v", planPath(root, id), err)
	}
	p.Root, p.ID = root, id // o ficheiro não decide onde o plano corre
	return &p, nil
}

func listPlans(root string) ([]*Plan, error) {
	entries, err := os.ReadDir(plansDir(root))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []*Plan{}, nil
		}
		return nil, err
	}
	out := []*Plan{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		if p, err := loadPlan(root, strings.TrimSuffix(name, ".json")); err == nil {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Criado.After(out[j].Criado) })
	return out, nil
}

func configPath(root string) string { return filepath.Join(root, stateDir, "project.json") }

// LoadConfig lê a configuração do projeto; sem ficheiro devolve uma vazia.
func LoadConfig(root string) Config {
	c := Config{Checks: map[string]string{}}
	if b, err := os.ReadFile(configPath(root)); err == nil {
		json.Unmarshal(b, &c)
	}
	if c.Checks == nil {
		c.Checks = map[string]string{}
	}
	if !validExecutor(c.Executor) {
		c.Executor = ""
	}
	return c
}

func saveConfig(root string, c Config) error {
	if !validExecutor(c.Executor) {
		return fmt.Errorf("executor inválido: %q", c.Executor)
	}
	clean := map[string]string{}
	for name, command := range c.Checks {
		name, command = strings.TrimSpace(name), strings.TrimSpace(command)
		if !checkRe.MatchString(name) {
			return fmt.Errorf("nome de verificação inválido: %q", name)
		}
		if command == "" {
			return fmt.Errorf("a verificação %s não tem comando", name)
		}
		clean[name] = command
	}
	c.Checks = clean
	if err := os.MkdirAll(filepath.Join(root, stateDir), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(configPath(root), b, 0o644)
}
