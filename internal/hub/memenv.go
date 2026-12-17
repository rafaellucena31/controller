package hub

import (
	"regexp"
	"sort"
	"strings"

	"github.com/rafaellucena31/controller/internal/memory"
)

// Variáveis de ambiente na memória. A app manda só os NOMES das variáveis da
// máquina do COMPILOT (os valores nunca saem de lá) e o hub diz que notas da
// instância referem cada um, e que nomes a memória refere sem que a variável
// exista nessa máquina.

// envRef é uma nota que refere uma variável.
type envRef struct {
	Project     string `json:"project,omitempty"` // "" = empresa
	Note        string `json:"note"`
	Description string `json:"description"`
}

type envRefsReply struct {
	// Refs: para cada nome recebido que aparece na memória, as notas.
	Refs map[string][]envRef `json:"refs"`
	// Missing: nomes que a memória refere como variável e que não vieram na lista.
	Missing map[string][]envRef `json:"missing"`
}

// envNameRE são os nomes aceites (os do Windows são mais soltos, mas estes
// cobrem o que se escreve numa nota).
var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{1,127}$`)

// envMentionREs encontram nomes de variáveis escritos como variáveis: $env:X,
// %X%, GetEnvironmentVariable('X'), $X numa linha de shell, e `X` em
// maiúsculas com _ numa linha que fala em variável ou ambiente.
var (
	envDollarRE = regexp.MustCompile(`(?i)\$env:([A-Za-z_][A-Za-z0-9_]*)`)
	envPctRE    = regexp.MustCompile(`%([A-Za-z_][A-Za-z0-9_]*)%`)
	envGetRE    = regexp.MustCompile(`(?i)GetEnvironmentVariable\(\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]`)
	envTickRE   = regexp.MustCompile("`([A-Z][A-Z0-9]*_[A-Z0-9_]+)`")
	envLineRE   = regexp.MustCompile(`(?i)vari[aá]ve(l|is)|\benv\b|ambiente|environment`)
)

// envMentions são os nomes que um texto refere como variáveis de ambiente.
func envMentions(text string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(n string) {
		k := strings.ToUpper(n)
		if !seen[k] && envNameRE.MatchString(n) {
			seen[k] = true
			out = append(out, n)
		}
	}
	for _, re := range []*regexp.Regexp{envDollarRE, envPctRE, envGetRE} {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			add(m[1])
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if !envLineRE.MatchString(line) {
			continue
		}
		for _, m := range envTickRE.FindAllStringSubmatch(line, -1) {
			add(m[1])
		}
	}
	return out
}

// refersTo diz se o texto refere a variável name: o nome tal e qual, como
// palavra inteira, ou em qualquer caixa quando escrito como variável.
func refersTo(text, name string, mentioned map[string]bool) bool {
	if mentioned[strings.ToUpper(name)] {
		return true
	}
	re := regexp.MustCompile(`(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(name) + `([^A-Za-z0-9_]|$)`)
	return re.MatchString(text)
}

// eachNote chama f para cada nota da instância (empresa e projetos), com o corpo.
func (h *Hub) eachNote(inst string, f func(project string, sc memory.Scope, n memory.Note)) error {
	scopes := []string{""}
	for _, p := range h.cfg.Store.Projects(inst) {
		scopes = append(scopes, p.ID)
	}
	for _, project := range scopes {
		sc, err := h.memScope(inst, project)
		if err != nil {
			return err
		}
		notes, err := h.cfg.Memory.List(inst, sc)
		if err != nil {
			return err
		}
		for _, meta := range notes {
			n, err := h.cfg.Memory.Read(inst, sc, meta.Name)
			if err != nil {
				continue
			}
			f(project, sc, n)
		}
	}
	return nil
}

// memEnvRefs: memory.envrefs {names: [...]} → envRefsReply.
func (h *Hub) memEnvRefs(inst string, data []byte) ([]byte, error) {
	var req struct {
		Names []string `json:"names"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var names []string
	have := map[string]bool{}
	for _, n := range req.Names {
		if envNameRE.MatchString(n) && len(n) >= 2 && !have[strings.ToUpper(n)] {
			have[strings.ToUpper(n)] = true
			names = append(names, n)
		}
	}
	out := envRefsReply{Refs: map[string][]envRef{}, Missing: map[string][]envRef{}}
	err := h.eachNote(inst, func(project string, _ memory.Scope, n memory.Note) {
		text := n.Description + "\n" + n.Body
		ref := envRef{Project: project, Note: n.Name, Description: n.Description}
		mentioned := map[string]bool{}
		for _, m := range envMentions(text) {
			mentioned[strings.ToUpper(m)] = true
			if !have[strings.ToUpper(m)] {
				out.Missing[m] = append(out.Missing[m], ref)
			}
		}
		for _, name := range names {
			if refersTo(text, name, mentioned) {
				out.Refs[name] = append(out.Refs[name], ref)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	for _, m := range []map[string][]envRef{out.Refs, out.Missing} {
		for k := range m {
			sort.Slice(m[k], func(i, j int) bool { return m[k][i].Project+"/"+m[k][i].Note < m[k][j].Project+"/"+m[k][j].Note })
		}
	}
	return reply(out)
}
