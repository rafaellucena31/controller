package memory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Memória externa (lado de quem consome): conectores de outros hubs que esta
// instância lê. Cada um fica em instances/<chave>/external/<id>/:
//
//	conn.json                     a configuração, as chaves de leitura e o último manifesto
//	mirror/<geração>/p-<projeto>.json  as notas de cada projeto externo, já decifradas e validadas
//
// O conn.json é o único ponto de troca: uma sincronização prepara a geração
// nova em tmp/ e só a promove (PromoteExternal) com o lock da instância, se o
// conector ainda for o mesmo e o de-para não tiver mudado. A pasta leva o id
// do conector (validado), nunca um nome vindo de fora.
//
// Ver o plano «memória externa por conectores», secção 6.

// MaxExternals é o máximo de memórias externas por instância.
const MaxExternals = 16

// ExtAll é a chave do de-para que liga projetos externos a todos os meus.
const ExtAll = "*"

// ExtCompany é o id (e o nome local) do pacote da empresa de quem partilha.
const ExtCompany = "empresa"

// Estados do espelho e motivos de congelamento.
const (
	ExtCurrent = "current"
	ExtStale   = "stale"
	ExtFrozen  = "frozen"

	ExtFrozenBadToken = "bad_token"
	ExtFrozenRevoked  = "revoked"
)

const (
	externalDir  = "external"
	extConnFile  = "conn.json"
	extMirrorDir = "mirror"
)

var (
	ErrNoExternal = errors.New("memória externa desconhecida")
	ErrExtLimit   = fmt.Errorf("já há %d memórias externas nesta instância", MaxExternals)
	ErrExtChanged = errors.New("a memória externa mudou entretanto")

	// AliasRE é o formato do alias de uma memória externa e do nome local
	// de um projeto externo.
	AliasRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	extProjRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	genRE     = regexp.MustCompile(`^g[0-9a-f]{16}$`)
)

// External é uma memória externa, como fica no conn.json.
type External struct {
	ID       string `json:"id"`       // id do conector (do link)
	Instance string `json:"instance"` // o código da instância que a lê
	// Epoch muda de cada vez que é adicionada: uma sincronização de antes de
	// a remover e adicionar de novo não promove nada.
	Epoch string `json:"epoch"`
	Alias string `json:"alias"`
	Name  string `json:"name"` // o nome que quem partilha lhe deu: texto de terceiros, só para mostrar

	Relay     string `json:"relay"` // https://host[:porta]
	Pin       string `json:"pin,omitempty"`
	EncKey    string `json:"enc_key"`    // k_cifra, em hex: nunca sai do hub
	ReadToken string `json:"read_token"` // t_leitura, em hex: nunca sai do hub

	// Links é o de-para: meu projeto (ou ExtAll) → ids dos projetos externos.
	// Names é o nome local de cada projeto externo ligado (escolhido ou
	// confirmado por mim; não muda se o projeto mudar de nome do outro lado).
	Links map[string][]string `json:"links,omitempty"`
	Names map[string]string   `json:"names,omitempty"`
	Rev   uint64              `json:"rev"` // sobe ao mudar o de-para, congelar ou descongelar

	Created time.Time `json:"created"`

	// O último manifesto autenticado (decifrado, em JSON), a geração dele e o
	// ETag: guardado logo que chega, antes da descarga (uma geração mais
	// baixa do que esta é sempre recusada, mesmo que a descarga falhe).
	Manifest json.RawMessage `json:"manifest,omitempty"`
	Seq      uint64          `json:"seq"`
	ETag     string          `json:"etag,omitempty"`

	// A geração do espelho em uso, a sequência do manifesto que ela reflete
	// e os projetos que tem.
	Gen       string       `json:"gen,omitempty"`
	MirrorSeq uint64       `json:"mirror_seq,omitempty"`
	Mirror    []ExtProject `json:"mirror,omitempty"`
	Synced    time.Time    `json:"synced,omitzero"`  // quando a geração em uso ficou atualizada
	Checked   time.Time    `json:"checked,omitzero"` // a última resposta válida do relay
	Error     string       `json:"error,omitempty"`  // o último erro, para a app

	State   string    `json:"state"`
	Reason  string    `json:"reason,omitempty"`
	StaleAt time.Time `json:"stale_at,omitzero"`
	// A geração congelada continua em uso (Gen), mesmo que já se tenha
	// autenticado um manifesto mais recente numa tentativa manual.
	Frozen    string    `json:"frozen,omitempty"`
	FrozenAt  time.Time `json:"frozen_at,omitzero"`
	FrozenGen string    `json:"frozen_gen,omitempty"`
}

// ExtProject é um projeto externo na geração em uso do espelho.
type ExtProject struct {
	ID       string `json:"id"`
	Name     string `json:"name"` // como veio no manifesto (texto de terceiros)
	Sum      string `json:"sum"`  // SHA-256 do pacote em claro
	Notes    int    `json:"notes"`
	Rejected int    `json:"rejected"` // notas que ficaram de fora à entrada
	Size     int64  `json:"size"`     // bytes do pacote em claro (conta para o limite do conector)
}

// ExtRejected é uma nota que ficou de fora à entrada, e porquê.
type ExtRejected struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// mirrorFile é o ficheiro de um projeto externo numa geração.
type mirrorFile struct {
	Sum      string        `json:"sum"`
	Notes    []Note        `json:"notes"`
	Rejected []ExtRejected `json:"rejected,omitempty"`
}

// ValidExtProject diz se id serve de id de um projeto externo.
func ValidExtProject(id string) bool { return extProjRE.MatchString(id) }

// Linked devolve os ids externos ligados (a qualquer projeto meu), ordenados.
func (e External) Linked() []string {
	var out []string
	for _, ids := range e.Links {
		for _, id := range ids {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	slices.Sort(out)
	return out
}

// MirrorProject devolve o projeto id da geração em uso.
func (e External) MirrorProject(id string) (ExtProject, bool) {
	for _, p := range e.Mirror {
		if p.ID == id {
			return p, true
		}
	}
	return ExtProject{}, false
}

func (e External) clone() External {
	e.Manifest = bytes.Clone(e.Manifest)
	e.Mirror = slices.Clone(e.Mirror)
	if e.Links != nil {
		links := make(map[string][]string, len(e.Links))
		for k, v := range e.Links {
			links[k] = slices.Clone(v)
		}
		e.Links = links
	}
	if e.Names != nil {
		names := make(map[string]string, len(e.Names))
		for k, v := range e.Names {
			names[k] = v
		}
		e.Names = names
	}
	return e
}

func (e External) check() error {
	bad := func(what string) error { return fmt.Errorf("%w: memória externa (%s)", ErrInvalid, what) }
	switch {
	case !lowerHex(e.ID, 16), e.Instance == "", !lowerHex(e.Epoch, 8):
		return bad("identidade")
	case !AliasRE.MatchString(e.Alias):
		return bad("alias")
	case e.Name == "" || len(e.Name) > 400:
		return bad("nome")
	case !strings.HasPrefix(e.Relay, "https://"), e.Pin != "" && !lowerHex(e.Pin, 32):
		return bad("relay")
	case !lowerHex(e.EncKey, 32), !lowerHex(e.ReadToken, 32):
		return bad("chaves")
	case e.Gen != "" && !genRE.MatchString(e.Gen):
		return bad("geração")
	case e.Frozen != "" && e.Frozen != ExtFrozenBadToken && e.Frozen != ExtFrozenRevoked:
		return bad("estado")
	case e.State == ExtFrozen:
		if e.Frozen == "" || e.Frozen != e.Reason || e.FrozenGen != e.Gen || e.FrozenAt.IsZero() || !e.StaleAt.IsZero() {
			return bad("congelamento")
		}
	case e.Frozen != "" || e.FrozenGen != "" || !e.FrozenAt.IsZero():
		return bad("congelamento")
	case e.State == ExtStale:
		if e.StaleAt.IsZero() || e.Reason == "" {
			return bad("desatualização")
		}
	case e.State != ExtCurrent || !e.StaleAt.IsZero() || e.Reason != "":
		return bad("estado")
	}
	locals := map[string]bool{}
	for id, local := range e.Names {
		if !extProjRE.MatchString(id) || !AliasRE.MatchString(local) || locals[local] ||
			(id == ExtCompany) != (local == ExtCompany) {
			return bad("nomes locais")
		}
		locals[local] = true
	}
	for mine, ids := range e.Links {
		if mine != ExtAll && !projectRE.MatchString(mine) || len(ids) == 0 {
			return bad("de-para")
		}
		for i, id := range ids {
			if e.Names[id] == "" || slices.Contains(ids[:i], id) {
				return bad("de-para")
			}
		}
	}
	for i, p := range e.Mirror {
		if !extProjRE.MatchString(p.ID) || !lowerHex(p.Sum, 32) || p.Notes < 0 || p.Rejected < 0 || p.Size < 0 ||
			slices.ContainsFunc(e.Mirror[:i], func(q ExtProject) bool { return q.ID == p.ID }) {
			return bad("espelho")
		}
	}
	if len(e.Mirror) > 0 && e.Gen == "" || e.MirrorSeq > e.Seq {
		return bad("espelho sem geração")
	}
	return nil
}

func mineExt(key string, e External) bool {
	k, err := InstanceKey(e.Instance)
	return err == nil && k == key && e.check() == nil
}

func (s *Store) extRoot(key string) string { return filepath.Join(s.instDir(key), externalDir) }

func (s *Store) extDir(key, id string) (string, error) {
	if !lowerHex(id, 16) {
		return "", ErrNoExternal
	}
	return filepath.Join(s.extRoot(key), id), nil
}

// errExtUnreadable: o conn.json existe mas não se lê (estragado, de outra
// instância, ou o disco falhou).
var errExtUnreadable = errors.New("memória externa ilegível")

// extLoadLocked lê o conn.json de id. ErrNoExternal se não existir;
// errExtUnreadable (que também é ErrNoExternal para quem só quer ler) se
// existir mas não se ler.
func (s *Store) extLoadLocked(key, id string) (External, error) {
	dir, err := s.extDir(key, id)
	if err != nil {
		return External{}, err
	}
	raw, err := readFile(filepath.Join(dir, extConnFile))
	if errors.Is(err, fs.ErrNotExist) {
		return External{}, ErrNoExternal
	}
	if err != nil {
		return External{}, fmt.Errorf("%w: %w: %v", ErrNoExternal, errExtUnreadable, err)
	}
	var e External
	if err := json.Unmarshal(raw, &e); err != nil {
		return External{}, fmt.Errorf("%w: %w", ErrNoExternal, errExtUnreadable)
	}
	if e.State == "" { // conn.json anterior ao ciclo
		e.State = ExtCurrent
	}
	if e.ID != id || !mineExt(key, e) {
		return External{}, fmt.Errorf("%w: %w", ErrNoExternal, errExtUnreadable)
	}
	return e, nil
}

func (s *Store) extSaveLocked(key string, e External) error {
	dir, err := s.extDir(key, e.ID)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.root, "tmp"), filepath.Join(dir, extConnFile), raw)
}

// extAllLocked devolve as memórias externas da instância, pela ordem em que
// foram adicionadas, e os ids das pastas com um conn.json que existe mas não
// se lê (não se veem, mas ocupam a vaga e não deixam confirmar um alias).
func (s *Store) extAllLocked(key string) ([]External, []string, error) {
	ents, err := os.ReadDir(s.extRoot(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var out []External
	var bad []string
	for _, d := range ents {
		if !d.IsDir() || !lowerHex(d.Name(), 16) {
			continue
		}
		e, err := s.extLoadLocked(key, d.Name())
		switch {
		case err == nil:
			out = append(out, e)
		case errors.Is(err, errExtUnreadable):
			bad = append(bad, d.Name())
		}
	}
	slices.SortFunc(out, func(a, b External) int { return a.Created.Compare(b.Created) })
	return out, bad, nil
}

// Externals devolve as memórias externas da instância.
func (s *Store) Externals(inst string) ([]External, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return nil, err
	}
	defer unlock()
	es, _, err := s.extAllLocked(key)
	return es, err
}

// External devolve a memória externa id da instância.
func (s *Store) External(inst, id string) (External, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return External{}, err
	}
	defer unlock()
	return s.extLoadLocked(key, id)
}

// AllExternals devolve as memórias externas de todas as instâncias (para o
// ciclo de sincronização). Uma instância estragada não para as outras.
func (s *Store) AllExternals() ([]External, error) {
	ents, err := os.ReadDir(filepath.Join(s.root, "instances"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []External
	var errs []error
	for _, d := range ents {
		if !d.IsDir() {
			continue
		}
		unlock, err := s.lockKey(d.Name())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		es, _, err := s.extAllLocked(d.Name())
		unlock()
		if err != nil {
			errs = append(errs, err)
		}
		out = append(out, es...)
	}
	return out, errors.Join(errs...)
}

// AddExternal guarda uma memória externa nova, com o manifesto já lido e
// sem espelho (a primeira descarga é uma sincronização). Recusa o mesmo
// conector duas vezes, um alias repetido e a 17.ª, e não adiciona nada com
// uma memória externa ilegível na instância (não se pode confirmar). Devolve-a
// como ficou (com Epoch e Created).
func (s *Store) AddExternal(inst string, e External) (External, error) {
	e.Instance = inst
	e.Epoch = newID()
	e.Created = s.now().UTC()
	e.Gen, e.Mirror, e.MirrorSeq = "", nil, 0
	e.State = ExtCurrent
	if e.Rev == 0 {
		e.Rev = 1
	}
	if err := e.check(); err != nil {
		return External{}, err
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return External{}, err
	}
	defer unlock()
	all, bad, err := s.extAllLocked(key)
	if err != nil {
		return External{}, err
	}
	if len(bad) > 0 {
		return External{}, fmt.Errorf("a memória externa %s… não se lê: resolve-a antes de adicionar outra", bad[0][:8])
	}
	for _, o := range all {
		switch {
		case o.ID == e.ID:
			return External{}, fmt.Errorf("%w: esta memória externa já foi adicionada (%s)", ErrInvalid, o.Alias)
		case o.Alias == e.Alias:
			return External{}, fmt.Errorf("%w: o alias %s já está em uso", ErrInvalid, e.Alias)
		}
	}
	if len(all) >= MaxExternals {
		return External{}, ErrExtLimit
	}
	// Uma pasta que sobrou (de uma remoção a meio, já sem conn.json) sai antes.
	dir, _ := s.extDir(key, e.ID)
	if _, err := os.Stat(filepath.Join(dir, extConnFile)); !errors.Is(err, fs.ErrNotExist) {
		return External{}, fmt.Errorf("a pasta da memória externa %s… ainda tem configuração", e.ID[:8])
	}
	if err := retry(func() error { return os.RemoveAll(dir) }); err != nil {
		return External{}, err
	}
	return e, s.extSaveLocked(key, e)
}

// UpdateExternal muda uma memória externa com fn, com o lock da instância.
// Se fn devolver um erro, nada muda. A identidade, as chaves e a geração não
// mudam aqui (a geração só muda com PromoteExternal); o de-para e a
// sequência não recuam; o alias continua único.
func (s *Store) UpdateExternal(inst, id string, fn func(*External) error) (External, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return External{}, err
	}
	defer unlock()
	return s.extUpdateLocked(key, id, func(e *External) error {
		gen, mseq, mirror := e.Gen, e.MirrorSeq, slices.Clone(e.Mirror)
		frozen := e.Frozen
		if err := fn(e); err != nil {
			return err
		}
		if e.Gen != gen || e.MirrorSeq != mseq || !slices.Equal(e.Mirror, mirror) {
			return fmt.Errorf("%w: o espelho só muda numa promoção", ErrInvalid)
		}
		if frozen != e.Frozen {
			if frozen == ExtFrozenRevoked || e.Frozen == "" {
				return ErrExtChanged // só uma promoção explícita pode descongelar
			}
			e.Rev++
		}
		return nil
	})
}

func (s *Store) extUpdateLocked(key, id string, fn func(*External) error) (External, error) {
	old, err := s.extLoadLocked(key, id)
	if err != nil {
		return External{}, err
	}
	e := old.clone()
	if err := fn(&e); err != nil {
		return old, err
	}
	if e.ID != old.ID || e.Instance != old.Instance || e.Epoch != old.Epoch || e.Relay != old.Relay || e.Pin != old.Pin ||
		e.EncKey != old.EncKey || e.ReadToken != old.ReadToken || !e.Created.Equal(old.Created) {
		return old, fmt.Errorf("%w: a identidade de uma memória externa não muda", ErrInvalid)
	}
	if e.Rev < old.Rev || e.Seq < old.Seq {
		return old, fmt.Errorf("%w: a revisão e a sequência não recuam", ErrInvalid)
	}
	for local, n := range old.Names {
		if e.Names[local] != n {
			return old, fmt.Errorf("%w: o nome local de um projeto externo não muda", ErrInvalid)
		}
	}
	if err := e.check(); err != nil {
		return old, err
	}
	if e.Alias != old.Alias {
		all, _, err := s.extAllLocked(key)
		if err != nil {
			return old, err
		}
		if slices.ContainsFunc(all, func(o External) bool { return o.ID != e.ID && o.Alias == e.Alias }) {
			return old, fmt.Errorf("%w: o alias %s já está em uso", ErrInvalid, e.Alias)
		}
	}
	return e, s.extSaveLocked(key, e)
}

// RemoveExternal apaga uma memória externa e o espelho, se ainda for a
// adição epoch (vazio: qualquer). Uma sincronização a meio deixa de a poder
// promover (o conn.json sai primeiro).
func (s *Store) RemoveExternal(inst, id, epoch string) error {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return err
	}
	defer unlock()
	cur, err := s.extLoadLocked(key, id)
	if err != nil {
		return err
	}
	if epoch != "" && cur.Epoch != epoch {
		return ErrExtChanged
	}
	dir, _ := s.extDir(key, id)
	if err := removeFile(filepath.Join(dir, extConnFile)); err != nil {
		return err
	}
	retry(func() error { return os.RemoveAll(dir) }) // o que sobrar sai no arranque
	return nil
}

// ExtStaging é uma geração em preparação, em tmp/ (fora do lock).
type ExtStaging struct {
	dir  string
	sums map[string]string // projeto → sum, do que foi gravado
}

// NewExtStaging começa uma geração nova.
func (s *Store) NewExtStaging() (*ExtStaging, error) {
	dir, err := os.MkdirTemp(filepath.Join(s.root, "tmp"), "ext-*")
	if err != nil {
		return nil, err
	}
	return &ExtStaging{dir: dir, sums: map[string]string{}}, nil
}

// mirrorName é o ficheiro de um projeto externo numa geração. O prefixo
// afasta os nomes de dispositivo do Windows (nul, con, com1…).
func mirrorName(project string) string { return "p-" + project + ".json" }

// Put grava as notas (já validadas) de um projeto externo na geração.
func (g *ExtStaging) Put(project, sum string, notes []Note, rejected []ExtRejected) error {
	if !extProjRE.MatchString(project) || !lowerHex(sum, 32) {
		return fmt.Errorf("%w: projeto externo %q", ErrInvalid, project)
	}
	if notes == nil {
		notes = []Note{}
	}
	raw, err := json.Marshal(mirrorFile{Sum: sum, Notes: notes, Rejected: rejected})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(g.dir, mirrorName(project)), raw, 0o600); err != nil {
		return err
	}
	g.sums[project] = sum
	return nil
}

// Discard apaga uma geração que não foi promovida.
func (g *ExtStaging) Discard() {
	if g != nil && g.dir != "" {
		retry(func() error { return os.RemoveAll(g.dir) })
		g.dir = ""
	}
}

// PromoteExternal põe em uso a geração g (nil: só muda conn.json), se a
// memória externa ainda for a mesma (epoch) e o de-para não tiver mudado
// (rev); senão ErrExtChanged e g é deitada fora. fn acerta os dados da
// sincronização (manifesto, sequência, Mirror…); a geração antiga é apagada
// depois. Os ficheiros de g têm de ser exatamente os de e.Mirror.
func (s *Store) PromoteExternal(inst, id, epoch string, rev uint64, g *ExtStaging, fn func(*External) error) (External, error) {
	return s.promoteExternal(inst, id, epoch, rev, g, fn, "")
}

// ThawExternal conclui uma verificação manual de uma cópia sem acesso.
// Só uma geração inteira pode substituí-la. Uma revogação é definitiva.
func (s *Store) ThawExternal(inst, id, epoch string, rev uint64, g *ExtStaging, fn func(*External) error) (External, error) {
	if g == nil {
		return External{}, ErrExtChanged
	}
	return s.promoteExternal(inst, id, epoch, rev, g, fn, ExtFrozenBadToken)
}

func (s *Store) promoteExternal(inst, id, epoch string, rev uint64, g *ExtStaging, fn func(*External) error, frozen string) (External, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		g.Discard()
		return External{}, err
	}
	defer unlock()
	cur, err := s.extLoadLocked(key, id)
	if err == nil && (cur.Epoch != epoch || cur.Rev != rev || cur.Frozen != frozen) {
		err = ErrExtChanged
	}
	if err != nil {
		g.Discard()
		return External{}, err
	}
	dir, _ := s.extDir(key, id)
	oldGen, newGen := cur.Gen, ""
	if g != nil {
		newGen = "g" + newID()
		if err := os.MkdirAll(filepath.Join(dir, extMirrorDir), 0o700); err != nil {
			g.Discard()
			return External{}, err
		}
		target := filepath.Join(dir, extMirrorDir, newGen)
		if err := retry(func() error { return os.Rename(g.dir, target) }); err != nil {
			g.Discard()
			return External{}, err
		}
		g.dir = ""
		defer func() {
			if newGen != "" { // não ficou em uso
				retry(func() error { return os.RemoveAll(target) })
			}
		}()
	}
	e, err := s.extUpdateLocked(key, id, func(e *External) error {
		if err := fn(e); err != nil {
			return err
		}
		if e.Rev != rev {
			return fmt.Errorf("%w: a promoção não muda o de-para", ErrInvalid)
		}
		if frozen != "" {
			e.Frozen, e.FrozenGen, e.FrozenAt = "", "", time.Time{}
			e.Rev++
		}
		if newGen == "" {
			if e.Gen != oldGen || !slices.Equal(e.Mirror, cur.Mirror) {
				return fmt.Errorf("%w: espelho sem geração nova", ErrInvalid)
			}
			return nil
		}
		// A geração tem exatamente os ficheiros do espelho que vai descrever.
		if len(e.Mirror) != len(g.sums) {
			return fmt.Errorf("%w: a geração não é o espelho", ErrInvalid)
		}
		for _, p := range e.Mirror {
			if g.sums[p.ID] != p.Sum {
				return fmt.Errorf("%w: a geração não é o espelho", ErrInvalid)
			}
			if _, err := os.Stat(filepath.Join(dir, extMirrorDir, newGen, mirrorName(p.ID))); err != nil {
				return fmt.Errorf("%w: falta o ficheiro de %s na geração", ErrInvalid, p.ID)
			}
		}
		e.Gen = newGen
		return nil
	})
	if err != nil {
		return cur, err
	}
	if newGen != "" {
		newGen = "" // em uso
		if oldGen != "" {
			old := filepath.Join(dir, extMirrorDir, oldGen)
			retry(func() error { return os.RemoveAll(old) })
		}
	}
	return e, nil
}

// ExternalNotes devolve as notas de um projeto externo na geração em uso
// (com o corpo), e o projeto como está no espelho.
func (s *Store) ExternalNotes(inst, id, project string) ([]Note, ExtProject, error) {
	notes, _, p, err := s.ExternalFile(inst, id, project)
	return notes, p, err
}

// ExternalFile é ExternalNotes com as notas que ficaram de fora à entrada
// (para reaproveitar o projeto numa geração nova).
func (s *Store) ExternalFile(inst, id, project string) ([]Note, []ExtRejected, ExtProject, error) {
	return s.externalFile(inst, id, project, nil)
}

// ExternalViewNotes lê apenas a cópia que autorizou a vista. Uma troca de
// geração, configuração ou adição obriga o consumidor a resolver a vista de novo.
func (s *Store) ExternalViewNotes(e External, project string) ([]Note, error) {
	notes, _, _, err := s.externalFile(e.Instance, e.ID, project, &e)
	return notes, err
}

func (s *Store) externalFile(inst, id, project string, view *External) ([]Note, []ExtRejected, ExtProject, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return nil, nil, ExtProject{}, err
	}
	defer unlock()
	e, err := s.extLoadLocked(key, id)
	if err != nil {
		return nil, nil, ExtProject{}, err
	}
	if view != nil && (view.Epoch != e.Epoch || view.Rev != e.Rev || view.Gen != e.Gen || view.State != e.State) {
		return nil, nil, ExtProject{}, ErrExtChanged
	}
	p, ok := e.MirrorProject(project)
	if !ok {
		return nil, nil, ExtProject{}, fmt.Errorf("%w: o projeto externo %s não está no espelho", ErrNotFound, project)
	}
	dir, _ := s.extDir(key, id)
	raw, err := readFile(filepath.Join(dir, extMirrorDir, e.Gen, mirrorName(project)))
	if err != nil {
		return nil, nil, ExtProject{}, err
	}
	var f mirrorFile
	if err := json.Unmarshal(raw, &f); err != nil || f.Sum != p.Sum || len(f.Notes) != p.Notes {
		return nil, nil, ExtProject{}, fmt.Errorf("%w: espelho de %s estragado", ErrInvalid, project)
	}
	return f.Notes, f.Rejected, p, nil
}

// CleanExternals apaga o que uma queda deixou: gerações em preparação em
// tmp/, gerações que não estão em uso e pastas sem um conn.json válido. Só
// no arranque, antes de qualquer sincronização.
func (s *Store) CleanExternals() error {
	if tmp, err := filepath.Glob(filepath.Join(s.root, "tmp", "ext-*")); err == nil {
		for _, d := range tmp {
			retry(func() error { return os.RemoveAll(d) })
		}
	}
	ents, err := os.ReadDir(filepath.Join(s.root, "instances"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, inst := range ents {
		if !inst.IsDir() {
			continue
		}
		key := inst.Name()
		unlock, err := s.lockKey(key)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		dirs, _ := os.ReadDir(s.extRoot(key))
		for _, d := range dirs {
			if !d.IsDir() || !lowerHex(d.Name(), 16) {
				continue // reads/ e o que vier depois
			}
			path := filepath.Join(s.extRoot(key), d.Name())
			e, err := s.extLoadLocked(key, d.Name())
			if errors.Is(err, ErrNoExternal) {
				if !errors.Is(err, errExtUnreadable) {
					retry(func() error { return os.RemoveAll(path) }) // removida a meio
				}
				continue // um conn.json que não se lê fica, para se ver
			}
			if err != nil {
				errs = append(errs, err)
				continue
			}
			gens, _ := os.ReadDir(filepath.Join(path, extMirrorDir))
			for _, g := range gens {
				if g.Name() != e.Gen {
					old := filepath.Join(path, extMirrorDir, g.Name())
					retry(func() error { return os.RemoveAll(old) })
				}
			}
		}
		unlock()
	}
	return errors.Join(errs...)
}
