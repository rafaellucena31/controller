package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"app/internal/memory"
	"app/internal/memshare"
	"app/internal/relay"
)

// O ficheiro é também o diário da mudança. Antes do rename só há registos
// vazios no destino, que connRegister reconhece pelo token de escrita.
// Depois do rename a mudança é definitiva: o ciclo termina o que faltar
// antes de publicar, sem depender de voltar a contactar o destino.
type memoryRelays struct {
	Cleanup []relayCleanup `json:"cleanup,omitempty"`
	Own     *MemRelay      `json:"own,omitempty"`
	Move    *relayMove     `json:"move,omitempty"`
	// Só para terminar revogações já pedidas, nunca para publicar.
	Revoking map[string]*MemRelay `json:"revoking,omitempty"`
}

// Guardar o próprio manifesto para poder repetir o commit mesmo
// depois de perder a resposta. O conector pode entretanto ser revogado.
type relayCleanup struct {
	Instance, ID    string
	Old             MemRelay
	Seq             uint64
	Write, Manifest []byte
	Confirmed       bool // conserva a confirmação se o dono apagar o registo local
	Fails           int
	Next            time.Time
}

type relayMove struct {
	URL, Pin string
	Items    []relayMoveItem
}

type relayMoveItem struct {
	Instance, ID string
	Seq          uint64
}

// memoryRelayLocked só se usa com relayMu (leitura durante toda a visita
// ou pedido de conector, escrita durante toda a mudança).
func (h *Hub) memoryRelayLocked() *MemRelay {
	if h.relayErr != nil {
		return nil
	}
	if h.memRelays.Own != nil {
		return h.memRelays.Own
	}
	return h.cfg.MemRelay
}

func (h *Hub) relayReadyLocked() error {
	if h.relayErr != nil {
		return h.relayErr
	}
	if h.memRelays.Move != nil {
		return errors.New("mudança de relay por concluir, o hub vai tentar novamente")
	}
	return nil
}

func (h *Hub) relayPath() string { return filepath.Join(h.cfg.Store.dir, "memory-relay.json") }

func (h *Hub) loadMemoryRelay() {
	if h.cfg.Memory == nil {
		return
	}
	raw, err := os.ReadFile(h.relayPath())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var cfg *memoryRelays
	if err != nil || json.Unmarshal(raw, &cfg) != nil || cfg == nil ||
		slices.ContainsFunc(cfg.Cleanup, func(p relayCleanup) bool {
			return !memshare.ValidID(p.ID) || p.Instance == "" || p.Seq == 0 || len(p.Manifest) == 0 || len(p.Write) != memshare.TokenSize || checkRelayURL(p.Old.URL, p.Old.Pin) != nil
		}) ||
		cfg.Move != nil && checkRelayURL(cfg.Move.URL, cfg.Move.Pin) != nil ||
		cfg.Own != nil && (cfg.Own.Token == "" || checkRelayURL(cfg.Own.URL, cfg.Own.Pin) != nil) {
		h.relayErr = errors.New("não foi possível ler a configuração do relay das memórias")
		h.cfg.Log.Print(h.relayErr)
		return
	}
	h.memRelays = *cfg
}

func (h *Hub) saveMemoryRelay(cfg memoryRelays) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(h.cfg.Store.dir, "memory-relay-*.tmp") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), h.relayPath()); err != nil {
		return err
	}
	h.memRelays = cfg
	return nil
}

func checkRelayURL(addr, pin string) error {
	u, err := url.Parse(addr)
	if err != nil || u.Hostname() == "" || u.Path != "" && u.Path != "/" || strings.ContainsAny(addr, "?#") {
		return relay.ErrAddress
	}
	return relay.CheckMemAddr(addr, pin)
}

type relayView struct {
	Unreadable bool   `json:"unreadable"`
	Pending    int    `json:"pending"`
	URL        string `json:"url"`
	Pin        string `json:"pin"`
	HasToken   bool   `json:"hasToken"`
	Own        bool   `json:"own"`
	Rooms      bool   `json:"rooms"`
	Connectors int    `json:"connectors"`
}

func (h *Hub) relayViewLocked(n int) ([]byte, error) {
	v := relayView{Unreadable: h.relayErr != nil, Pending: len(h.memRelays.Cleanup), Own: h.memRelays.Own != nil, Rooms: h.cfg.MemRelay != nil, Connectors: n}
	if r := h.memoryRelayLocked(); r != nil {
		v.URL, v.Pin, v.HasToken = r.URL, normPin(r.Pin), r.Token != ""
	}
	return reply(v)
}

func (h *Hub) sharedConnectorsLocked() ([]memory.Connector, map[string]*MemRelay, error) {
	all, err := h.cfg.Memory.AllConnectors()
	if err != nil {
		return nil, nil, err
	}
	live, revoking := h.splitConnectors(all)
	return live, revoking, nil
}

func (h *Hub) splitConnectors(all []memory.Connector) ([]memory.Connector, map[string]*MemRelay) {
	var live []memory.Connector
	revoking := make(map[string]*MemRelay)
	for _, c := range all {
		switch c.State {
		case memory.ConnRevoked:
		case memory.ConnRevoking:
			key := connKey(c.Instance, c.ID)
			if h.sameRelay(c) {
				revoking[key] = h.memoryRelayLocked()
			} else if old := h.memRelays.Revoking[key]; old != nil {
				revoking[key] = old
			}
		default:
			live = append(live, c)
		}
	}
	return live, revoking
}

func (h *Hub) memRelayGet(inst string, _ []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	h.relayMu.RLock()
	defer h.relayMu.RUnlock()
	if h.memRelays.Move != nil {
		return nil, h.relayReadyLocked()
	}
	cs, _, err := h.sharedConnectorsLocked()
	if err != nil {
		return nil, err
	}
	return h.relayViewLocked(len(cs))
}

func (h *Hub) memRelaySet(inst string, data []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var req struct {
		MemRelay
		Preview  bool   `json:"preview"`
		Revision string `json:"revision"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	h.relayMu.Lock()
	defer h.relayMu.Unlock()
	if req.Preview && h.memRelays.Move != nil {
		return nil, h.relayReadyLocked()
	}
	if h.relayErr == nil {
		if err := h.finishRelayMoveLocked(); err != nil {
			return nil, err
		}
	}
	old := h.memoryRelayLocked()
	all, err := h.cfg.Memory.AllConnectors()
	if err != nil {
		return nil, err
	}
	cs, revoking := h.splitConnectors(all)
	cfg := memoryRelays{Revoking: revoking, Cleanup: slices.Clone(h.memRelays.Cleanup)}
	target := h.cfg.MemRelay
	inherited := false // sem token no pedido: vale o do relay em uso
	req.URL = strings.TrimSpace(req.URL)
	if req.URL != "" {
		req.Pin = strings.TrimSpace(req.Pin)
		if err := checkRelayURL(req.URL, req.Pin); err != nil {
			return nil, err
		}
		req.Pin = normPin(req.Pin)
		req.Token = strings.TrimSpace(req.Token)
		if req.Token == "" && old != nil {
			// Sem token novo vale o do relay em uso, também noutro endereço.
			// O token é a chave do túnel e nunca é enviado: um relay que não
			// o tenha só consegue recusar, e a confirmação abaixo diz-o.
			req.Token, inherited = old.Token, true
		}
		if req.Token == "" && !req.Preview {
			return nil, errors.New("indica o token do relay das memórias")
		}
		target = &req.MemRelay
		cfg.Own = target
	} else if target == nil && len(cs) > 0 {
		return nil, errors.New("este hub não tem relay das salas e há conectores a partilhar")
	}
	var moving []memory.Connector
	for _, c := range cs {
		if !relay.SameRelay(c.Relay, c.Pin, target.URL, target.Pin) {
			moving = append(moving, c)
		}
	}
	revision := h.relayRevision(target, cfg.Own != nil, all)
	if req.Preview {
		return reply(map[string]any{"moving": len(moving), "revision": revision})
	}
	if req.Revision != revision {
		return nil, errors.New("a configuração ou os conectores mudaram entretanto. Volta a guardar para confirmar")
	}
	for k, r := range revoking {
		if target != nil && relay.SameRelay(r.URL, r.Pin, target.URL, target.Pin) {
			delete(revoking, k) // a revogação já pode usar o token atual
		}
	}
	if target != nil {
		client, err := relay.MemClientFor(target.URL, target.Pin, target.Token)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		caps, err := client.Caps(ctx)
		if inherited && errors.Is(err, relay.ErrTunnelAuth) {
			return nil, errors.New("esse relay não aceita o token guardado: indica o token desse relay")
		}
		if err != nil {
			return nil, fmt.Errorf("não foi possível confirmar o relay das memórias (%s). Verifica o endereço, o pin e a ligação direta do hub, sem proxy", connErrText(err))
		}
		if len(moving) > 0 {
			// Se voltarmos a um relay com limpeza pendente, passa a ser
			// de novo o destino. Nunca esvaziar uma publicação retomada.
			cfg.Cleanup = slices.DeleteFunc(cfg.Cleanup, func(p relayCleanup) bool {
				return relay.SameRelay(p.Old.URL, "", target.URL, "") && slices.ContainsFunc(moving, func(c memory.Connector) bool { return c.ID == p.ID && c.Instance == p.Instance })
			})
			err = h.prepareRelayMove(ctx, &cfg, target, client, moving, caps)
			if err != nil {
				return nil, err
			}
		}
	}
	if h.relayErr != nil {
		if err := h.backupRelay(); err != nil {
			return nil, fmt.Errorf("não foi possível guardar a cópia da configuração ilegível: %w", err)
		}
	}
	if err = h.saveMemoryRelay(cfg); err != nil {
		return nil, err
	}
	h.relayErr = nil
	h.conns.mu.Lock()
	h.conns.tokenRefus = false
	h.conns.mu.Unlock()
	if err = h.finishRelayMoveLocked(); err != nil {
		return nil, err
	}
	for _, c := range cs {
		h.conns.resume(c.Instance, c.ID)
	}
	return h.relayViewLocked(len(cs))
}

func (h *Hub) backupRelay() error {
	raw, err := os.ReadFile(h.relayPath())
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(h.cfg.Store.dir, "memory-relay-*.bak")
	if err != nil {
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// A revisão cobre também uma troca de token e uma substituição de
// conectores que não altere a contagem. Só o resumo sai do hub.
func (h *Hub) relayRevision(target *MemRelay, own bool, all []memory.Connector) string {
	sum := sha256.New()
	enc := json.NewEncoder(sum)
	enc.Encode([]any{target, own, h.cfg.MemRelay, h.memRelays.Own, h.memRelays.Revoking, h.relayErr != nil})
	for _, c := range all {
		enc.Encode([]string{c.Instance, c.ID, c.State, c.Relay, c.Pin})
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func (h *Hub) prepareRelayMove(ctx context.Context, cfg *memoryRelays, target *MemRelay, client *relay.MemClient, cs []memory.Connector, caps relay.MemCaps) error {
	m := &relayMove{URL: client.Base(), Pin: normPin(target.Pin)}
	cfg.Move = m
	for _, c := range cs {
		res, st, err := connRegister(ctx, client, target.Token, c)
		if res != regDone {
			return fmt.Errorf("o novo relay não confirmou o registo do conector %s… (%s). Mantém-se o relay anterior", c.ID[:8], connErrText(err))
		}
		clear := !relay.SameRelay(c.Relay, "", m.URL, "")
		if st.Seq == math.MaxUint64 || c.Seq == math.MaxUint64 || clear && c.Seq == math.MaxUint64-1 {
			return errors.New("não há gerações livres para mudar o conector de relay")
		}
		if clear {
			// Reservar apenas a geração seguinte à conhecida na origem.
			// Um destino adiantado não autoriza apagar gerações posteriores.
			c.Seq++
			p, err := h.newCleanup(c)
			if err != nil {
				return err
			}
			cfg.Cleanup = append(cfg.Cleanup, p)
		}
		c.Seq = max(c.Seq, st.Seq)
		if err := h.checkCapacity(c, caps); err != nil {
			return fmt.Errorf("o conector %s… não cabe no novo relay (%w). Mantém-se o relay anterior", c.ID[:8], err)
		}
		m.Items = append(m.Items, relayMoveItem{Instance: c.Instance, ID: c.ID, Seq: c.Seq})
	}
	return nil
}

func (h *Hub) checkCapacity(c memory.Connector, caps relay.MemCaps) error {
	pkgs, _, err := h.connBuild(c, connPkgs{})
	if err != nil {
		return err
	}
	if len(pkgs) > caps.MaxKeep || len(pkgs) > caps.MaxPendingBlobs {
		return errors.New("demasiados pacotes")
	}
	c.Blobs = nil
	blobs, _, manifest, err := h.sealPublication(c, &connVisitState{}, pkgs)
	if err != nil {
		return err
	}
	var size int64
	for _, b := range blobs {
		if b.Size > caps.MaxBlob {
			return errors.New("pacote demasiado grande")
		}
		size += b.Size
	}
	if int64(len(manifest)) > caps.MaxManifest || size > caps.MaxPendingBytes || size+int64(len(manifest)) > caps.MaxConnBytes {
		return errors.New("quota insuficiente para os pacotes e o manifesto")
	}
	return nil
}

func (h *Hub) resumeRelayMove() error {
	h.relayMu.RLock()
	err := h.relayReadyLocked()
	h.relayMu.RUnlock()
	if err == nil {
		return nil
	}
	h.relayMu.Lock()
	defer h.relayMu.Unlock()
	return h.finishRelayMoveLocked()
}

func (h *Hub) finishRelayMoveLocked() error {
	m := h.memRelays.Move
	if m == nil {
		return h.relayErr
	}

	for _, it := range m.Items {
		_, err := h.cfg.Memory.MoveConnector(it.Instance, it.ID, m.URL, m.Pin, it.Seq)
		if err != nil {
			return fmt.Errorf("mudança de relay pendente, o hub vai repetir: %w", err)
		}
		h.conns.forget(it.Instance, it.ID)
	}
	cfg := h.memRelays
	cfg.Move = nil
	if err := h.saveMemoryRelay(cfg); err != nil {
		return fmt.Errorf("mudança de relay pendente, o hub vai repetir: %w", err)
	}
	return nil
}

// Uma revogação que ficou por confirmar no relay anterior ainda precisa
// do túnel dele. Assim que acabar, retira o token do ficheiro.
func (h *Hub) pruneRevocations() {
	h.relayMu.RLock()
	pending := len(h.memRelays.Revoking) > 0
	h.relayMu.RUnlock()
	if !pending {
		return
	}
	h.relayMu.Lock()
	defer h.relayMu.Unlock()
	_, still, err := h.sharedConnectorsLocked()
	if err != nil {
		return
	}
	cfg := h.memRelays
	for k := range still {
		if cfg.Revoking[k] == nil {
			delete(still, k)
		}
	}
	if len(still) < len(cfg.Revoking) {
		cfg.Revoking = still
		if err := h.saveMemoryRelay(cfg); err != nil {
			h.cfg.Log.Printf("memória: limpar configuração de revogação: %v", err)
		}
	}
}

func (p relayCleanup) authorized(c memory.Connector) bool {
	if p.Instance != c.Instance || p.ID != c.ID || relay.SameRelay(c.Relay, "", p.Old.URL, "") {
		return false
	}
	// A revogação definitiva também autoriza a limpeza, mesmo que o
	// destino nunca tenha publicado depois da geração reservada.
	return c.State == memory.ConnRevoked || !c.Published.IsZero() && c.Seq > p.Seq
}

// Gravar a autorização antes de apagar o registo local revogado.
func (h *Hub) preserveCleanup(c memory.Connector) error {
	cfg := h.memRelays
	cfg.Cleanup = slices.Clone(cfg.Cleanup)
	changed := false
	for i, p := range cfg.Cleanup {
		if !p.Confirmed && p.authorized(c) {
			cfg.Cleanup[i].Confirmed = true
			changed = true
		}
	}
	if changed {
		return h.saveMemoryRelay(cfg)
	}
	return nil
}

func (h *Hub) newCleanup(c memory.Connector) (relayCleanup, error) {
	old := MemRelay{URL: c.Relay, Pin: c.Pin}
	for _, r := range []*MemRelay{h.memoryRelayLocked(), h.cfg.MemRelay} {
		if r != nil && relay.SameRelay(c.Relay, c.Pin, r.URL, r.Pin) {
			old = *r
			break
		}
	}
	var keys memshare.Keys
	enc, _ := hex.DecodeString(c.EncKey)
	copy(keys.Enc[:], enc)
	write, _ := hex.DecodeString(c.WriteToken)
	manifest, err := memshare.SealManifest(keys, c.ID, memshare.Manifest{Seq: c.Seq, Time: time.Now().UTC(), Name: "Partilha removida", Projects: []memshare.ManifestProject{}})
	if err != nil {
		return relayCleanup{}, err
	}
	return relayCleanup{Instance: c.Instance, ID: c.ID, Old: old, Seq: c.Seq, Write: write, Manifest: manifest}, nil
}

func (h *Hub) retryRelayCleanup(ctx context.Context) {
	h.relayMu.RLock()
	pending := slices.Clone(h.memRelays.Cleanup)
	h.relayMu.RUnlock()
	for _, p := range pending {
		if ctx.Err() != nil {
			return
		}
		if h.conns.now().Before(p.Next) {
			continue
		}
		attempted, err := h.tryRelayCleanup(ctx, p)
		if !attempted {
			continue
		}
		h.recordRelayCleanup(p, err)
	}
}

func (h *Hub) cleanupIndex(p relayCleanup) int {
	return slices.IndexFunc(h.memRelays.Cleanup, func(q relayCleanup) bool {
		return p.Instance == q.Instance && p.ID == q.ID && p.Seq == q.Seq && p.Old == q.Old
	})
}

func (h *Hub) tryRelayCleanup(ctx context.Context, p relayCleanup) (bool, error) {
	h.relayMu.RLock()
	defer h.relayMu.RUnlock()
	if h.relayReadyLocked() != nil || h.cleanupIndex(p) < 0 {
		return false, nil
	}
	// MoveConnector repõe Published a zero. Só a confirmação do commit
	// (ou a reconciliação pelo State) a preenche no destino.
	if !p.Confirmed {
		c, err := h.connFind(p.Instance, p.ID)
		if err != nil || !p.authorized(c) {
			return false, nil
		}
	}
	if p.Old.Token == "" {
		return true, errOtherRelay
	}
	client, err := relay.MemClientFor(p.Old.URL, p.Old.Pin, p.Old.Token)
	if err != nil {
		return true, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err = client.Commit(ctx, p.ID, p.Write, p.Seq, p.Manifest, nil)
	var pe *memshare.Error
	if errors.As(err, &pe) && (pe.Code == memshare.CodeRevoked || pe.Code == memshare.CodeUnknownConnector) {
		return true, nil
	}
	return true, err
}

func (h *Hub) recordRelayCleanup(p relayCleanup, attempt error) {
	h.relayMu.Lock()
	defer h.relayMu.Unlock()
	i := h.cleanupIndex(p)
	if i < 0 {
		return
	}
	cfg := h.memRelays
	cfg.Cleanup = slices.Clone(cfg.Cleanup)
	if attempt == nil {
		cfg.Cleanup = slices.Delete(cfg.Cleanup, i, i+1)
	} else {
		h.cfg.Log.Printf("memória: limpeza de %s… no relay antigo por confirmar: %s", p.ID[:8], connErrText(attempt))
		p.Confirmed = true
		p.Fails++
		p.Next = h.conns.now().Add(connBackoff(p.Fails))
		cfg.Cleanup[i] = p
	}
	if err := h.saveMemoryRelay(cfg); err != nil {
		h.cfg.Log.Printf("memória: gravar limpeza: %v", err)
	}
}
