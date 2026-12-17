package memshare

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// Manifest diz o que um conector publica: a geração (Seq), quando, e um
// pacote por projeto. Vai cifrado; o relay só lhe vê o tamanho.
type Manifest struct {
	V        int               `json:"v"`
	Seq      uint64            `json:"seq"`
	Time     time.Time         `json:"time"`
	Name     string            `json:"name"` // o nome que quem partilha deu ao conector
	Projects []ManifestProject `json:"projects"`
}

// ManifestProject é um projeto do manifesto.
type ManifestProject struct {
	ID    string `json:"id"`    // id do projeto no hub que partilha, ou CompanyProject
	Name  string `json:"name"`  // nome do projeto (texto de terceiros: só para mostrar)
	Notes int    `json:"notes"` // notas no pacote
	Blob  string `json:"blob"`  // nome do blob no relay (SHA-256 do cifrado)
	Size  int64  `json:"size"`  // bytes do blob cifrado
	Sum   string `json:"sum"`   // SHA-256 do pacote em claro
}

// SealManifest valida e cifra um manifesto.
func SealManifest(k Keys, conn string, m Manifest) ([]byte, error) {
	m.V = FormatVersion
	if err := m.Check(); err != nil {
		return nil, err
	}
	plain, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	blob, err := Seal(k, conn, KindManifest, "", plain)
	if err != nil {
		return nil, err
	}
	if len(blob) > MaxManifest {
		return nil, fmt.Errorf("%w: o manifesto tem %d bytes (máximo %d)", ErrTooLarge, len(blob), MaxManifest)
	}
	return blob, nil
}

// OpenManifest decifra e valida um manifesto. Um manifesto inválido é
// recusado por inteiro: sem ele não se pode confiar em nenhum pacote.
func OpenManifest(k Keys, conn string, blob []byte) (Manifest, error) {
	if len(blob) > MaxManifest {
		return Manifest{}, ErrTooLarge
	}
	plain, err := Open(k, conn, KindManifest, "", blob)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(plain))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%w: mal formado", ErrManifest)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Manifest{}, fmt.Errorf("%w: lixo depois do manifesto", ErrManifest)
	}
	if err := m.Check(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Check confere um manifesto: versão, nomes limpos, ids únicos, hashes e
// tamanhos no formato e nos limites.
func (m Manifest) Check() error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrManifest}, a...)...)
	}
	if m.V != FormatVersion {
		return bad("versão %d", m.V)
	}
	if m.Seq == 0 {
		return bad("sequência 0")
	}
	if !ValidName(m.Name, MaxConnectorName) {
		return bad("nome do conector")
	}
	seen := map[string]bool{}
	notes := 0
	for _, p := range m.Projects {
		switch {
		case !projectRE.MatchString(p.ID):
			return bad("id de projeto %q", clip(p.ID, 64))
		case seen[p.ID]:
			return bad("projeto repetido %s", p.ID)
		case !ValidName(p.Name, MaxProjectName):
			return bad("nome do projeto %s", p.ID)
		case p.Notes < 0 || p.Notes > MaxConnectorNotes:
			return bad("número de notas do projeto %s", p.ID)
		case !hashRE.MatchString(p.Blob) || !hashRE.MatchString(p.Sum):
			return bad("hash do projeto %s", p.ID)
		case p.Size <= 0 || p.Size > MaxBlob:
			return bad("tamanho do projeto %s", p.ID)
		}
		seen[p.ID] = true
		notes += p.Notes
	}
	if notes > MaxConnectorNotes {
		return fmt.Errorf("%w: %d notas (máximo %d)", ErrTooLarge, notes, MaxConnectorNotes)
	}
	return nil
}

// Project devolve o projeto id do manifesto.
func (m Manifest) Project(id string) (ManifestProject, bool) {
	for _, p := range m.Projects {
		if p.ID == id {
			return p, true
		}
	}
	return ManifestProject{}, false
}

// ValidName diz se s serve de nome (de um conector ou de um projeto): não
// vazio, até max caracteres, uma linha sem controlos nem marcas bidi.
func ValidName(s string, max int) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= max && cleanLine(s)
}
