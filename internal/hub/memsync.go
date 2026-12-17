package hub

// Ciclo de publicação dos conectores (memória externa, lado de quem
// partilha). Um só, de minuto a minuto; cada conector é visitado de 5 em 5
// minutos, um de cada vez. Ver o plano «memória externa por conectores»,
// secção 4 («Ciclo» e «Respostas perdidas e reinícios»).
//
// Uma visita:
//  1. um registo por confirmar confirma-se pelo estado (com o token de
//     escrita) e só se repete com unknown_connector do relay;
//  2. uma publicação pendente confirma-se pelo estado do relay (sequência,
//     manifesto e blobs); senão deita-se fora e a seguinte é obrigatória,
//     acima da sequência dela e da do relay;
//  3. monta-se o que seria enviado e compara-se o hash com o da última
//     publicação confirmada; igual, só se pergunta o estado ao relay de 30 em
//     30 minutos (dá por um relay que perdeu os dados);
//  4. diferente: grava-se a publicação pendente (sequência, hash do
//     manifesto e mapa dos blobs), enviam-se os pacotes que mudaram e faz-se
//     o commit.
// A sequência nunca recua. A criação, a revogação e o ciclo excluem-se por
// conector (connSyncer.hold).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/rafaellucena31/controller/internal/memory"
	"github.com/rafaellucena31/controller/internal/memshare"
	"github.com/rafaellucena31/controller/internal/relay"
)

const (
	connEvery   = time.Minute      // o ciclo acorda
	connVisit   = 5 * time.Minute  // cada conector é visitado
	connVerify  = 30 * time.Minute // sem alterações, pergunta o estado ao relay
	connMaxWait = 60 * time.Minute // espera máxima depois de falhas seguidas
	// connTimeout limita uma visita. Cada pedido tem o seu prazo (60 s) e uma
	// visita faz no máximo um envio por projeto, mais uns poucos pedidos.
	connTimeout = 30 * time.Minute
)

// connMaxPlain é o máximo em claro de todos os pacotes de um conector (o que
// quem consome aceita); variável só para os testes.
var connMaxPlain int64 = memshare.MaxConnectorPlain

var (
	// errConnAgain: a visita parou a meio por uma razão que a seguinte
	// resolve (registo refeito, sequência ou blobs desatualizados). A
	// primeira vez repete no minuto seguinte; seguidas, contam como falhas.
	errConnAgain = errors.New("conector: repetir na volta seguinte")
	// errConnStop: o conector parou (revogado, ou o relay recusou o token de
	// escrita). Só «Sincronizar agora» volta a tentar.
	errConnStop = errors.New("conector parado")
	// errRelayToken: o relay recusou o token do relay deste hub. Até o hub
	// reiniciar (com outro token), nenhum registo se tenta, nem na criação:
	// cada tentativa conta no limitador do relay.
	errRelayToken    = errors.New("o relay recusou o token do relay deste hub")
	errRelayTokenFix = errors.New("o relay recusou o token do relay deste hub; corrige-o e reinicia o hub")
	errNoOrigin      = errors.New("o conector é de outro relay")
	errTooMuch       = errors.New("as notas a partilhar passam do limite")
)

// connVisitState é o que o ciclo sabe de cada conector, só em memória.
type connVisitState struct {
	last  time.Time // o fim da última visita
	fails int       // falhas seguidas
	again bool      // a última visita pediu para repetir já
	stop  bool      // parado, mesmo que não se tenha conseguido gravar
	// sealed guarda os pacotes cifrados de uma publicação que não chegou ao
	// fim (projeto + hash em claro): a seguinte reenvia os mesmos blobs, e o
	// relay não junta mais envios à espera.
	sealed map[string][]byte
}

// connSyncer é o ciclo dos conectores.
type connSyncer struct {
	mu         sync.Mutex
	running    bool
	now        func() time.Time
	visits     map[string]*connVisitState
	busy       map[string]bool // conectores com uma operação em curso
	tokenRefus bool            // errRelayToken
}

func newConnSyncer() *connSyncer {
	return &connSyncer{now: time.Now, visits: map[string]*connVisitState{}, busy: map[string]bool{}}
}

func (x *connSyncer) tryLock() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.running {
		return false
	}
	x.running = true
	return true
}

func (x *connSyncer) unlock() {
	x.mu.Lock()
	x.running = false
	x.mu.Unlock()
}

// hold reserva um conector para uma operação (criação, visita, revogação).
// false se outra já o tem.
func (x *connSyncer) hold(id string) (func(), bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.busy[id] {
		return func() {}, false
	}
	x.busy[id] = true
	return func() {
		x.mu.Lock()
		delete(x.busy, id)
		x.mu.Unlock()
	}, true
}

func (x *connSyncer) relayTokenRefused() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.tokenRefus
}

func (x *connSyncer) setRelayTokenRefused() {
	x.mu.Lock()
	x.tokenRefus = true
	x.mu.Unlock()
}

func (x *connSyncer) visit(id string) *connVisitState {
	x.mu.Lock()
	defer x.mu.Unlock()
	v := x.visits[id]
	if v == nil {
		v = &connVisitState{}
		x.visits[id] = v
	}
	return v
}

// connBackoff é a espera depois de n falhas seguidas: 1, 2, 4… até 60 min.
func connBackoff(n int) time.Duration {
	if n <= 0 {
		return 0
	}
	if n > 7 {
		return connMaxWait
	}
	return min(time.Minute<<(n-1), connMaxWait)
}

// connDue diz se o conector é visitado agora.
func connDue(c memory.Connector, v *connVisitState, now time.Time) bool {
	switch {
	case c.State == memory.ConnRevoking || c.State == memory.ConnRevoked:
		return false // a revogação é tratada à parte (passo 9)
	case c.Halt != "" || v.stop:
		return false
	case v.last.IsZero() || v.again:
		return true
	case v.fails > 0:
		return now.Sub(v.last) >= connBackoff(v.fails)
	}
	return now.Sub(v.last) >= connVisit
}

// StartConnectors arranca o ciclo de publicação dos conectores (só com
// --memory). A primeira volta é logo: conclui o que um reinício deixou a meio.
func (h *Hub) StartConnectors(ctx context.Context) {
	if h.cfg.Memory == nil {
		return
	}
	go func() {
		t := time.NewTicker(connEvery)
		defer t.Stop()
		for {
			h.connTick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// connTick é uma volta: visita os conectores que estão na hora, um de cada
// vez. Percorre os conectores em disco (não as instâncias com projetos: um
// conector sem projetos continua a ser tratado).
func (h *Hub) connTick(ctx context.Context) {
	if !h.conns.tryLock() {
		return
	}
	defer h.conns.unlock()
	all, err := h.cfg.Memory.AllConnectors()
	if err != nil {
		h.cfg.Log.Printf("memória: conectores: %v", err)
	}
	cache := connPkgs{}
	for _, snap := range all {
		if ctx.Err() != nil {
			return
		}
		v := h.conns.visit(snap.ID)
		if !connDue(snap, v, h.conns.now()) {
			continue
		}
		release, ok := h.conns.hold(snap.ID)
		if !ok {
			continue // a ser criado ou revogado agora
		}
		h.connVisitHeld(ctx, snap, v, cache)
		release()
	}
}

// connVisitHeld relê o conector (com a reserva já feita: a fotografia da
// volta pode estar velha) e visita-o.
func (h *Hub) connVisitHeld(ctx context.Context, snap memory.Connector, v *connVisitState, cache connPkgs) {
	cs, err := h.cfg.Memory.Connectors(snap.Instance)
	i := slices.IndexFunc(cs, func(c memory.Connector) bool { return c.ID == snap.ID })
	if err != nil || i < 0 || !connDue(cs[i], v, h.conns.now()) {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, connTimeout)
	err = h.connVisit(cctx, cs[i], v, cache)
	cancel()
	v.last = h.conns.now()
	switch {
	case err == nil:
		v.fails, v.again, v.sealed = 0, false, nil
	case errors.Is(err, errConnAgain) && !v.again && v.fails == 0:
		v.again = true
	default:
		v.again = false
		v.fails++
		if !errors.Is(err, errConnStop) {
			h.cfg.Log.Printf("memória: conector %s…: %v", snap.ID[:8], err)
		}
	}
}

// connPkgs guarda os pacotes de uma volta (instância + projeto): conectores
// da mesma instância reaproveitam a exportação, o filtro e o hash.
type connPkgs map[string]connPkgResult

type connPkgResult struct {
	pkg connPkg
	err error
}

// connPkg é o pacote de um projeto, em claro, como seria enviado.
type connPkg struct {
	ID, Name string
	Notes    int
	Sum      string
	plain    []byte
}

func (e connPkgs) get(h *Hub, inst, id string, sc memory.Scope) (connPkg, error) {
	k := inst + "\x00" + id
	if r, ok := e[k]; ok {
		return r.pkg, r.err
	}
	pkg, err := func() (connPkg, error) {
		notes, err := h.cfg.Memory.Export(inst, sc)
		if err != nil {
			return connPkg{}, err
		}
		kept := make([]memory.Note, 0, len(notes))
		for _, n := range notes {
			if heldReason(n) == "" {
				kept = append(kept, n)
			}
		}
		plain, sum, err := memshare.EncodePackage(id, kept)
		return connPkg{ID: id, Notes: len(kept), Sum: sum, plain: plain}, err
	}()
	e[k] = connPkgResult{pkg, err}
	return pkg, err
}

// connProjectName limpa um nome de projeto para o manifesto (uma linha, sem
// controlos, até 80 caracteres); sem nada que sirva, fica o id.
func connProjectName(name, id string) string {
	var b strings.Builder
	n := 0
	for _, r := range name {
		if n == memshare.MaxProjectName {
			break
		}
		if unicode.IsPrint(r) && !unicode.Is(unicode.Bidi_Control, r) {
			b.WriteRune(r)
			n++
		}
	}
	if s := strings.TrimSpace(b.String()); memshare.ValidName(s, memshare.MaxProjectName) {
		return s
	}
	return id
}

// connBuild monta o que o conector enviaria agora: a empresa (se pedida) e
// os projetos do âmbito que existem, cada um sem as notas retidas. Recusa
// passar do que quem consome aceita (connMaxPlain em claro).
func (h *Hub) connBuild(c memory.Connector, cache connPkgs) ([]connPkg, error) {
	type part struct {
		id, name string
		scope    memory.Scope
	}
	var parts []part
	if c.Company {
		parts = append(parts, part{memshare.CompanyProject, "Empresa", memory.Company()})
	}
	var projects []Project
	if c.All {
		projects = h.cfg.Store.Projects(c.Instance)
	} else {
		for _, id := range c.Projects {
			if p, ok := h.cfg.Store.Project(id, c.Instance); ok {
				projects = append(projects, p) // um projeto apagado sai sozinho
			}
		}
	}
	slices.SortFunc(projects, func(a, b Project) int { return strings.Compare(a.ID, b.ID) })
	for _, p := range projects {
		parts = append(parts, part{p.ID, p.Name, memory.ProjectScope(p.ID)})
	}
	out := make([]connPkg, 0, len(parts))
	var total int64
	for _, p := range parts {
		pkg, err := cache.get(h, c.Instance, p.id, p.scope)
		if err != nil {
			return nil, err
		}
		if total += int64(len(pkg.plain)); total > connMaxPlain {
			return nil, errTooMuch
		}
		pkg.Name = connProjectName(p.name, p.id)
		out = append(out, pkg)
	}
	return out, nil
}

// connHash é o hash do que seria enviado: o nome do conector e, de cada
// projeto, o id, o nome, as notas e o hash do pacote em claro.
func connHash(name string, pkgs []connPkg) string {
	type item struct {
		ID, Name string
		Notes    int
		Sum      string
	}
	items := make([]item, len(pkgs))
	for i, p := range pkgs {
		items[i] = item{p.ID, p.Name, p.Notes, p.Sum}
	}
	raw, _ := json.Marshal(struct {
		Name     string
		Projects []item
	}{name, items})
	s := sha256.Sum256(raw)
	return hex.EncodeToString(s[:])
}

// sameBlobs diz se o relay tem em vigor exatamente os blobs de bs.
func sameBlobs(have []string, bs []memory.ConnBlob) bool {
	want := map[string]bool{}
	for _, b := range bs {
		want[b.Blob] = true
	}
	if len(have) != len(want) {
		return false
	}
	for _, n := range have {
		if !want[n] {
			return false
		}
	}
	return true
}

// sameRelay diz se c nasceu no relay deste hub (o único cujo token o hub tem).
func (h *Hub) sameRelay(c memory.Connector) bool {
	if h.cfg.MemRelay == nil {
		return false
	}
	cl, err := relay.MemClientFor(h.cfg.MemRelay.URL, h.cfg.MemRelay.Pin)
	return err == nil && cl.Base() == c.Relay && normPin(h.cfg.MemRelay.Pin) == c.Pin
}

// connUpdate grava uma mudança no conector e devolve-o como ficou.
func (h *Hub) connUpdate(c memory.Connector, fn func(*memory.Connector)) (memory.Connector, error) {
	return h.cfg.Memory.UpdateConnector(c.Instance, c.ID, func(x *memory.Connector) error {
		fn(x)
		return nil
	})
}

// connFail grava o erro para a app (msg: uma categoria fixa, nunca o texto
// de uma resposta) e devolve err.
func (h *Hub) connFail(c memory.Connector, msg string, err error) error {
	if c.Error != msg {
		h.connUpdate(c, func(x *memory.Connector) { x.Error = msg })
	}
	return err
}

// connStop para o conector: grava o motivo; se não conseguir, fica parado
// em memória até o hub reiniciar.
func (h *Hub) connStop(c memory.Connector, v *connVisitState, fn func(*memory.Connector)) error {
	v.stop = true
	if _, err := h.connUpdate(c, fn); err != nil {
		return fmt.Errorf("parado, mas não gravado: %w", err)
	}
	v.stop = false // gravado: o estado no disco basta
	return errConnStop
}

// connVisit é uma visita a um conector.
func (h *Hub) connVisit(ctx context.Context, c memory.Connector, v *connVisitState, cache connPkgs) error {
	client, err := relay.MemClientFor(c.Relay, c.Pin)
	if err != nil {
		return h.connFail(c, "o endereço do relay deste conector é inválido", err)
	}
	write, err := hex.DecodeString(c.WriteToken)
	if err != nil {
		return err
	}
	if c.State == memory.ConnRegistering {
		// Primeiro o estado, com o token de escrita: o registo pode ter
		// ficado feito (com a resposta perdida) e isto não pede o token do
		// relay. Só um unknown_connector do relay leva a registar.
		st, err := client.State(ctx, c.ID, write)
		if err != nil {
			if c, err = h.connRelayErr(ctx, client, c, v, err); err != nil {
				return err
			}
		} else if c, err = h.connUpdate(c, func(x *memory.Connector) {
			x.State, x.Seq, x.Error = memory.ConnRegistered, max(x.Seq, st.Seq), ""
		}); err != nil {
			return err
		}
	}
	if c.Pending != nil {
		if c, err = h.connSettle(ctx, client, write, c, v); err != nil {
			return err
		}
	}
	pkgs, err := h.connBuild(c, cache)
	if errors.Is(err, errTooMuch) {
		return h.connFail(c, fmt.Sprintf("as notas a partilhar passam do limite (%d MiB em claro)", memshare.MaxConnectorPlain>>20), err)
	}
	if err != nil {
		return h.connFail(c, "não consegui ler as notas a partilhar", err)
	}
	hash := connHash(c.Name, pkgs)
	if c.State == memory.ConnPublished && hash == c.Hash {
		now := h.conns.now()
		if now.Sub(c.Checked) < connVerify {
			if c.Error != "" {
				_, err := h.connUpdate(c, func(x *memory.Connector) { x.Error = "" })
				return err
			}
			return nil
		}
		st, err := client.State(ctx, c.ID, write)
		if err != nil {
			if c, err = h.connRelayErr(ctx, client, c, v, err); err != nil {
				return err
			}
		} else if st.Seq <= c.Seq && st.Sum == c.Sum && sameBlobs(st.Blobs, c.Blobs) {
			_, err := h.connUpdate(c, func(x *memory.Connector) { x.Checked, x.Error = now, "" })
			return err
		} else {
			// O relay tem outra coisa (perdeu os dados, ou voltou atrás):
			// publica-se tudo de novo, acima da sequência dele.
			h.cfg.Log.Printf("memória: conector %s…: o relay não tem a última publicação; a publicar de novo", c.ID[:8])
			if c, err = h.connUpdate(c, func(x *memory.Connector) {
				x.Seq, x.Blobs, x.Hash = max(x.Seq, st.Seq), nil, ""
			}); err != nil {
				return err
			}
		}
	}
	return h.connSend(ctx, client, write, c, v, pkgs, hash)
}

// connRegisterAgain regista de novo um conector que o relay não conhece
// (perdeu-o, ou o registo nunca chegou). Pede o token do relay: só no relay
// deste hub, e nunca a um conector a revogar. Depois, a publicação seguinte
// vai inteira.
func (h *Hub) connRegisterAgain(ctx context.Context, client *relay.MemClient, c memory.Connector, v *connVisitState) (memory.Connector, error) {
	switch {
	case c.State == memory.ConnRevoking || c.State == memory.ConnRevoked:
		return c, errConnStop
	case !h.sameRelay(c):
		return c, h.connFail(c, "precisa do token do relay de origem ("+c.Relay+"): este hub está noutro relay", errNoOrigin)
	case h.conns.relayTokenRefused():
		return c, h.connFail(c, "o relay recusou o token do relay deste hub", errRelayToken)
	}
	res, st, err := connRegister(ctx, client, h.cfg.MemRelay.Token, c)
	switch res {
	case regDone:
		return h.connUpdate(c, func(x *memory.Connector) {
			if x.State == memory.ConnRegistering {
				x.State = memory.ConnRegistered
			}
			x.Seq = max(x.Seq, st.Seq)
			x.Blobs, x.Hash, x.Pending, x.Error = nil, "", nil, ""
		})
	case regRelayToken:
		h.conns.setRelayTokenRefused()
		return c, h.connFail(c, "o relay recusou o token do relay deste hub", errRelayToken)
	case regForeignID:
		return c, h.connStop(c, v, func(x *memory.Connector) {
			x.Halt, x.Error = "bad_token", "o relay recusou o token de escrita deste conector"
		})
	case regRevoked:
		return c, h.connStop(c, v, func(x *memory.Connector) {
			x.State, x.Pending, x.Error = memory.ConnRevoked, nil, ""
		})
	case regRefused:
		return c, h.connFail(c, "o relay recusou o registo: "+connErrText(err), err)
	}
	return c, h.connFail(c, "registo por confirmar: "+connErrText(err), err)
}

// connRelayErr trata um erro do relay num pedido com o token de escrita.
// Devolve nil só quando o conector foi registado de novo (o relay não o
// conhecia): a publicação segue, inteira.
func (h *Hub) connRelayErr(ctx context.Context, client *relay.MemClient, c memory.Connector, v *connVisitState, err error) (memory.Connector, error) {
	var pe *memshare.Error
	if errors.As(err, &pe) {
		switch pe.Code {
		case memshare.CodeUnknownConnector:
			// Só um relay com memória responde isto (com o cabeçalho): não
			// conhece o conector. Um 404 de um proxy é ErrForeign e nunca
			// chega aqui.
			h.cfg.Log.Printf("memória: conector %s…: o relay não o conhece; a registar", c.ID[:8])
			return h.connRegisterAgain(ctx, client, c, v)
		case memshare.CodeBadToken:
			return c, h.connStop(c, v, func(x *memory.Connector) {
				x.Halt, x.Error = "bad_token", "o relay recusou o token de escrita deste conector"
			})
		case memshare.CodeRevoked:
			// Revogado no relay (talvez por este hub, com a resposta perdida).
			return c, h.connStop(c, v, func(x *memory.Connector) {
				x.State, x.Pending, x.Error = memory.ConnRevoked, nil, ""
			})
		}
	}
	return c, h.connFail(c, connErrText(err), err)
}

// connSettle confirma ou deita fora a publicação pendente, pelo estado do
// relay: com a mesma sequência, o mesmo manifesto e os mesmos blobs, ficou
// publicada. Senão não se sabe se ainda chega (um commit atrasado): a
// seguinte é obrigatória (Hash vazio) e vai acima das duas sequências, e o
// relay recusa o atrasado (stale_seq).
func (h *Hub) connSettle(ctx context.Context, client *relay.MemClient, write []byte, c memory.Connector, v *connVisitState) (memory.Connector, error) {
	p := *c.Pending
	st, err := client.State(ctx, c.ID, write)
	if err != nil {
		return h.connRelayErr(ctx, client, c, v, err)
	}
	now := h.conns.now()
	return h.connUpdate(c, func(x *memory.Connector) {
		if x.Pending == nil || x.Pending.Seq != p.Seq {
			return
		}
		if st.Seq == p.Seq && st.Sum == p.Sum && sameBlobs(st.Blobs, p.Blobs) {
			x.Blobs, x.Sum, x.Hash = p.Blobs, p.Sum, p.Hash
			if x.State == memory.ConnRegistered {
				x.State = memory.ConnPublished
			}
			x.Published, x.Checked, x.Error = now, now, ""
		} else {
			x.Hash = ""
			if st.Sum != x.Sum || !sameBlobs(st.Blobs, x.Blobs) {
				x.Blobs = nil // o relay já não tem a última confirmada
			}
			x.Seq = max(x.Seq, st.Seq)
		}
		x.Pending = nil
	})
}

// connSend publica pkgs: cifra os pacotes que mudaram, grava a publicação
// pendente, envia-os e faz o commit.
func (h *Hub) connSend(ctx context.Context, client *relay.MemClient, write []byte, c memory.Connector, v *connVisitState, pkgs []connPkg, hash string) error {
	if c.Seq == math.MaxUint64 {
		return h.connStop(c, v, func(x *memory.Connector) {
			x.Halt, x.Error = "seq", "a sequência deste conector esgotou-se: cria um novo"
		})
	}
	var keys memshare.Keys
	if b, err := hex.DecodeString(c.EncKey); err != nil || len(b) != len(keys.Enc) {
		return fmt.Errorf("chave do conector inválida")
	} else {
		copy(keys.Enc[:], b)
	}
	old := map[string]memory.ConnBlob{}
	for _, b := range c.Blobs {
		old[b.ID] = b
	}
	if v.sealed == nil {
		v.sealed = map[string][]byte{}
	}
	sealedNow := map[string][]byte{}
	blobs := make([]memory.ConnBlob, 0, len(pkgs))
	var uploads [][]byte
	for _, p := range pkgs {
		b := memory.ConnBlob{ID: p.ID, Name: p.Name, Notes: p.Notes, Sum: p.Sum}
		if o, ok := old[p.ID]; ok && o.Sum == p.Sum {
			b.Blob, b.Size = o.Blob, o.Size // não mudou: fica o blob que o relay já tem
		} else {
			key := p.ID + "/" + p.Sum
			sealed := v.sealed[key]
			if sealed == nil {
				var err error
				if sealed, err = memshare.SealPackage(keys, c.ID, p.ID, p.plain); err != nil {
					return h.connFail(c, "o pacote de "+p.Name+" passa do limite", err)
				}
			}
			sealedNow[key] = sealed
			b.Blob, b.Size = memshare.BlobName(sealed), int64(len(sealed))
			uploads = append(uploads, sealed)
		}
		blobs = append(blobs, b)
	}
	v.sealed = sealedNow // só os desta publicação
	seq := c.Seq + 1
	m := memshare.Manifest{Seq: seq, Time: h.conns.now().UTC().Truncate(time.Second), Name: c.Name, Projects: make([]memshare.ManifestProject, len(blobs))}
	for i, b := range blobs {
		m.Projects[i] = memshare.ManifestProject{ID: b.ID, Name: b.Name, Notes: b.Notes, Blob: b.Blob, Size: b.Size, Sum: b.Sum}
	}
	sealed, err := memshare.SealManifest(keys, c.ID, m)
	if errors.Is(err, memshare.ErrTooLarge) {
		return h.connFail(c, "o manifesto passa do limite (projetos ou notas a mais)", err)
	}
	if err != nil {
		return h.connFail(c, "o manifesto é inválido", err)
	}
	msum := memshare.Sum(sealed)

	// A publicação pendente fica gravada antes do primeiro pedido.
	c, err = h.cfg.Memory.UpdateConnector(c.Instance, c.ID, func(x *memory.Connector) error {
		if x.Seq != seq-1 || x.Pending != nil || x.Halt != "" ||
			(x.State != memory.ConnRegistered && x.State != memory.ConnPublished) {
			return errConnAgain // mudou entretanto
		}
		x.Seq = seq
		x.Pending = &memory.ConnPending{Seq: seq, Sum: msum, Hash: hash, Blobs: blobs}
		return nil
	})
	if err != nil {
		return err
	}
	for _, b := range uploads {
		if err := client.Upload(ctx, c.ID, write, b); err != nil {
			if _, err := h.connRelayErr(ctx, client, c, v, err); err != nil {
				return err
			}
			return errConnAgain // registado de novo: a seguinte vai inteira
		}
	}
	keep := make([]string, len(blobs))
	for i, b := range blobs {
		keep[i] = b.Blob
	}
	if _, err := client.Commit(ctx, c.ID, write, seq, sealed, keep); err != nil {
		var pe *memshare.Error
		if errors.As(err, &pe) {
			switch pe.Code {
			case memshare.CodeStaleSeq:
				// O relay vai à frente: a visita seguinte lê-lhe o estado,
				// deita fora a pendente e sobe a sequência.
				h.connFail(c, "a sequência do relay ia à frente; a publicar de novo", nil)
				return errConnAgain
			case memshare.CodeMissingBlob:
				// O relay não tem um blob que se julgava publicado: a seguinte
				// vai inteira.
				if _, err := h.connUpdate(c, func(x *memory.Connector) { x.Blobs, x.Hash = nil, "" }); err != nil {
					return err
				}
				return errConnAgain
			}
		}
		if _, err := h.connRelayErr(ctx, client, c, v, err); err != nil {
			return err
		}
		return errConnAgain
	}
	now := h.conns.now()
	_, err = h.connUpdate(c, func(x *memory.Connector) {
		x.Pending = nil
		x.Blobs, x.Sum, x.Hash = blobs, msum, hash
		if x.State == memory.ConnRegistered {
			x.State = memory.ConnPublished
		}
		x.Published, x.Checked, x.Error = now, now, ""
	})
	if err == nil {
		h.cfg.Log.Printf("memória: conector %s… publicado (geração %d, %d projeto(s), %d enviado(s))", c.ID[:8], seq, len(blobs), len(uploads))
	}
	return err
}
