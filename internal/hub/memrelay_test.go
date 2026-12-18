package hub

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"app/internal/link"
	"app/internal/memory"
	"app/internal/memshare"
	"app/internal/relay"
)

func readRelay(t *testing.T, lc *link.Conn) relayView {
	t.Helper()
	var raw json.RawMessage
	if err := call(t, lc, "memory.relay.get", nil, &raw, nil); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(memRelayToken)) || bytes.Contains(raw, []byte(`"token"`)) {
		t.Fatal("o token saiu no pedido de leitura")
	}
	var v relayView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func changeRelay(t *testing.T, lc *link.Conn, req any) error {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var m map[string]any
	if err = json.Unmarshal(data, &m); err != nil {
		return err
	}
	if _, ok := m["revision"]; !ok {
		m["preview"] = true
		var pv struct{ Revision string }
		if err := call(t, lc, "memory.relay.set", m, &pv, nil); err != nil {
			return err
		}
		m["revision"] = pv.Revision
	}
	m["preview"] = false
	var raw json.RawMessage
	if err := call(t, lc, "memory.relay.set", m, &raw, nil); err != nil {
		return err
	}
	if bytes.Contains(raw, []byte(memRelayToken)) {
		t.Error("o token saiu na resposta à alteração")
	}
	return nil
}

func setRelay(t *testing.T, lc *link.Conn, req any) relayView {
	t.Helper()
	if err := changeRelay(t, lc, req); err != nil {
		t.Fatal(err)
	}
	return readRelay(t, lc)
}

func TestMemoryRelaySettings(t *testing.T) {
	r := newSyncRig(t)
	rooms := r.f.h.cfg.MemRelay
	if v := readRelay(t, r.lc); v.URL != rooms.URL || v.Pin != rooms.Pin || !v.HasToken || v.Own || !v.Rooms {
		t.Fatal("não usa o relay das salas por omissão")
	}
	own := memRelayTLS(t, true, nil)
	if v := setRelay(t, r.lc, own); !v.Own || v.URL != own.URL || !v.HasToken || v.Pin != own.Pin {
		t.Fatal("configuração própria incorreta")
	}
	fi, err := os.Stat(r.f.h.relayPath())
	if err != nil || runtime.GOOS != "windows" && fi.Mode().Perm()&0077 != 0 {
		t.Fatal("ficheiro do relay em falta ou sem proteção")
	}
	// O mesmo endereço em https, sem trocar o token.
	setRelay(t, r.lc, MemRelay{URL: strings.Replace(own.URL, "wss", "https", 1), Pin: own.Pin})
	r.f.h.cfg.MemRelay = nil // reinício só com --listen
	r.restart()
	r.lc = dialHub(t, r.f.h, memInstA)
	if v := readRelay(t, dialHub(t, r.f.h, memInstB)); !v.Own || v.Rooms || !v.HasToken {
		t.Fatal("a outra instância perdeu a configuração ao reiniciar")
	}
	out := r.create(map[string]any{"name": "direto", "company": true})
	l, err := memshare.ParseLink(out.Link)
	if err != nil || !relay.SameRelay(l.Relay, l.Pin, own.URL, own.Pin) {
		t.Fatal("link do hub direto não usa o relay próprio")
	}
	openLink(t, out.Link, out.Password)
	if err := call(t, r.lc, "memory.relay.set", MemRelay{}, nil, nil); err == nil {
		t.Fatal("deixou um conector sem relay")
	}
}

func TestMemoryRelayRefused(t *testing.T) {
	r := newSyncRig(t)
	cur := setRelay(t, r.lc, memRelayTLS(t, true, nil))
	before, err := os.ReadFile(r.f.h.relayPath())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	down := "wss://" + ln.Addr().String()
	ln.Close()
	bad := *memRelayTLS(t, true, nil)
	bad.Token = "token-incorreto-de-teste-com-32-caracteres"
	for _, tc := range []struct {
		req  MemRelay
		want string
	}{
		{bad, "token"},
		{MemRelay{URL: down, Token: memRelayToken}, "relay"},
		{MemRelay{URL: cur.URL + "/caminho", Pin: cur.Pin}, "endereço"},
		{MemRelay{URL: cur.URL, Pin: "errado"}, "pin"},
		{*memRelayTLS(t, false, nil), "memória externa"},
	} {
		err := changeRelay(t, r.lc, tc.req)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), bad.Token) {
			t.Errorf("esperava recusa sem segredos (%s)", tc.want)
		}
		raw, err := os.ReadFile(r.f.h.relayPath())
		if err != nil || !bytes.Equal(before, raw) || readRelay(t, r.lc) != cur {
			t.Fatal("uma recusa alterou a configuração")
		}
	}
	if upgradesOf(bad.URL) != 1 {
		t.Fatal("não testou o token pelo túnel")
	}
}

// Mudar só o endereço: sem token novo, vale o do relay em uso. Um relay com
// outro token recusa, e a recusa pede o token dele sem mexer em nada.
func TestMemoryRelayKeepsToken(t *testing.T) {
	r := newSyncRig(t)
	first := setRelay(t, r.lc, memRelayTLS(t, true, nil))
	same := memRelayTLS(t, true, nil)
	v := setRelay(t, r.lc, MemRelay{URL: same.URL, Pin: same.Pin})
	if v.URL != same.URL || v.URL == first.URL || !v.HasToken || !v.Own || upgradesOf(same.URL) == 0 {
		t.Fatalf("não mudou só o endereço: %+v", v)
	}
	out := r.create(map[string]any{"name": "A", "company": true})
	r.tick(0)
	published(t, out.Link, out.Password)
	if !strings.HasPrefix(out.Link, strings.Replace(same.URL, "wss://", "https://", 1)) {
		t.Fatal("o conector não ficou no relay novo")
	}

	store, err := relay.OpenMem(relay.MemConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ts := httptest.NewUnstartedServer(relay.NewHub(relay.HubConfig{Token: "outro-token-para-o-relay-das-memorias", Mem: store}))
	ts.Config = relay.HTTPServer(ts.Config.Handler)
	ts.StartTLS()
	defer ts.Close()
	sum := sha256.Sum256(ts.Certificate().Raw)
	cur := readRelay(t, r.lc)
	before, err := os.ReadFile(r.f.h.relayPath())
	if err != nil {
		t.Fatal(err)
	}
	err = changeRelay(t, r.lc, MemRelay{URL: ts.URL, Pin: hex.EncodeToString(sum[:])})
	if err == nil || !strings.Contains(err.Error(), "indica o token desse relay") {
		t.Fatalf("esperava o pedido do token do outro relay: %v", err)
	}
	raw, err := os.ReadFile(r.f.h.relayPath())
	if err != nil || !bytes.Equal(before, raw) || readRelay(t, r.lc) != cur {
		t.Fatal("uma recusa alterou a configuração")
	}
	// Com o mesmo endereço, um token errado continua a dar o erro geral.
	err = changeRelay(t, r.lc, MemRelay{URL: same.URL, Pin: same.Pin, Token: "token-incorreto-de-teste-com-32-caracteres"})
	if err == nil || strings.Contains(err.Error(), "desse relay") {
		t.Fatalf("erro errado para um token dado à mão: %v", err)
	}
}

func TestMemoryRelayMoveAndReturn(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "versão A")
	out := r.create(map[string]any{"name": "A", "company": true, "password": syncPW})
	ws := dialHub(t, r.f.h, memInstB)
	var other connCreated
	if err := call(t, ws, "memory.conn.create", map[string]any{"name": "B", "company": true}, &other, nil); err != nil {
		t.Fatal(err)
	}
	r.tick(0)
	before := r.conn(out.Connector.ID)
	next := memRelayTLS(t, true, nil)
	req := map[string]any{"url": next.URL, "token": next.Token, "pin": next.Pin, "preview": true}
	var pv struct {
		Moving   int
		Revision string
	}
	if err := call(t, r.lc, "memory.relay.set", req, &pv, nil); err != nil || pv.Moving != 2 || upgradesOf(next.URL) != 0 {
		t.Fatalf("pré-visualização: %d %v", pv.Moving, err)
	}
	req["preview"], req["revision"] = false, "anterior"
	if err := call(t, r.lc, "memory.relay.set", req, nil, nil); err == nil || upgradesOf(next.URL) != 0 {
		t.Fatal("aceitou uma confirmação desatualizada")
	}
	req["revision"] = pv.Revision
	if v := setRelay(t, r.lc, req); v.Connectors != 2 || !v.Own {
		t.Fatal("não migrou as duas instâncias")
	}
	after := r.conn(before.ID)
	if after.EncKey != before.EncKey || after.WriteToken != before.WriteToken || after.ReadHash != before.ReadHash || after.State != memory.ConnRegistered || after.Hash != "" || after.Pending != nil || len(after.Blobs) != 0 || after.Seq < before.Seq {
		t.Fatal("chaves ou estado da nova publicação incorretos")
	}
	client, err := relay.MemClientFor(next.URL, next.Pin, next.Token)
	if err != nil {
		t.Fatal(err)
	}
	for _, lc := range []*link.Conn{ws, r.lc} {
		var views []connView
		if err := call(t, lc, "memory.conn.list", nil, &views, nil); err != nil || len(views) != 1 || views[0].Relay != client.Base() || views[0].Pin != next.Pin {
			t.Fatal("destino da lista incorreto")
		}
	}
	cs, err := r.f.mem.AllConnectors()
	if err != nil || len(cs) != 2 {
		t.Fatal("faltam conectores")
	}
	for _, c := range cs {
		w, _ := hex.DecodeString(c.WriteToken)
		if _, err := client.State(context.Background(), c.ID, w); err != nil {
			t.Fatal("registo em falta", err)
		}
	}
	if m, _ := published(t, out.Link, syncPW); len(m.Projects) == 0 {
		t.Fatal("apagou antes de publicar no destino")
	}
	r.tick(0)
	if m, _ := published(t, out.Link, syncPW); len(m.Projects) != 0 {
		t.Fatal("o relay antigo ainda publica as notas")
	}
	r.tick(0)
	l, _ := memshare.ParseLink(out.Link)
	l.Relay, l.Pin = after.Relay, after.Pin
	if m, notes := published(t, l.String(), syncPW); m.Seq <= before.Seq || notes[memshare.CompanyProject]["regras"] != "versão A" {
		t.Fatal("link atualizado sem a publicação")
	}
	if v := setRelay(t, ws, MemRelay{}); v.Own || v.URL != r.f.h.cfg.MemRelay.URL {
		t.Fatal("não voltou às salas")
	}
	r.restart()
	r.tick(0)
	if _, notes := published(t, out.Link, syncPW); notes[memshare.CompanyProject]["regras"] != "versão A" {
		t.Fatal("não voltou a publicar no relay das salas")
	}
}

func TestMemoryRelayRetryRegistration(t *testing.T) {
	r := newSyncRig(t)
	for _, name := range []string{"A", "B"} {
		r.create(map[string]any{"name": name, "company": true})
	}
	r.tick(0)
	var regs atomic.Int32
	next := memRelayTLS(t, true, func(real http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == "POST" && req.URL.Path == "/v1/mem" && regs.Add(1) == 2 {
				memshare.WriteError(w, memshare.CodeBusy)
				return
			}
			real.ServeHTTP(w, req)
		})
	})
	if err := changeRelay(t, r.lc, next); err == nil || regs.Load() != 2 {
		t.Fatal("não recusou o segundo registo")
	}
	if readRelay(t, r.lc).Own {
		t.Fatal("mudou antes da confirmação de todos")
	}
	cs, err := r.f.mem.AllConnectors()
	if err != nil || len(cs) != 2 {
		t.Fatal("perdeu conectores")
	}
	for _, c := range cs {
		if c.State != memory.ConnPublished || !r.f.h.sameRelay(c) {
			t.Fatal("mudança parcial")
		}
	}
	r.restart()
	setRelay(t, dialHub(t, r.f.h, memInstA), next)
	r.tick(0)
	cs, err = r.f.mem.AllConnectors()
	if err != nil || len(cs) != 2 || regs.Load() != 4 {
		t.Fatal("não retomou os dois registos")
	}
	for _, c := range cs {
		if c.State != memory.ConnPublished || !relay.SameRelay(c.Relay, c.Pin, next.URL, next.Pin) {
			t.Fatal("não voltou a publicar")
		}
	}
}

func TestMemoryRelayRestartDuringMove(t *testing.T) {
	r := newSyncRig(t)
	for _, name := range []string{"A", "B"} {
		r.create(map[string]any{"name": name, "company": true})
	}
	r.tick(0)
	h := r.f.h
	next := memRelayTLS(t, true, nil)
	client, err := relay.MemClientFor(next.URL, next.Pin, next.Token)
	if err != nil {
		t.Fatal(err)
	}
	cs, _, err := h.sharedConnectorsLocked()
	if err != nil {
		t.Fatal(err)
	}
	cfg := memoryRelays{Own: next}
	caps, err := client.Caps(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = h.prepareRelayMove(t.Context(), &cfg, next, client, cs, caps); err != nil {
		t.Fatal(err)
	}
	if err = h.saveMemoryRelay(cfg); err != nil {
		t.Fatal(err)
	}
	if err := call(t, r.lc, "memory.conn.list", nil, nil, nil); err == nil || !strings.Contains(err.Error(), "por concluir") {
		t.Fatalf("RPC durante a mudança: %v", err)
	}
	m := cfg.Move
	// O processo cai entre as duas gravações de connectors.json.
	it := m.Items[0]
	if _, err := r.f.mem.MoveConnector(it.Instance, it.ID, m.URL, m.Pin, it.Seq); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.tick(0)
	for _, old := range cs {
		c := r.conn(old.ID)
		if c.State != memory.ConnPublished || c.Relay != m.URL || c.WriteToken != old.WriteToken || c.Seq <= old.Seq {
			t.Fatal("não retomou a publicação")
		}
	}
	r.restart()
	if r.f.h.memRelays.Move != nil {
		t.Fatal("mudança ainda pendente")
	}
}

func TestMemoryRelayCleanupFailure(t *testing.T) {
	r := newSyncRig(t)
	var buf bytes.Buffer
	r.f.h.cfg.Log = log.New(&buf, "", 0)
	out := r.create(map[string]any{"name": "A", "company": true})
	r.tick(0)
	r.mode.Store(rigDropCommit)
	next := memRelayTLS(t, true, nil)
	setRelay(t, r.lc, next)
	r.tick(0)
	if r.commits.Load() != 1 || !strings.Contains(buf.String(), "relay antigo") || strings.Contains(buf.String(), memRelayToken) {
		t.Fatal("falta a tentativa de limpeza ou o aviso sem segredos")
	}
	r.tick(0)
	if c := r.conn(out.Connector.ID); c.State != memory.ConnPublished || !relay.SameRelay(c.Relay, c.Pin, next.URL, next.Pin) {
		t.Fatal("a falha no antigo impediu a mudança")
	}
}

func TestMemoryRelayDuringPublication(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "A", "company": true})
	next := memRelayTLS(t, true, nil)
	arrived, gate, tickDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r.onUpload = func() {
		close(arrived)
		<-gate
	}
	go func() {
		r.tick(0)
		close(tickDone)
	}()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		close(gate)
		t.Fatal("a publicação não chegou ao relay")
	}
	done := make(chan error, 1)
	go func() { done <- changeRelay(t, r.lc, next) }()
	// A visita detém a leitura. Espera até o pedido de escrita estar na fila.
	deadline := time.Now().Add(4 * time.Second)
	for r.f.h.relayMu.TryRLock() {
		r.f.h.relayMu.RUnlock()
		if time.Now().After(deadline) {
			close(gate)
			t.Fatal("a mudança não esperou pela visita")
		}
		time.Sleep(time.Millisecond)
	}
	close(gate)
	select {
	case <-tickDone:
	case <-time.After(5 * time.Second):
		t.Fatal("a publicação não terminou")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.tick(0)
	c := r.conn(out.Connector.ID)
	if c.State != memory.ConnPublished || c.Pending != nil || !relay.SameRelay(c.Relay, c.Pin, next.URL, next.Pin) {
		t.Fatal("visita antiga sobrepôs-se à nova")
	}
	l, _ := memshare.ParseLink(out.Link)
	l.Relay, l.Pin = c.Relay, c.Pin
	published(t, l.String(), out.Password)
}

// O httptest usa sempre o mesmo certificado. Aqui tanto o pin como o
// token do destino são diferentes dos do relay das salas.
func TestMemoryRelayDifferentCredentials(t *testing.T) {
	r := newSyncRig(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	store, err := relay.OpenMem(relay.MemConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	token := "outro-token-para-o-relay-das-memorias"
	ts := httptest.NewUnstartedServer(relay.NewHub(relay.HubConfig{Token: token, Mem: store}))
	ts.Config = relay.HTTPServer(ts.Config.Handler)
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}}}
	ts.StartTLS()
	defer ts.Close()
	sum := sha256.Sum256(der)
	next := MemRelay{URL: ts.URL, Pin: hex.EncodeToString(sum[:]), Token: token}
	a := r.create(map[string]any{"name": "A", "company": true})
	b := r.create(map[string]any{"name": "B", "company": true})
	r.tick(0)
	r.revoking(b.Connector.ID)
	before := r.conn(a.Connector.ID)
	setRelay(t, r.lc, next)
	r.restart()
	r.tick(0)
	c := r.conn(before.ID)
	if c.Pin != next.Pin || c.Relay != ts.URL || c.State != memory.ConnPublished {
		t.Fatal("não publicou com o novo pin e token")
	}
	if r.conn(b.Connector.ID).State != memory.ConnRevoked || len(r.f.h.memRelays.Revoking) > 0 {
		t.Fatal("a revogação no antigo não ficou concluída")
	}
	old, err := r.f.h.memClient(before.Relay, before.Pin)
	if err != nil {
		t.Fatal(err)
	}
	write, _ := hex.DecodeString(before.WriteToken)
	if st, err := old.State(context.Background(), before.ID, write); err != nil || st.Seq <= before.Seq || len(st.Blobs) != 0 {
		t.Fatal("o relay das salas não foi limpo com o token antigo")
	}
	if err := changeRelay(t, dialHub(t, r.f.h, memInstA), MemRelay{}); err != nil {
		t.Fatal(err)
	}
	r.tick(0)
	client, err := relay.MemClientFor(next.URL, next.Pin, token)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := client.State(context.Background(), before.ID, write); err != nil || st.Seq <= c.Seq || len(st.Blobs) != 0 {
		t.Fatal("o relay próprio não foi limpo com o token antigo")
	}
}

func TestMemoryRelayRecovery(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode int32
	}{
		{"indisponível", rigDown}, {"pedido perdido", rigDropCommit}, {"resposta perdida", rigLoseCommit}, {"confirmada", rigUp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSyncRig(t)
			r.note(memory.Company(), "regras", "versão A")
			out := r.create(map[string]any{"name": "A", "company": true})
			r.tick(0)
			old := r.conn(out.Connector.ID)
			next := memRelayTLS(t, true, nil)
			r.mode.Store(tc.mode)
			if v := setRelay(t, r.lc, next); v.Pending != 1 {
				t.Fatal("limpeza não registada")
			}
			r.restart() // registo confirmado, mas ainda sem publicação
			h := r.f.h
			h.retryRelayCleanup(t.Context())
			if r.commits.Load() != 1 {
				t.Fatal("limpeza antes da publicação")
			}
			h.connTick(t.Context())
			c := r.conn(old.ID)
			if c.State != memory.ConnPublished {
				t.Fatal("destino sem publicação")
			}
			l, _ := memshare.ParseLink(out.Link)
			l.Relay, l.Pin = c.Relay, c.Pin
			if _, notes := published(t, l.String(), out.Password); notes[memshare.CompanyProject]["regras"] != "versão A" {
				t.Fatal("faltam dados no destino")
			}
			r.restart() // publicação confirmada, mas ainda sem limpeza
			h = r.f.h
			p := h.memRelays.Cleanup[0]
			if tc.mode == rigUp {
				// O processo não chega a retirar a confirmação do diário.
				if ok, err := h.tryRelayCleanup(t.Context(), p); !ok || err != nil {
					t.Fatalf("limpeza: %v", err)
				}
			} else {
				h.retryRelayCleanup(t.Context())
				if len(h.memRelays.Cleanup) != 1 || h.memRelays.Cleanup[0].Fails != 1 {
					t.Fatal("perdeu a limpeza")
				}
			}
			r.mode.Store(rigUp)
			m, _ := published(t, out.Link, out.Password)
			if empty := len(m.Projects) == 0; empty != (tc.mode == rigLoseCommit || tc.mode == rigUp) {
				t.Fatal("estado inesperado antes de repetir")
			}
			r.restart()
			if tc.mode != rigUp {
				r.tick(0)
				if r.commits.Load() != 0 || len(r.f.h.memRelays.Cleanup) != 1 {
					t.Fatal("não respeitou a espera após reinício")
				}
			}
			r.tick(time.Minute)
			r.restart()
			if readRelay(t, dialHub(t, r.f.h, memInstA)).Pending != 0 {
				t.Fatal("não confirmou a limpeza")
			}
			if m, _ := published(t, out.Link, out.Password); len(m.Projects) != 0 || m.Seq != p.Seq || m.Name != "Partilha removida" {
				t.Fatal("o relay antigo não ficou vazio")
			}
		})
	}
}

func TestMemoryRelayDestinationBarrier(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "ainda no antigo")
	out := r.create(map[string]any{"name": "A", "company": true})
	r.tick(0)
	arrived, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	next := memRelayTLS(t, true, func(real http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if strings.HasSuffix(req.URL.Path, "/commit") && first.CompareAndSwap(false, true) {
				close(arrived)
				<-release
				memshare.WriteError(w, memshare.CodeBusy)
				return
			}
			real.ServeHTTP(w, req)
		})
	})
	setRelay(t, r.lc, next)
	done := make(chan struct{})
	go func() { r.f.h.connTick(t.Context()); close(done) }()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("sem commit no destino")
	}
	r.f.h.retryRelayCleanup(t.Context())
	close(release)
	<-done
	r.f.h.retryRelayCleanup(t.Context())
	if m, _ := published(t, out.Link, out.Password); len(m.Projects) == 0 {
		t.Fatal("limpou sem confirmação do destino")
	}
	r.restart()
	r.tick(0)
	if m, _ := published(t, out.Link, out.Password); len(m.Projects) != 0 {
		t.Fatal("não limpou após publicar")
	}
}

func TestMemoryRelayQuota(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "A", "company": true})
	r.tick(0)
	store, err := relay.OpenMem(relay.MemConfig{Dir: t.TempDir(), MaxConnBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	next := memRelayTLS(t, false, func(http.Handler) http.Handler {
		return relay.NewHub(relay.HubConfig{Token: memRelayToken, Mem: store}).MemHandler()
	})
	if err := changeRelay(t, r.lc, next); err == nil || !strings.Contains(err.Error(), "quota") {
		t.Fatalf("quota não recusada: %v", err)
	}
	if v := readRelay(t, r.lc); v.Own || v.Pending != 0 {
		t.Fatal("alterou o relay")
	}
	if m, _ := published(t, out.Link, out.Password); len(m.Projects) == 0 {
		t.Fatal("perdeu a publicação")
	}
}

func TestMemoryRelayRevision(t *testing.T) {
	r := newSyncRig(t)
	a := r.create(map[string]any{"name": "A", "company": true})
	next := memRelayTLS(t, true, nil)
	req := map[string]any{"url": next.URL, "token": next.Token, "pin": next.Pin, "preview": true}
	var pv struct {
		Moving   int
		Revision string
	}
	if err := call(t, r.lc, "memory.relay.set", req, &pv, nil); err != nil || pv.Moving != 1 || pv.Revision == "" {
		t.Fatal("pré-visualização", err)
	}
	for _, op := range []string{"revoke", "delete"} {
		if err := call(t, r.lc, "memory.conn."+op, connReq{ID: a.Connector.ID}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	r.create(map[string]any{"name": "B", "company": true})
	if all, err := r.f.mem.AllConnectors(); err != nil || len(all) != 1 || all[0].ID == a.Connector.ID {
		t.Fatal("a substituição não manteve um único registo", err)
	}
	req["preview"], req["revision"] = false, pv.Revision
	if err := call(t, r.lc, "memory.relay.set", req, nil, nil); err == nil || upgradesOf(next.URL) != 0 || readRelay(t, r.lc).Connectors != 1 {
		t.Fatal("trocou um conector com a mesma contagem")
	}
}

func TestMemoryRelayRepair(t *testing.T) {
	r := newSyncRig(t)
	own := memRelayTLS(t, true, nil)
	setRelay(t, r.lc, own)
	out := r.create(map[string]any{"name": "A", "company": true})
	path := r.f.h.relayPath()
	bad := []byte("{incompleto")
	if err := os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.tick(0)
	lc := dialHub(t, r.f.h, memInstA)
	if v := readRelay(t, lc); !v.Unreadable || v.URL != "" || v.HasToken || r.conn(out.Connector.ID).State == memory.ConnPublished || r.total.Load() != 0 {
		t.Fatal("assumiu configuração após erro")
	}
	// Sem configuração legível não há token para herdar.
	if err := changeRelay(t, lc, MemRelay{URL: own.URL, Pin: own.Pin}); err == nil || !strings.Contains(err.Error(), "indica o token") {
		t.Fatal("reparou sem token")
	}
	if v := setRelay(t, lc, own); v.Unreadable || !v.Own {
		t.Fatal("reparação falhou")
	}
	entries, err := os.ReadDir(r.f.h.cfg.Store.dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".bak") {
			raw, err := os.ReadFile(filepath.Join(r.f.h.cfg.Store.dir, e.Name()))
			found = err == nil && bytes.Equal(raw, bad)
		}
	}
	if !found {
		t.Fatal("falta cópia do ficheiro ilegível")
	}
	r.restart()
	r.tick(0)
	published(t, out.Link, out.Password)
}

func TestMemoryRelayNewerGeneration(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "A", "company": true})
	r.tick(0)
	c := r.conn(out.Connector.ID)
	// O estado local ficou atrás do relay antigo. A geração mais nova
	// não pode ser substituída ao repetir a limpeza.
	h := r.f.h
	client, err := h.memClient(c.Relay, c.Pin)
	if err != nil {
		t.Fatal(err)
	}
	c.Seq += 10
	pkgs, _, err := h.connBuild(c, connPkgs{})
	if err != nil {
		t.Fatal(err)
	}
	blobs, _, manifest, err := h.sealPublication(c, &connVisitState{}, pkgs)
	if err != nil {
		t.Fatal(err)
	}
	write, _ := hex.DecodeString(c.WriteToken)
	if _, err := client.Commit(t.Context(), c.ID, write, c.Seq+1, manifest, []string{blobs[0].Blob}); err != nil {
		t.Fatal(err)
	}
	setRelay(t, r.lc, memRelayTLS(t, true, nil))
	r.tick(0)
	r.restart()
	r.tick(time.Minute)
	if len(r.f.h.memRelays.Cleanup) != 1 || r.f.h.memRelays.Cleanup[0].Fails != 2 {
		t.Fatal("esqueceu o conflito")
	}
	if m, _ := published(t, out.Link, out.Password); m.Seq != c.Seq+1 || len(m.Projects) == 0 {
		t.Fatal("substituiu a publicação posterior")
	}
	r.tick(time.Minute)
	if r.commits.Load() != 0 {
		t.Fatal("não aumentou a espera")
	}
}

func TestMemoryRelayCleanupAfterDelete(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "A", "company": true})
	r.tick(0)
	setRelay(t, r.lc, memRelayTLS(t, true, nil))
	r.f.h.connTick(t.Context())
	for _, op := range []string{"revoke", "delete"} {
		if err := call(t, r.lc, "memory.conn."+op, connReq{ID: out.Connector.ID}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	r.restart()
	r.tick(0)
	if m, _ := published(t, out.Link, out.Password); len(m.Projects) != 0 || len(r.f.h.memRelays.Cleanup) != 0 {
		t.Fatal("limpeza dependente do registo local")
	}
}

func TestMemoryRelayRevokeBeforePublish(t *testing.T) {
	for _, op := range []string{"manter", "apagar"} {
		t.Run(op, func(t *testing.T) {
			r := newSyncRig(t)
			out := r.create(map[string]any{"name": "A", "company": true})
			r.tick(0)
			id := out.Connector.ID
			reserved := r.conn(id).Seq + 1
			setRelay(t, r.lc, memRelayTLS(t, true, nil))
			r.revoking(id)
			r.f.h.retryRelayCleanup(t.Context())
			if m, _ := published(t, out.Link, out.Password); len(m.Projects) == 0 {
				t.Fatal("limpou com revogação por confirmar")
			}
			if err := call(t, r.lc, "memory.conn.revoke", connReq{ID: id}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if c := r.conn(id); c.State != memory.ConnRevoked || !c.Published.IsZero() || c.Seq != reserved {
				t.Fatal("esperava revogação antes de publicar")
			}
			if op == "apagar" {
				if err := call(t, r.lc, "memory.conn.delete", connReq{ID: id}, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			r.restart()
			h := r.f.h
			if len(h.memRelays.Cleanup) != 1 || op == "apagar" && !h.memRelays.Cleanup[0].Confirmed {
				t.Fatal("não gravou autorização")
			}
			h.StartConnectors(t.Context())
			deadline := time.Now().Add(4 * time.Second)
			for {
				h.relayMu.RLock()
				done := len(h.memRelays.Cleanup) == 0
				h.relayMu.RUnlock()
				if done {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("ciclo não confirmou a limpeza")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if m, _ := published(t, out.Link, out.Password); len(m.Projects) != 0 || m.Seq != reserved {
				t.Fatal("publicação antiga não foi esvaziada na geração reservada")
			}
		})
	}
}

func TestMemoryRelayReturnPending(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "A", "company": true})
	r.tick(0)
	setRelay(t, r.lc, memRelayTLS(t, true, nil))
	r.mode.Store(rigDropCommit)
	r.tick(0)
	p := r.f.h.memRelays.Cleanup[0]
	if p.Fails == 0 || !p.Next.After(r.clock) {
		t.Fatal("sem repetição agendada")
	}
	r.restart()
	lc := dialHub(t, r.f.h, memInstA)
	var pv struct{ Revision string }
	if err := call(t, lc, "memory.relay.set", map[string]any{"preview": true}, &pv, nil); err != nil {
		t.Fatal(err)
	}
	r.tick(time.Minute)
	if q := r.f.h.memRelays.Cleanup[0]; q.Fails <= p.Fails || !q.Next.After(p.Next) {
		t.Fatal("não repetiu a limpeza")
	}
	r.mode.Store(rigUp)
	setRelay(t, lc, map[string]any{"revision": pv.Revision})
	r.restart()
	r.clock = r.clock.Add(time.Hour)
	r.f.h.retryRelayCleanup(t.Context())
	if m, _ := published(t, out.Link, out.Password); len(m.Projects) == 0 || m.Seq >= p.Seq {
		t.Fatal("esvaziou o relay retomado")
	}
	r.tick(0)
	if m, _ := published(t, out.Link, out.Password); len(m.Projects) == 0 || m.Seq <= p.Seq || len(r.f.h.memRelays.Cleanup) != 0 {
		t.Fatal("não retomou a publicação")
	}
}

func TestMemoryRelayOldRevoked(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "A", "company": true})
	r.tick(0)
	c := r.conn(out.Connector.ID)
	client, err := r.f.h.memClient(c.Relay, c.Pin)
	if err != nil {
		t.Fatal(err)
	}
	setRelay(t, r.lc, memRelayTLS(t, true, nil))
	write, _ := hex.DecodeString(c.WriteToken)
	if err := client.Revoke(t.Context(), c.ID, write); err != nil {
		t.Fatal(err)
	}
	r.tick(0)
	r.restart()
	if len(r.f.h.memRelays.Cleanup) != 0 {
		t.Fatal("repete a limpeza de um conector já revogado na origem")
	}
}
