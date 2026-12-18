package memory

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// ConnectorSource identifica o que foi lido, mesmo que o alias mude depois.
type ConnectorSource struct {
	ID      string `json:"id"`
	Alias   string `json:"alias"`
	Project string `json:"project"`
}

// ConnectorMark acompanha a conversa, não o projeto. Uma fonte desconhecida
// não apaga as conhecidas e não deixa de contar ao ler outra fonte.
type ConnectorMark struct {
	Sources []ConnectorSource `json:"sources,omitempty"`
	Unknown bool              `json:"unknown,omitempty"`
}

func (m ConnectorMark) Marked() bool { return m.Unknown || len(m.Sources) != 0 }

// SourceText identifica as fontes consultadas pela conversa, não a origem
// de cada frase. Escapar os componentes mantém inequívocos os separadores.
func (m ConnectorMark) SourceText() string {
	var sources []string
	for _, s := range m.Sources[:min(10, len(m.Sources))] {
		sources = append(sources, url.PathEscape(s.ID)+"/"+url.PathEscape(s.Alias)+"/"+url.PathEscape(s.Project))
	}
	if m.Unknown {
		sources = append(sources, "fonte desconhecida")
	}
	return strings.Join(sources, ", ")
}

func (m ConnectorMark) valid() bool {
	for _, src := range m.Sources {
		if src.ID == "" || src.Alias == "" || src.Project == "" {
			return false
		}
	}
	return m.Marked()
}

func (s *Store) connectorFile(key, session string) string {
	return filepath.Join(s.instDir(key), "connector", session)
}

// ConnectorMark só devolve a marca vazia quando não existe nenhum ficheiro.
func (s *Store) ConnectorMark(inst, session string) ConnectorMark {
	if !sessionRE.MatchString(session) {
		return ConnectorMark{Unknown: true}
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return ConnectorMark{Unknown: true}
	}
	defer unlock()
	path := s.connectorFile(key, session)
	m, _ := readConnectorMark(path)
	if _, pending := s.connectorPending.Load(path); pending {
		m.Unknown = true
	}
	return m
}

func readConnectorMark(path string) (ConnectorMark, error) {
	var m ConnectorMark
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return ConnectorMark{Unknown: true}, err
	case json.Unmarshal(b, &m) != nil || !m.valid():
		return ConnectorMark{Unknown: true}, nil
	}
	if _, err := os.Stat(path + ".unknown"); !errors.Is(err, fs.ErrNotExist) {
		m.Unknown = true
	}
	return m, nil
}

// MarkConnector acrescenta fontes sem repetir nem substituir as anteriores.
func (s *Store) MarkConnector(inst, session string, add ConnectorMark) error {
	if !sessionRE.MatchString(session) || !add.valid() {
		return ErrInvalid
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return err
	}
	defer unlock()
	return s.mergeConnectorLocked(s.connectorFile(key, session), add)
}

func (s *Store) mergeConnectorLocked(path string, add ConnectorMark) error {
	m, err := readConnectorMark(path)
	if err != nil {
		return err // não substituir fontes que não conseguimos ler
	}
	m.Unknown = m.Unknown || add.Unknown
	seen := make(map[ConnectorSource]bool)
	all := append(m.Sources, add.Sources...)
	m.Sources = nil
	for _, src := range all {
		if !seen[src] {
			seen[src] = true
			m.Sources = append(m.Sources, src)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.root, "tmp"), path, b)
}

// MarkConnectorUnknown é a proteção de recurso de um fork. Fica à parte
// para funcionar mesmo se o ficheiro das fontes não se puder substituir.
func (s *Store) MarkConnectorUnknown(inst, session string) error {
	if !sessionRE.MatchString(session) {
		return ErrInvalid
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return err
	}
	defer unlock()
	return writeAtomic(filepath.Join(s.root, "tmp"), s.connectorFile(key, session)+".unknown", nil)
}

func (s *Store) ForgetConnector(inst, session string) error {
	if !sessionRE.MatchString(session) {
		return ErrInvalid
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return err
	}
	defer unlock()
	path := s.connectorFile(key, session)
	s.connectorPending.Delete(path)
	return forgetConnector(path)
}

func forgetConnector(path string) error {
	for _, p := range []string{path, path + ".unknown"} {
		if err := removeFile(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ReconcileConnectorMarks corre antes de servir pedidos. live é o conjunto
// de conversas do índice por InstanceKey. Percorre também as instâncias que
// perderam o último projeto.
func (s *Store) ReconcileConnectorMarks(live map[string]map[string]bool) error {
	s.connectorPending.Clear()
	dirs, err := os.ReadDir(filepath.Join(s.root, "instances"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		for key, sessions := range live {
			s.protectConnectorMarks(key, sessions)
		}
		return err
	}
	var errs []error
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		if err := s.reconcileConnectorMarks(d.Name(), live[d.Name()]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Se nem a pasta ou o diário puderem ser lidos, não se sabe quais das
// conversas desta instância têm provisórias por recuperar.
func (s *Store) protectConnectorMarks(key string, sessions map[string]bool) {
	for id := range sessions {
		s.connectorPending.Store(s.connectorFile(key, id), true)
	}
}

func (s *Store) reconcileConnectorMarks(key string, live map[string]bool) error {
	files, err := os.ReadDir(s.connectorFile(key, ""))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		s.protectConnectorMarks(key, live)
		return err
	}
	unlock, err := s.lockKey(key)
	if err != nil {
		s.protectConnectorMarks(key, live)
		return err
	}
	defer unlock()
	// Journal esconde os aliases. Só é preciso ler o diário se sobrou um fork.
	var aliases map[string]string
	var errs []error
	for _, f := range files {
		id := strings.TrimSuffix(f.Name(), ".unknown")
		if !sessionRE.MatchString(id) || live[id] {
			continue
		}
		path := s.connectorFile(key, id)
		if strings.HasPrefix(id, "fork-") {
			if aliases == nil {
				entries, err := s.readJournalLocked(key)
				if err != nil {
					s.protectConnectorMarks(key, live)
					return err
				}
				aliases = sessionAliases(entries)
			}
			if real := aliases[id]; live[real] && sessionRE.MatchString(real) {
				m, err := readConnectorMark(path)
				if err == nil && m.Marked() {
					err = s.mergeConnectorLocked(s.connectorFile(key, real), m)
				}
				if err != nil {
					s.connectorPending.Store(s.connectorFile(key, real), true)
					errs = append(errs, err)
					continue // a provisória é a única cópia: voltar a tentar no próximo arranque
				}
			}
		}
		if err := forgetConnector(path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
