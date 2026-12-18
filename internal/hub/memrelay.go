package hub

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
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
	Own  *MemRelay  `json:"own,omitempty"`
	Move *relayMove `json:"move,omitempty"`
	// Só para terminar revogações já pedidas, nunca para publicar.
	Revoking map[string]*MemRelay `json:"revoking,omitempty"`
}

type relayMove struct {
	Old      *MemRelay
	URL, Pin string
	Items    []relayMoveItem
}

type relayMoveItem struct {
	Instance, ID string
	Seq          uint64
	Clear        bool
}

// memoryRelayLocked só se usa com relayMu (leitura durante toda a visita
// ou pedido de conector, escrita durante toda a mudança).
func (h *Hub) memoryRelayLocked() *MemRelay {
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
	URL        string `json:"url"`
	Pin        string `json:"pin"`
	HasToken   bool   `json:"hasToken"`
	Own        bool   `json:"own"`
	Rooms      bool   `json:"rooms"`
	Connectors int    `json:"connectors"`
}

func (h *Hub) relayViewLocked(n int) ([]byte, error) {
	v := relayView{Own: h.memRelays.Own != nil, Rooms: h.cfg.MemRelay != nil, Connectors: n}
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
	live := all[:0]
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
	return live, revoking, nil
}

func (h *Hub) memRelayGet(inst string, _ []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	h.relayMu.RLock()
	defer h.relayMu.RUnlock()
	if err := h.relayReadyLocked(); err != nil {
		return nil, err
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
		Preview  bool `json:"preview"`
		Expected *int `json:"expected"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if req.Preview {
		h.relayMu.RLock()
		defer h.relayMu.RUnlock()
		if err := h.relayReadyLocked(); err != nil {
			return nil, err
		}
	} else {
		h.relayMu.Lock()
		defer h.relayMu.Unlock()
		if err := h.finishRelayMoveLocked(); err != nil {
			return nil, err
		}
	}
	old := h.memoryRelayLocked()
	cs, revoking, err := h.sharedConnectorsLocked()
	if err != nil {
		return nil, err
	}
	cfg := memoryRelays{Revoking: revoking}
	target := h.cfg.MemRelay
	req.URL = strings.TrimSpace(req.URL)
	if req.URL != "" {
		req.Pin = strings.TrimSpace(req.Pin)
		if err := checkRelayURL(req.URL, req.Pin); err != nil {
			return nil, err
		}
		req.Pin = normPin(req.Pin)
		req.Token = strings.TrimSpace(req.Token)
		if req.Token == "" && old != nil && relay.SameRelay(req.URL, "", old.URL, "") {
			req.Token = old.Token
		}
		if req.Token == "" && !req.Preview {
			return nil, errors.New("indica o token do novo relay das memórias")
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
	if req.Preview {
		return reply(map[string]int{"moving": len(moving)})
	}
	if req.Expected != nil && *req.Expected != len(moving) {
		return nil, errors.New("o número de conectores mudou entretanto. Volta a guardar para confirmar")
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
		if _, err = client.Caps(ctx); err != nil {
			return nil, fmt.Errorf("não foi possível confirmar o relay das memórias (%s). Verifica o endereço, o pin e a ligação direta do hub, sem proxy", connErrText(err))
		}
		if len(moving) > 0 {
			cfg.Move, err = prepareRelayMove(ctx, old, target, client, moving)
			if err != nil {
				return nil, err
			}
		}
	}
	if err = h.saveMemoryRelay(cfg); err != nil {
		return nil, err
	}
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

func prepareRelayMove(ctx context.Context, old, target *MemRelay, client *relay.MemClient, cs []memory.Connector) (*relayMove, error) {
	m := &relayMove{Old: old, URL: client.Base(), Pin: normPin(target.Pin)}
	for _, c := range cs {
		res, st, err := connRegister(ctx, client, target.Token, c)
		if res != regDone {
			return nil, fmt.Errorf("o novo relay não confirmou o registo do conector %s… (%s). Mantém-se o relay anterior", c.ID[:8], connErrText(err))
		}
		item := relayMoveItem{Instance: c.Instance, ID: c.ID, Seq: max(c.Seq, st.Seq)}
		// Uma troca de pin não deve apagar a publicação no mesmo servidor.
		item.Clear = !relay.SameRelay(c.Relay, "", m.URL, "") && old != nil && relay.SameRelay(c.Relay, c.Pin, old.URL, old.Pin)
		if item.Clear {
			if item.Seq >= math.MaxUint64-1 {
				return nil, errors.New("não há gerações livres para mudar o conector de relay")
			}
			item.Seq++ // reserva uma geração para apagar no antigo
		}
		m.Items = append(m.Items, item)
	}
	return m, nil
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
	var clear []memory.Connector
	for _, it := range m.Items {
		c, err := h.cfg.Memory.MoveConnector(it.Instance, it.ID, m.URL, m.Pin, it.Seq)
		if err != nil {
			return fmt.Errorf("mudança de relay pendente, o hub vai repetir: %w", err)
		}
		h.conns.forget(it.Instance, it.ID)
		if it.Clear && m.Old != nil {
			clear = append(clear, c)
		}
	}
	// Só apagar depois de atualizar todos os ficheiros. Uma falha local
	// não causa pedidos repetidos de limpeza nem acorda o ciclo em laço.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, c := range clear {
		if err := clearOldRelay(ctx, m.Old, c); err != nil {
			h.cfg.Log.Printf("memória: não foi possível apagar a publicação de %s… no relay antigo: %s", c.ID[:8], connErrText(err))
		}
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

// Revoke inutilizaria o id para sempre, mesmo ao voltar ao relay das salas.
// Um commit sem blobs apaga os dados publicados e deixa apenas o registo
// com um manifesto vazio. A publicação no destino usa a geração seguinte.
func clearOldRelay(ctx context.Context, r *MemRelay, c memory.Connector) error {
	client, err := relay.MemClientFor(r.URL, r.Pin, r.Token)
	if err != nil {
		return err
	}
	var keys memshare.Keys
	enc, _ := hex.DecodeString(c.EncKey)
	copy(keys.Enc[:], enc)
	write, _ := hex.DecodeString(c.WriteToken)
	manifest, err := memshare.SealManifest(keys, c.ID, memshare.Manifest{Seq: c.Seq, Time: time.Now().UTC(), Name: "Partilha removida", Projects: []memshare.ManifestProject{}})
	if err != nil {
		return err
	}
	_, err = client.Commit(ctx, c.ID, write, c.Seq, manifest, nil)
	return err
}
