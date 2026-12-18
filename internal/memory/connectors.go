package memory

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// Conectores de partilha (memória externa): quem partilha publica as notas de
// alguns projetos, cifradas, num relay. Cada instância guarda os seus em
// instances/<chave>/connectors.json, com o lock da instância. O ficheiro tem
// as chaves do conector: fica só no hub (0600) e nunca vai para a app.
//
// Ver o plano «memória externa por conectores», secção 4.

// MaxConnectors é o máximo de conectores por instância (os revogados não contam).
const MaxConnectors = 16

// MaxConnAllow é o máximo de notas «enviar mesmo assim» de um conector.
const MaxConnAllow = 2000

const connectorsFile = "connectors.json"

// Estados de um conector.
const (
	ConnRegistering = "registering" // criado; o registo no relay ainda não foi confirmado
	ConnRegistered  = "registered"  // registado no relay; ainda sem nenhum commit
	ConnPublished   = "published"   // o relay confirmou pelo menos um commit
	ConnRevoking    = "revoking"    // revogação pedida, ainda não confirmada pelo relay
	ConnRevoked     = "revoked"     // revogado: definitivo
)

var (
	ErrConnLimit   = fmt.Errorf("já há %d conectores nesta instância", MaxConnectors)
	ErrNoConnector = errors.New("conector desconhecido")
)

// Connector é um conector de partilha, como fica no disco.
type Connector struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Instance string `json:"instance"` // o código da instância (a pasta só tem o hash)

	// O relay da publicação atual. Só MoveConnector o pode mudar.
	Relay string `json:"relay"` // https://host[:porta]
	Pin   string `json:"pin,omitempty"`

	EncKey     string `json:"enc_key"`     // k_cifra, em hex: nunca sai do hub
	ReadHash   string `json:"read_hash"`   // SHA-256 do token de leitura (o relay guarda o mesmo)
	WriteToken string `json:"write_token"` // token de escrita, em hex: só este hub o tem

	// Âmbito: todos os projetos da instância (também os criados depois), ou
	// a lista; a empresa é à parte.
	All      bool     `json:"all"`
	Projects []string `json:"projects,omitempty"`
	Company  bool     `json:"company,omitempty"`

	Created time.Time `json:"created"`
	State   string    `json:"state"`
	Seq     uint64    `json:"seq"`             // a última sequência usada (nunca volta atrás)
	Error   string    `json:"error,omitempty"` // o último erro, para a app

	// A última publicação confirmada pelo relay: o SHA-256 do manifesto
	// cifrado (Sum), o hash do que foi enviado (Hash: nomes, contagens e os
	// hashes em claro dos pacotes; muda com «enviar mesmo assim», nomes e
	// âmbito) e os blobs em vigor, para reaproveitar os que não mudaram.
	Sum       string     `json:"sum,omitempty"`
	Hash      string     `json:"hash,omitempty"`
	Blobs     []ConnBlob `json:"blobs,omitempty"`
	Published time.Time  `json:"published,omitzero"` // quando
	Checked   time.Time  `json:"checked,omitzero"`   // a última vez que o relay confirmou o estado

	// Pending é a publicação começada e ainda não confirmada: gravada antes
	// do primeiro pedido, confirmada (ou deitada fora) pelo estado do relay.
	Pending *ConnPending `json:"pending,omitempty"`

	// Halt: o ciclo não tenta sozinho (o relay recusou o token de escrita).
	// Só «Sincronizar agora» volta a tentar.
	Halt string `json:"halt,omitempty"`

	// Allow são as notas retidas que o utilizador mandou enviar mesmo assim,
	// cada uma numa versão: se a nota mudar, volta a ser avaliada.
	Allow []ConnAllow `json:"allow,omitempty"`
}

// ConnAllow é uma nota retida que vai mesmo assim, só nesta versão.
type ConnAllow struct {
	Project string `json:"project"` // id do projeto, ou "empresa"
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ConnBlob é o pacote de um projeto numa publicação.
type ConnBlob struct {
	ID    string `json:"id"`    // id do projeto (ou "empresa")
	Name  string `json:"name"`  // nome do projeto, como foi no manifesto
	Notes int    `json:"notes"` // notas no pacote
	Blob  string `json:"blob"`  // SHA-256 do cifrado: o nome no relay
	Size  int64  `json:"size"`  // bytes do cifrado
	Sum   string `json:"sum"`   // SHA-256 do pacote em claro
}

// ConnPending é uma publicação por confirmar.
type ConnPending struct {
	Seq   uint64     `json:"seq"`
	Sum   string     `json:"sum"`  // SHA-256 do manifesto cifrado
	Hash  string     `json:"hash"` // o Hash que fica se for confirmada
	Blobs []ConnBlob `json:"blobs"`
}

func (b ConnBlob) check() bool {
	return b.ID != "" && lowerHex(b.Blob, 32) && lowerHex(b.Sum, 32) && b.Size > 0 && b.Notes >= 0
}

// clone copia c sem partilhar as listas nem a operação pendente.
func (c Connector) clone() Connector {
	c.Projects = slices.Clone(c.Projects)
	c.Blobs = slices.Clone(c.Blobs)
	c.Allow = slices.Clone(c.Allow)
	if c.Pending != nil {
		p := *c.Pending
		p.Blobs = slices.Clone(p.Blobs)
		c.Pending = &p
	}
	return c
}

// lowerHex diz se s é hex minúsculo com n bytes (a forma canónica do
// protocolo: o relay recusa maiúsculas).
func lowerHex(s string, n int) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == n && s == strings.ToLower(s)
}

var connStates = map[string]bool{ConnRegistering: true, ConnRegistered: true, ConnPublished: true, ConnRevoking: true, ConnRevoked: true}

// connNext são as mudanças de estado permitidas (além de ficar no mesmo).
// Revogado é definitivo; chega-se lá de qualquer estado quando o relay o
// confirma (uma revogação cuja resposta se perdeu).
var connNext = map[string][]string{
	ConnRegistering: {ConnRegistered, ConnRevoking, ConnRevoked},
	ConnRegistered:  {ConnPublished, ConnRevoking, ConnRevoked},
	ConnPublished:   {ConnRevoking, ConnRevoked},
	ConnRevoking:    {ConnRevoked},
}

func (c Connector) check() error {
	switch {
	case !lowerHex(c.ID, 16), c.Instance == "", c.Name == "", !strings.HasPrefix(c.Relay, "https://"),
		c.Pin != "" && !lowerHex(c.Pin, 32):
		return fmt.Errorf("%w: conector", ErrInvalid)
	case !lowerHex(c.EncKey, 32), !lowerHex(c.ReadHash, 32), !lowerHex(c.WriteToken, 32):
		return fmt.Errorf("%w: chaves do conector", ErrInvalid)
	case !connStates[c.State]:
		return fmt.Errorf("%w: estado do conector", ErrInvalid)
	case c.All && len(c.Projects) > 0, !c.All && len(c.Projects) == 0 && !c.Company:
		return fmt.Errorf("%w: âmbito do conector", ErrInvalid)
	case c.Sum != "" && !lowerHex(c.Sum, 32), c.Hash != "" && !lowerHex(c.Hash, 32),
		slices.ContainsFunc(c.Blobs, func(b ConnBlob) bool { return !b.check() }):
		return fmt.Errorf("%w: publicação do conector", ErrInvalid)
	case len(c.Allow) > MaxConnAllow, slices.ContainsFunc(c.Allow, func(a ConnAllow) bool {
		return a.Project == "" || ValidName(a.Name) != nil || !lowerHex(a.Version, 8)
	}):
		return fmt.Errorf("%w: notas a enviar mesmo assim", ErrInvalid)
	case c.Pending != nil && (c.Pending.Seq == 0 || c.Pending.Seq > c.Seq || !lowerHex(c.Pending.Sum, 32) || !lowerHex(c.Pending.Hash, 32) ||
		slices.ContainsFunc(c.Pending.Blobs, func(b ConnBlob) bool { return !b.check() })):
		return fmt.Errorf("%w: publicação pendente do conector", ErrInvalid)
	}
	return nil
}

// mine diz se c é um conector válido da pasta key. Os outros (copiados de
// outra instância, ou estragados) ficam no ficheiro, mas não se veem nem se
// mudam.
func mine(key string, c Connector) bool {
	k, err := InstanceKey(c.Instance)
	return err == nil && k == key && c.check() == nil
}

func (s *Store) connPath(key string) string { return filepath.Join(s.instDir(key), connectorsFile) }

func (s *Store) connsLocked(key string) ([]Connector, error) {
	raw, err := readFile(s.connPath(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cs []Connector
	if err := json.Unmarshal(raw, &cs); err != nil {
		return nil, fmt.Errorf("connectors.json: %w", err)
	}
	return cs, nil
}

func (s *Store) saveConnsLocked(key string, cs []Connector) error {
	sort.Slice(cs, func(i, j int) bool { return cs[i].Created.Before(cs[j].Created) })
	raw, err := json.MarshalIndent(cs, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.root, "tmp"), s.connPath(key), raw)
}

// Connectors devolve os conectores da instância, pela ordem em que foram criados.
func (s *Store) Connectors(inst string) ([]Connector, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return nil, err
	}
	defer unlock()
	cs, err := s.connsLocked(key)
	if err != nil {
		return nil, err
	}
	var out []Connector
	for _, c := range cs {
		if mine(key, c) {
			out = append(out, c)
		}
	}
	return out, nil
}

// AddConnector guarda um conector novo. Recusa um id repetido e o 17.º
// conector vivo.
func (s *Store) AddConnector(inst string, c Connector) error {
	if err := c.check(); err != nil {
		return err
	}
	if c.Instance != inst {
		return fmt.Errorf("%w: conector de outra instância", ErrInvalid)
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return err
	}
	defer unlock()
	cs, err := s.connsLocked(key)
	if err != nil {
		return err
	}
	live := 0
	for _, o := range cs {
		if o.ID == c.ID {
			return fmt.Errorf("%w: conector repetido", ErrInvalid)
		}
		if k, err := InstanceKey(o.Instance); err == nil && k == key && o.State != ConnRevoked {
			live++ // um estragado desta instância também ocupa a vaga
		}
	}
	if live >= MaxConnectors {
		return ErrConnLimit
	}
	if c.Created.IsZero() {
		c.Created = s.now().UTC()
	}
	return s.saveConnsLocked(key, append(cs, c))
}

// UpdateConnector muda um conector com fn, com o lock da instância. Se fn
// devolver um erro, nada muda. O id, a instância, o relay, o pin e as chaves
// não mudam; o estado só avança (connNext) e a sequência nunca recua
// (ErrInvalid se fn o tentar).
func (s *Store) UpdateConnector(inst, id string, fn func(*Connector) error) (Connector, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Connector{}, err
	}
	defer unlock()
	cs, err := s.connsLocked(key)
	if err != nil {
		return Connector{}, err
	}
	for i := range cs {
		if cs[i].ID != id || !mine(key, cs[i]) {
			continue
		}
		old, c := cs[i], cs[i].clone()
		if err := fn(&c); err != nil {
			return old, err
		}
		if c.ID != old.ID || c.Instance != old.Instance || c.Relay != old.Relay || c.Pin != old.Pin ||
			c.EncKey != old.EncKey || c.ReadHash != old.ReadHash || c.WriteToken != old.WriteToken || !c.Created.Equal(old.Created) {
			return old, fmt.Errorf("%w: a identidade de um conector não muda", ErrInvalid)
		}
		if c.State != old.State && !slices.Contains(connNext[old.State], c.State) {
			return old, fmt.Errorf("%w: um conector %s não passa a %s", ErrInvalid, old.State, c.State)
		}
		if c.Seq < old.Seq {
			return old, fmt.Errorf("%w: a sequência de um conector não recua", ErrInvalid)
		}
		if err := c.check(); err != nil {
			return old, err
		}
		cs[i] = c
		return c, s.saveConnsLocked(key, cs)
	}
	return Connector{}, ErrNoConnector
}

// MoveConnector instala um registo já confirmado no destino. Não reutiliza
// blobs nem confirmações de outro relay. Repetir depois de uma falha não
// apaga uma publicação já feita no destino.
func (s *Store) MoveConnector(inst, id, addr, pin string, seq uint64) (Connector, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Connector{}, err
	}
	defer unlock()
	cs, err := s.connsLocked(key)
	if err != nil {
		return Connector{}, err
	}
	for i, c := range cs {
		if c.ID != id || !mine(key, c) || c.State == ConnRevoking || c.State == ConnRevoked {
			continue
		}
		if c.Relay == addr && c.Pin == pin {
			return c, nil
		}
		c.Relay, c.Pin, c.Seq = addr, pin, max(c.Seq, seq)
		c.State, c.Error, c.Halt = ConnRegistered, "", ""
		c.Sum, c.Hash, c.Blobs, c.Pending = "", "", nil, nil
		c.Published, c.Checked = time.Time{}, time.Time{}
		if err := c.check(); err != nil {
			return Connector{}, err
		}
		cs[i] = c
		return c, s.saveConnsLocked(key, cs)
	}
	return Connector{}, ErrNoConnector
}

// RemoveConnector tira um conector do ficheiro (um registo que falhou, ou um
// revogado que o utilizador apaga).
func (s *Store) RemoveConnector(inst, id string) error {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return err
	}
	defer unlock()
	cs, err := s.connsLocked(key)
	if err != nil {
		return err
	}
	for i := range cs {
		if cs[i].ID == id && mine(key, cs[i]) {
			return s.saveConnsLocked(key, append(cs[:i], cs[i+1:]...))
		}
	}
	return ErrNoConnector
}

// RemoveRegistering tira um conector que o relay recusou registar, só se
// ainda estiver «a registar» e nunca tiver publicado nada (ErrNoConnector se
// já não estiver assim).
func (s *Store) RemoveRegistering(inst, id string) error {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return err
	}
	defer unlock()
	cs, err := s.connsLocked(key)
	if err != nil {
		return err
	}
	for i, c := range cs {
		if c.ID == id && mine(key, c) && c.State == ConnRegistering && c.Seq == 0 && c.Pending == nil && c.Sum == "" {
			return s.saveConnsLocked(key, append(cs[:i], cs[i+1:]...))
		}
	}
	return ErrNoConnector
}

// AllConnectors percorre as instâncias e devolve os conectores de todas, para
// o ciclo de publicação: um conector continua a ser tratado mesmo que a
// instância já não tenha projetos. Um ficheiro estragado não para os outros.
func (s *Store) AllConnectors() ([]Connector, error) {
	ents, err := os.ReadDir(filepath.Join(s.root, "instances"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Connector
	var errs []error
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		unlock, err := s.lockKey(e.Name())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		cs, err := s.connsLocked(e.Name())
		unlock()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, c := range cs {
			if mine(e.Name(), c) {
				out = append(out, c) // fora da pasta da sua instância, ou estragado, não conta
			}
		}
	}
	return out, errors.Join(errs...)
}

// Export devolve todas as notas de um scope, com o corpo e a versão, numa
// só passagem e com um só lock (para publicar). Uma nota que existe mas não
// se lê é um erro: a fotografia tem de estar inteira.
func (s *Store) Export(inst string, sc Scope) ([]Note, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.scanLocked(key, sc, true)
}
