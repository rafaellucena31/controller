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
// Espaço: cada conector tem uma quota para a geração em vigor e outra para os
// envios à espera de commit (assim um conector cheio consegue publicar a
// geração seguinte); o total do relay conta as duas e os envios em curso, que
// reservam o espaço antes de serem aceites.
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
	"net"
	"net/http"
	"net/netip"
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
	// memMinBlob é o mínimo de um blob cifrado: versão + nonce + etiqueta.
	memMinBlob = 1 + 24 + 16
	// memWriteHeader leva o token de escrita de um conector. O de leitura vai
	// em "Authorization: Bearer"; o do relay também, mas só no registo.
	memWriteHeader = "X-Mem-Write"
	// memRegPrefix é o prefixo das pastas de um registo a meio.
	memRegPrefix = ".reg-"
	// Limites ao carregar um state.json (folgados, para sobreviverem a uma
	// mudança dos limites; só travam um estado estragado e as contas a
	// transbordar).
	memLoadMaxBlobs = 1 << 16
	memLoadMaxSize  = 1 << 34
)

// MemConfig configura a memória externa do relay. Os zeros ficam com os
// valores do plano.
type MemConfig struct {
	Dir         string // <state-dir>/mem
	MaxBlob     int64  // por blob: 8 MiB
	MaxManifest int64  // por manifesto: 256 KiB

	MaxConnBytes    int64         // geração em vigor de um conector (manifesto incluído): 64 MiB
	MaxConnBlobs    int           // blobs numa geração: 512
	MaxPendingBytes int64         // envios à espera de commit, por conector: 64 MiB
	MaxPendingBlobs int           // idem, em número: 512
	MaxConns        int           // conectores vivos (os revogados não contam): 256
	MaxTotal        int64         // tudo junto, envios em curso incluídos: 2 GiB
	PendingTTL      time.Duration // envios sem commit apagados ao fim de: 1 h

	MaxRequests    int           // pedidos simultâneos nestas rotas: 32
	RequestTimeout time.Duration // prazo de cada pedido destas rotas (ler e responder): 60 s
	MaxFails       int           // tokens errados por IP antes do bloqueio: 10
	FailWindow     time.Duration // 5 min
	Lockout        time.Duration // 10 min
	SweepEvery     time.Duration // limpeza periódica: 5 min

	// TrustedProxies são os proxies (IPs ou redes) à frente do relay: só de
	// uma ligação vinda deles se lê o IP do cliente em X-Forwarded-For, para
	// o limitador. Vazio: vale o IP da ligação.
	TrustedProxies []string

	Log *log.Logger
}

func (c *MemConfig) setDefaults() {
	def := func(v *int64, d int64) {
		if *v <= 0 {
			*v = d
		}
	}
	defi := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	defd := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&c.MaxBlob, memshare.MaxBlob)
	def(&c.MaxManifest, memshare.MaxManifest)
	def(&c.MaxConnBytes, 64<<20)
	defi(&c.MaxConnBlobs, 512)
	def(&c.MaxPendingBytes, 64<<20)
	defi(&c.MaxPendingBlobs, 512)
	defi(&c.MaxConns, 256)
	def(&c.MaxTotal, 2<<30)
	defd(&c.PendingTTL, time.Hour)
	defi(&c.MaxRequests, 32)
	defd(&c.RequestTimeout, time.Minute)
	defi(&c.MaxFails, 10)
	defd(&c.FailWindow, 5*time.Minute)
	defd(&c.Lockout, 10*time.Minute)
	defd(&c.SweepEvery, 5*time.Minute)
	if c.Log == nil {
		c.Log = log.New(discard{}, "", 0)
	}
}

// MemStore guarda os conectores. Um lock por conector cobre o commit, a
// revogação, a promoção de um envio, a abertura de um blob para leitura e a
// limpeza; nunca é segurado durante uma transferência.
type MemStore struct {
	cfg   MemConfig
	sem   chan struct{}
	fails *failTable
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once

	proxies proxyList

	mu     sync.Mutex
	conns  map[string]*memConn
	broken map[string]bool // pastas com um state.json ilegível: nem servidas nem substituídas

	qmu   sync.Mutex
	total int64 // soma das pegadas de todos os conectores (ver footprint)
}

type memConn struct {
	id  string
	dir string

	mu        sync.Mutex
	st        memState
	pending   map[string]memPending // enviados e ainda sem um commit que os inclua
	inflight  int64                 // espaço reservado pelos envios em curso
	inflightN int
	active    map[string]bool // temporários de envios em curso (a limpeza não lhes toca)

	// dirty: o state.json em vigor já foi renomeado, mas a pasta não foi
	// sincronizada; uma falha de energia pode trazer de volta o anterior.
	// Enquanto dirty, durable guarda os blobs do anterior (a limpeza não os
	// apaga) e nenhum pedido é servido sem antes sincronizar (settle).
	dirty   bool
	durable map[string]int64
}

func newMemConn(id, dir string, st memState) *memConn {
	return &memConn{id: id, dir: dir, st: st, pending: map[string]memPending{}, active: map[string]bool{}}
}

type memPending struct {
	size int64
	at   time.Time
}

// memState é o state.json de um conector. Um revogado guarda só os hashes, a
// sequência e a marca: os dados saem.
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

func (st memState) published() int64 {
	n := int64(len(st.Manifest))
	for _, b := range st.Blobs {
		n += b
	}
	return n
}

// footprint é o espaço que o conector ocupa ou reservou: o manifesto, cada
// blob uma vez (em vigor, à espera ou da geração durável anterior) e os
// envios em curso. Com o lock do conector.
func (c *memConn) footprint() int64 {
	return footOf(c.st, c.pending, c.durable, c.inflight)
}

func footOf(st memState, pending map[string]memPending, durable map[string]int64, inflight int64) int64 {
	n := st.published() + inflight
	for b, p := range pending {
		if _, cur := st.Blobs[b]; !cur {
			n += p.size
		}
	}
	for b, size := range durable {
		_, cur := st.Blobs[b]
		_, pend := pending[b]
		if !cur && !pend {
			n += size
		}
	}
	return n
}

// settle sincroniza a pasta de um conector dirty. Com o lock do conector.
func (c *memConn) settle(s *MemStore) error {
	if !c.dirty {
		return nil
	}
	err := fault("settle")
	if err == nil {
		err = syncDir(c.dir)
	}
	if err != nil {
		return err
	}
	before := c.footprint()
	c.dirty, c.durable = false, nil
	s.adjust(c.footprint() - before)
	return nil
}

// pendingUse é o que conta para a quota dos envios à espera. Com o lock.
func (c *memConn) pendingUse() (bytes int64, blobs int) {
	for _, p := range c.pending {
		bytes += p.size
	}
	return bytes + c.inflight, len(c.pending) + c.inflightN
}

// tryAdjust soma delta ao total, se couber (um delta negativo cabe sempre).
func (s *MemStore) tryAdjust(delta int64) bool {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	if delta > 0 && s.total+delta > s.cfg.MaxTotal {
		return false
	}
	s.total += delta
	return true
}

// adjust soma delta ao total sem conferir o limite (libertar, ou ocupar o que
// já estava reservado).
func (s *MemStore) adjust(delta int64) {
	s.qmu.Lock()
	s.total += delta
	s.qmu.Unlock()
}

// memFault simula uma falha num passo (só nos testes).
var memFault func(step string) error

func fault(step string) error {
	if memFault != nil {
		return memFault(step)
	}
	return nil
}

// OpenMem abre (ou cria) a memória externa em cfg.Dir, carrega os conectores,
// apaga o que ficou de fora (envios a meio, blobs que nenhuma geração usa) e
// arranca a limpeza periódica. Close para-a.
func OpenMem(cfg MemConfig) (*MemStore, error) {
	if cfg.Dir == "" {
		return nil, errors.New("relay: memória externa sem pasta")
	}
	cfg.setDefaults()
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	s := &MemStore{
		cfg: cfg, conns: map[string]*memConn{}, broken: map[string]bool{},
		sem:   make(chan struct{}, cfg.MaxRequests),
		fails: newFailTable(cfg.MaxFails, cfg.FailWindow, cfg.Lockout),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	var err error
	if s.proxies, err = parseProxies(cfg.TrustedProxies); err != nil {
		return nil, err
	}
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
		s.total += c.footprint()
	}
	go s.janitor()
	return s, nil
}

// MemStats resume a memória externa, para o log do arranque.
type MemStats struct {
	Live, Revoked, Broken int
	Bytes                 int64
}

// Stats devolve o número de conectores e o espaço ocupado.
func (s *MemStore) Stats() MemStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := MemStats{Broken: len(s.broken)}
	for _, c := range s.conns {
		c.mu.Lock()
		if c.st.Revoked {
			st.Revoked++
		} else {
			st.Live++
		}
		c.mu.Unlock()
	}
	s.qmu.Lock()
	st.Bytes = s.total
	s.qmu.Unlock()
	return st
}

// Close para a limpeza periódica e espera que acabe.
func (s *MemStore) Close() {
	s.once.Do(func() { close(s.stop) })
	<-s.done
}

func (s *MemStore) janitor() {
	defer close(s.done)
	t := time.NewTicker(s.cfg.SweepEvery)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case now := <-t.C:
			s.sweep(now)
		}
	}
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
	case st.Revoked && (len(st.Manifest) > 0 || len(st.Blobs) > 0):
		return nil, errors.New("revogado com dados")
	case !st.Revoked && (st.Seq == 0) != (len(st.Manifest) == 0):
		return nil, errors.New("sequência e manifesto não batem")
	case !st.Revoked && st.Seq > 0 && st.Sum != sum256(st.Manifest):
		return nil, errors.New("o manifesto não bate com o hash")
	}
	if len(st.Blobs) > memLoadMaxBlobs {
		return nil, errors.New("demasiados blobs")
	}
	for b, size := range st.Blobs {
		if !memshare.ValidHash(b) {
			return nil, errors.New("nome de blob inválido")
		}
		if size < memMinBlob || size > memLoadMaxSize {
			return nil, errors.New("tamanho de blob impossível")
		}
	}
	c := newMemConn(id, dir, st)

	// Arranque: os envios a meio e à espera perderam-se com o processo; os
	// blobs que a geração em vigor não usa saem.
	if left, _ := filepath.Glob(filepath.Join(dir, "state-*.tmp")); len(left) > 0 {
		for _, f := range left {
			os.Remove(f)
		}
	}
	os.RemoveAll(filepath.Join(dir, "tmp"))
	for _, d := range []string{"o", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	if n := c.removeOrphans(); n > 0 {
		s.cfg.Log.Printf("memória: conector %s…: %d blobs sem uso apagados", id[:8], n)
	}
	for b, size := range st.Blobs {
		if fi, err := os.Stat(filepath.Join(dir, "o", b)); err != nil || fi.Size() != size {
			// Fica servido como está: o hub que publica dá por isso pelo estado
			// e volta a enviar (o envio repara um blob com o tamanho errado).
			s.cfg.Log.Printf("memória: conector %s…: blob %s… em falta ou com o tamanho errado", id[:8], b[:8])
		}
	}
	return c, nil
}

// removeOrphans apaga de o/ os blobs que nem a geração em vigor nem um envio
// à espera usam. Com o lock do conector (ou antes de ele ser servido).
func (c *memConn) removeOrphans() int {
	entries, err := os.ReadDir(filepath.Join(c.dir, "o"))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		name := e.Name()
		if _, cur := c.st.Blobs[name]; cur {
			continue
		}
		if _, pend := c.pending[name]; pend {
			continue
		}
		if _, keep := c.durable[name]; keep {
			continue
		}
		if os.RemoveAll(filepath.Join(c.dir, "o", name)) == nil {
			n++
		}
	}
	return n
}

// sweep apaga os envios à espera há mais de PendingTTL, os blobs sem uso e os
// temporários abandonados. Corre de SweepEvery em SweepEvery.
func (s *MemStore) sweep(now time.Time) {
	s.mu.Lock()
	conns := make([]*memConn, 0, len(s.conns))
	for _, c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		c.mu.Lock()
		before := c.footprint()
		if err := c.settle(s); err != nil {
			s.cfg.Log.Printf("memória: conector %s…: pasta ainda por sincronizar: %v", c.id[:8], err)
		}
		for name, p := range c.pending {
			if now.Sub(p.at) > s.cfg.PendingTTL {
				delete(c.pending, name)
			}
		}
		c.removeOrphans()
		if entries, err := os.ReadDir(filepath.Join(c.dir, "tmp")); err == nil {
			for _, e := range entries {
				if c.active[e.Name()] {
					continue // um envio em curso, mesmo que lento
				}
				if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > s.cfg.PendingTTL {
					os.Remove(filepath.Join(c.dir, "tmp", e.Name()))
				}
			}
		}
		s.adjust(c.footprint() - before)
		c.mu.Unlock()
	}
}

func sum256(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (s *MemStore) clientIP(r *http.Request) string { return s.proxies.clientIP(r) }

// proxyList são os proxies de confiança à frente do relay (IPs ou redes).
type proxyList []netip.Prefix

func parseProxies(list []string) (proxyList, error) {
	var out proxyList
	for _, p := range list {
		pf, err := netip.ParsePrefix(p)
		if err != nil {
			a, aerr := netip.ParseAddr(p)
			if aerr != nil {
				return nil, errors.New("relay: proxy inválido: " + p)
			}
			pf = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		out = append(out, pf.Masked())
	}
	return out, nil
}

// CheckProxies confere uma lista de proxies de confiança (IPs ou redes).
func CheckProxies(list []string) error {
	_, err := parseProxies(list)
	return err
}

// clientIP é o IP de quem fez o pedido, para o limitador. Atrás de um proxy
// de confiança é o primeiro endereço de X-Forwarded-For, a contar da direita,
// que não é de um proxy de confiança; numa ligação direta o cabeçalho não
// conta (senão bastava inventá-lo para fugir ao limitador).
func (pl proxyList) clientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	a, err := netip.ParseAddr(host)
	if err != nil || !pl.trusted(a) {
		return host
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		h, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break // cadeia estragada: fica o último endereço de confiança
		}
		if !pl.trusted(h) {
			return h.Unmap().String()
		}
		a = h
	}
	return a.Unmap().String()
}

func (pl proxyList) trusted(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range pl {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// clientIP é o IP de quem liga ao relay, para o limitador (ver
// proxyList.clientIP). Sem proxies no HubConfig, usa os da memória.
func (h *Hub) clientIP(r *http.Request) string {
	if len(h.proxies) == 0 && h.cfg.Mem != nil {
		return h.cfg.Mem.clientIP(r)
	}
	return h.proxies.clientIP(r)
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
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		w.Header().Set("Retry-After", "5")
		memshare.WriteError(w, memshare.CodeBusy)
		return true
	}
	// Prazo só nestas rotas: as salas são ligações longas e não o podem ter.
	// No fim tira-se (o servidor do Go também o limpa antes do pedido
	// seguinte da mesma ligação; fica por segurança).
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(s.cfg.RequestTimeout)
	rc.SetReadDeadline(deadline)
	rc.SetWriteDeadline(deadline)
	defer func() {
		rc.SetReadDeadline(time.Time{})
		rc.SetWriteDeadline(time.Time{})
	}()
	if rest == "" && r.Method == http.MethodGet {
		s.caps(w) // também com o IP bloqueado: diz que o relay tem memória
		return true
	}
	if s.fails.locked(s.clientIP(r)) {
		w.Header().Set("Retry-After", strconv.Itoa(int(s.cfg.Lockout.Seconds())))
		memshare.WriteError(w, memshare.CodeBusy)
		return true
	}
	if rest == "" {
		if r.Method == http.MethodPost {
			s.register(w, r, h.cfg.Token)
		} else {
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
	case len(parts) == 2 && parts[1] == "revoke" && r.Method == http.MethodPost:
		s.revoke(w, r, id)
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

// badToken conta um token errado no limitador da memória (não no das salas).
func (s *MemStore) badToken(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if s.fails.fail(ip) {
		s.cfg.Log.Printf("memória: token errado de %s: IP bloqueado por %s", ip, s.cfg.Lockout)
	}
	memshare.WriteError(w, memshare.CodeBadToken)
}

// caps diz que este relay tem memória externa, a versão e os limites.
func (s *MemStore) caps(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, map[string]int64{
		"v":                 memProtocol,
		"max_blob":          s.cfg.MaxBlob,
		"max_manifest":      s.cfg.MaxManifest,
		"max_keep":          int64(s.cfg.MaxConnBlobs),
		"max_conn_bytes":    s.cfg.MaxConnBytes,
		"max_pending_bytes": s.cfg.MaxPendingBytes,
		"max_pending_blobs": int64(s.cfg.MaxPendingBlobs),
	})
}

// register cria um conector. Pede o token do relay, para que um estranho não
// gaste disco. Só cria: um id que já existe (revogado ou ilegível incluídos)
// dá exists. A pasta é montada à parte e só ganha o nome do id inteira.
func (s *MemStore) register(w http.ResponseWriter, r *http.Request, relayToken string) {
	if !sameToken(bearer(r), relayToken) {
		s.badToken(w, r)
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
	live := 0
	for _, c := range s.conns {
		c.mu.Lock()
		if !c.st.Revoked {
			live++
		}
		c.mu.Unlock()
	}
	if live >= s.cfg.MaxConns {
		memshare.WriteError(w, memshare.CodeQuota)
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
	s.conns[req.ID] = newMemConn(req.ID, dir, st)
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
// de escrita (X-Mem-Write) ou o de leitura (Authorization: Bearer). Um
// conector revogado responde revoked a qualquer um que tenha o id.
func (s *MemStore) open(w http.ResponseWriter, r *http.Request, id string, write bool) *memConn {
	s.mu.Lock()
	c, broken := s.conns[id], s.broken[id]
	s.mu.Unlock()
	if c == nil {
		if broken {
			memshare.WriteError(w, memshare.CodeInternal) // existe, mas não se lê: não é «desconhecido»
		} else {
			memshare.WriteError(w, memshare.CodeUnknownConnector)
		}
		return nil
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
	err = c.settle(s) // um estado que ainda se pode perder não é servido
	revoked := c.st.Revoked
	hash := c.st.Read
	if write {
		hash = c.st.Write
	}
	c.mu.Unlock()
	if err != nil {
		s.internal(w, "sincronizar a pasta de", id, err)
		return nil
	}
	if revoked {
		memshare.WriteError(w, memshare.CodeRevoked)
		return nil
	}
	if tok == nil || !memshare.TokenMatches(tok, hash) {
		s.badToken(w, r)
		return nil
	}
	return c
}

// upload recebe um blob em fluxo para tmp/ e só depois, com o lock, o promove
// para o/. O nome tem de ser o SHA-256 do corpo. Um blob que já cá está é
// recebido e conferido na mesma; se o que está no disco tiver outro tamanho
// (estragado), é substituído pelo que chegou. O espaço é reservado antes de
// ler: o Content-Length, ou MaxBlob se não vier.
func (s *MemStore) upload(w http.ResponseWriter, r *http.Request, id, name string) {
	if !memshare.ValidHash(name) {
		memshare.WriteError(w, memshare.CodeBadRequest)
		return
	}
	c := s.open(w, r, id, true)
	if c == nil {
		return
	}
	if r.ContentLength > s.cfg.MaxBlob {
		memshare.WriteError(w, memshare.CodeTooLarge)
		return
	}
	reserve := r.ContentLength
	if reserve < 0 {
		reserve = s.cfg.MaxBlob
	}
	if code := c.reserve(s, reserve); code != "" {
		memshare.WriteError(w, code)
		return
	}
	consumed := false
	defer func() {
		if !consumed {
			c.release(s, reserve)
		}
	}()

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
	// A reserva passa a envio à espera num só passo: o total só muda pela
	// diferença (size ≤ reserva).
	before := c.footprint()
	c.inflight -= reserve
	c.inflightN--
	consumed = true
	c.pending[name] = memPending{size: size, at: time.Now()} // até um commit o incluir
	s.adjust(c.footprint() - before)
	w.WriteHeader(http.StatusNoContent)
}

// reserve guarda o espaço de um envio antes de o ler: na quota dos envios à
// espera do conector e no total do relay.
func (c *memConn) reserve(s *MemStore, n int64) memshare.Code {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.Revoked {
		return memshare.CodeRevoked
	}
	pb, pn := c.pendingUse()
	if pb+n > s.cfg.MaxPendingBytes || pn+1 > s.cfg.MaxPendingBlobs || !s.tryAdjust(n) {
		return memshare.CodeQuota
	}
	c.inflight += n
	c.inflightN++
	return ""
}

func (c *memConn) release(s *MemStore, n int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inflight -= n
	c.inflightN--
	s.adjust(-n)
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
	base := filepath.Base(f.Name())
	c.mu.Lock()
	c.active[base] = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.active, base)
		c.mu.Unlock()
	}()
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
// quotas; gravar state.json; trocar a RAM; responder; apagar os que saíram.
//
// Repetição: a mesma sequência só dá sucesso com o mesmo manifesto e o mesmo
// conjunto de blobs; qualquer diferença é stale_seq.
func (s *MemStore) commit(w http.ResponseWriter, r *http.Request, id string) {
	c := s.open(w, r, id, true)
	if c == nil {
		return
	}
	var req struct {
		Seq      uint64   `json:"seq"`
		Manifest []byte   `json:"manifest"` // base64 no JSON
		Keep     []string `json:"keep"`     // obrigatório; [] é uma geração vazia
	}
	if !decodeBody(w, r, s.cfg.MaxManifest*4/3+int64(s.cfg.MaxConnBlobs)*72+1024, &req) {
		return
	}
	if int64(len(req.Manifest)) > s.cfg.MaxManifest || len(req.Keep) > s.cfg.MaxConnBlobs {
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
	if next.published() > s.cfg.MaxConnBytes {
		memshare.WriteError(w, memshare.CodeQuota)
		return
	}

	// Só o aumento é reservado antes de gravar; uma redução só liberta espaço
	// depois de o estado novo estar no lugar.
	pendAfter := make(map[string]memPending, len(c.pending))
	for b, p := range c.pending {
		if !keep[b] {
			pendAfter[b] = p
		}
	}
	before := c.footprint()
	reserved := max(footOf(next, pendAfter, c.durable, c.inflight)-before, 0)
	if reserved > 0 && !s.tryAdjust(reserved) {
		memshare.WriteError(w, memshare.CodeQuota)
		return
	}
	renamed, err := writeState(c.dir, next)
	if !renamed {
		s.adjust(-reserved)
		s.internal(w, "commit de", id, err) // vale o state.json anterior
		return
	}
	old := c.st.Blobs
	c.st, c.pending = next, pendAfter
	if err != nil {
		// O state.json novo está no lugar mas pode não sobreviver a uma falha
		// de energia: os blobs do anterior ficam guardados (durable) e nenhum
		// pedido é servido até a pasta se sincronizar. A repetição do hub
		// sincroniza e dá sucesso.
		c.dirty, c.durable = true, old
		s.adjust(c.footprint() - before - reserved)
		s.internal(w, "commit (sem fsync da pasta) de", id, err)
		return
	}
	s.adjust(c.footprint() - before - reserved)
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

// revoke é definitivo: grava primeiro o state.json revogado, troca a RAM, e só
// depois apaga os dados. A partir daí todos os pedidos dão revoked (410), um
// envio que acabe depois é recusado e o id nunca volta a ser registado. Pedir
// de novo dá revoked, que o hub conta como sucesso.
func (s *MemStore) revoke(w http.ResponseWriter, r *http.Request, id string) {
	c := s.open(w, r, id, true)
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.Revoked {
		memshare.WriteError(w, memshare.CodeRevoked)
		return
	}
	next := c.st
	next.Revoked, next.Sum, next.Manifest, next.Blobs = true, "", nil, nil
	renamed, err := writeState(c.dir, next)
	if !renamed {
		s.internal(w, "revogar", id, err)
		return
	}
	before := c.footprint()
	old := c.st.Blobs
	c.st = next
	c.pending = map[string]memPending{}
	if err != nil {
		// Revogado na RAM, mas ainda se pode perder: os dados ficam (durable)
		// e nenhum pedido é servido até a pasta se sincronizar; só então a
		// repetição do hub recebe revoked, e a limpeza apaga os dados.
		c.dirty, c.durable = true, old
		s.adjust(c.footprint() - before)
		s.internal(w, "revogar (sem fsync da pasta)", id, err)
		return
	}
	s.adjust(c.footprint() - before)
	s.cfg.Log.Printf("memória: conector %s… revogado", id[:8])
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
	c.removeOrphans() // sem geração nem envios à espera: sai tudo de o/
	os.RemoveAll(filepath.Join(c.dir, "tmp"))
	os.MkdirAll(filepath.Join(c.dir, "tmp"), 0o700)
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
	c := s.open(w, r, id, true)
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.st.Revoked { // revogado entre open e aqui
		c.mu.Unlock()
		memshare.WriteError(w, memshare.CodeRevoked)
		return
	}
	blobs := make([]string, 0, len(c.st.Blobs))
	for b := range c.st.Blobs {
		blobs = append(blobs, b)
	}
	pb, pn := c.pendingUse()
	out := map[string]any{"seq": c.st.Seq, "sum": c.st.Sum, "bytes": c.st.published(),
		"pending_bytes": pb, "pending_blobs": pn}
	c.mu.Unlock()
	sort.Strings(blobs)
	out["blobs"] = blobs
	writeJSON(w, http.StatusOK, out)
}

// manifest serve o manifesto em vigor, da RAM. Com If-None-Match igual ao
// ETag responde 304 sem tocar no disco.
func (s *MemStore) manifest(w http.ResponseWriter, r *http.Request, id string) {
	c := s.open(w, r, id, false)
	if c == nil {
		return
	}
	c.mu.Lock()
	seq, sum, m, revoked := c.st.Seq, c.st.Sum, c.st.Manifest, c.st.Revoked
	c.mu.Unlock()
	if revoked { // revogado entre open e aqui
		memshare.WriteError(w, memshare.CodeRevoked)
		return
	}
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
	c := s.open(w, r, id, false)
	if c == nil {
		return
	}
	c.mu.Lock()
	_, cur := c.st.Blobs[name]
	revoked := c.st.Revoked
	var f *os.File
	var err error
	if cur {
		f, err = os.Open(filepath.Join(c.dir, "o", name))
	}
	c.mu.Unlock()
	switch {
	case revoked:
		memshare.WriteError(w, memshare.CodeRevoked)
		return
	case !cur:
		memshare.WriteError(w, memshare.CodeGoneBlob)
		return
	case err != nil:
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
