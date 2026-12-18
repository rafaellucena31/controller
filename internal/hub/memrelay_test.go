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

func setRelay(t *testing.T, lc *link.Conn, req any) relayView {
	t.Helper()
	var raw json.RawMessage
	if err := call(t, lc, "memory.relay.set", req, &raw, nil); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(memRelayToken)) {
		t.Fatal("o token saiu na resposta à alteração")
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
		{MemRelay{URL: bad.URL, Pin: bad.Pin}, "token"},
		{MemRelay{URL: cur.URL + "/caminho", Pin: cur.Pin}, "endereço"},
		{MemRelay{URL: cur.URL, Pin: "errado"}, "pin"},
		{*memRelayTLS(t, false, nil), "memória externa"},
	} {
		err := call(t, r.lc, "memory.relay.set", tc.req, nil, nil)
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
	var pv struct{ Moving int }
	if err := call(t, r.lc, "memory.relay.set", req, &pv, nil); err != nil || pv.Moving != 2 || upgradesOf(next.URL) != 0 {
		t.Fatalf("pré-visualização: %d %v", pv.Moving, err)
	}
	req["preview"], req["expected"] = false, 1
	if err := call(t, r.lc, "memory.relay.set", req, nil, nil); err == nil || upgradesOf(next.URL) != 0 {
		t.Fatal("aceitou uma confirmação desatualizada")
	}
	req["expected"] = 2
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
	if err := call(t, r.lc, "memory.relay.set", next, nil, nil); err == nil || regs.Load() != 2 {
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
	m, err := prepareRelayMove(context.Background(), h.cfg.MemRelay, next, client, cs)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.saveMemoryRelay(memoryRelays{Own: next, Move: m}); err != nil {
		t.Fatal(err)
	}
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
	if r.commits.Load() != 2 || !strings.Contains(buf.String(), "relay antigo") || strings.Contains(buf.String(), memRelayToken) {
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
	go func() { done <- call(t, r.lc, "memory.relay.set", next, nil, nil) }()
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
	if err := call(t, dialHub(t, r.f.h, memInstA), "memory.relay.set", MemRelay{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	client, err := relay.MemClientFor(next.URL, next.Pin, token)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := client.State(context.Background(), before.ID, write); err != nil || st.Seq <= c.Seq || len(st.Blobs) != 0 {
		t.Fatal("o relay próprio não foi limpo com o token antigo")
	}
}
