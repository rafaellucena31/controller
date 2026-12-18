package memory

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Ações registadas no diário.
const (
	ActCreate   = "create"
	ActUpdate   = "update"
	ActDelete   = "delete"
	ActRestore  = "restore"
	ActExternal = "external" // a nota mudou por fora do hub (à mão, ou uma falha a meio)
	// ActAlias liga o id provisório de uma conversa (Origin.Session) ao
	// definitivo (Version): um fork só sabe o seu id no fim do primeiro turno.
	ActAlias = "alias"
)

// Origin diz quem fez uma alteração: a conversa (se houver) e o autor
// (user, claude, codex, import, extract, ...). Why é o motivo, quando o
// autor não é quem decide: na extração automática, o porquê e a citação da
// conversa.
type Origin struct {
	Session string `json:"session,omitempty"`
	Author  string `json:"author"`
	Why     string `json:"why,omitempty"`
	// By é o convidado de coworking em nome de quem o modelo mexeu na memória.
	By      string `json:"by,omitempty"`
	Sources string `json:"sources,omitempty"` // ConnectorMark.SourceText, mesmo após remover o conector

	AutoAccepted string `json:"auto_accepted,omitempty"` // opção que aceitou a proposta: connector ou extract
}

// Entry é uma linha do diário. Guarda a nota como estava antes (Prev), por
// isso o diário é também o histórico de cada nota e o lixo: recuperar uma
// nota apagada é voltar a gravar o Prev da entrada que a apagou.
type Entry struct {
	ID          string    `json:"id"`
	Time        time.Time `json:"ts"`
	Scope       Scope     `json:"scope"`
	Name        string    `json:"name"`
	Action      string    `json:"action"`
	Origin      Origin    `json:"origin"`
	Flags       []string  `json:"flags,omitempty"`
	Version     string    `json:"version,omitempty"` // depois da ação ("" se a nota deixou de existir)
	PrevVersion string    `json:"prev_version,omitempty"`
	PrevSources string    `json:"prev_sources,omitempty"` // no delete, as da versão apagada
	Prev        *Note     `json:"prev,omitempty"`
}

// Filter escolhe entradas do diário. Os campos vazios não filtram.
type Filter struct {
	Scope   *Scope
	Name    string
	Session string
	Since   time.Time
}

func (f Filter) match(e Entry) bool {
	return (f.Scope == nil || *f.Scope == e.Scope) &&
		(f.Name == "" || f.Name == e.Name) &&
		(f.Session == "" || f.Session == e.Origin.Session) &&
		(f.Since.IsZero() || !e.Time.Before(f.Since))
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Store) journalPath(key string) string { return filepath.Join(s.instDir(key), "journal.jsonl") }

// appendLocked acrescenta uma entrada ao diário da instância.
func (s *Store) appendLocked(key string, e Entry) error {
	if e.Origin.Sources != "" {
		e.Flags = append(e.Flags, FlagConnector)
	}
	if e.ID == "" {
		e.ID = newID()
	}
	if e.Time.IsZero() {
		e.Time = s.now()
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if err := os.MkdirAll(s.instDir(key), 0o700); err != nil {
		return err
	}
	return retry(func() error {
		f, err := os.OpenFile(s.journalPath(key), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		_, err = f.Write(line)
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	})
}

// readJournalLocked lê o diário por ordem. Uma última linha incompleta (o hub
// caiu a meio de a escrever) é cortada do ficheiro.
func (s *Store) readJournalLocked(key string) ([]Entry, error) {
	b, err := readFile(s.journalPath(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(b) > 0 && b[len(b)-1] != '\n' {
		cut := bytes.LastIndexByte(b, '\n') + 1
		if err := os.Truncate(s.journalPath(key), int64(cut)); err != nil {
			return nil, err
		}
		b = b[:cut]
	}
	var out []Entry
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

// reconcileLocked compara as notas no disco com o que o diário diz delas e
// regista como "external" o que não bate: notas editadas à mão, apagadas por
// fora, ou uma falha entre gravar a nota e escrever no diário.
func (s *Store) reconcileLocked(key string) error {
	entries, err := s.readJournalLocked(key)
	if err != nil {
		return err
	}
	type id struct {
		scope Scope
		name  string
	}
	known := map[id]string{}
	for _, e := range entries {
		if e.Action != ActAlias {
			known[id{e.Scope, e.Name}] = e.Version
		}
	}
	scopes := []Scope{Company()}
	if projects, err := os.ReadDir(filepath.Join(s.instDir(key), "projects")); err == nil {
		for _, p := range projects {
			if p.IsDir() && projectRE.MatchString(p.Name()) {
				scopes = append(scopes, ProjectScope(p.Name()))
			}
		}
	}
	onDisk := map[id]Note{}
	for _, sc := range scopes {
		notes, err := s.listLocked(key, sc)
		if err != nil {
			return err
		}
		for _, n := range notes {
			onDisk[id{sc, n.Name}] = n
		}
	}
	ext := Origin{Author: "external"}
	var keys []id
	for k := range onDisk {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].scope.Project+"/"+keys[i].name < keys[j].scope.Project+"/"+keys[j].name
	})
	for _, k := range keys {
		n := onDisk[k]
		if prev, ok := known[k]; !ok || prev != n.Version {
			if err := s.appendLocked(key, Entry{Scope: k.scope, Name: k.name, Action: ActExternal, Origin: ext, Version: n.Version, PrevVersion: prev}); err != nil {
				return err
			}
		}
	}
	for k, v := range known {
		if _, ok := onDisk[k]; !ok && v != "" {
			if err := s.appendLocked(key, Entry{Scope: k.scope, Name: k.name, Action: ActExternal, Origin: ext, PrevVersion: v}); err != nil {
				return err
			}
		}
	}
	return nil
}

func sessionAliases(entries []Entry) map[string]string {
	alias := map[string]string{}
	for _, e := range entries {
		if e.Action == ActAlias {
			alias[e.Origin.Session] = e.Version
		}
	}
	return alias
}

// Journal devolve as entradas do diário da instância que passam no filtro,
// das mais recentes para as mais antigas.
func (s *Store) Journal(inst string, f Filter) ([]Entry, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return nil, err
	}
	defer unlock()
	entries, err := s.readJournalLocked(key)
	if err != nil {
		return nil, err
	}
	alias := sessionAliases(entries)
	var out []Entry
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.Action == ActAlias {
			continue
		}
		if real, ok := alias[e.Origin.Session]; ok {
			e.Origin.Session = real
		}
		if f.match(e) {
			out = append(out, e)
		}
	}
	return out, nil
}

// AliasSession diz que as alterações feitas com o id provisório de uma
// conversa são da conversa real (um fork só sabe o seu id no fim do turno).
func (s *Store) AliasSession(inst, provisional, real string) error {
	if provisional == "" || real == "" || provisional == real {
		return nil
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return err
	}
	defer unlock()
	return s.appendLocked(key, Entry{Action: ActAlias, Origin: Origin{Session: provisional}, Version: real})
}

// Trash devolve as notas apagadas que se podem recuperar: a entrada que as
// apagou, desde que o nome não tenha voltado a ser usado depois.
func (s *Store) Trash(inst string) ([]Entry, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return nil, err
	}
	defer unlock()
	entries, err := s.readJournalLocked(key)
	if err != nil {
		return nil, err
	}
	type id struct {
		scope Scope
		name  string
	}
	last := map[id]Entry{}
	for _, e := range entries {
		if e.Action != ActAlias {
			last[id{e.Scope, e.Name}] = e
		}
	}
	var out []Entry
	for _, e := range last {
		if e.Action == ActDelete && e.Prev != nil {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, nil
}

// Restore volta a gravar a nota apagada pela entrada id. name, se não for
// vazio, é o nome a dar à nota (para quando o original já está ocupado).
func (s *Store) Restore(inst, id, name string, o Origin) (Note, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Note{}, err
	}
	defer unlock()
	entries, err := s.readJournalLocked(key)
	if err != nil {
		return Note{}, err
	}
	var del *Entry
	for i := range entries {
		if entries[i].ID == id {
			del = &entries[i]
		}
	}
	if del == nil || del.Action != ActDelete || del.Prev == nil {
		return Note{}, ErrNotFound
	}
	n := *del.Prev
	o.Sources = del.PrevSources
	if strings.TrimSpace(name) != "" {
		n.Name = name
	}
	n.Version = ""
	out, err := s.putLocked(key, del.Scope, n, "")
	if err != nil {
		return Note{}, err
	}
	return out, s.appendLocked(key, Entry{Scope: del.Scope, Name: out.Name, Action: ActRestore, Origin: o, Version: out.Version})
}
