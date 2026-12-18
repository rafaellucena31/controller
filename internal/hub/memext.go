package hub

// Memória externa, lado de quem consome: adicionar um conector de outro hub
// (pelo link e pela password), escolher o de-para com os meus projetos, e
// manter um espelho local, por gerações, dos projetos ligados.
//
// Ver o plano «memória externa por conectores», secção 6.

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"app/internal/memory"
	"app/internal/memshare"
	"app/internal/relay"
)

// extTimeout é o prazo de uma visita ou pedido da app: a descarga inteira
// (incluindo uma eventual repetição) cabe aqui.
const extTimeout = 90 * time.Second

// StartExternals visita os espelhos logo no arranque e depois de cinco em
// cinco minutos. Devolve a função que cancela e espera pela última volta.
func (h *Hub) StartExternals(ctx context.Context) func() {
	if h.cfg.Memory == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for ctx.Err() == nil {
			h.extTick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

// extTick não espera pela vez de uma memória ocupada. Cada visita tem o
// seu prazo e corre em paralelo com as das outras instâncias e memórias.
func (h *Hub) extTick(ctx context.Context) {
	all, err := h.cfg.Memory.AllExternals()
	if err != nil {
		h.cfg.Log.Printf("memórias externas: %v", err)
	}
	var visits sync.WaitGroup
	for _, e := range all {
		if ctx.Err() != nil {
			break
		}
		if e.Frozen != "" {
			continue
		}
		release, ok := h.exts.tryLock(e.Instance, e.ID)
		if !ok {
			continue
		}
		visits.Go(func() {
			defer release()
			visit, cancel := context.WithTimeout(ctx, extTimeout)
			defer cancel()
			if err := h.extSync(visit, e, extCycle); err != nil && !errors.Is(err, memory.ErrExtChanged) && ctx.Err() == nil {
				h.cfg.Log.Printf("memória externa %s (%s…): %s", e.Alias, e.ID[:8], extErrText(err))
			}
		})
	}
	visits.Wait()
}

// extSyncer serializa as sincronizações de cada memória externa.
type extSyncer struct {
	mu    sync.Mutex
	locks map[string]chan struct{}
	now   func() time.Time
}

func newExtSyncer() *extSyncer {
	return &extSyncer{locks: map[string]chan struct{}{}, now: time.Now}
}

func (x *extSyncer) slot(inst, id string) chan struct{} {
	k := connKey(inst, id)
	x.mu.Lock()
	defer x.mu.Unlock()
	ch := x.locks[k]
	if ch == nil {
		ch = make(chan struct{}, 1)
		x.locks[k] = ch
	}
	return ch
}

// tryLock toma a vez de (inst, id), se estiver livre.
func (x *extSyncer) tryLock(inst, id string) (func(), bool) {
	ch := x.slot(inst, id)
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, true
	default:
		return nil, false
	}
}

// lock espera pela vez de (inst, id), ou desiste com ctx.
func (x *extSyncer) lock(ctx context.Context, inst, id string) (func(), error) {
	ch := x.slot(inst, id)
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// extErrText é o erro de um pedido ao relay, numa categoria fixa (nunca o
// texto de uma resposta).
func extErrText(err error) string {
	var pe *memshare.Error
	if errors.As(err, &pe) {
		switch pe.Code {
		case memshare.CodeBadToken:
			return "o relay recusou a password (errada, ou o acesso foi retirado)"
		case memshare.CodeRevoked:
			return "quem partilhou revogou esta memória"
		case memshare.CodeUnknownConnector:
			return "o relay não conhece esta memória"
		case memshare.CodeNotPublished:
			return "ainda não foi publicado nada: tenta daqui a uns minutos"
		case memshare.CodeGoneBlob:
			return "a memória mudou durante a descarga"
		}
	}
	switch {
	case errors.Is(err, errExtLocal):
		return "não consegui gravar o espelho neste computador"
	case errors.Is(err, memshare.ErrDecrypt):
		return "a password não abre esta memória"
	case errors.Is(err, memshare.ErrTooLarge):
		return "a memória passa dos limites (64 MiB ou 20 000 notas)"
	case errors.Is(err, memshare.ErrManifest), errors.Is(err, memshare.ErrFormat), errors.Is(err, memshare.ErrSum),
		errors.Is(err, relay.ErrBadBlob):
		return "o que veio do relay não é válido"
	}
	return connErrText(err)
}

// extProbed é um conector lido pelo link e pela password: o manifesto em
// vigor, já decifrado e validado.
type extProbed struct {
	link   memshare.Link
	keys   memshare.Keys
	client *relay.MemClient
	m      memshare.Manifest
	etag   string
}

// extOpen lê o manifesto de um link, com a password. Só links do relay
// deste hub: a memória passa pelo túnel cifrado, com o token do relay.
func (h *Hub) extOpen(ctx context.Context, link, password string) (extProbed, error) {
	l, err := memshare.ParseLink(link)
	if err != nil {
		return extProbed{}, errors.New("o link não é de uma memória externa")
	}
	if password == "" {
		return extProbed{}, errors.New("falta a password")
	}
	p := extProbed{link: l, keys: memshare.DeriveKeys(password, l.Secret)}
	if p.client, err = h.memClient(l.Relay, l.Pin); err != nil {
		switch {
		case errors.Is(err, errOtherRelay):
			return extProbed{}, errors.New("o link é de outro relay (" + l.Relay + "): a ligação cifrada precisa do token desse relay, e este hub só tem o do seu")
		case errors.Is(err, errNoMemRelay):
			return extProbed{}, err
		}
		return extProbed{}, errors.New("o endereço do relay do link é inválido")
	}
	blob, etag, _, err := p.client.Manifest(ctx, l.ID, p.keys.Read[:], "")
	if err != nil {
		return extProbed{}, errors.New(extErrText(err))
	}
	if p.m, err = memshare.OpenManifest(p.keys, l.ID, blob); err != nil {
		return extProbed{}, errors.New(extErrText(err))
	}
	p.etag = etag
	return p, nil
}

var extUnaccent = func() map[rune]rune {
	m := map[rune]rune{}
	for plain, accented := range map[rune]string{'a': "áàâãäå", 'e': "éèêë", 'i': "íìîï", 'o': "óòôõö", 'u': "úùûü", 'c': "ç", 'n': "ñ", 'y': "ýÿ"} {
		for _, r := range accented {
			m[r] = plain
		}
	}
	return m
}()

// extSlug é a sugestão de nome local para um projeto externo: minúsculas,
// sem acentos, algarismos e hífenes, até 32. Nunca «empresa» (é a empresa de
// quem partilha), e nunca um nome já usado.
func extSlug(name string, taken map[string]bool) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		if plain, ok := extUnaccent[r]; ok {
			r = plain
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	base := strings.Trim(b.String(), "-")
	if len(base) > 32 {
		base = strings.Trim(base[:32], "-")
	}
	if base == "" {
		base = "projeto"
	}
	for n := 1; ; n++ {
		s := base
		if n > 1 {
			suffix := "-" + strconv.Itoa(n)
			s = strings.Trim(base[:min(len(base), 32-len(suffix))], "-") + suffix
		}
		if s != memory.ExtCompany && !taken[s] {
			return s
		}
	}
}

// extSuggest dá um nome local a cada projeto externo que ainda não tem
// (pela ordem do manifesto), sem colidir com os que já têm.
func extSuggest(projects []memshare.ManifestProject, names map[string]string) map[string]string {
	taken := map[string]bool{}
	for _, local := range names {
		taken[local] = true
	}
	out := map[string]string{}
	for _, p := range projects {
		switch {
		case names[p.ID] != "":
		case p.ID == memshare.CompanyProject:
			out[p.ID] = memory.ExtCompany
		default:
			out[p.ID] = extSlug(p.Name, taken)
			taken[out[p.ID]] = true
		}
	}
	return out
}

// extLinks valida um de-para pedido pela app: os meus projetos existem na
// instância, os externos existem em avail, e cada externo ligado tem um nome
// local (o que já tinha, ou um novo de want, válido e único). Devolve o
// de-para limpo e os nomes todos.
func (h *Hub) extLinks(inst string, avail map[string]bool, old map[string]string, links map[string][]string, want map[string]string) (map[string][]string, map[string]string, error) {
	names := map[string]string{}
	taken := map[string]bool{}
	for id, local := range old {
		names[id] = local
		taken[local] = true
	}
	out := map[string][]string{}
	for mine, ids := range links {
		if mine != memory.ExtAll {
			if _, ok := h.cfg.Store.Project(mine, inst); !ok {
				return nil, nil, fmt.Errorf("projeto desconhecido: %s", mine)
			}
		}
		var clean []string
		for _, id := range ids {
			if !avail[id] {
				return nil, nil, fmt.Errorf("o projeto externo %s não está nesta memória", id)
			}
			if slices.Contains(clean, id) {
				continue
			}
			clean = append(clean, id)
			if names[id] != "" {
				continue // o nome local não muda
			}
			local := want[id]
			switch {
			case id == memshare.CompanyProject:
				local = memory.ExtCompany
			case local == "":
				return nil, nil, fmt.Errorf("falta o nome local do projeto externo %s", id)
			case !memory.AliasRE.MatchString(local):
				return nil, nil, fmt.Errorf("nome local inválido: %q (minúsculas, algarismos e hífenes, até 32)", local)
			case local == memory.ExtCompany || taken[local]:
				return nil, nil, fmt.Errorf("o nome local %s já está em uso", local)
			}
			names[id] = local
			taken[local] = true
		}
		if len(clean) > 0 {
			slices.Sort(clean)
			out[mine] = clean
		}
	}
	return out, names, nil
}

func manifestIDs(m memshare.Manifest) map[string]bool {
	out := map[string]bool{}
	for _, p := range m.Projects {
		out[p.ID] = true
	}
	return out
}

// extManifest lê o último manifesto guardado (nil se não houver, ou se não
// for válido: a sincronização seguinte pede-o inteiro).
func extManifest(e memory.External) *memshare.Manifest {
	if len(e.Manifest) == 0 {
		return nil
	}
	var m memshare.Manifest
	if json.Unmarshal(e.Manifest, &m) != nil || m.Check() != nil || m.Seq != e.Seq {
		return nil
	}
	return &m
}

// sameManifest diz se a e b são o mesmo manifesto (o guardado no conn.json
// vem reformatado: compara-se o conteúdo).
func sameManifest(a, b memshare.Manifest) bool {
	ra, err1 := json.Marshal(a)
	rb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ra, rb)
}

// extAvail são os projetos externos que se podem ligar: os do manifesto, ou,
// numa cópia congelada, só os que estão no espelho.
func extAvail(e memory.External) map[string]bool {
	if e.Frozen != "" {
		out := map[string]bool{}
		for _, p := range e.Mirror {
			out[p.ID] = true
		}
		return out
	}
	if m := extManifest(e); m != nil {
		return manifestIDs(*m)
	}
	return map[string]bool{}
}

func extKeys(e memory.External) (memshare.Keys, error) {
	var k memshare.Keys
	enc, err1 := hex.DecodeString(e.EncKey)
	read, err2 := hex.DecodeString(e.ReadToken)
	if err1 != nil || err2 != nil || len(enc) != len(k.Enc) || len(read) != len(k.Read) {
		return k, errors.New("chaves da memória externa inválidas")
	}
	copy(k.Enc[:], enc)
	copy(k.Read[:], read)
	return k, nil
}

// errExtLocal marca uma falha deste computador (disco, pasta), não do relay.
var errExtLocal = errors.New("falha local")

// extFail grava o erro (uma categoria fixa), só se a memória externa ainda
// for a adição e a revisão que a sincronização leu (uma sincronização antiga
// não escreve na adição nova). Devolve err, ou ErrExtChanged se já não é.
func (h *Hub) extFail(e memory.External, msg string, err error) error {
	if errors.Is(err, context.Canceled) {
		return err // o hub está a encerrar, não é uma falha da rede
	}
	now := h.exts.now()
	reason := "network"
	// Só o MemClient reconhece erros do protocolo, com cabeçalho, código
	// e estado HTTP concordantes. Um 401 de um proxy nunca congela.
	var pe *memshare.Error
	switch {
	case errors.As(err, &pe):
		reason, e.Checked = string(pe.Code), now
	case errors.Is(err, errExtLocal):
		reason = "local"
	case errors.Is(err, relay.ErrForeign):
		reason = "foreign"
	case errors.Is(err, relay.ErrBadBlob):
		reason, e.Checked = "invalid", now
	case errors.Is(err, memshare.ErrManifest), errors.Is(err, memshare.ErrFormat), errors.Is(err, memshare.ErrSum),
		errors.Is(err, memshare.ErrDecrypt), errors.Is(err, memshare.ErrTooLarge):
		reason = "invalid"
	}
	_, uerr := h.cfg.Memory.UpdateExternal(e.Instance, e.ID, func(x *memory.External) error {
		if x.Epoch != e.Epoch || x.Rev != e.Rev || x.Frozen != e.Frozen {
			return memory.ErrExtChanged
		}
		x.Error, x.Checked = msg, e.Checked
		switch {
		case reason == memory.ExtFrozenRevoked || reason == memory.ExtFrozenBadToken && x.Frozen == "":
			x.State, x.Reason, x.StaleAt = memory.ExtFrozen, reason, time.Time{}
			x.Frozen, x.FrozenAt, x.FrozenGen = reason, now, x.Gen
		case x.Frozen == "":
			x.State, x.Reason = memory.ExtStale, reason
			if x.StaleAt.IsZero() {
				x.StaleAt = now
			}
		} // Uma verificação manual falhada conserva o congelamento anterior.
		return nil
	})
	switch {
	case errors.Is(uerr, memory.ErrExtChanged), errors.Is(uerr, memory.ErrNoExternal):
		return memory.ErrExtChanged
	case uerr != nil:
		return errors.Join(err, uerr)
	}
	return err
}

type extSyncMode int

const (
	extStored extSyncMode = iota // adicionar ou mudar o de-para
	extCycle
	extManual // só memory.ext.sync
)

// extSync relê a memória com a vez tomada. Só um pedido explícito feito
// já sobre esta revisão congelada por bad_token pode voltar a tentar.
func (h *Hub) extSync(ctx context.Context, first memory.External, mode extSyncMode) error {
	e, err := h.cfg.Memory.External(first.Instance, first.ID)
	if errors.Is(err, memory.ErrNoExternal) || err == nil && e.Epoch != first.Epoch {
		return memory.ErrExtChanged
	}
	if err != nil {
		return err
	}
	if e.Frozen != "" && (mode != extManual || e.Frozen != memory.ExtFrozenBadToken || e.Rev != first.Rev) {
		return nil
	}
	return h.extAttempt(ctx, e, mode == extStored, true)
}

// extAttempt tem a vez da memória. Só o pedido manual entra aqui com
// bad_token. Um gone_blob permite recomeçar uma vez, com novo manifesto.
func (h *Hub) extAttempt(ctx context.Context, e memory.External, useStored, retry bool) error {
	inst, id := e.Instance, e.ID
	if err := ctx.Err(); err != nil {
		return err
	}
	keys, err := extKeys(e)
	if err != nil {
		return err
	}
	client, err := h.memClient(e.Relay, e.Pin)
	if err != nil {
		switch {
		case errors.Is(err, errOtherRelay):
			return h.extFail(e, "é de outro relay ("+e.Relay+"): este hub só tem o token do seu", err)
		case errors.Is(err, errNoMemRelay):
			return h.extFail(e, "este hub não tem relay com memória externa", err)
		}
		return h.extFail(e, "o endereço do relay desta memória é inválido", err)
	}
	stored := extManifest(e)
	contacted := false // o relay respondeu bem nesta sincronização
	var m memshare.Manifest
	if useStored && stored != nil {
		m = *stored
	} else {
		etag := e.ETag
		if stored == nil {
			etag = ""
		}
		blob, newTag, notModified, err := client.Manifest(ctx, id, keys.Read[:], etag)
		if err != nil {
			return h.extFail(e, extErrText(err), err)
		}
		contacted, e.Checked = true, h.exts.now()
		if notModified {
			m = *stored
		} else {
			if m, err = memshare.OpenManifest(keys, id, blob); err != nil {
				return h.extFail(e, extErrText(err), err)
			}
			switch {
			case m.Seq < e.Seq:
				return h.extFail(e, "o relay deu uma geração anterior à já vista", memshare.ErrManifest)
			case m.Seq == e.Seq && stored != nil && !sameManifest(m, *stored):
				return h.extFail(e, "o relay deu duas versões da mesma geração", memshare.ErrManifest)
			}
			// Autenticado: fica guardado já, antes da descarga.
			raw, err := json.Marshal(m)
			if err != nil {
				return err
			}
			updated, err := h.cfg.Memory.UpdateExternal(inst, id, func(x *memory.External) error {
				if x.Epoch != e.Epoch || x.Rev != e.Rev || x.Frozen != e.Frozen {
					return memory.ErrExtChanged
				}
				if m.Seq < x.Seq {
					return errors.New("geração anterior")
				}
				x.Manifest, x.Seq, x.ETag, x.Name, x.Checked = raw, m.Seq, newTag, m.Name, e.Checked
				return nil
			})
			if err != nil {
				if errors.Is(err, memory.ErrExtChanged) || errors.Is(err, memory.ErrNoExternal) {
					return memory.ErrExtChanged
				}
				return h.extFail(e, "não consegui gravar o manifesto neste computador", fmt.Errorf("%w: %w", errExtLocal, err))
			}
			e = updated
		}
	}

	// Os projetos ligados que o manifesto tem; os que não mudaram vêm da
	// geração em uso, sem os pedir ao relay.
	var need []memshare.ManifestProject
	for _, pid := range e.Linked() {
		if p, ok := m.Project(pid); ok {
			need = append(need, p)
		}
	}
	same := e.MirrorSeq == m.Seq && len(need) == len(e.Mirror) && !slices.ContainsFunc(need, func(p memshare.ManifestProject) bool {
		o, ok := e.MirrorProject(p.ID)
		return !ok || o.Sum != p.Sum || o.Name != p.Name
	})
	// Ao descongelar, mesmo com 304, volta a conferir a geração inteira.
	if same && e.Frozen == "" {
		if !contacted {
			return nil // nada a fazer, e nada a dizer sobre o relay
		}
		_, err := h.cfg.Memory.PromoteExternal(inst, id, e.Epoch, e.Rev, nil, func(x *memory.External) error {
			extCurrent(x, e.Checked)
			return nil
		})
		return extChanged(err)
	}
	g, err := h.cfg.Memory.NewExtStaging()
	if err != nil {
		return h.extFail(e, extErrText(errExtLocal), fmt.Errorf("%w: %w", errExtLocal, err))
	}
	budget, total := int64(memshare.MaxConnectorPlain), 0
	mirror := make([]memory.ExtProject, 0, len(need))
	for _, p := range need {
		var notes []memory.Note
		var rejected []memory.ExtRejected
		var size int64
		if o, ok := e.MirrorProject(p.ID); ok && o.Sum == p.Sum {
			if notes, rejected, _, err = h.cfg.Memory.ExternalFile(inst, id, p.ID); err != nil {
				err = fmt.Errorf("%w: %w", errExtLocal, err)
			}
			size = o.Size
		} else {
			var blob []byte
			if blob, err = client.Blob(ctx, id, keys.Read[:], p.Blob); err == nil {
				contacted, e.Checked = true, h.exts.now()
				var bad []memshare.Rejected
				notes, bad, size, err = memshare.OpenPackageN(keys, id, p.ID, blob, p.Sum, budget, p.Notes)
				for _, r := range bad {
					rejected = append(rejected, memory.ExtRejected{Name: r.Name, Reason: r.Reason})
				}
			} else if retry {
				var pe *memshare.Error
				if errors.As(err, &pe) && pe.Code == memshare.CodeGoneBlob {
					g.Discard()
					cur, err := h.cfg.Memory.External(inst, id)
					if err != nil || cur.Epoch != e.Epoch || cur.Rev != e.Rev {
						return memory.ErrExtChanged
					}
					e.Checked = h.exts.now()
					return h.extAttempt(ctx, e, false, false)
				}
			}
		}
		if err == nil {
			// Aceites e de fora contam: o manifesto declarou-as todas.
			budget -= size
			total += len(notes) + len(rejected)
			if budget < 0 || total > memshare.MaxConnectorNotes || len(notes)+len(rejected) != p.Notes {
				err = memshare.ErrTooLarge
			}
		}
		if err == nil {
			if err = g.Put(p.ID, p.Sum, notes, rejected); err != nil {
				err = fmt.Errorf("%w: %w", errExtLocal, err)
			}
		}
		if err != nil {
			g.Discard()
			return h.extFail(e, extErrText(err), err)
		}
		mirror = append(mirror, memory.ExtProject{ID: p.ID, Name: p.Name, Sum: p.Sum, Notes: len(notes), Rejected: len(rejected), Size: size})
	}
	promote := h.cfg.Memory.PromoteExternal
	if e.Frozen == memory.ExtFrozenBadToken {
		promote = h.cfg.Memory.ThawExternal
	}
	_, err = promote(inst, id, e.Epoch, e.Rev, g, func(x *memory.External) error {
		x.Mirror, x.MirrorSeq, x.Synced = mirror, m.Seq, h.exts.now()
		if contacted {
			extCurrent(x, e.Checked)
		}
		return nil
	})
	if err == nil {
		h.cfg.Log.Printf("memória externa %s (%s…): geração %d, %d projeto(s)", e.Alias, id[:8], m.Seq, len(mirror))
		return nil
	}
	if errors.Is(err, memory.ErrExtChanged) || errors.Is(err, memory.ErrNoExternal) {
		return memory.ErrExtChanged
	}
	return h.extFail(e, extErrText(errExtLocal), fmt.Errorf("%w: %w", errExtLocal, err))
}

func extCurrent(x *memory.External, checked time.Time) {
	x.State, x.Reason, x.StaleAt = memory.ExtCurrent, "", time.Time{}
	x.Checked, x.Error = checked, ""
}

func extChanged(err error) error {
	if errors.Is(err, memory.ErrExtChanged) || errors.Is(err, memory.ErrNoExternal) {
		return memory.ErrExtChanged
	}
	return err
}

// extSyncReply corre a sincronização de um pedido da app e devolve a vista.
// Um erro gravado vai na vista (error); um que não se conseguiu gravar vem
// como erro do pedido. Uma sincronização invalidada entretanto não é erro.
func (h *Hub) extSyncReply(ctx context.Context, e memory.External, mode extSyncMode) ([]byte, error) {
	err := h.extSync(ctx, e, mode)
	cur, verr := h.cfg.Memory.External(e.Instance, e.ID)
	switch {
	case verr != nil:
		return nil, verr
	case e.Epoch != cur.Epoch:
		return nil, memory.ErrExtChanged
	case err != nil && !errors.Is(err, memory.ErrExtChanged) && cur.Error == "":
		return nil, errors.New("a sincronização falhou: " + extErrText(err))
	}
	return reply(extViewOf(cur))
}

// extProjView é um projeto externo, como a app o vê.
type extProjView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`            // como veio de quem partilha (texto de terceiros)
	Local    string `json:"local,omitempty"` // o nome local, se já tem
	Suggest  string `json:"suggest,omitempty"`
	Notes    int    `json:"notes"`             // no manifesto
	Mirrored bool   `json:"mirrored"`          // está no espelho
	Copied   int    `json:"copied"`            // notas no espelho
	Rejected int    `json:"rejected"`          // ficaram de fora à entrada
	Pending  bool   `json:"pending,omitempty"` // ligado e ainda por descarregar (ou com uma versão nova por descarregar)
	Gone     bool   `json:"gone,omitempty"`    // ligado, mas já não está no manifesto
}

// extView é uma memória externa, como a app a vê (sem chaves).
type extView struct {
	ID       string              `json:"id"`
	Alias    string              `json:"alias"`
	Name     string              `json:"name"`
	Relay    string              `json:"relay"`
	Seq      uint64              `json:"seq"`
	Synced   time.Time           `json:"synced,omitzero"`
	Checked  time.Time           `json:"checked,omitzero"`
	Error    string              `json:"error,omitempty"`
	State    string              `json:"state"`
	Reason   string              `json:"reason,omitempty"`
	StaleAt  time.Time           `json:"stale_at,omitzero"`
	Frozen   string              `json:"frozen,omitempty"`
	FrozenAt time.Time           `json:"frozen_at,omitzero"`
	Links    map[string][]string `json:"links"`
	Projects []extProjView       `json:"projects"`
}

func extViewOf(e memory.External) extView {
	v := extView{ID: e.ID, Alias: e.Alias, Name: e.Name, Relay: e.Relay, Seq: e.Seq, Synced: e.Synced, Checked: e.Checked,
		State: e.State, Reason: e.Reason, StaleAt: e.StaleAt,
		Error: e.Error, Frozen: e.Frozen, FrozenAt: e.FrozenAt, Links: e.Links, Projects: []extProjView{}}
	if v.Links == nil {
		v.Links = map[string][]string{}
	}
	m := extManifest(e)
	var projects []memshare.ManifestProject
	if m != nil {
		projects = m.Projects
	}
	linked := e.Linked()
	suggest := extSuggest(projects, e.Names)
	seen := map[string]bool{}
	add := func(p extProjView, sum string) {
		mp, mirrored := e.MirrorProject(p.ID)
		if mirrored {
			p.Mirrored, p.Copied, p.Rejected = true, mp.Notes, mp.Rejected
			if p.Name == "" {
				p.Name = mp.Name
			}
		}
		p.Local = e.Names[p.ID]
		if p.Local == "" {
			p.Suggest = suggest[p.ID]
		}
		if slices.Contains(linked, p.ID) && sum != "" && (!mirrored || mp.Sum != sum) && e.Frozen == "" {
			p.Pending = true
		}
		seen[p.ID] = true
		v.Projects = append(v.Projects, p)
	}
	for _, p := range projects {
		add(extProjView{ID: p.ID, Name: p.Name, Notes: p.Notes}, p.Sum)
	}
	for _, p := range e.Mirror {
		if !seen[p.ID] {
			add(extProjView{ID: p.ID, Gone: m != nil}, "")
		}
	}
	for _, id := range linked {
		if !seen[id] {
			add(extProjView{ID: id, Gone: m != nil}, "")
		}
	}
	return v
}

func (h *Hub) extViewFor(inst, id string) (extView, error) {
	e, err := h.cfg.Memory.External(inst, id)
	if err != nil {
		return extView{}, err
	}
	return extViewOf(e), nil
}

// memExtProbe lê um link com a password e mostra o que partilha: o nome, os
// projetos (com uma sugestão de nome local) e se já foi adicionado aqui.
func (h *Hub) memExtProbe(inst string, data []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var req struct {
		Link     string `json:"link"`
		Password string `json:"password"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), extTimeout)
	defer cancel()
	p, err := h.extOpen(ctx, req.Link, req.Password)
	if err != nil {
		return nil, err
	}
	out := struct {
		ID       string        `json:"id"`
		Name     string        `json:"name"`
		Relay    string        `json:"relay"`
		Seq      uint64        `json:"seq"`
		Time     time.Time     `json:"time"`
		Projects []extProjView `json:"projects"`
		Added    string        `json:"added,omitempty"` // o alias, se já foi adicionada
		Own      bool          `json:"own,omitempty"`   // é um conector desta instância
	}{ID: p.link.ID, Name: p.m.Name, Relay: p.client.Base(), Seq: p.m.Seq, Time: p.m.Time, Projects: []extProjView{}}
	suggest := extSuggest(p.m.Projects, nil)
	for _, mp := range p.m.Projects {
		out.Projects = append(out.Projects, extProjView{ID: mp.ID, Name: mp.Name, Notes: mp.Notes, Suggest: suggest[mp.ID]})
	}
	if e, err := h.cfg.Memory.External(inst, p.link.ID); err == nil {
		out.Added = e.Alias
	}
	out.Own = h.extOwn(inst, p.link.ID)
	return reply(out)
}

// extOwn diz se id é um conector que esta instância partilha.
func (h *Hub) extOwn(inst, id string) bool {
	_, err := h.connFind(inst, id)
	return err == nil
}

// memExtAdd adiciona uma memória externa: lê o manifesto, grava a
// configuração (alias, de-para, nomes locais) com o manifesto, e faz a
// primeira descarga, só dos projetos ligados. Se a descarga falhar, fica
// adicionada com o erro (e o de-para continua a poder mudar).
func (h *Hub) memExtAdd(inst string, data []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var req struct {
		Link     string              `json:"link"`
		Password string              `json:"password"`
		Alias    string              `json:"alias"`
		Links    map[string][]string `json:"links"`
		Names    map[string]string   `json:"names"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if !memory.AliasRE.MatchString(req.Alias) {
		return nil, errors.New("alias inválido: minúsculas, algarismos e hífenes, até 32")
	}
	ctx, cancel := context.WithTimeout(context.Background(), extTimeout)
	defer cancel()
	p, err := h.extOpen(ctx, req.Link, req.Password)
	if err != nil {
		return nil, err
	}
	if h.extOwn(inst, p.link.ID) {
		return nil, errors.New("esta memória é partilhada por esta empresa: já a tens")
	}
	links, names, err := h.extLinks(inst, manifestIDs(p.m), nil, req.Links, req.Names)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(p.m)
	if err != nil {
		return nil, err
	}
	// Reservar antes de tornar a adição visível ao ciclo.
	release, ok := h.exts.tryLock(inst, p.link.ID)
	if ok {
		defer release()
	}
	e, err := h.cfg.Memory.AddExternal(inst, memory.External{
		ID: p.link.ID, Alias: req.Alias, Name: p.m.Name, Relay: p.client.Base(), Pin: p.link.Pin,
		EncKey: hex.EncodeToString(p.keys.Enc[:]), ReadToken: hex.EncodeToString(p.keys.Read[:]),
		Links: links, Names: names, Manifest: raw, Seq: p.m.Seq, ETag: p.etag, Checked: h.exts.now(),
	})
	if err != nil {
		return nil, err
	}
	h.cfg.Log.Printf("memória externa %s (%s…) adicionada", e.Alias, e.ID[:8])
	// A primeira descarga, com o manifesto guardado. Se uma descarga de antes
	// (removida e adicionada de novo) ainda tiver a vez, não se espera por
	// ela: falha ao promover, e a seguinte descarrega.
	if !ok {
		return h.extReply(inst, e.ID)
	}
	return h.extSyncReply(ctx, e, extStored)
}

// memExtSync é «Atualizar agora» ou «Verificar de novo». Um pedido em
// espera não autoriza descongelar uma cópia que ainda não estava congelada.
func (h *Hub) memExtSync(inst string, data []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var req connReq
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	first, err := h.cfg.Memory.External(inst, req.ID)
	if err != nil {
		return nil, err
	}
	if first.Frozen == memory.ExtFrozenRevoked {
		return reply(extViewOf(first))
	}
	ctx, cancel := context.WithTimeout(context.Background(), extTimeout)
	defer cancel()
	release, err := h.exts.lock(ctx, inst, first.ID)
	if err != nil {
		return nil, errors.New("a memória externa está ocupada: tenta de novo")
	}
	defer release()
	return h.extSyncReply(ctx, first, extManual)
}

func (h *Hub) extReply(inst, id string) ([]byte, error) {
	v, err := h.extViewFor(inst, id)
	if err != nil {
		return nil, err
	}
	return reply(v)
}

// memExtList devolve as memórias externas da instância (sem chaves).
func (h *Hub) memExtList(inst string, _ []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	es, err := h.cfg.Memory.Externals(inst)
	if err != nil {
		return nil, err
	}
	out := make([]extView, 0, len(es))
	for _, e := range es {
		out = append(out, extViewOf(e))
	}
	return reply(out)
}

// memExtRemove apaga uma memória externa e o espelho. Uma sincronização a
// meio já não a repõe.
func (h *Hub) memExtRemove(inst string, data []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var req connReq
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	e, err := h.cfg.Memory.External(inst, req.ID)
	if err != nil {
		return nil, err
	}
	if err := h.cfg.Memory.RemoveExternal(inst, e.ID, e.Epoch); err != nil {
		return nil, err
	}
	h.cfg.Log.Printf("memória externa %s (%s…) removida", e.Alias, e.ID[:8])
	return reply(map[string]any{"removed": true})
}

// memExtSetLinks muda o de-para (e dá nome local aos projetos externos que
// passam a estar ligados), e descarrega já os que faltam, com o manifesto
// guardado. Numa cópia congelada só se desliga, ou se liga o que já está no
// espelho. Tudo sobre a adição que leu: se for removida e adicionada de novo
// entretanto, o pedido é recusado.
func (h *Hub) memExtSetLinks(inst string, data []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var req struct {
		ID    string              `json:"id"`
		Links map[string][]string `json:"links"`
		Names map[string]string   `json:"names"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), extTimeout)
	defer cancel()
	first, err := h.cfg.Memory.External(inst, req.ID)
	if err != nil {
		return nil, err
	}
	release, err := h.exts.lock(ctx, inst, first.ID)
	if err != nil {
		return nil, errors.New("a memória externa está ocupada: tenta de novo")
	}
	defer release()
	e, err := h.cfg.Memory.External(inst, first.ID)
	if err == nil && e.Epoch != first.Epoch {
		err = memory.ErrExtChanged
	}
	if err != nil {
		return nil, err
	}
	links, names, err := h.extLinks(inst, extAvail(e), e.Names, req.Links, req.Names)
	if err != nil {
		return nil, err
	}
	if e, err = h.cfg.Memory.UpdateExternal(inst, e.ID, func(x *memory.External) error {
		if x.Epoch != first.Epoch || x.Rev != e.Rev {
			return memory.ErrExtChanged
		}
		x.Links, x.Names, x.Rev = links, names, x.Rev+1
		return nil
	}); err != nil {
		return nil, err
	}
	return h.extSyncReply(ctx, e, extStored)
}

// Consulta local do dono, independente das conversas e do estado do relay.
// Só a identificação e o estado da cópia, sem as chaves nem o de-para.
type extNoteSource struct {
	ID       string    `json:"id"`
	Alias    string    `json:"alias"`
	Local    string    `json:"local"`
	State    string    `json:"state"`
	Checked  time.Time `json:"checked,omitzero"`
	StaleAt  time.Time `json:"stale_at,omitzero"`
	Reason   string    `json:"reason,omitempty"`
	FrozenAt time.Time `json:"frozen_at,omitzero"`
}

func extSourceOf(e memory.External, project string) extNoteSource {
	return extNoteSource{ID: e.ID, Alias: e.Alias, Local: e.Names[project], State: e.State,
		Checked: e.Checked, StaleAt: e.StaleAt, Reason: e.Reason, FrozenAt: e.FrozenAt}
}

func (h *Hub) memExtNotes(inst string, data []byte) ([]byte, error) {
	return h.extNotes(inst, data, false)
}

func (h *Hub) memExtRead(inst string, data []byte) ([]byte, error) {
	return h.extNotes(inst, data, true)
}

func (h *Hub) extNotes(inst string, data []byte, read bool) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var req struct {
		ID      string `json:"id"`
		Project string `json:"project"`
		Name    string `json:"name"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	e, err := h.cfg.Memory.External(inst, req.ID)
	if err != nil {
		return nil, err
	}
	notes, err := h.cfg.Memory.ExternalViewNotes(e, req.Project)
	if err != nil {
		return nil, err
	}
	if read {
		n, err := externalNote(notes, req.Name)
		if err != nil {
			return nil, err
		}
		// O estado pode ter mudado desde a listagem ou a procura.
		return reply(struct {
			memory.Note
			External extNoteSource `json:"external"`
		}{n, extSourceOf(e, req.Project)})
	}
	out := make([]memory.Note, 0, len(notes))
	for _, n := range notes {
		out = append(out, memory.Note{Name: n.Name, Description: n.Description, Type: n.Type})
	}
	return reply(out)
}
