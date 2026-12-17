// Package memory guarda a memória do COMPILOT no hub: as notas de cada empresa
// (uma instância do COMPILOT) e de cada projeto dessa empresa. Cada nota é um
// ficheiro markdown com frontmatter, no formato da memória do Claude Code. O
// índice (a lista de notas com a descrição de cada uma) é gerado das notas e
// nunca é guardado, por isso não pode ficar diferente delas.
package memory

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Limites de uma nota.
const (
	MaxBody        = 32 << 10 // bytes do corpo
	MaxDescription = 150      // caracteres da descrição
)

// Types são os tipos de nota, os mesmos da memória do Claude Code.
var Types = []string{"user", "feedback", "project", "reference"}

var (
	// ErrInvalid marca um pedido mal formado: nome, descrição, tipo ou corpo.
	ErrInvalid = errors.New("pedido inválido")
	// ErrNotFound é uma nota que não existe.
	ErrNotFound = errors.New("a nota não existe")
	// ErrExists é criar uma nota com um nome já usado.
	ErrExists = errors.New("já existe uma nota com esse nome")
	// ErrConflict é alterar uma nota que mudou desde que foi lida.
	ErrConflict = errors.New("a nota mudou desde que foi lida: lê-a de novo")
	// ErrNoInstance é pedir memória sem instância (projetos legados).
	ErrNoInstance = errors.New("sem instância não há memória")
)

// Note é uma nota. Version é o hash do ficheiro e não é guardado nele: muda
// sempre que o conteúdo muda.
type Note struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Body        string `json:"body,omitempty"`
	Version     string `json:"version,omitempty"`
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// reserved são nomes que o Windows não deixa usar como ficheiro (com ou sem
// extensão), mais "memory", que é o nome do índice no Claude Code.
var reserved = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true, "memory": true}

func init() {
	for i := 1; i <= 9; i++ {
		reserved[fmt.Sprintf("com%d", i)] = true
		reserved[fmt.Sprintf("lpt%d", i)] = true
	}
}

// ValidName diz se name pode ser o nome de uma nota.
func ValidName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("%w: o nome tem de ter só minúsculas, algarismos e hífenes (até 64), e começar por letra ou algarismo", ErrInvalid)
	}
	if reserved[name] {
		return fmt.Errorf("%w: %q é um nome reservado", ErrInvalid, name)
	}
	return nil
}

// Validate confirma que a nota pode ser gravada.
func (n Note) Validate() error {
	if err := ValidName(n.Name); err != nil {
		return err
	}
	d := n.Description
	switch {
	case strings.TrimSpace(d) == "":
		return fmt.Errorf("%w: falta a descrição", ErrInvalid)
	case strings.ContainsAny(d, "\r\n"):
		return fmt.Errorf("%w: a descrição tem de ser uma só linha", ErrInvalid)
	case utf8.RuneCountInString(d) > MaxDescription:
		return fmt.Errorf("%w: a descrição passa de %d caracteres", ErrInvalid, MaxDescription)
	}
	ok := false
	for _, t := range Types {
		ok = ok || n.Type == t
	}
	if !ok {
		return fmt.Errorf("%w: o tipo tem de ser um de %s", ErrInvalid, strings.Join(Types, ", "))
	}
	if len(n.Body) > MaxBody {
		return fmt.Errorf("%w: o corpo passa de %d KB", ErrInvalid, MaxBody>>10)
	}
	if !utf8.ValidString(n.Body) {
		return fmt.Errorf("%w: o corpo não é UTF-8", ErrInvalid)
	}
	return nil
}

// Encode escreve a nota no formato do ficheiro.
func (n Note) Encode() []byte {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("name: " + n.Name + "\n")
	b.WriteString("description: " + strings.TrimSpace(n.Description) + "\n")
	b.WriteString("metadata:\n")
	b.WriteString("  type: " + n.Type + "\n")
	b.WriteString("---\n\n")
	body := strings.TrimRight(strings.ReplaceAll(n.Body, "\r\n", "\n"), "\n")
	if body != "" {
		b.WriteString(body + "\n")
	}
	return []byte(b.String())
}

// VersionOf é a versão de um ficheiro de nota: o hash do seu conteúdo.
func VersionOf(content []byte) string {
	h := sha256.Sum256(content)
	return hex.EncodeToString(h[:8])
}

// Decode lê um ficheiro de nota. Aceita o formato da memória do Claude Code
// (com campos a mais em metadata, ou type no topo) e ignora o que não conhece.
// Não valida: uma nota escrita à mão pode ter de ser corrigida antes de gravar.
func Decode(content []byte) (Note, error) {
	text := strings.ReplaceAll(string(content), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return Note{}, fmt.Errorf("%w: falta o frontmatter", ErrInvalid)
	}
	end := strings.Index(text[4:], "\n---")
	if end < 0 {
		return Note{}, fmt.Errorf("%w: o frontmatter não fecha", ErrInvalid)
	}
	head, rest := text[4:4+end], text[4+end+4:]
	if i := strings.IndexByte(rest, '\n'); i >= 0 {
		rest = rest[i+1:]
	} else {
		rest = ""
	}
	var n Note
	sc := bufio.NewScanner(strings.NewReader(head))
	for sc.Scan() {
		line := sc.Text()
		indented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
		key, val, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		val = unquote(strings.TrimSpace(val))
		switch {
		case !indented && key == "name":
			n.Name = val
		case !indented && key == "description":
			n.Description = val
		case key == "type": // em metadata ou no topo
			n.Type = val
		}
	}
	n.Body = strings.Trim(rest, "\n")
	n.Version = VersionOf(content)
	return n, nil
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}
