package memshare

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rafaellucena31/controller/internal/memory"
)

// Limites do contrato. O relay e o hub que consome aplicam-nos antes de ler.
const (
	MaxBlob           = 8 << 20   // um pacote cifrado
	MaxManifest       = 256 << 10 // o manifesto cifrado
	MaxConnectorPlain = 64 << 20  // todos os pacotes de um conector, descomprimidos
	MaxConnectorNotes = 20000     // notas de um conector
	MaxProjectName    = 80        // caracteres do nome de um projeto
	MaxConnectorName  = 80        // caracteres do nome de um conector
)

// CompanyProject é o id do pacote da empresa (os projetos do hub são hex).
const CompanyProject = "empresa"

var (
	ErrTooLarge = errors.New("memshare: passa do limite")
	ErrSum      = errors.New("memshare: o pacote não é o que o manifesto diz")
	ErrManifest = errors.New("memshare: manifesto inválido")
)

// Package é o conteúdo em claro do pacote de um projeto.
type Package struct {
	V       int           `json:"v"`
	Project string        `json:"project"`
	Notes   []memory.Note `json:"notes"`
}

// Rejected é uma nota que ficou de fora à entrada, e porquê.
type Rejected struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

var (
	projectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	versionRE = regexp.MustCompile(`^[0-9a-f]{16}$`)
	hashRE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// EncodePackage monta o pacote em claro de um projeto, sempre com os mesmos
// bytes para as mesmas notas (ordenadas pelo nome), e devolve o SHA-256 dele:
// é o que se compara para saber se algo mudou, e o que o manifesto leva.
func EncodePackage(project string, notes []memory.Note) ([]byte, string, error) {
	if !projectRE.MatchString(project) {
		return nil, "", fmt.Errorf("%w: id de projeto %q", ErrFormat, project)
	}
	ns := append([]memory.Note(nil), notes...)
	sort.Slice(ns, func(i, j int) bool { return ns[i].Name < ns[j].Name })
	if ns == nil {
		ns = []memory.Note{}
	}
	plain, err := json.Marshal(Package{V: FormatVersion, Project: project, Notes: ns})
	if err != nil {
		return nil, "", err
	}
	return plain, Sum(plain), nil
}

// Sum é o SHA-256 de um pacote em claro, em hex.
func Sum(plain []byte) string {
	h := sha256.Sum256(plain)
	return hex.EncodeToString(h[:])
}

// SealPackage comprime e cifra um pacote em claro.
func SealPackage(k Keys, conn, project string, plain []byte) ([]byte, error) {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	if _, err := gz.Write(plain); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	blob, err := Seal(k, conn, KindPackage, project, b.Bytes())
	if err != nil {
		return nil, err
	}
	if len(blob) > MaxBlob {
		return nil, fmt.Errorf("%w: o pacote de %s tem %d bytes cifrado (máximo %d)", ErrTooLarge, project, len(blob), MaxBlob)
	}
	return blob, nil
}

// OpenPackage decifra, descomprime (no máximo maxPlain bytes) e valida o
// pacote de um projeto, como se viesse de um estranho: confere que é o que o
// manifesto diz (sum) e deixa de fora as notas inválidas ou repetidas, que
// devolve à parte. Devolve também quantos bytes o pacote tinha em claro.
func OpenPackage(k Keys, conn, project string, blob []byte, sum string, maxPlain int64) ([]memory.Note, []Rejected, int64, error) {
	if len(blob) > MaxBlob {
		return nil, nil, 0, ErrTooLarge
	}
	gzBytes, err := Open(k, conn, KindPackage, project, blob)
	if err != nil {
		return nil, nil, 0, err
	}
	plain, err := gunzip(gzBytes, maxPlain)
	if err != nil {
		return nil, nil, 0, err
	}
	if Sum(plain) != sum {
		return nil, nil, 0, ErrSum
	}
	// As notas são lidas uma a uma: o encoding/json trocaria em silêncio bytes
	// que não são UTF-8 por U+FFFD, e uma nota assim tem de ficar de fora.
	var p struct {
		V       int               `json:"v"`
		Project string            `json:"project"`
		Notes   []json.RawMessage `json:"notes"`
	}
	dec := json.NewDecoder(bytes.NewReader(plain))
	if err := dec.Decode(&p); err != nil || dec.More() {
		return nil, nil, 0, fmt.Errorf("%w: pacote mal formado", ErrFormat)
	}
	if p.V != FormatVersion || p.Project != project {
		return nil, nil, 0, fmt.Errorf("%w: pacote de outra versão ou de outro projeto", ErrFormat)
	}
	var ok []memory.Note
	var bad []Rejected
	seen := map[string]bool{}
	for _, raw := range p.Notes {
		var n memory.Note
		if err := json.Unmarshal(raw, &n); err != nil {
			bad = append(bad, Rejected{Reason: "nota mal formada"})
			continue
		}
		if !utf8.Valid(raw) {
			bad = append(bad, Rejected{Name: clip(n.Name, 64), Reason: "texto que não é UTF-8"})
			continue
		}
		if reason := checkNote(n); reason != "" {
			bad = append(bad, Rejected{Name: clip(n.Name, 64), Reason: reason})
			continue
		}
		if seen[n.Name] {
			bad = append(bad, Rejected{Name: n.Name, Reason: "nome repetido"})
			continue
		}
		seen[n.Name] = true
		ok = append(ok, n)
	}
	// Uma nota repetida fica de fora por inteiro: não se sabe qual das duas vale.
	if len(bad) > 0 {
		dup := map[string]bool{}
		for _, r := range bad {
			if r.Reason == "nome repetido" {
				dup[r.Name] = true
			}
		}
		kept := ok[:0]
		for _, n := range ok {
			if dup[n.Name] {
				bad = append(bad, Rejected{Name: n.Name, Reason: "nome repetido"})
				continue
			}
			kept = append(kept, n)
		}
		ok = kept
	}
	return ok, bad, int64(len(plain)), nil
}

// gunzip descomprime até max bytes: um pacote maior (uma bomba de gzip) é
// recusado sem ser lido até ao fim.
func gunzip(b []byte, max int64) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("%w: gzip", ErrFormat)
	}
	gz.Multistream(false)
	out, err := io.ReadAll(io.LimitReader(gz, max+1))
	if err != nil {
		return nil, fmt.Errorf("%w: gzip", ErrFormat)
	}
	if int64(len(out)) > max {
		return nil, ErrTooLarge
	}
	return out, nil
}

// checkNote valida uma nota que veio de outro hub: as regras da memória, mais
// texto limpo na descrição (que aparece em listas) e a versão no formato certo.
func checkNote(n memory.Note) string {
	if err := n.Validate(); err != nil {
		return strings.TrimPrefix(err.Error(), memory.ErrInvalid.Error()+": ")
	}
	if !cleanLine(n.Description) {
		return "a descrição tem caracteres de controlo"
	}
	if !versionRE.MatchString(n.Version) {
		return "versão inválida"
	}
	return ""
}

// cleanLine diz se s é uma linha de texto sem surpresas: UTF-8 válido, sem
// caracteres de controlo, separadores de linha Unicode ou formatação
// bidirecional (que mudam o que se vê numa lista).
func cleanLine(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		switch {
		case unicode.IsControl(r), r == ' ', r == ' ', r == '\u0085':
			return false
		case r >= '‪' && r <= '‮', r >= '⁦' && r <= '⁩', r == '‎', r == '‏', r == '؜':
			return false
		}
	}
	return true
}

func clip(s string, n int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
