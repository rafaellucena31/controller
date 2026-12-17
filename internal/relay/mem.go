package relay

// Memória externa (conectores): o relay guarda o que os hubs publicam, sempre
// cifrado. Recebe blobs e um manifesto cifrados, confere tokens (guarda só os
// SHA-256) e hashes, e nunca vê o texto das notas.
//
// Disco, em <Dir>/<id>/:
//
//	state.json  o estado do conector; gravá-lo (temporário + rename) é o commit
//	o/<sha256>  os blobs, com o SHA-256 do conteúdo no nome
//	tmp/        envios a meio
//
// Durabilidade: cada ficheiro é sincronizado antes do rename, e a pasta depois
// dele, por isso um commit confirmado nunca aponta para um blob perdido numa
// falha de energia. Isto vale em Linux, onde o relay corre. No Windows não se
// sincronizam pastas e o rename não é garantidamente atómico: serve para
// desenvolvimento e testes.
//
// Ver o plano «memória externa por conectores», secção 5.

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rafaellucena31/controller/internal/memshare"
)

const (
	memProtocol  = 1
	memStateFile = "state.json"
	memMaxKeep   = 512 // blobs numa geração
	// memMinBlob é o mínimo de um blob cifrado: versão + nonce + etiqueta.
	memMinBlob = 1 + 24 + 16
	// memWriteHeader leva o token de escrita de um conector. O de leitura vai
	// em "Authorization: Bearer"; o do relay também, mas só no registo.
	memWriteHeader = "X-Mem-Write"
	// memRegPrefix é o prefixo das pastas de um registo a meio.
	memRegPrefix = ".reg-"
)

// MemConfig configura a memória externa do relay.
type MemConfig struct {
	Dir         string // <state-dir>/mem
	MaxBlob     int64  // por blob (omissão: memshare.MaxBlob)
	MaxManifest int64  // por manifesto (omissão: memshare.MaxManifest)
	Log         *log.Logger
}

// MemStore guarda os conectores. Um lock por conector cobre o commit, a
// promoção de um envio, a abertura de um blob para leitura e a limpeza; nunca
// é segurado durante uma transferência.
type MemStore struct {
	cfg MemConfig

	mu     sync.Mutex
	conns  map[string]*memConn
	broken map[string]bool // pastas com um state.json ilegível: nem servidas nem substituídas
}

type memConn struct {
	id  string
	dir string

	mu      sync.Mutex
	st      memState
	pending map[string]memPending // enviados e ainda sem um commit que os inclua
}

type memPending struct {
	size int64
	at   time.Time
}

// memState é o state.json de um conector.
type memState struct {
	V        int              `json:"v"`
	Read     string           `json:"read"`  // SHA-256 do token de leitura
	Write    string           `json:"write"` // SHA-256 do token de escrita
	Created  time.Time        `json:"created"`
	Seq      uint64           `json:"seq"`
	Sum      string           `json:"sum,omitempty"`      // SHA-256 do manifesto em vigor
	Manifest []byte           `json:"manifest,omitempty"` // cifrado
	Blobs    map[string]int64 `json:"blobs,omitempty"`    // a geração em vigor: nome → tamanho
	Revoked  bool             `json:"revoked,omitempty"`
}

// memFault simula uma falha num passo (só nos testes).
var memFault func(step string) error

func fault(step string) error {
	if memFault != nil {
		return memFault(step)
	}
	return nil
}

// OpenMem abre (ou cria) a memória externa em cfg.Dir e carrega os conectores.
func OpenMem(cfg MemConfig) (*MemStore, error) {
	if cfg.Dir == "" {
		return nil, errors.New("relay: memória externa sem pasta")
	}
	if cfg.MaxBlob <= 0 {
		cfg.MaxBlob = memshare.MaxBlob
	}
	if cfg.MaxManifest <= 0 {
		cfg.MaxManifest = memshare.MaxManifest
	}
	if cfg.Log == nil {
		cfg.Log = log.New(discard{}, "", 0)
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	s := &MemStore{cfg: cfg, conns: map[string]*memConn{}, broken: map[string]bool{}}
	entries, err := os.ReadDir(cfg.Dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, memRegPrefix) {
			os.RemoveAll(filepath.Join(cfg.Dir, name)) // registo que não chegou ao fim
			continue
		}
		if !e.IsDir() || !memshare.ValidID(name) {
			continue
		}
		c, err := s.load(name)
		if err != nil {
			cfg.Log.Printf("memória: conector %s… com estado ilegível, fora de serviço: %v", name[:8], err)
			s.broken[name] = true
			continue
		}
		s.conns[c.id] = c
	}
	return s, nil
}

func (s *MemStore) load(id string) (*memConn, error) {
	dir := filepath.Join(s.cfg.Dir, id)
	raw, err := os.ReadFile(filepath.Join(dir, memStateFile))
	if err != nil {
		return nil, err
	}
	var st memState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	switch {
	case st.V != memProtocol:
		return nil, errors.New("versão desconhecida")
	case !memshare.ValidHash(st.Read) || !memshare.ValidHash(st.Write):
		return nil, errors.New("hashes dos tokens inválidos")
	case (st.Seq == 0) != (len(st.Manifest) == 0):
		return nil, errors.New("sequência e manifesto não batem")
	case st.Seq > 0 && st.Sum != sum256(st.Manifest):
		return nil, errors.New("o manifesto não bate com o hash")
	}
	for b, size := range st.Blobs {
		if !memshare.ValidHash(b) {
			return nil, errors.New("nome de blob inválido")
		}
		if fi, err := os.Stat(filepath.Join(dir, "o", b)); err != nil || fi.Size() != size {
			// Fica servido como está: o hub que publica dá por isso pelo estado
			// e volta a enviar (o envio repara um blob com o tamanho errado).
			s.cfg.Log.Printf("memória: conector %s…: blob %s… em falta ou com o tamanho errado", id[:8], b[:8])
		}
	}
	for _, d := range []string{"o", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	return &memConn{id: id, dir: dir, st: st, pending: map[string]memPending{}}, nil
}

func sum256(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// serveMem responde às rotas /v1/mem. Devolve false se o caminho não for delas.
func (h *Hub) serveMem(w http.ResponseWriter, r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/v1/mem")
	if !ok || (rest != "" && rest[0] != '/') {
		return false
	}
	s := h.cfg.Mem
	if s == nil {
		return false // sem memória externa: 404 sem HeaderMem
	}
	w.Header().Set(memshare.HeaderMem, "1")
	w.Header().Set("Cache-Control", "no-store")
	if rest == "" {
		switch r.Method {
		case http.MethodGet:
			s.caps(w)
		case http.MethodPost:
			s.register(w, r, h.cfg.Token)
		default:
			memshare.WriteError(w, memshare.CodeBadRequest)
		}
		return true
	}
	parts := strings.Split(rest[1:], "/")
	id := parts[0]
	if !memshare.ValidID(id) {
		memshare.WriteError(w, memshare.CodeBadRequest)
		return true
	}
	switch {
	case len(parts) == 3 && parts[1] == "o" && r.Method == http.MethodPost:
		s.upload(w, r, id, parts[2])
	case len(parts) == 3 && parts[1] == "o" && r.Method == http.MethodGet:
		s.blob(w, r, id, parts[2])
	case len(parts) == 2 && parts[1] == "commit" && r.Method == http.MethodPost:
		s.commit(w, r, id)
	case len(parts) == 2 && parts[1] == "state" && r.Method == http.MethodGet:
		s.state(w, r, id)
	case len(parts) == 2 && parts[1] == "manifest" && r.Method == http.MethodGet:
		s.manifest(w, r, id)
	default:
		memshare.WriteError(w, memshare.CodeBadRequest)
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// bearer lê "Authorization: Bearer <token>"; sem o esquema não há token.
func bearer(r *http.Request) string {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return tok
}

// sameToken compara dois tokens de comprimento variável em tempo constante
// (compara os SHA-256, que têm sempre 32 bytes).
func sameToken(got, want string) bool {
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return want != "" && subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// caps diz que este relay tem memória externa, a versão e os limites.
func (s *MemStore) caps(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, map[string]int64{
		"v":            memProtocol,
		"max_blob":     s.cfg.MaxBlob,
		"max_manifest": s.cfg.MaxManifest,
		"max_keep":     memMaxKeep,
	})
}

// register cria um conector. Pede o token do relay, para que um estranho não
// gaste disco. Só cria: um id que já existe (revogado ou ilegível incluídos)
// dá exists. A pasta é montada à parte e só ganha o nome do id inteira.
func (s *MemStore) register(w http.ResponseWriter, r *http.Request, relayToken string) {
	if !sameToken(bearer(r), relayToken) {
		memshare.WriteError(w, memshare.CodeBadToken)
		return
	}
	var req struct {
		ID    string `json:"id"`
		Read  string `json:"read"`
		Write string `json:"write"`
	}
	if !decodeBody(w, r, 4096, &req) {
		return
	}
	if !memshare.ValidID(req.ID) || !memshare.ValidHash(req.Read) || !memshare.ValidHash(req.Write) || req.Read == req.Write {
		memshare.WriteError(w, memshare.CodeBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns[req.ID] != nil || s.broken[req.ID] {
		memshare.WriteError(w, memshare.CodeExists)
		return
	}
	dir := filepath.Join(s.cfg.Dir, req.ID)
	if _, err := os.Lstat(dir); err == nil {
		memshare.WriteError(w, memshare.CodeExists)
		return
	} else if !errors.Is(err, fs.ErrNotExist) {
		s.internal(w, "registar", req.ID, err)
		return
	}
	st := memState{V: memProtocol, Read: req.Read, Write: req.Write, Created: time.Now().UTC()}
	if err := s.create(dir, st); err != nil {
		s.internal(w, "registar", req.ID, err)
		return
	}
	s.conns[req.ID] = &memConn{id: req.ID, dir: dir, st: st, pending: map[string]memPending{}}
	s.cfg.Log.Printf("memória: conector %s… registado", req.ID[:8])
	writeJSON(w, http.StatusCreated, map[string]string{"id": req.ID})
}

// create monta a pasta de um conector novo em .reg-*, com o estado inicial, e
// muda-lhe o nome para dir. Uma falha a meio deixa só a .reg-*, que o
// arranque apaga.
func (s *MemStore) create(dir string, st memState) error {
	stage, err := os.MkdirTemp(s.cfg.Dir, memRegPrefix)
	if err != nil {
		return err
	}
	err = func() error {
		for _, d := range []string{"o", "tmp"} {
			if err := os.Mkdir(filepath.Join(stage, d), 0o700); err != nil {
				return err
			}
		}
		if renamed, err := writeState(stage, st); !renamed || err != nil {
			return errors.Join(err, errors.New("estado inicial"))
		}
		if err := fault("reg-rename"); err != nil {
			return err
		}
		return os.Rename(stage, dir)
	}()
	if err != nil {
		os.RemoveAll(stage)
		return err
	}
	if err := syncDir(s.cfg.Dir); err != nil {
		// A pasta já tem o nome certo; se a entrada se perder, o registo
		// repete-se (o hub resolve o 409 pelo estado).
		s.cfg.Log.Printf("memória: registo sem fsync da pasta: %v", err)
	}
	return nil
}

// decodeBody lê um corpo JSON pequeno: um só documento, com limite e sem
// campos desconhecidos.
func decodeBody(w http.ResponseWriter, r *http.Request, max int64, v any) bool {
	if r.ContentLength > max {
		memshare.WriteError(w, memshare.CodeTooLarge)
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	if err != nil {
		memshare.WriteError(w, memshare.CodeBadRequest)
		return false
	}
	if int64(len(raw)) > max {
		memshare.WriteError(w, memshare.CodeTooLarge)
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		memshare.WriteError(w, memshare.CodeBadRequest)
		return false
	}
	return true
}

// internal responde a uma falha do próprio relay (o detalhe fica no log).
func (s *MemStore) internal(w http.ResponseWriter, what, id string, err error) {
	s.cfg.Log.Printf("memória: %s %s…: %v", what, id[:8], err)
	if errors.Is(err, syscall.ENOSPC) {
		memshare.WriteError(w, memshare.CodeQuota)
		return
	}
	memshare.WriteError(w, memshare.CodeInternal)
}

// open devolve o conector se o token do pedido servir. write escolhe o token
// de escrita (X-Mem-Write) ou o de leitura (Authorization: Bearer).
func (s *MemStore) open(r *http.Request, id string, write bool) (*memConn, memshare.Code) {
	s.mu.Lock()
	c, broken := s.conns[id], s.broken[id]
	s.mu.Unlock()
	if c == nil {
		if broken {
			return nil, memshare.CodeInternal // existe, mas não se lê: não é «desconhecido»
		}
		return nil, memshare.CodeUnknownConnector
	}
	raw := bearer(r)
	if write {
		raw = r.Header.Get(memWriteHeader)
	}
	tok, err := hex.DecodeString(raw)
	if err != nil || len(tok) != memshare.TokenSize {
		tok = nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.Revoked {
		return nil, memshare.CodeRevoked
	}
	hash := c.st.Read
	if write {
		hash = c.st.Write
	}
	if tok == nil || !memshare.TokenMatches(tok, hash) {
		return nil, memshare.CodeBadToken
	}
	return c, ""
}

// upload recebe um blob em fluxo para tmp/ e só depois, com o lock, o promove
// para o/. O nome tem de ser o SHA-256 do corpo. Um blob que já cá está é
// recebido e conferido na mesma; se o que está no disco tiver outro tamanho
// (estragado), é substituído pelo que chegou.
func (s *MemStore) upload(w http.ResponseWriter, r *http.Request, id, name string) {
	if !memshare.ValidHash(name) {
		memshare.WriteError(w, memshare.CodeBadRequest)
		return
	}
	c, code := s.open(r, id, true)
	if code != "" {
		memshare.WriteError(w, code)
		return
	}
	if r.ContentLength > s.cfg.MaxBlob {
		memshare.WriteError(w, memshare.CodeTooLarge)
		return
	}
	tmp, size, sum, err := c.receive(r.Body, s.cfg.MaxBlob)
	switch {
	case errors.Is(err, errTooLarge):
		memshare.WriteError(w, memshare.CodeTooLarge)
		return
	case errors.Is(err, errBody):
		memshare.WriteError(w, memshare.CodeBadRequest)
		return
	case err != nil:
		s.internal(w, "receber um blob de", id, err)
		return
	}
	defer os.Remove(tmp) // sem efeito depois do rename
	if sum != name || size < memMinBlob {
		memshare.WriteError(w, memshare.CodeBadRequest)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.Revoked {
		memshare.WriteError(w, memshare.CodeRevoked)
		return
	}
	dst := filepath.Join(c.dir, "o", name)
	if fi, err := os.Lstat(dst); err != nil || !fi.Mode().IsRegular() || fi.Size() != size {
		err := fault("blob-rename")
		if err == nil {
			err = os.Rename(tmp, dst)
		}
		if err == nil {
			err = syncDir(filepath.Join(c.dir, "o"))
		}
		if err != nil {
			s.internal(w, "guardar um blob de", id, err)
			return
		}
	}
	c.pending[name] = memPending{size: size, at: time.Now()} // até um commit o incluir
	w.WriteHeader(http.StatusNoContent)
}

var (
	errTooLarge = errors.New("demasiado grande")
	errBody     = errors.New("corpo do pedido interrompido")
)

// bodyReader distingue uma falha a ler o pedido de uma falha do disco.
type bodyReader struct {
	r   io.Reader
	err error
}

func (b *bodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		b.err = err
	}
	return n, err
}

// receive copia o corpo para um temporário em tmp/, sem passar de max.
func (c *memConn) receive(body io.Reader, max int64) (path string, size int64, sum string, err error) {
	f, err := os.CreateTemp(filepath.Join(c.dir, "tmp"), "up-*")
	if err != nil {
		return "", 0, "", err
	}
	h := sha256.New()
	br := &bodyReader{r: io.LimitReader(body, max+1)}
	n, err := io.Copy(io.MultiWriter(f, h), br)
	switch {
	case br.err != nil:
		err = errBody
	case err == nil && n > max:
		err = errTooLarge
	case err == nil:
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", 0, "", err
	}
	return f.Name(), n, hex.EncodeToString(h.Sum(nil)), nil
}

// commit passa a geração em vigor para {seq, manifesto, manter}. Ordem, com o
// lock do conector: não revogado; sequência; blobs de «manter» presentes;
// gravar state.json; trocar a RAM; responder; apagar os que saíram.
//
// Repetição: a mesma sequência só dá sucesso com o mesmo manifesto e o mesmo
// conjunto de blobs; qualquer diferença é stale_seq.
func (s *MemStore) commit(w http.ResponseWriter, r *http.Request, id string) {
	c, code := s.open(r, id, true)
	if code != "" {
		memshare.WriteError(w, code)
		return
	}
	var req struct {
		Seq      uint64   `json:"seq"`
		Manifest []byte   `json:"manifest"` // base64 no JSON
		Keep     []string `json:"keep"`     // obrigatório; [] é uma geração vazia
	}
	if !decodeBody(w, r, s.cfg.MaxManifest*4/3+memMaxKeep*72+1024, &req) {
		return
	}
	if int64(len(req.Manifest)) > s.cfg.MaxManifest || len(req.Keep) > memMaxKeep {
		memshare.WriteError(w, memshare.CodeTooLarge)
		return
	}
	if req.Seq == 0 || req.Keep == nil || len(req.Manifest) < memMinBlob || req.Manifest[0] != memshare.FormatVersion {
		memshare.WriteError(w, memshare.CodeBadRequest)
		return
	}
	keep := map[string]bool{}
	for _, b := range req.Keep {
		if !memshare.ValidHash(b) || keep[b] {
			memshare.WriteError(w, memshare.CodeBadRequest)
			return
		}
		keep[b] = true
	}
	sum := sum256(req.Manifest)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.Revoked {
		memshare.WriteError(w, memshare.CodeRevoked)
		return
	}
	switch {
	case req.Seq < c.st.Seq:
		memshare.WriteError(w, memshare.CodeStaleSeq)
		return
	case req.Seq == c.st.Seq:
		if sum != c.st.Sum || !sameSet(keep, c.st.Blobs) {
			memshare.WriteError(w, memshare.CodeStaleSeq)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"seq": c.st.Seq, "sum": c.st.Sum}) // repetição
		return
	}
	blobs := make(map[string]int64, len(keep))
	for b := range keep {
		fi, err := os.Lstat(filepath.Join(c.dir, "o", b))
		if errors.Is(err, fs.ErrNotExist) {
			memshare.WriteError(w, memshare.CodeMissingBlob)
			return
		}
		if err != nil || !fi.Mode().IsRegular() {
			s.internal(w, "commit de", id, errors.Join(err, errors.New("blob "+b[:8]+"… ilegível")))
			return
		}
		blobs[b] = fi.Size()
	}
	next := c.st
	next.Seq, next.Sum, next.Manifest, next.Blobs = req.Seq, sum, req.Manifest, blobs
	renamed, err := writeState(c.dir, next)
	if !renamed {
		s.internal(w, "commit de", id, err) // vale o state.json anterior
		return
	}
	old := c.st.Blobs
	c.st = next
	for b := range keep {
		delete(c.pending, b)
	}
	if err != nil {
		// O state.json novo já está no lugar, mas pode não sobreviver a uma
		// falha de energia: não se apaga nada da geração anterior. O hub
		// repete o commit, e a repetição dá sucesso.
		s.internal(w, "commit (sem fsync da pasta) de", id, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"seq": next.Seq, "sum": next.Sum})
	for b := range old {
		if _, cur := blobs[b]; cur {
			continue
		}
		if _, pend := c.pending[b]; pend {
			continue // voltou a ser enviado para a geração seguinte
		}
		if err := os.Remove(filepath.Join(c.dir, "o", b)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.cfg.Log.Printf("memória: %s…: blob antigo fica para a limpeza: %v", id[:8], err)
		}
	}
}

func sameSet(a map[string]bool, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

// writeState grava state.json por inteiro: temporário na mesma pasta, fsync,
// rename e fsync da pasta. renamed diz se o novo já está no lugar: com
// renamed falso vale o anterior; com renamed verdadeiro e erro, o novo está
// no lugar mas a pasta não foi sincronizada.
func writeState(dir string, st memState) (renamed bool, err error) {
	raw, err := json.Marshal(st)
	if err != nil {
		return false, err
	}
	f, err := os.CreateTemp(dir, "state-*.tmp")
	if err != nil {
		return false, err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = fault("state-rename")
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, memStateFile))
	}
	if err != nil {
		os.Remove(f.Name())
		return false, err
	}
	if err := fault("state-sync"); err != nil {
		return true, err
	}
	return true, syncDir(dir)
}

// syncDir sincroniza uma pasta (as entradas criadas ou renomeadas nela). No
// Windows não se abre uma pasta para isto.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// state diz ao hub que publica o que está em vigor (token de escrita).
func (s *MemStore) state(w http.ResponseWriter, r *http.Request, id string) {
	c, code := s.open(r, id, true)
	if code != "" {
		memshare.WriteError(w, code)
		return
	}
	c.mu.Lock()
	blobs := make([]string, 0, len(c.st.Blobs))
	used := int64(len(c.st.Manifest))
	for b, n := range c.st.Blobs {
		blobs = append(blobs, b)
		used += n
	}
	var pending int64
	for _, p := range c.pending {
		pending += p.size
	}
	out := map[string]any{"seq": c.st.Seq, "sum": c.st.Sum, "bytes": used, "pending_bytes": pending}
	c.mu.Unlock()
	sort.Strings(blobs)
	out["blobs"] = blobs
	writeJSON(w, http.StatusOK, out)
}

// manifest serve o manifesto em vigor, da RAM. Com If-None-Match igual ao
// ETag responde 304 sem tocar no disco.
func (s *MemStore) manifest(w http.ResponseWriter, r *http.Request, id string) {
	c, code := s.open(r, id, false)
	if code != "" {
		memshare.WriteError(w, code)
		return
	}
	c.mu.Lock()
	seq, sum, m := c.st.Seq, c.st.Sum, c.st.Manifest
	c.mu.Unlock()
	if seq == 0 {
		memshare.WriteError(w, memshare.CodeNotPublished)
		return
	}
	etag := `"` + sum + `"`
	w.Header().Set("ETag", etag)
	if etagMatch(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(m)))
	w.Write(m) // m nunca é alterado: um commit troca o slice inteiro
}

// etagMatch aplica If-None-Match (RFC 9110 §13.1.2): comparação fraca, "*"
// e vários valores.
func etagMatch(values []string, etag string) bool {
	for _, v := range values {
		for _, t := range strings.Split(v, ",") {
			t = strings.TrimSpace(t)
			if t == "*" || strings.TrimPrefix(t, "W/") == etag {
				return true
			}
		}
	}
	return false
}

// blob serve um blob da geração em vigor. O ficheiro é aberto com o lock e
// enviado sem ele.
func (s *MemStore) blob(w http.ResponseWriter, r *http.Request, id, name string) {
	if !memshare.ValidHash(name) {
		memshare.WriteError(w, memshare.CodeBadRequest)
		return
	}
	c, code := s.open(r, id, false)
	if code != "" {
		memshare.WriteError(w, code)
		return
	}
	c.mu.Lock()
	_, cur := c.st.Blobs[name]
	var f *os.File
	var err error
	if cur {
		f, err = os.Open(filepath.Join(c.dir, "o", name))
	}
	c.mu.Unlock()
	if !cur {
		memshare.WriteError(w, memshare.CodeGoneBlob)
		return
	}
	if err != nil {
		s.internal(w, "abrir um blob de", id, err)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		s.internal(w, "abrir um blob de", id, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	io.Copy(w, f)
}
