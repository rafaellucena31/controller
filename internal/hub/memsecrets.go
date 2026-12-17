package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rafaellucena31/controller/internal/memory"
)

// Assessment: encontrar os segredos guardados na memória e passá-los para
// variáveis de ambiente da máquina do COMPILOT, deixando na memória só a
// referência à variável.
//
// 1. memory.secrets.scan: regras (o pedaço exato) e, se escolhido, a leitura
//    de um modelo (Claude, ou o Codex se o Claude falhar). Os achados ficam no
//    hub; para a app vão tapados.
// 2. memory.secrets.take: o valor de um achado, para a app criar a variável.
//    Vai pelo canal cifrado do link, como tudo o resto.
// 3. memory.secrets.apply: só depois de a variável existir. A nota passa a
//    referir a variável e o segredo sai de todo o lado (histórico, lixo,
//    propostas, resumos).

// AuthorAssessment é o autor das alterações feitas pelo assessment.
const AuthorAssessment = "assessment"

const (
	secretsTimeout = 10 * time.Minute
	secretsChunk   = 60 << 10 // texto das notas por pedido ao modelo
)

// secretFinding é um segredo encontrado numa nota. secret nunca sai do hub
// por aqui: só por memory.secrets.take.
type secretFinding struct {
	ID          string `json:"id"`
	Project     string `json:"project,omitempty"` // "" = empresa
	Note        string `json:"note"`
	Version     string `json:"version"`
	Kind        string `json:"kind"`
	Masked      string `json:"masked"`
	Length      int    `json:"length"`
	Var         string `json:"var"`              // nome sugerido para a variável
	Source      string `json:"source"`           // rules, claude, codex (ou rules+claude…)
	Reason      string `json:"reason,omitempty"` // do modelo
	Context     string `json:"context"`          // a linha, com o segredo tapado
	Description string `json:"description"`      // a descrição nova
	Body        string `json:"body"`             // o corpo novo, com a referência
	secret      string
}

type secretScanReply struct {
	Findings   []secretFinding `json:"findings"`
	Notes      int             `json:"notes"`
	Engine     string          `json:"engine,omitempty"` // quem leu ("" = só as regras)
	ModelError string          `json:"model_error,omitempty"`
}

// secretBook guarda os achados da última procura de cada instância.
type secretBook struct {
	mu sync.Mutex
	m  map[string]map[string]*secretFinding
}

func (b *secretBook) put(inst string, fs []*secretFinding) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[string]map[string]*secretFinding{}
	}
	m := map[string]*secretFinding{}
	for _, f := range fs {
		m[f.ID] = f
	}
	b.m[inst] = m
}

func (b *secretBook) get(inst, id string) (*secretFinding, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f, ok := b.m[inst][id]
	if !ok {
		return nil, false
	}
	c := *f
	return &c, true
}

var envVarRE = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{1,63}$`)

// secretRef é o texto que fica na nota no lugar do segredo.
func secretRef(v string) string { return "na variável de ambiente `" + v + "`" }

// secretMarker é o que fica no histórico, no lixo, nas propostas e nos resumos.
func secretMarker(v string) string { return "[segredo → variável de ambiente " + v + "]" }

var kindVar = map[string]string{
	"github-token": "GITHUB_TOKEN", "api-key": "API_KEY", "aws-key": "AWS_ACCESS_KEY_ID", "slack-token": "SLACK_TOKEN",
	"jwt": "JWT", "private-key": "PRIVATE_KEY", "url-password": "PASSWORD", "azure-pat": "ADO_PAT", "password": "PASSWORD",
	"token": "TOKEN", "connection-string": "CONNECTION_STRING",
}

// suggestVar: o nome da nota em maiúsculas e o tipo do segredo.
func suggestVar(note, kind string) string {
	k := kindVar[kind]
	if k == "" {
		k = "SECRET"
	}
	base := strings.ToUpper(strings.ReplaceAll(note, "-", "_"))
	v := base + "_" + k
	if len(v) > 64 {
		v = strings.TrimRight(v[:64], "_")
	}
	return v
}

// secretContext é a linha do segredo, tapado, com um tamanho razoável.
func secretContext(text, secret string) string {
	i := strings.Index(text, secret)
	if i < 0 {
		return ""
	}
	start := strings.LastIndex(text[:i], "\n") + 1
	end := len(text)
	if j := strings.Index(text[i+len(secret):], "\n"); j >= 0 {
		end = i + len(secret) + j
	}
	line := strings.ReplaceAll(text[start:end], secret, memory.MaskSecret(secret))
	return clip(strings.TrimSpace(line), 240)
}

type noteRef struct {
	project string
	sc      memory.Scope
	n       memory.Note
}

// memSecretsScan: memory.secrets.scan {engine?, model?, effort?}.
func (h *Hub) memSecretsScan(inst string, data []byte) ([]byte, error) {
	var req struct {
		Engine string `json:"engine"` // "" = só as regras; claude; codex
		Model  string `json:"model"`
		Effort string `json:"effort"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var notes []noteRef
	if err := h.eachNote(inst, func(project string, sc memory.Scope, n memory.Note) {
		notes = append(notes, noteRef{project, sc, n})
	}); err != nil {
		return nil, err
	}
	out := secretScanReply{Notes: len(notes)}
	type k struct{ project, note, secret string }
	found := map[k]*secretFinding{}
	var order []*secretFinding
	add := func(r noteRef, secret, kind, source, v, reason string) {
		key := k{r.project, r.n.Name, secret}
		if f, ok := found[key]; ok {
			if source != "rules" && !strings.Contains(f.Source, source) {
				f.Source += "+" + source
			}
			if envVarRE.MatchString(v) {
				f.Var = v // o nome do modelo é melhor do que o das regras
			}
			if f.Reason == "" {
				f.Reason = reason
			}
			return
		}
		if !envVarRE.MatchString(v) {
			v = suggestVar(r.n.Name, kind)
		}
		f := &secretFinding{Project: r.project, Note: r.n.Name, Version: r.n.Version, Kind: kind, Masked: memory.MaskSecret(secret), Length: len([]rune(secret)),
			Var: v, Source: source, Reason: reason, Context: secretContext(r.n.Description+"\n"+r.n.Body, secret), secret: secret}
		found[key] = f
		order = append(order, f)
	}
	for _, r := range notes {
		for _, s := range memory.FindSecrets(r.n.Description + "\n" + r.n.Body) {
			add(r, s.Value, s.Kind, "rules", "", "")
		}
	}
	if req.Engine != "" {
		engine, err := h.secretsByModel(inst, req.Engine, req.Model, req.Effort, notes, func(project, note, secret, kind, v, reason, engine string) {
			for _, r := range notes {
				if r.project == project && r.n.Name == note && len(secret) >= memory.MinSecret && strings.Contains(r.n.Description+"\n"+r.n.Body, secret) {
					add(r, secret, kind, engine, v, reason)
				}
			}
		})
		out.Engine = engine
		if err != nil {
			out.ModelError = err.Error()
		}
	}
	// O mesmo segredo em várias notas fica com o mesmo nome; nomes diferentes
	// para segredos diferentes.
	byValue, used := map[string]string{}, map[string]string{}
	for _, f := range order {
		if v, ok := byValue[f.secret]; ok {
			f.Var = v
			continue
		}
		base, v := f.Var, f.Var
		for i := 2; used[v] != "" && used[v] != f.secret; i++ {
			v = fmt.Sprintf("%s_%d", base, i)
		}
		f.Var, byValue[f.secret], used[v] = v, v, f.secret
	}
	for i, f := range order {
		f.ID = fmt.Sprintf("s%d", i+1)
		r := notes[0]
		for _, x := range notes {
			if x.project == f.Project && x.n.Name == f.Note {
				r = x
			}
		}
		f.Description = strings.ReplaceAll(r.n.Description, f.secret, secretRef(f.Var))
		f.Body = strings.ReplaceAll(r.n.Body, f.secret, secretRef(f.Var))
		out.Findings = append(out.Findings, *f)
	}
	h.secrets.put(inst, order)
	h.cfg.Log.Printf("assessment: %d segredo(s) em %d nota(s) (leitor: %s)", len(order), len(notes), firstSet(out.Engine, "só regras"))
	return reply(out)
}

func firstSet(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// secretsByModel pede ao modelo os segredos das notas, em bocados. Com o
// Claude a falhar (limite, erro), tenta o Codex, se o hub o tiver.
func (h *Hub) secretsByModel(inst, engine, model, effort string, notes []noteRef, add func(project, note, secret, kind, v, reason, engine string)) (string, error) {
	cfg, err := h.cfg.Memory.ExtractConfig(inst)
	if err != nil {
		return "", err
	}
	try := func(engine, model, effort string) error {
		ask := askReq{Engine: engine, Model: model, Effort: effort, Project: Project{Instance: inst}, Timeout: secretsTimeout}
		if engine == EngineClaude && ask.Model == "" {
			ask.Model = extractModel
		}
		for _, chunk := range secretChunks(notes) {
			ask.Prompt = secretsPrompt(chunk)
			text, err := h.askModel(context.Background(), ask)
			if err != nil {
				return err
			}
			got, err := parseSecrets(text)
			if err != nil {
				return err
			}
			for _, s := range got {
				add(s.Project, s.Note, s.Secret, s.Kind, s.Var, s.Reason, engine)
			}
		}
		return nil
	}
	switch engine {
	case EngineCodex:
		if h.cfg.Codex == nil {
			return "", errors.New("este hub não tem o Codex (arranque-o com --codex)")
		}
		return EngineCodex, try(EngineCodex, firstSet(model, cfg.CodexModel), firstSet(effort, cfg.CodexEffort))
	case EngineClaude:
		var err error
		if h.cfg.Backend != nil {
			if err = try(EngineClaude, firstSet(model, cfg.ClaudeModel), firstSet(effort, cfg.ClaudeEffort)); err == nil {
				return EngineClaude, nil
			}
		} else {
			err = errors.New("este hub não tem o Claude")
		}
		if h.cfg.Codex == nil {
			return EngineClaude, err
		}
		h.cfg.Log.Printf("assessment: o Claude falhou (%v); a tentar o Codex", err)
		if err2 := try(EngineCodex, cfg.CodexModel, cfg.CodexEffort); err2 != nil {
			return EngineCodex, fmt.Errorf("o Claude falhou (%v) e o Codex também (%v)", err, err2)
		}
		return EngineCodex, nil
	}
	return "", fmt.Errorf("motor desconhecido %q", engine)
}

func secretChunks(notes []noteRef) [][]noteRef {
	var out [][]noteRef
	var cur []noteRef
	size := 0
	for _, r := range notes {
		n := len(r.n.Description) + len(r.n.Body) + 100
		if size+n > secretsChunk && len(cur) > 0 {
			out = append(out, cur)
			cur, size = nil, 0
		}
		cur = append(cur, r)
		size += n
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func secretsPrompt(notes []noteRef) string {
	var b strings.Builder
	b.WriteString(`You check the notes of the user's COMPILOT memory for secrets that were written into them by mistake: passwords, tokens, API keys, personal access tokens, private keys, connection strings with a password, session cookies, recovery codes.
A note that only says WHERE a secret is kept (the name of an environment variable, a vault entry, a file path) is fine: that is not a secret. Account names, hostnames, URLs without credentials and hashes of commits are not secrets either.
For each secret VALUE you find, copy it exactly, character by character, as it is in the note (it is used to find and remove it), and give a name for the environment variable that will hold it: UPPER_SNAKE_CASE, at most 64 characters, saying what it is (for example ADO_PAT, HETZNER_RELAY_SSH_PASSWORD, OPENAI_API_KEY).
Do not use any tools: everything you need is below.

`)
	for _, r := range notes {
		fmt.Fprintf(&b, "<note project=%q name=%q>\n%s\n\n%s\n</note>\n", r.project, r.n.Name, r.n.Description, r.n.Body)
	}
	b.WriteString(`
Reply with ONLY one JSON object and no other text (an empty list is a good answer):
{"secrets": [{"project": "the project attribute of the note", "note": "the name of the note", "secret": "the exact value", "kind": "password" | "token" | "api-key" | "private-key" | "connection-string" | "other", "var": "ENV_VAR_NAME", "reason": "one sentence in European Portuguese"}]}
`)
	return b.String()
}

type modelSecret struct {
	Project string `json:"project"`
	Note    string `json:"note"`
	Secret  string `json:"secret"`
	Kind    string `json:"kind"`
	Var     string `json:"var"`
	Reason  string `json:"reason"`
}

func parseSecrets(text string) ([]modelSecret, error) {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j < i {
		return nil, fmt.Errorf("o leitor não devolveu JSON: %s", clip(text, 200))
	}
	var r struct {
		Secrets []modelSecret `json:"secrets"`
	}
	if err := json.Unmarshal([]byte(text[i:j+1]), &r); err != nil {
		return nil, fmt.Errorf("resposta ilegível do leitor: %v", err)
	}
	for k := range r.Secrets {
		r.Secrets[k].Var = strings.ToUpper(strings.TrimSpace(r.Secrets[k].Var))
		r.Secrets[k].Kind = strings.ToLower(strings.TrimSpace(r.Secrets[k].Kind))
	}
	return r.Secrets, nil
}

// memSecretsList: memory.secrets.list → os achados que faltam aplicar, com o
// texto refeito da nota atual (depois de aplicar um, os outros mudam).
func (h *Hub) memSecretsList(inst string, _ []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	h.secrets.mu.Lock()
	var fs []*secretFinding
	for _, f := range h.secrets.m[inst] {
		fs = append(fs, f)
	}
	h.secrets.mu.Unlock()
	out := []secretFinding{}
	for _, f := range fs {
		c := *f
		if sc, err := h.memScope(inst, f.Project); err == nil {
			if n, err := h.cfg.Memory.Read(inst, sc, f.Note); err == nil && strings.Contains(n.Description+"\n"+n.Body, f.secret) {
				c.Version = n.Version
				c.Description = strings.ReplaceAll(n.Description, f.secret, secretRef(f.Var))
				c.Body = strings.ReplaceAll(n.Body, f.secret, secretRef(f.Var))
				c.Context = secretContext(n.Description+"\n"+n.Body, f.secret)
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].ID, out[j].ID
		if len(a) != len(b) {
			return len(a) < len(b)
		}
		return a < b
	})
	return reply(map[string]any{"findings": out})
}

// memSecretsTake: memory.secrets.take {id} → {value}.
func (h *Hub) memSecretsTake(inst string, data []byte) ([]byte, error) {
	var req struct {
		ID string `json:"id"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	f, ok := h.secrets.get(inst, req.ID)
	if !ok {
		return nil, errors.New("achado desconhecido: procura de novo")
	}
	h.cfg.Log.Printf("assessment: a app pediu o valor do segredo da nota %s (para a variável de ambiente)", f.Note)
	return reply(map[string]string{"value": f.secret})
}

// memSecretsApply: memory.secrets.apply {id, var, body?, description?}.
// Só depois de a variável existir na máquina do COMPILOT.
func (h *Hub) memSecretsApply(inst string, data []byte) ([]byte, error) {
	var req struct {
		ID          string  `json:"id"`
		Var         string  `json:"var"`
		Body        *string `json:"body"`
		Description *string `json:"description"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if !envVarRE.MatchString(req.Var) {
		return nil, errors.New("nome de variável inválido: maiúsculas, dígitos e _, até 64")
	}
	f, ok := h.secrets.get(inst, req.ID)
	if !ok {
		return nil, errors.New("achado desconhecido: procura de novo")
	}
	sc, err := h.memScope(inst, f.Project)
	if err != nil {
		return nil, err
	}
	n, err := h.cfg.Memory.Read(inst, sc, f.Note)
	if err != nil {
		return nil, err
	}
	if n.Version != f.Version {
		return nil, fmt.Errorf("%w: a nota mudou desde a procura; procura de novo", memory.ErrConflict)
	}
	next := n
	next.Description = strings.ReplaceAll(n.Description, f.secret, secretRef(req.Var))
	next.Body = strings.ReplaceAll(n.Body, f.secret, secretRef(req.Var))
	if req.Description != nil {
		next.Description = *req.Description
	}
	if req.Body != nil {
		next.Body = *req.Body
	}
	if strings.Contains(next.Description+next.Body, f.secret) {
		return nil, errors.New("o texto novo ainda tem o segredo")
	}
	o := memory.Origin{Author: AuthorAssessment, Why: "segredo passado para a variável de ambiente " + req.Var}
	if _, err := h.cfg.Memory.Update(inst, sc, next, n.Version, o); err != nil {
		return nil, err
	}
	res, err := h.cfg.Memory.RedactSecret(inst, f.secret, secretMarker(req.Var), o)
	if err != nil {
		return nil, fmt.Errorf("a nota já refere a variável, mas tirar o segredo do resto da memória falhou: %w", err)
	}
	// Os achados do mesmo segredo ficam resolvidos; os outros da mesma nota
	// passam a apontar para a versão nova.
	h.secrets.mu.Lock()
	for id, x := range h.secrets.m[inst] {
		if x.secret == f.secret {
			delete(h.secrets.m[inst], id)
		}
	}
	for _, x := range h.secrets.m[inst] {
		xs, err := h.memScope(inst, x.Project)
		if err != nil {
			continue
		}
		if cur, err := h.cfg.Memory.Read(inst, xs, x.Note); err == nil && strings.Contains(cur.Description+"\n"+cur.Body, x.secret) {
			x.Version = cur.Version
		}
	}
	h.secrets.mu.Unlock()
	sort.Strings(res.Notes)
	h.cfg.Log.Printf("assessment: segredo da nota %s passou para a variável %s (notas %d, diário %d, propostas %d, resumos %d)", f.Note, req.Var, len(res.Notes)+1, res.Journal, res.Proposals, res.Sessions)
	return reply(map[string]any{"note": f.Note, "var": req.Var, "redacted": res})
}
