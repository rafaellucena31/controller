package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Scope diz de quem é uma nota: da empresa (Project vazio) ou de um projeto.
type Scope struct {
	Project string `json:"project,omitempty"`
}

// Company é a memória da empresa, lida por todos os projetos da instância.
func Company() Scope { return Scope{} }

// ProjectScope é a memória de um projeto.
func ProjectScope(id string) Scope { return Scope{Project: id} }

// IsCompany diz se é a memória da empresa.
func (s Scope) IsCompany() bool { return s.Project == "" }

func (s Scope) String() string {
	if s.IsCompany() {
		return "empresa"
	}
	return "projeto " + s.Project
}

var projectRE = regexp.MustCompile(`^[a-z0-9]{1,64}$`)

// Store é a memória guardada numa pasta do hub:
//
//	<root>/instances/<chave>/empresa/<nome>.md
//	<root>/instances/<chave>/projects/<projeto>/<nome>.md
//	<root>/tmp/
//
// O hub é o único processo que escreve. Cada instância tem um só lock, que
// também protege as leituras: no Windows, ler um ficheiro enquanto outro o
// substitui faz falhar a substituição.
type Store struct {
	root  string
	now   func() time.Time
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	// checked marca as instâncias cujo diário já foi conferido com as notas
	// desde que o hub arrancou.
	checked map[string]bool
	// Provisórias que não foi possível recuperar no arranque. A cópia no
	// disco fica para o arranque seguinte. Até lá, a origem é desconhecida.
	connectorPending sync.Map // caminho da marca definitiva → true
}

// Open abre (e cria, se preciso) a memória em root.
func Open(root string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o700); err != nil {
		return nil, err
	}
	return &Store{root: root, now: time.Now, locks: map[string]*sync.Mutex{}, checked: map[string]bool{}}, nil
}

// Root é a pasta da memória.
func (s *Store) Root() string { return s.root }

// InstanceKey é o nome da pasta de uma instância: um hash do código, para que
// códigos que só diferem em maiúsculas não partilhem a pasta (o NTFS não
// distingue maiúsculas) e para que o código nunca vá parar a um caminho.
func InstanceKey(code string) (string, error) {
	if code == "" {
		return "", ErrNoInstance
	}
	h := sha256.Sum256([]byte(code))
	return hex.EncodeToString(h[:8]), nil
}

// lock fica com a vez de mexer na memória da instância. Na primeira vez que
// uma instância é usada, confere o diário com as notas no disco.
func (s *Store) lock(inst string) (key string, unlock func(), err error) {
	key, err = InstanceKey(inst)
	if err != nil {
		return "", nil, err
	}
	unlock, err = s.lockKey(key)
	return key, unlock, err
}

// lockKey é lock pela chave (a pasta) da instância.
func (s *Store) lockKey(key string) (unlock func(), err error) {
	s.mu.Lock()
	l := s.locks[key]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[key] = l
	}
	s.mu.Unlock()
	l.Lock()
	s.mu.Lock()
	done := s.checked[key]
	s.mu.Unlock()
	if !done {
		if err := s.reconcileLocked(key); err != nil {
			l.Unlock()
			return nil, err
		}
		s.mu.Lock()
		s.checked[key] = true
		s.mu.Unlock()
	}
	return l.Unlock, nil
}

func (s *Store) instDir(key string) string { return filepath.Join(s.root, "instances", key) }

func (s *Store) dir(key string, sc Scope) (string, error) {
	if sc.IsCompany() {
		return filepath.Join(s.instDir(key), "empresa"), nil
	}
	if !projectRE.MatchString(sc.Project) {
		return "", fmt.Errorf("%w: projeto %q", ErrInvalid, sc.Project)
	}
	return filepath.Join(s.instDir(key), "projects", sc.Project), nil
}

func (s *Store) notePath(key string, sc Scope, name string) (string, error) {
	if err := ValidName(name); err != nil {
		return "", err
	}
	dir, err := s.dir(key, sc)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+".md"), nil
}

// List devolve as notas de um scope, sem o corpo, por ordem de nome.
// Ficheiros que não são notas válidas ficam de fora.
func (s *Store) List(inst string, sc Scope) ([]Note, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.listLocked(key, sc)
}

func (s *Store) listLocked(key string, sc Scope) ([]Note, error) { return s.scanLocked(key, sc, false) }

// scanLocked lê as notas de um scope, por ordem de nome. Sem export, salta
// as que não consegue ler e tira o corpo; com export, traz o corpo e uma nota
// ilegível é um erro (publicar sem ela seria apagá-la do outro lado).
func (s *Store) scanLocked(key string, sc Scope, export bool) ([]Note, error) {
	dir, err := s.dir(key, sc)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Note
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".md")
		if !ok || e.IsDir() || ValidName(name) != nil {
			continue
		}
		n, err := s.readLocked(key, sc, name)
		if err != nil {
			if export && !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("nota %s: %w", name, err)
			}
			continue
		}
		if !export {
			n.Body = ""
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Read lê uma nota, com o corpo e a versão.
func (s *Store) Read(inst string, sc Scope, name string) (Note, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Note{}, err
	}
	defer unlock()
	return s.readLocked(key, sc, name)
}

func (s *Store) readLocked(key string, sc Scope, name string) (Note, error) {
	path, err := s.notePath(key, sc, name)
	if err != nil {
		return Note{}, err
	}
	b, err := readFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Note{}, ErrNotFound
	}
	if err != nil {
		return Note{}, err
	}
	n, err := Decode(b)
	if err != nil {
		return Note{}, err
	}
	n.Name = name // o nome é o do ficheiro
	return n, nil
}

// Create grava uma nota nova. Falha com ErrExists se o nome já for usado.
func (s *Store) Create(inst string, sc Scope, n Note, o Origin) (Note, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Note{}, err
	}
	defer unlock()
	out, err := s.putLocked(key, sc, n, "")
	if err != nil {
		return Note{}, err
	}
	return out, s.appendLocked(key, Entry{Scope: sc, Name: out.Name, Action: ActCreate, Origin: o, Version: out.Version})
}

// Update substitui uma nota que já existe. base é a versão que quem altera
// leu: se a nota entretanto mudou, falha com ErrConflict e nada muda.
func (s *Store) Update(inst string, sc Scope, n Note, base string, o Origin) (Note, error) {
	if base == "" {
		return Note{}, fmt.Errorf("%w: para alterar uma nota é preciso a versão lida", ErrInvalid)
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Note{}, err
	}
	defer unlock()
	return s.updateLocked(key, sc, n, base, o)
}

func (s *Store) updateLocked(key string, sc Scope, n Note, base string, o Origin) (Note, error) {
	prev, err := s.readLocked(key, sc, n.Name)
	if err != nil {
		return Note{}, err
	}
	out, err := s.putLocked(key, sc, n, base)
	if err != nil {
		return Note{}, err
	}
	return out, s.appendLocked(key, Entry{Scope: sc, Name: out.Name, Action: ActUpdate, Origin: o, Version: out.Version, PrevVersion: prev.Version, Prev: &prev})
}

// putLocked cria (base vazio) ou substitui (base = versão atual) uma nota.
func (s *Store) putLocked(key string, sc Scope, n Note, base string) (Note, error) {
	if err := n.Validate(); err != nil {
		return Note{}, err
	}
	path, err := s.notePath(key, sc, n.Name)
	if err != nil {
		return Note{}, err
	}
	cur, err := s.readLocked(key, sc, n.Name)
	switch {
	case err == nil && base == "":
		return Note{}, ErrExists
	case errors.Is(err, ErrNotFound) && base != "":
		return Note{}, ErrNotFound
	case err == nil && cur.Version != base:
		return Note{}, ErrConflict
	case err != nil && !errors.Is(err, ErrNotFound):
		return Note{}, err
	}
	data := n.Encode()
	if err := writeAtomic(filepath.Join(s.root, "tmp"), path, data); err != nil {
		return Note{}, err
	}
	out, err := Decode(data)
	if err != nil {
		return Note{}, err
	}
	out.Name = n.Name
	return out, nil
}

// Delete apaga uma nota, se ainda estiver na versão base, e devolve-a como
// estava (é o que fica no histórico para a poder recuperar).
func (s *Store) Delete(inst string, sc Scope, name, base string, o Origin) (Note, error) {
	if base == "" {
		return Note{}, fmt.Errorf("%w: para apagar uma nota é preciso a versão lida", ErrInvalid)
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Note{}, err
	}
	defer unlock()
	return s.deleteLocked(key, sc, name, base, o)
}

func (s *Store) deleteLocked(key string, sc Scope, name, base string, o Origin) (Note, error) {
	entries, err := s.readJournalLocked(key)
	if err != nil {
		return Note{}, err
	}
	return s.deleteNoteLocked(key, sc, name, base, o, entries)
}

func (s *Store) deleteNoteLocked(key string, sc Scope, name, base string, o Origin, entries []Entry) (Note, error) {
	cur, err := s.readLocked(key, sc, name)
	if err != nil {
		return Note{}, err
	}
	if cur.Version != base {
		return Note{}, ErrConflict
	}
	del := Entry{Scope: sc, Name: cur.Name, Action: ActDelete, Origin: o, PrevVersion: cur.Version, Prev: &cur}
	for i := len(entries) - 1; i >= 0; i-- {
		e := &entries[i]
		if e.Scope == sc && e.Name == cur.Name {
			if e.Version == cur.Version {
				del.PrevSources = e.Origin.Sources
			}
			break
		}
	}
	path, _ := s.notePath(key, sc, cur.Name)
	if err := removeFile(path); err != nil {
		return Note{}, err
	}
	return cur, s.appendLocked(key, del)
}

// DeleteScope apaga todas as notas de um scope (ao apagar um projeto). Cada
// uma fica no diário e pode ser recuperada.
func (s *Store) DeleteScope(inst string, sc Scope, o Origin) (int, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return 0, err
	}
	defer unlock()
	notes, err := s.listLocked(key, sc)
	if err != nil {
		return 0, err
	}
	entries, err := s.readJournalLocked(key)
	if err != nil {
		return 0, err
	}
	for i, n := range notes {
		if _, err := s.deleteNoteLocked(key, sc, n.Name, n.Version, o, entries); err != nil {
			return i, err
		}
	}
	return len(notes), nil
}

// ProjectScopes devolve os ids dos projetos que têm pasta de notas na
// instância (para encontrar as de projetos que já não existem).
func (s *Store) ProjectScopes(inst string) ([]string, error) {
	key, err := InstanceKey(inst)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(filepath.Join(s.instDir(key), "projects"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() && projectRE.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Index é o índice de um conjunto de notas: uma linha por nota com o nome e a
// descrição, no formato do MEMORY.md do Claude Code.
func Index(notes []Note) string {
	var b strings.Builder
	for _, n := range notes {
		fmt.Fprintf(&b, "- %s — %s\n", n.Name, n.Description)
	}
	return b.String()
}
