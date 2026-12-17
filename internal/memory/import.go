package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// ImportResult conta o que uma importação fez com cada ficheiro.
type ImportResult struct {
	Proposed []Proposal       // propostas novas em "Por rever"
	Same     []string         // já existiam iguais (nota ou proposta)
	Skipped  map[string]error // ficheiros que não deram uma nota válida
}

var secretRE = regexp.MustCompile(`(?i)` +
	`((password|passwd|senha|secret|token|api[_-]?key|pat)\s*[:=]\s*\S{6,})` +
	`|(gh[pousr]_[A-Za-z0-9]{20,})|(sk-[A-Za-z0-9_-]{20,})|(AKIA[0-9A-Z]{16})` +
	`|(\b[A-Fa-f0-9]{40,}\b)|(\b[A-Za-z0-9+/]{48,}={0,2})`)

// LooksSecret diz se um texto parece ter um segredo (password, token, chave).
// É uma heurística para chamar a atenção em "Por rever", não uma garantia.
func LooksSecret(text string) bool { return secretRE.MatchString(text) }

var badRun = regexp.MustCompile(`[^a-z0-9]+`)

// importName dá um nome válido a partir do nome de um ficheiro.
func importName(file string) string {
	n := strings.ToLower(strings.TrimSuffix(file, filepath.Ext(file)))
	n = strings.Trim(badRun.ReplaceAllString(n, "-"), "-")
	if len(n) > 64 {
		n = strings.TrimRight(n[:64], "-")
	}
	if reserved[n] {
		n += "-nota"
	}
	return n
}

// fitNote ajusta uma nota de fora às regras: nome do ficheiro, tipo
// conhecido, descrição numa linha e com o tamanho máximo.
func fitNote(file string, n Note) (Note, error) {
	n.Name = importName(file)
	ok := false
	for _, t := range Types {
		ok = ok || n.Type == t
	}
	if !ok {
		n.Type = "project"
	}
	d := strings.Join(strings.Fields(n.Description), " ")
	if d == "" {
		for _, line := range strings.Split(n.Body, "\n") {
			if line = strings.TrimSpace(strings.TrimLeft(line, "#-* ")); line != "" {
				d = line
				break
			}
		}
	}
	if utf8.RuneCountInString(d) > MaxDescription {
		d = string([]rune(d)[:MaxDescription-1]) + "…"
	}
	n.Description, n.Version = d, ""
	return n, n.Validate()
}

// Import propõe para sc as notas de uma pasta de memória (a do Claude Code,
// por exemplo). Nada é gravado: tudo vai para "Por rever". Pode ser repetida:
// o que já existe igual, como nota ou como proposta (pendente, aceite ou
// rejeitada), não volta a ser proposto. Não precisa da vez da instância nem
// confere o diário, por isso pode correr com o hub ligado.
func (s *Store) Import(inst string, sc Scope, dir string, o Origin) (ImportResult, error) {
	res := ImportResult{Skipped: map[string]error{}}
	key, err := InstanceKey(inst)
	if err != nil {
		return res, err
	}
	if _, err := s.dir(key, sc); err != nil {
		return res, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return res, err
	}
	notes, err := s.listLocked(key, sc)
	if err != nil {
		return res, err
	}
	current := map[string]string{} // nome -> versão
	for _, n := range notes {
		current[n.Name] = n.Version
	}
	props, err := s.proposalsLocked(key)
	if err != nil {
		return res, err
	}
	seen := map[string]bool{} // scope + nome + conteúdo já propostos
	sig := func(sc Scope, n Note) string { return sc.Project + "/" + n.Name + "/" + VersionOf(n.Encode()) }
	for _, p := range props {
		seen[sig(p.Scope, p.Note)] = true
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".md") && !strings.EqualFold(e.Name(), "MEMORY.md") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	for _, file := range files {
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			res.Skipped[file] = err
			continue
		}
		raw, err := Decode(b)
		if err != nil {
			res.Skipped[file] = err
			continue
		}
		n, err := fitNote(file, raw)
		if err != nil {
			res.Skipped[file] = err
			continue
		}
		version := VersionOf(n.Encode())
		if current[n.Name] == version || seen[sig(sc, n)] {
			res.Same = append(res.Same, file)
			continue
		}
		p := Proposal{Scope: sc, Action: ActCreate, Note: n, Origin: o, Reason: "importada de " + file}
		if base, ok := current[n.Name]; ok {
			p.Action, p.Base = ActUpdate, base
			p.Reason += " (difere da nota atual)"
		}
		if LooksSecret(n.Description + "\n" + n.Body) {
			p.Flags = append(p.Flags, FlagSecret)
		}
		p, err = s.Propose(inst, p)
		if err != nil {
			res.Skipped[file] = err
			continue
		}
		seen[sig(sc, n)] = true
		res.Proposed = append(res.Proposed, p)
	}
	return res, nil
}

// Summary é uma linha a dizer o resultado da importação.
func (r ImportResult) Summary() string {
	s := fmt.Sprintf("%d proposta(s) em \"Por rever\", %d já existiam", len(r.Proposed), len(r.Same))
	secret := 0
	for _, p := range r.Proposed {
		for _, f := range p.Flags {
			if f == FlagSecret {
				secret++
			}
		}
	}
	if secret > 0 {
		s += fmt.Sprintf(", %d com possível segredo", secret)
	}
	if len(r.Skipped) > 0 {
		s += fmt.Sprintf(", %d ignorada(s)", len(r.Skipped))
	}
	return s
}

// SkippedError junta os erros dos ficheiros ignorados, para mostrar.
func (r ImportResult) SkippedError() error {
	var errs []error
	for f, err := range r.Skipped {
		errs = append(errs, fmt.Errorf("%s: %w", f, err))
	}
	return errors.Join(errs...)
}
