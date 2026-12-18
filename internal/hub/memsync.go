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

	"app/internal/memory"
	"app/internal/memshare"
	"app/internal/relay"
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
	// errRelayToken: o relay recusou o token do relay deste hub. Até mudar
	// a configuração ou reiniciar, nenhum registo se tenta, nem na criação:
	// cada tentativa conta no limitador do relay.
	errRelayToken    = errors.New("o relay recusou o token do relay deste hub")
	errRelayTokenFix = errors.New("o relay recusou o token do relay deste hub. Corrige-o nas Definições ou reinicia o hub com o token correto")
	errNoOrigin      = errors.New("o conector é de outro relay")
	// errOtherRelay: o endereço é de outro relay. A memória externa só
	// passa pelo túnel cifrado, com a chave do token do relay, e o hub só
	// tem o token do seu.
	errOtherRelay = errors.New("é de outro relay: a ligação cifrada precisa do token desse relay, e este hub só tem o do seu")
	errTooMuch    = errors.New("as notas a partilhar passam do limite")
)

// connVisitState é o que o ciclo sabe de cada conector, só em memória.
type connVisitState struct {
	last  time.Time // o fim da última visita
	fails int       // falhas seguidas
	again bool      // a última visita pediu para repetir já
	kick  bool      // «Sincronizar agora», uma autorização, um projeto apagado: visitar já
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
	busy       map[string]bool               // conectores com uma operação em curso
	cancels    map[string]context.CancelFunc // a visita em curso de cada conector
	tokenRefus bool                          // errRelayToken
	wake       chan struct{}                 // acorda o ciclo antes do minuto
}

func newConnSyncer() *connSyncer {
	return &connSyncer{now: time.Now, visits: map[string]*connVisitState{}, busy: map[string]bool{},
		cancels: map[string]context.CancelFunc{}, wake: make(chan struct{}, 1)}
}

// connKey é a chave de um conector no ciclo: a instância e o id (o id só é
// único dentro da instância).
func connKey(inst, id string) string { return inst + "\x00" + id }

// kick marca um conector para a volta seguinte, que acorda já.
func (x *connSyncer) kick(inst, id string) {
	v := x.visit(inst, id)
	x.mu.Lock()
	v.kick = true
	x.mu.Unlock()
	select {
	case x.wake <- struct{}{}:
	default:
	}
}

// resume é um pedido explícito do utilizador («Sincronizar agora», revogar):
// esquece as falhas e uma paragem em memória, e visita já.
func (x *connSyncer) resume(inst, id string) {
	v := x.visit(inst, id)
	x.mu.Lock()
	v.fails, v.again, v.stop = 0, false, false
	x.mu.Unlock()
	x.kick(inst, id)
}

// interrupt cancela a visita em curso de um conector (revogar, ou mudar o
// que se pode enviar): os pedidos ainda não feitos já não se fazem.
func (x *connSyncer) interrupt(inst, id string) {
	x.mu.Lock()
	cancel := x.cancels[connKey(inst, id)]
	x.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// forget tira o que o ciclo sabe de um conector apagado.
func (x *connSyncer) forget(inst, id string) {
	x.mu.Lock()
	delete(x.visits, connKey(inst, id))
	x.mu.Unlock()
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
func (x *connSyncer) hold(inst, id string) (func(), bool) {
	k := connKey(inst, id)
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.busy[k] {
		return func() {}, false
	}
	x.busy[k] = true
	return func() {
		x.mu.Lock()
		delete(x.busy, k)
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

// due é connDue com o lock (o kick vem de um pedido da app). kicked é um
// pedido de visita já consumido.
func (x *connSyncer) due(c memory.Connector, v *connVisitState, kicked bool) bool {
	now := x.now()
	x.mu.Lock()
	defer x.mu.Unlock()
	return connDue(c, v, kicked || v.kick, now)
}

func (x *connSyncer) visit(inst, id string) *connVisitState {
	k := connKey(inst, id)
	x.mu.Lock()
	defer x.mu.Unlock()
	v := x.visits[k]
	if v == nil {
		v = &connVisitState{}
		x.visits[k] = v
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

// connDue diz se o conector é visitado agora. Um «a revogar» também: o
// ciclo insiste na revogação.
func connDue(c memory.Connector, v *connVisitState, kicked bool, now time.Time) bool {
	switch {
	case c.State == memory.ConnRevoked:
		return false
	case c.Halt != "" || v.stop:
		return false
	case kicked || v.last.IsZero() || v.again:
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
	// Uma falha no relay antigo não atrasa as visitas ao destino.
	cleanup := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-cleanup:
				h.retryRelayCleanup(ctx)
			}
		}
	}()
	go func() {
		t := time.NewTicker(connEvery)
		defer t.Stop()
		for {
			h.connTick(ctx)
			select {
			case cleanup <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-h.conns.wake:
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
	if err := h.resumeRelayMove(); err != nil {
		h.cfg.Log.Printf("memória: %v", err)
		return
	}
	all, err := h.cfg.Memory.AllConnectors()
	if err != nil {
		h.cfg.Log.Printf("memória: conectores: %v", err)
	}
	cache := connPkgs{}
	for _, snap := range all {
		if ctx.Err() != nil {
			return
		}
		h.visitOnRelay(ctx, snap, cache)
	}
	h.pruneRevocations()
}

// A mudança espera só pela visita em curso. A seguinte relê o conector
// já no novo relay, mesmo que a fotografia da volta seja anterior.
func (h *Hub) visitOnRelay(ctx context.Context, snap memory.Connector, cache connPkgs) {
	h.relayMu.RLock()
	defer h.relayMu.RUnlock()
	v := h.conns.visit(snap.Instance, snap.ID)
	if h.relayReadyLocked() != nil || !h.conns.due(snap, v, false) {
		return
	}
	release, ok := h.conns.hold(snap.Instance, snap.ID)
	if !ok {
		return // a ser criado ou revogado agora
	}
	defer release()
	h.connVisitHeld(ctx, snap, v, cache)
}

// connVisitHeld relê o conector (com a reserva já feita: a fotografia da
// volta pode estar velha) e visita-o. O pedido de visita (kick) é consumido
// antes de reler: um pedido que chegue depois fica para a volta seguinte. Uma
// visita pedida não reaproveita os pacotes da volta (podem ser de antes).
func (h *Hub) connVisitHeld(ctx context.Context, snap memory.Connector, v *connVisitState, cache connPkgs) {
	h.conns.mu.Lock()
	kicked := v.kick
	v.kick = false
	h.conns.mu.Unlock()
	cs, err := h.cfg.Memory.Connectors(snap.Instance)
	i := slices.IndexFunc(cs, func(c memory.Connector) bool { return c.ID == snap.ID })
	if err != nil || i < 0 || !h.conns.due(cs[i], v, kicked) {
		if kicked {
			h.conns.mu.Lock()
			v.kick = true
			h.conns.mu.Unlock()
		}
		return
	}
	if kicked {
		cache = connPkgs{}
	}
	key := connKey(snap.Instance, snap.ID)
	cctx, cancel := context.WithTimeout(ctx, connTimeout)
	h.conns.mu.Lock()
	h.conns.cancels[key] = cancel
	h.conns.mu.Unlock()
	defer func() {
		h.conns.mu.Lock()
		delete(h.conns.cancels, key)
		h.conns.mu.Unlock()
	}()
	if cs[i].State == memory.ConnRevoking {
		err = h.connRevoke(cctx, cs[i], v)
	} else {
		err = h.connVisit(cctx, cs[i], v, cache)
	}
	cancel()
	now := h.conns.now()
	h.conns.mu.Lock()
	defer h.conns.mu.Unlock()
	v.last = now
	switch {
	case err == nil:
		v.fails, v.again, v.stop, v.sealed = 0, false, false, nil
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
	pkg     connPkg
	allowed []string // as retidas que foram por estarem autorizadas
	err     error
}

// connPkg é o pacote de um projeto, em claro, como seria enviado.
type connPkg struct {
	ID, Name string
	Notes    int
	Sum      string
	plain    []byte
}

// get devolve o pacote de um projeto. allow são as notas retidas que vão
// mesmo assim (nome → versão): fazem parte da chave da cache.
func (e connPkgs) get(h *Hub, inst, id string, sc memory.Scope, allow map[string]string) (connPkg, []string, error) {
	k := inst + "\x00" + id
	if len(allow) > 0 {
		names := make([]string, 0, len(allow))
		for n, ver := range allow {
			names = append(names, n+"@"+ver)
		}
		slices.Sort(names)
		k += "\x00" + strings.Join(names, ",")
	}
	if r, ok := e[k]; ok {
		return r.pkg, r.allowed, r.err
	}
	var allowed []string
	pkg, err := func() (connPkg, error) {
		notes, err := h.cfg.Memory.Export(inst, sc)
		if err != nil {
			return connPkg{}, err
		}
		kept := make([]memory.Note, 0, len(notes))
		for _, n := range notes {
			switch {
			case heldReason(n) == "":
				kept = append(kept, n)
			case allow[n.Name] != "" && allow[n.Name] == n.Version:
				kept = append(kept, n)
				allowed = append(allowed, n.Name)
			}
		}
		plain, sum, err := memshare.EncodePackage(id, kept)
		return connPkg{ID: id, Notes: len(kept), Sum: sum, plain: plain}, err
	}()
	e[k] = connPkgResult{pkg, allowed, err}
	return pkg, allowed, err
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

// connPart é uma parte do que um conector publica: a empresa ou um projeto.
type connPart struct {
	id, name string
	scope    memory.Scope
}

// connParts são as partes de um conector agora: a empresa (se pedida) e os
// projetos do âmbito que existem, por id.
func (h *Hub) connParts(c memory.Connector) []connPart {
	var parts []connPart
	if c.Company {
		parts = append(parts, connPart{memshare.CompanyProject, "Empresa", memory.Company()})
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
		parts = append(parts, connPart{p.ID, p.Name, memory.ProjectScope(p.ID)})
	}
	return parts
}

// connBuild monta o que o conector enviaria agora: a empresa (se pedida) e
// os projetos do âmbito que existem, cada um sem as notas retidas (menos as
// autorizadas na versão atual). Devolve também as autorizações que serviram
// (projeto, nome, versão). Recusa passar do que quem consome aceita
// (connMaxPlain em claro).
func (h *Hub) connBuild(c memory.Connector, cache connPkgs) ([]connPkg, map[memory.ConnAllow]bool, error) {
	parts := h.connParts(c)
	allow := map[string]map[string]string{}
	for _, a := range c.Allow {
		if allow[a.Project] == nil {
			allow[a.Project] = map[string]string{}
		}
		allow[a.Project][a.Name] = a.Version
	}
	out := make([]connPkg, 0, len(parts))
	used := map[memory.ConnAllow]bool{}
	var total int64
	for _, p := range parts {
		pkg, allowed, err := cache.get(h, c.Instance, p.id, p.scope, allow[p.id])
		if err != nil {
			return nil, nil, err
		}
		if total += int64(len(pkg.plain)); total > connMaxPlain {
			return nil, nil, errTooMuch
		}
		for _, n := range allowed {
			used[memory.ConnAllow{Project: p.id, Name: n, Version: allow[p.id][n]}] = true
		}
		pkg.Name = connProjectName(p.name, p.id)
		out = append(out, pkg)
	}
	return out, used, nil
}

// connAllowSig resume as autorizações de um conector: a publicação confere
// que não mudaram desde que montou os pacotes.
func connAllowSig(as []memory.ConnAllow) string {
	keys := make([]string, len(as))
	for i, a := range as {
		keys[i] = a.Project + "\x00" + a.Name + "\x00" + a.Version
	}
	slices.Sort(keys)
	return strings.Join(keys, "\x01")
}

// connGuard relê o conector antes de um pedido que publica: se entretanto
// passou a «a revogar», parou, ou mudaram as autorizações, a visita não
// continua (um pedido já entregue ao relay não se desfaz; os seguintes não
// se fazem).
func (h *Hub) connGuard(c memory.Connector, sig string) error {
	cur, err := h.connFind(c.Instance, c.ID)
	if err != nil {
		return err
	}
	if cur.Halt != "" || (cur.State != memory.ConnRegistered && cur.State != memory.ConnPublished) || connAllowSig(cur.Allow) != sig {
		return errConnAgain
	}
	return nil
}

// connHalt para a publicação de um conector (o relay recusou o token de
// escrita, ou a sequência esgotou-se), menos se já estiver a ser revogado:
// a revogação tem prioridade e não pode ficar presa atrás de uma paragem.
func connHalt(reason, msg string) func(*memory.Connector) {
	return func(x *memory.Connector) {
		if x.State != memory.ConnRevoking && x.State != memory.ConnRevoked {
			x.Halt, x.Error = reason, msg
		}
	}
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

// Ao consumir, segue o link. Só usa um token se o endereço e o pin
// coincidirem, incluindo links do relay das salas depois de uma mudança.
func (h *Hub) memClient(addr, pin string) (*relay.MemClient, error) {
	h.relayMu.RLock()
	defer h.relayMu.RUnlock()
	own := h.memoryRelayLocked()
	if own == nil || !relay.SameRelay(addr, pin, own.URL, own.Pin) {
		if rooms := h.cfg.MemRelay; rooms != nil {
			own = rooms
		}
	}
	return relayClient(own, addr, pin)
}

func relayClient(own *MemRelay, addr, pin string) (*relay.MemClient, error) {
	if own == nil {
		return nil, errNoMemRelay
	}
	if err := relay.CheckMemAddr(addr, pin); err != nil {
		return nil, err
	}
	if !relay.SameRelay(addr, pin, own.URL, own.Pin) {
		return nil, errOtherRelay
	}
	return relay.MemClientFor(own.URL, own.Pin, own.Token)
}

// A publicação só pode usar o relay efetivo.
func (h *Hub) sameRelay(c memory.Connector) bool {
	r := h.memoryRelayLocked()
	return r != nil && relay.SameRelay(c.Relay, c.Pin, r.URL, r.Pin)
}

// connClientFail grava porque não há cliente para o relay de c.
func (h *Hub) connClientFail(c memory.Connector, err error) error {
	if errors.Is(err, errOtherRelay) {
		return h.connFail(c, "precisa do token do relay de origem ("+c.Relay+"): este hub está noutro relay", errNoOrigin)
	}
	if errors.Is(err, errNoMemRelay) {
		return h.connFail(c, "este hub não tem relay com memória externa", err)
	}
	return h.connFail(c, "o endereço do relay deste conector é inválido", err)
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
	if _, err := h.connUpdate(c, fn); err != nil {
		h.conns.mu.Lock()
		v.stop = true
		h.conns.mu.Unlock()
		return fmt.Errorf("parado, mas não gravado: %w", err)
	}
	return errConnStop
}

// connVisit é uma visita a um conector.
func (h *Hub) connVisit(ctx context.Context, c memory.Connector, v *connVisitState, cache connPkgs) error {
	client, err := relayClient(h.memoryRelayLocked(), c.Relay, c.Pin)
	if err != nil {
		return h.connClientFail(c, err)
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
			if x.State == memory.ConnRegistering { // nunca por cima de «a revogar»
				x.State, x.Error = memory.ConnRegistered, ""
			}
			x.Seq = max(x.Seq, st.Seq)
		}); err != nil {
			return err
		}
		if c.State != memory.ConnRegistered {
			return errConnAgain
		}
	}
	if c.Pending != nil {
		if c, err = h.connSettle(ctx, client, write, c, v); err != nil {
			return err
		}
	}
	pkgs, used, err := h.connBuild(c, cache)
	if errors.Is(err, errTooMuch) {
		return h.connFail(c, fmt.Sprintf("as notas a partilhar passam do limite (%d MiB em claro)", memshare.MaxConnectorPlain>>20), err)
	}
	if err != nil {
		return h.connFail(c, "não consegui ler as notas a partilhar", err)
	}
	if slices.ContainsFunc(c.Allow, func(a memory.ConnAllow) bool { return !used[a] }) {
		// Autorizações de notas que mudaram, saíram ou deixaram de estar
		// retidas: saem (uma nota que volte à mesma versão é avaliada outra vez).
		if c, err = h.cfg.Memory.UpdateConnector(c.Instance, c.ID, func(x *memory.Connector) error {
			if connAllowSig(x.Allow) != connAllowSig(c.Allow) {
				return errConnAgain // o utilizador mudou-as entretanto
			}
			x.Allow = slices.DeleteFunc(x.Allow, func(a memory.ConnAllow) bool { return !used[a] })
			return nil
		}); err != nil {
			return err
		}
	}
	sig := connAllowSig(c.Allow)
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
	return h.connSend(ctx, client, write, c, v, pkgs, hash, sig)
}

// connRegisterAgain regista de novo um conector que o relay não conhece
// (perdeu-o, ou o registo nunca chegou). Pede o token do relay: só no relay
// deste hub, e nunca a um conector a revogar. Depois, a publicação seguinte
// vai inteira.
func (h *Hub) connRegisterAgain(ctx context.Context, client *relay.MemClient, c memory.Connector, v *connVisitState) (memory.Connector, error) {
	// O estado gravado, não a cópia da visita: a revogação pode ter chegado
	// entretanto. A revogar, o relay de origem a dizer que não conhece o
	// conector conclui-a.
	if cur, err := h.connFind(c.Instance, c.ID); err == nil {
		c = cur
	}
	switch {
	case c.State == memory.ConnRevoking:
		return c, h.connStop(c, v, func(x *memory.Connector) {
			x.State, x.Pending, x.Error = memory.ConnRevoked, nil, ""
		})
	case c.State == memory.ConnRevoked:
		return c, errConnStop
	case !h.sameRelay(c):
		return c, h.connFail(c, "precisa do token do relay de origem ("+c.Relay+"): este hub está noutro relay", errNoOrigin)
	case h.conns.relayTokenRefused():
		return c, h.connFail(c, "o relay recusou o token do relay deste hub", errRelayToken)
	}
	res, st, err := connRegister(ctx, client, h.memoryRelayLocked().Token, c)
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
		return c, h.connStop(c, v, connHalt("bad_token", "o relay recusou o token de escrita deste conector"))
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
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		return c, errConnAgain // interrompida (revogar, ou mudaram as autorizações)
	}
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
			return c, h.connStop(c, v, connHalt("bad_token", "o relay recusou o token de escrita deste conector"))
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

// sealPublication também serve para medir a primeira publicação no destino.
func (h *Hub) sealPublication(c memory.Connector, v *connVisitState, pkgs []connPkg) ([]memory.ConnBlob, [][]byte, []byte, error) {
	var keys memshare.Keys
	if b, err := hex.DecodeString(c.EncKey); err != nil || len(b) != len(keys.Enc) {
		return nil, nil, nil, fmt.Errorf("chave do conector inválida")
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
					return nil, nil, nil, fmt.Errorf("o pacote de %s passa do limite: %w", p.Name, err)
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
		return nil, nil, nil, fmt.Errorf("o manifesto passa do limite (projetos ou notas a mais): %w", err)
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("o manifesto é inválido: %w", err)
	}
	return blobs, uploads, sealed, nil
}

// connSend publica pkgs: cifra os pacotes que mudaram, grava a publicação
// pendente, envia-os e faz o commit.
func (h *Hub) connSend(ctx context.Context, client *relay.MemClient, write []byte, c memory.Connector, v *connVisitState, pkgs []connPkg, hash, sig string) error {
	if c.Seq == math.MaxUint64 {
		return h.connStop(c, v, connHalt("seq", "a sequência deste conector esgotou-se: cria um novo"))
	}
	blobs, uploads, sealed, err := h.sealPublication(c, v, pkgs)
	if err != nil {
		return h.connFail(c, err.Error(), err)
	}
	seq := c.Seq + 1
	msum := memshare.Sum(sealed)

	// A publicação pendente fica gravada antes do primeiro pedido.
	c, err = h.cfg.Memory.UpdateConnector(c.Instance, c.ID, func(x *memory.Connector) error {
		if x.Seq != seq-1 || x.Pending != nil || x.Halt != "" || connAllowSig(x.Allow) != sig ||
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
		if err := h.connGuard(c, sig); err != nil {
			return err
		}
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
	if err := h.connGuard(c, sig); err != nil {
		return err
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

// connRevoke pede ao relay a revogação de um conector «a revogar», com o
// token de escrita (pelo túnel: só no relay deste hub). O relay com memória
// a dizer que não conhece o conector também a conclui: não há nada a servir.
// Nunca regista de novo.
func (h *Hub) connRevoke(ctx context.Context, c memory.Connector, v *connVisitState) error {
	r := h.memoryRelayLocked()
	if old := h.memRelays.Revoking[connKey(c.Instance, c.ID)]; !h.sameRelay(c) && old != nil {
		r = old
	}
	client, err := relayClient(r, c.Relay, c.Pin)
	if err != nil {
		return h.connClientFail(c, err)
	}
	write, err := hex.DecodeString(c.WriteToken)
	if err != nil {
		return err
	}
	err = client.Revoke(ctx, c.ID, write)
	var pe *memshare.Error
	switch {
	case err == nil, errors.As(err, &pe) && (pe.Code == memshare.CodeUnknownConnector || pe.Code == memshare.CodeRevoked):
		_, uerr := h.connUpdate(c, func(x *memory.Connector) {
			x.State, x.Pending, x.Error = memory.ConnRevoked, nil, ""
		})
		if uerr == nil {
			h.conns.mu.Lock()
			v.sealed = nil
			h.conns.mu.Unlock()
			h.cfg.Log.Printf("memória: conector %s… revogado", c.ID[:8])
		}
		return uerr
	case errors.As(err, &pe) && pe.Code == memshare.CodeBadToken:
		return h.connStop(c, v, func(x *memory.Connector) {
			x.Halt, x.Error = "bad_token", "o relay recusou o token de escrita deste conector: a revogação não foi feita"
		})
	}
	return h.connFail(c, "revogação por confirmar: "+connErrText(err), err)
}

// connKickInstance marca os conectores de uma instância para a volta
// seguinte (um projeto foi apagado: sai da partilha já).
func (h *Hub) connKickInstance(inst string) {
	if h.cfg.Memory == nil {
		return
	}
	cs, err := h.cfg.Memory.Connectors(inst)
	if err != nil {
		return
	}
	for _, c := range cs {
		if c.State != memory.ConnRevoked {
			h.conns.kick(inst, c.ID)
		}
	}
}
