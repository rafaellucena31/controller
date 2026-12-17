package memory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Segredos nas notas: encontrar o pedaço exato (para o passar para uma
// variável de ambiente) e tirá-lo de todo o lado onde a memória o guardou.

// SecretSpan é um segredo encontrado num texto: Value aparece tal e qual em
// text[Start:End].
type SecretSpan struct {
	Kind  string
	Value string
	Start int
	End   int
}

var secretRules = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"private-key", regexp.MustCompile(`(-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]+?-----END [A-Z ]*PRIVATE KEY-----)`)},
	{"github-token", regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{50,})`)},
	{"api-key", regexp.MustCompile(`\b(sk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,})`)},
	{"aws-key", regexp.MustCompile(`\b(AKIA[0-9A-Z]{16})\b`)},
	{"slack-token", regexp.MustCompile(`\b(xox[abprs]-[A-Za-z0-9-]{10,})`)},
	{"jwt", regexp.MustCompile(`\b(eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})`)},
	{"url-password", regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:([^/\s@]{3,})@`)},
	{"azure-pat", regexp.MustCompile(`\b([a-z2-7]{52})\b`)},
	{"password", regexp.MustCompile("(?i)\\b(?:password|passwd|pwd|senha|palavra-passe|client[_-]?secret|secret|token|api[_-]?key|apikey|access[_-]?key|pat)\\b[\"']?\\s*[:=]\\s*[\"'`]?([^\\s\"'`,;)]{6,})")},
}

var (
	envRefRE  = regexp.MustCompile(`^(\$env:|\$\{?[A-Za-z_]|%[A-Za-z_][A-Za-z0-9_]*%)`)
	envNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
)

// looksLikeValue separa um valor de segredo de uma referência ou de uma
// palavra: «password: $env:X», «token: ADO_PAT», «senha: guardada» não são
// segredos; «password: Xk9-2fq!» é.
func looksLikeValue(v string) bool {
	if envRefRE.MatchString(v) || strings.HasPrefix(v, "<") || strings.HasPrefix(v, "[") || strings.ContainsAny(v, `\/`) {
		return false
	}
	if envNameRE.MatchString(v) && strings.Contains(v, "_") {
		return false // o nome de uma variável
	}
	if strings.Trim(v, "*x•.") == "" {
		return false // tapado
	}
	var lower, upperInside, digit, symbol bool
	for i, r := range []rune(v) {
		switch {
		case unicode.IsLower(r):
			lower = true
		case unicode.IsUpper(r):
			upperInside = upperInside || i > 0
		case unicode.IsDigit(r):
			digit = true
		case !strings.ContainsRune("-_.", r):
			symbol = true
		}
	}
	// Uma palavra («guardada», «Cofre», «no-cofre») não conta.
	return digit || symbol || (lower && upperInside)
}

// FindSecrets devolve os segredos de um texto, por ordem, sem sobreposições.
func FindSecrets(text string) []SecretSpan {
	var out []SecretSpan
	for _, r := range secretRules {
		for _, m := range r.re.FindAllStringSubmatchIndex(text, -1) {
			start, end := m[2], m[3]
			v := text[start:end]
			if r.kind == "password" || r.kind == "url-password" {
				v = strings.TrimRight(v, ".:")
				end = start + len(v)
				if !looksLikeValue(v) {
					continue
				}
			}
			out = append(out, SecretSpan{Kind: r.kind, Value: v, Start: start, End: end})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	var keep []SecretSpan
	for _, s := range out {
		if len(keep) > 0 && s.Start < keep[len(keep)-1].End {
			continue // sobrepõe-se ao anterior (as regras mais específicas vêm primeiro)
		}
		keep = append(keep, s)
	}
	return keep
}

// MinSecret é o tamanho mínimo de um segredo a tirar da memória: abaixo
// disto a substituição apanharia texto normal.
const MinSecret = 6

// RedactResult diz onde o segredo foi tirado.
type RedactResult struct {
	Notes     []string `json:"notes"` // scope/nome das notas alteradas
	Journal   int      `json:"journal"`
	Proposals int      `json:"proposals"`
	Sessions  int      `json:"sessions"`
}

// RedactSecret tira secret de toda a memória da instância e põe marker no
// lugar: nas notas (cada uma como uma alteração normal, com o autor o), no
// diário (que é também o histórico e o lixo), nas propostas e no estado das
// conversas (resumos). Tudo com o lock da instância; os ficheiros são
// reescritos de forma atómica. Depois disto, o segredo só fica fora da
// memória (por exemplo nas conversas guardadas pelo Claude ou pelo Codex).
func (s *Store) RedactSecret(inst, secret, marker string, o Origin) (RedactResult, error) {
	var res RedactResult
	if len(secret) < MinSecret {
		return res, fmt.Errorf("%w: segredo demasiado curto para o tirar com segurança", ErrInvalid)
	}
	if strings.Contains(marker, secret) {
		return res, fmt.Errorf("%w: o texto novo contém o segredo", ErrInvalid)
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return res, err
	}
	defer unlock()

	// 1. As notas, empresa e projetos.
	scopes := []Scope{{}}
	if ents, err := os.ReadDir(filepath.Join(s.instDir(key), "projects")); err == nil {
		for _, e := range ents {
			if e.IsDir() && projectRE.MatchString(e.Name()) {
				scopes = append(scopes, ProjectScope(e.Name()))
			}
		}
	}
	for _, sc := range scopes {
		notes, err := s.listLocked(key, sc)
		if err != nil {
			return res, err
		}
		for _, meta := range notes {
			n, err := s.readLocked(key, sc, meta.Name)
			if err != nil || !strings.Contains(n.Description+"\n"+n.Body, secret) {
				continue
			}
			next := n
			next.Description = strings.ReplaceAll(n.Description, secret, marker)
			next.Body = strings.ReplaceAll(n.Body, secret, marker)
			if _, err := s.updateLocked(key, sc, next, n.Version, o); err != nil {
				return res, fmt.Errorf("nota %s: %w", n.Name, err)
			}
			res.Notes = append(res.Notes, sc.Project+"/"+n.Name)
		}
	}

	// 2. O diário (histórico e lixo): só as linhas que o têm mudam.
	jp := s.journalPath(key)
	if b, err := os.ReadFile(jp); err == nil {
		lines := bytes.SplitAfter(b, []byte("\n"))
		changed := 0
		for i, line := range lines {
			out, ok, err := redactJSON(line, secret, marker)
			if err != nil {
				return res, fmt.Errorf("diário, linha %d: %w", i+1, err)
			}
			if ok {
				lines[i] = append(out, '\n')
				changed++
			}
		}
		if changed > 0 {
			if err := writeAtomic(filepath.Join(s.root, "tmp"), jp, bytes.Join(lines, nil)); err != nil {
				return res, err
			}
		}
		res.Journal = changed
	} else if !errors.Is(err, os.ErrNotExist) {
		return res, err
	}

	// 3. Propostas e estado das conversas: um JSON por ficheiro.
	for _, d := range []struct {
		dir string
		n   *int
	}{{s.reviewDir(key), &res.Proposals}, {filepath.Join(s.instDir(key), "sessions"), &res.Sessions}} {
		ents, err := os.ReadDir(d.dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return res, err
		}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			p := filepath.Join(d.dir, e.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				return res, err
			}
			out, ok, err := redactJSON(b, secret, marker)
			if err != nil {
				return res, fmt.Errorf("%s: %w", e.Name(), err)
			}
			if ok {
				if err := writeAtomic(filepath.Join(s.root, "tmp"), p, out); err != nil {
					return res, err
				}
				*d.n++
			}
		}
	}
	return res, nil
}

// redactJSON troca secret por marker em todos os textos de um documento JSON
// (lido e escrito de novo, para o segredo escapado também ser apanhado).
// ok diz se mudou alguma coisa; uma linha vazia fica como está.
func redactJSON(b []byte, secret, marker string) ([]byte, bool, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, false, nil
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		if bytes.Contains(b, []byte(secret)) {
			return nil, false, err // não se pode deixar o segredo num registo ilegível
		}
		return nil, false, nil
	}
	changed := false
	var walk func(x any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case string:
			if strings.Contains(t, secret) {
				changed = true
				return strings.ReplaceAll(t, secret, marker)
			}
		case map[string]any:
			for k, val := range t {
				t[k] = walk(val)
			}
		case []any:
			for i, val := range t {
				t[i] = walk(val)
			}
		}
		return x
	}
	v = walk(v)
	if !changed {
		return nil, false, nil
	}
	out, err := json.Marshal(v)
	return out, true, err
}

// MaskSecret mostra só o princípio e o fim de um segredo.
func MaskSecret(v string) string {
	r := []rune(v)
	switch {
	case len(r) <= 6:
		return strings.Repeat("•", len(r))
	case len(r) <= 12:
		return string(r[:2]) + "…" + string(r[len(r)-1:])
	default:
		return string(r[:4]) + "…" + string(r[len(r)-2:])
	}
}
