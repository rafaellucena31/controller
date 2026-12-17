package hub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/memory"
	"github.com/rafaellucena31/controller/internal/memshare"
	"github.com/rafaellucena31/controller/internal/relay"
)

// woken diz se o ciclo foi acordado (e consome o sinal).
func (r *syncRig) woken() bool {
	select {
	case <-r.f.h.conns.wake:
		return true
	default:
		return false
	}
}

// revokedOnRelay diz se quem consome já recebe revoked.
func revokedOnRelay(t *testing.T, link string) bool {
	t.Helper()
	l, err := memshare.ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	client, _ := relay.MemClientFor(l.Relay, l.Pin, memRelayToken)
	keys := memshare.DeriveKeys(syncPW, l.Secret)
	_, _, _, err = client.Manifest(context.Background(), l.ID, keys.Read[:], "")
	var pe *memshare.Error
	return errors.As(err, &pe) && pe.Code == memshare.CodeRevoked
}

func TestConnSyncNow(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "R")
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.tick(0)

	// Parado (o relay recusou o token de escrita): o ciclo não insiste.
	if _, err := r.f.mem.UpdateConnector(memInstA, out.Connector.ID, func(x *memory.Connector) error { x.Halt = "bad_token"; return nil }); err != nil {
		t.Fatal(err)
	}
	r.note(memory.Company(), "regras", "S")
	r.tick(5 * time.Minute)
	r.expect("parado", [4]int32{})

	// «Sincronizar agora»: tira a paragem, acorda o ciclo e a volta seguinte
	// trata-o sem esperar pelos 5 minutos.
	r.woken()
	var v connView
	if err := call(t, r.lc, "memory.conn.sync", map[string]string{"id": out.Connector.ID}, &v, nil); err != nil {
		t.Fatal(err)
	}
	if v.Halted || !r.woken() {
		t.Fatalf("sync: parado %v", v.Halted)
	}
	r.tick(0)
	r.expect("agora", [4]int32{0, 1, 1, 0})
	if _, notes := published(t, out.Link, syncPW); notes[memshare.CompanyProject]["regras"] != "S" {
		t.Fatalf("publicado: %v", notes)
	}

	// A WS não sincroniza nem revoga conectores da ALS.
	ws := dialHub(t, r.f.h, memInstB)
	for _, m := range []string{"memory.conn.sync", "memory.conn.revoke", "memory.conn.held"} {
		if err := call(t, ws, m, map[string]string{"id": out.Connector.ID}, nil, nil); err == nil {
			t.Fatalf("%s de outra instância aceite", m)
		}
	}
}

func TestConnRevoke(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "R")
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.tick(0)

	if err := call(t, r.lc, "memory.conn.delete", map[string]string{"id": out.Connector.ID}, nil, nil); err == nil {
		t.Fatal("apagou um conector vivo")
	}
	var res struct {
		Connector connView
		Revoked   bool
	}
	if err := call(t, r.lc, "memory.conn.revoke", map[string]string{"id": out.Connector.ID}, &res, nil); err != nil {
		t.Fatal(err)
	}
	if !res.Revoked || res.Connector.State != memory.ConnRevoked || !revokedOnRelay(t, out.Link) {
		t.Fatalf("revogar: %v %s", res.Revoked, res.Connector.State)
	}
	r.note(memory.Company(), "regras", "S")
	for range 3 {
		r.tick(5 * time.Minute)
		if r.total.Load() != 0 {
			t.Fatal("o ciclo mexeu num revogado")
		}
	}
	for _, m := range []string{"memory.conn.sync", "memory.conn.allow"} {
		if err := call(t, r.lc, m, map[string]any{"id": out.Connector.ID, "project": "empresa", "name": "regras", "version": strings.Repeat("0", 16), "allow": true}, nil, nil); err == nil {
			t.Fatalf("%s num revogado aceite", m)
		}
	}
	// Revogar de novo não faz mal; apagar só agora.
	if err := call(t, r.lc, "memory.conn.revoke", map[string]string{"id": out.Connector.ID}, &res, nil); err != nil || !res.Revoked {
		t.Fatalf("revogar de novo: %v", err)
	}
	if err := call(t, r.lc, "memory.conn.delete", map[string]string{"id": out.Connector.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if cs, _ := r.f.mem.Connectors(memInstA); len(cs) != 0 {
		t.Fatal("o revogado não saiu")
	}
}

// Com o relay em baixo, fica «a revogar»: nada mais se publica, nunca se
// regista de novo, e o ciclo insiste até o relay confirmar.
func TestConnRevokeDown(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "R")
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.tick(0)
	r.mode.Store(rigDown)
	var res struct {
		Connector connView
		Revoked   bool
	}
	if err := call(t, r.lc, "memory.conn.revoke", map[string]string{"id": out.Connector.ID}, &res, nil); err != nil {
		t.Fatal(err)
	}
	if res.Revoked || res.Connector.State != memory.ConnRevoking || !strings.Contains(res.Connector.Error, "por confirmar") {
		t.Fatalf("revogar sem rede: %v %s %q", res.Revoked, res.Connector.State, res.Connector.Error)
	}
	r.note(memory.Company(), "regras", "S")
	for range 4 {
		r.tick(5 * time.Minute)
		if r.registers.Load()+r.uploads.Load()+r.commits.Load() != 0 {
			t.Fatal("publicou ou registou um conector a revogar")
		}
	}
	r.mode.Store(rigUp)
	r.tick(time.Hour)
	if c := r.conn(out.Connector.ID); c.State != memory.ConnRevoked || c.Error != "" {
		t.Fatalf("depois de voltar: %s %q", c.State, c.Error)
	}
	if !revokedOnRelay(t, out.Link) {
		t.Fatal("o relay não revogou")
	}
}

// O relay perdeu o conector enquanto estava «a revogar»: a revogação fecha
// sem registar de novo.
func TestConnRevokeLost(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.tick(0)
	r.swapRelay()
	var res struct{ Revoked bool }
	if err := call(t, r.lc, "memory.conn.revoke", map[string]string{"id": out.Connector.ID}, &res, nil); err != nil || !res.Revoked {
		t.Fatalf("revogar um perdido: %v %v", res.Revoked, err)
	}
	if r.registers.Load() != 0 {
		t.Fatal("registou de novo para revogar")
	}
}

// Revogar com uma visita em curso: grava «a revogar» e responde; a visita
// não publica por cima, e a volta seguinte (acordada já) revoga.
func TestConnRevokeBusy(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.tick(0)
	release, ok := r.f.h.conns.hold(memInstA, out.Connector.ID)
	if !ok {
		t.Fatal("não reservou")
	}
	var res struct {
		Connector connView
		Revoked   bool
	}
	if err := call(t, r.lc, "memory.conn.revoke", map[string]string{"id": out.Connector.ID}, &res, nil); err != nil {
		t.Fatal(err)
	}
	if res.Revoked || res.Connector.State != memory.ConnRevoking {
		t.Fatalf("revogar ocupado: %v %s", res.Revoked, res.Connector.State)
	}
	// A visita em curso tenta reservar uma publicação: recusado.
	c := r.conn(out.Connector.ID)
	if _, err := r.f.h.connUpdate(c, func(x *memory.Connector) { x.State = memory.ConnPublished }); err == nil {
		t.Fatal("a revogação foi desfeita")
	}
	release()
	if !r.woken() {
		t.Fatal("o ciclo não foi acordado")
	}
	r.tick(0)
	if c := r.conn(out.Connector.ID); c.State != memory.ConnRevoked {
		t.Fatalf("depois da volta: %s", c.State)
	}
}

func TestConnAllow(t *testing.T) {
	r := newSyncRig(t)
	gel := memory.ProjectScope(r.f.gel.ID)
	r.note(gel, "docs", "C:\\docs")
	r.note(gel, "hash", "commit 0123456789abcdef0123456789abcdef01234567 token: abcdefgh12345") // falso positivo
	out := r.create(map[string]any{"name": "ALS", "projects": []string{r.f.gel.ID}, "password": syncPW})
	r.tick(0)
	if _, notes := published(t, out.Link, syncPW); len(notes[r.f.gel.ID]) != 1 {
		t.Fatalf("antes: %v", notes)
	}

	var held []connHeldNote
	if err := call(t, r.lc, "memory.conn.held", map[string]string{"id": out.Connector.ID}, &held, nil); err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || held[0].Name != "hash" || held[0].Allowed || held[0].ProjectName != "GelCore" || held[0].Version == "" {
		t.Fatalf("retidas: %+v", held)
	}
	ask := func(version string, allow bool) error {
		return call(t, r.lc, "memory.conn.allow", map[string]any{"id": out.Connector.ID, "project": r.f.gel.ID, "name": "hash", "version": version, "allow": allow}, nil, nil)
	}
	if err := ask(strings.Repeat("0", 16), true); err == nil {
		t.Fatal("versão antiga aceite")
	}
	if err := call(t, r.lc, "memory.conn.allow", map[string]any{"id": out.Connector.ID, "project": r.f.gel.ID, "name": "docs", "version": strings.Repeat("0", 16), "allow": true}, nil, nil); err == nil {
		t.Fatal("aceitou uma nota que não está retida")
	}
	r.woken()
	if err := ask(held[0].Version, true); err != nil {
		t.Fatal(err)
	}
	if !r.woken() {
		t.Fatal("o ciclo não foi acordado")
	}
	r.tick(0)
	r.expect("enviar mesmo assim", [4]int32{0, 1, 1, 0})
	if _, notes := published(t, out.Link, syncPW); len(notes[r.f.gel.ID]) != 2 {
		t.Fatalf("com a retida: %v", notes)
	}

	// A nota muda (continua a parecer um segredo): volta a ficar retida.
	r.note(gel, "hash", "commit fedcba9876543210fedcba9876543210fedcba98 token: zyxwvuts98765")
	r.tick(5 * time.Minute)
	r.expect("mudou", [4]int32{0, 1, 1, 0})
	if _, notes := published(t, out.Link, syncPW); len(notes[r.f.gel.ID]) != 1 {
		t.Fatalf("depois de mudar: %v", notes)
	}
	if c := r.conn(out.Connector.ID); len(c.Allow) != 0 {
		t.Fatalf("a autorização da versão antiga ficou: %+v", c.Allow)
	}
	if err := call(t, r.lc, "memory.conn.held", map[string]string{"id": out.Connector.ID}, &held, nil); err != nil || len(held) != 1 || held[0].Allowed {
		t.Fatalf("retidas depois de mudar: %+v %v", held, err)
	}
	// Desfazer: a entrada sai (e as de versões antigas também).
	if err := ask(held[0].Version, true); err != nil {
		t.Fatal(err)
	}
	if err := ask("", false); err != nil {
		t.Fatal(err)
	}
	if c := r.conn(out.Connector.ID); len(c.Allow) != 0 {
		t.Fatalf("ficaram %d", len(c.Allow))
	}
}

// Apagar um projeto acorda os conectores: sai da partilha na volta
// seguinte, sem esperar pelos 5 minutos.
func TestConnProjectDeleted(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.ProjectScope(r.f.quote.ID), "x", "y")
	out := r.create(map[string]any{"name": "ALS", "all": true, "password": syncPW})
	r.tick(0)
	r.woken()
	if err := call(t, r.lc, "project.delete", map[string]string{"project": r.f.quote.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !r.woken() {
		t.Fatal("o ciclo não foi acordado")
	}
	r.tick(0)
	r.expect("projeto apagado", [4]int32{0, 0, 1, 0})
	if m, _ := published(t, out.Link, syncPW); len(m.Projects) != 2 {
		t.Fatalf("projetos: %+v", m.Projects)
	}
}

// revoking grava «a revogar» à mão (como um revogar que chega a meio).
func (r *syncRig) revoking(id string) {
	if _, err := r.f.mem.UpdateConnector(memInstA, id, func(x *memory.Connector) error {
		x.State = memory.ConnRevoking
		return nil
	}); err != nil {
		r.t.Error(err)
	}
}

// barrier segura o primeiro pedido do tipo kind: a volta corre noutra
// goroutine; devolve quando o pedido chegou. open deixa-o seguir e espera
// pelo fim da volta; interrupted diz se a volta acabou sem o pedido seguir
// (a visita foi interrompida).
func (r *syncRig) barrier(kind string, d time.Duration) (open func(), interrupted func() bool) {
	arrived, gate, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.onReq = func(k string) {
		if k == kind {
			once.Do(func() {
				close(arrived)
				<-gate
			})
		}
	}
	go func() {
		r.tick(d)
		close(done)
	}()
	select {
	case <-arrived:
	case <-done:
		r.t.Fatalf("a volta acabou sem pedir %s", kind)
	case <-time.After(5 * time.Second):
		r.t.Fatalf("o pedido %s não chegou", kind)
	}
	return func() {
			close(gate)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				r.t.Fatal("a volta não acabou")
			}
			r.onReq = nil
		}, func() bool {
			select {
			case <-done:
				return true
			case <-time.After(3 * time.Second):
				return false
			}
		}
}

// Revogar a meio de um envio (pela app): a visita é interrompida, não faz o
// commit, e a volta seguinte revoga.
func TestConnRevokeMidSend(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "R")
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.tick(0)
	r.note(memory.Company(), "regras", "S")
	open, interrupted := r.barrier("upload", 5*time.Minute)
	var res struct {
		Connector connView
		Revoked   bool
	}
	if err := call(t, r.lc, "memory.conn.revoke", map[string]string{"id": out.Connector.ID}, &res, nil); err != nil {
		t.Fatal(err)
	}
	if res.Revoked || res.Connector.State != memory.ConnRevoking {
		t.Fatalf("revogar a meio: %v %s", res.Revoked, res.Connector.State)
	}
	if !interrupted() {
		t.Error("a visita não foi interrompida (esperou pelo relay)")
	}
	open()
	if r.commits.Load() != 0 || r.registers.Load() != 0 {
		t.Fatalf("a visita continuou: %v", r.counts())
	}
	if c := r.conn(out.Connector.ID); c.State != memory.ConnRevoking || c.Error != "" {
		t.Fatalf("depois da visita: %s %q", c.State, c.Error)
	}
	r.tick(0)
	if c := r.conn(out.Connector.ID); c.State != memory.ConnRevoked || !revokedOnRelay(t, out.Link) {
		t.Fatalf("depois da volta: %s", c.State)
	}
}

// «A revogar» gravado depois do último envio (sem interromper): a visita
// relê o conector antes do commit e não o faz.
func TestConnRevokeBeforeCommit(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "R")
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.tick(0)
	r.note(memory.Company(), "regras", "S")
	r.onReq = func(k string) {
		if k == "upload" {
			r.revoking(out.Connector.ID)
		}
	}
	r.tick(5 * time.Minute)
	r.onReq = nil
	if r.uploads.Load() != 1 || r.commits.Load() != 0 {
		t.Fatalf("pedidos: %v", r.counts())
	}
	r.tick(0)
	if c := r.conn(out.Connector.ID); c.State != memory.ConnRevoked {
		t.Fatalf("depois: %s", c.State)
	}
}

// O relay perdeu o conector e a resposta unknown_connector chega depois de
// gravado «a revogar»: não regista de novo, e a revogação fica concluída.
func TestConnRevokeLateUnknown(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "R")
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.tick(0)
	r.swapRelay()
	r.note(memory.Company(), "regras", "S")
	r.onReq = func(k string) {
		if k == "upload" {
			r.revoking(out.Connector.ID)
		}
	}
	r.tick(5 * time.Minute)
	r.onReq = nil
	if r.registers.Load() != 0 {
		t.Fatal("registou de novo um conector a revogar")
	}
	if c := r.conn(out.Connector.ID); c.State != memory.ConnRevoked {
		t.Fatalf("depois: %s", c.State)
	}
}

// Uma paragem do relay (bad_token) que chega depois de «a revogar» não a
// prende; e revogar um conector parado tenta mesmo assim.
func TestConnRevokeHalted(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "R")
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	id := out.Connector.ID
	r.tick(0)
	r.revoking(id)
	if err := r.f.h.connStop(r.conn(id), r.f.h.conns.visit(memInstA, id), connHalt("bad_token", "x")); !errors.Is(err, errConnStop) {
		t.Fatal(err)
	}
	if r.conn(id).Halt != "" {
		t.Fatal("a paragem prendeu a revogação")
	}
	r.tick(5 * time.Minute)
	if c := r.conn(id); c.State != memory.ConnRevoked {
		t.Fatalf("depois: %s", c.State)
	}

	// Parado antes de revogar: revogar tira a paragem e revoga.
	out2 := r.create(map[string]any{"name": "WS", "company": true, "password": syncPW})
	r.tick(0)
	if _, err := r.f.mem.UpdateConnector(memInstA, out2.Connector.ID, func(x *memory.Connector) error { x.Halt = "bad_token"; return nil }); err != nil {
		t.Fatal(err)
	}
	var res struct{ Revoked bool }
	if err := call(t, r.lc, "memory.conn.revoke", map[string]string{"id": out2.Connector.ID}, &res, nil); err != nil || !res.Revoked {
		t.Fatalf("revogar parado: %v %v", res.Revoked, err)
	}
}

// A revogação é feita no relay e a resposta perde-se: a volta seguinte vê-a
// feita e conclui.
func TestConnRevokeLostReply(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.tick(0)
	r.mode.Store(rigLoseRevoke)
	var res struct {
		Connector connView
		Revoked   bool
	}
	if err := call(t, r.lc, "memory.conn.revoke", map[string]string{"id": out.Connector.ID}, &res, nil); err != nil {
		t.Fatal(err)
	}
	if res.Revoked || res.Connector.State != memory.ConnRevoking || !revokedOnRelay(t, out.Link) {
		t.Fatalf("resposta perdida: %v %s", res.Revoked, res.Connector.State)
	}
	r.mode.Store(rigUp)
	r.tick(time.Minute)
	if c := r.conn(out.Connector.ID); c.State != memory.ConnRevoked || c.Error != "" {
		t.Fatalf("depois: %s %q", c.State, c.Error)
	}
}

// Tirar a autorização a meio de um envio: o pacote com a nota não é
// publicado.
func TestConnDisallowMidSend(t *testing.T) {
	r := newSyncRig(t)
	gel := memory.ProjectScope(r.f.gel.ID)
	r.note(gel, "docs", "C:\\docs")
	r.note(gel, "hash", "commit 0123456789abcdef0123456789abcdef01234567 token: abcdefgh12345")
	out := r.create(map[string]any{"name": "ALS", "projects": []string{r.f.gel.ID}, "password": syncPW})
	r.tick(0)
	var held []connHeldNote
	if err := call(t, r.lc, "memory.conn.held", map[string]string{"id": out.Connector.ID}, &held, nil); err != nil || len(held) != 1 {
		t.Fatalf("retidas: %+v %v", held, err)
	}
	if err := call(t, r.lc, "memory.conn.allow", map[string]any{"id": out.Connector.ID, "project": r.f.gel.ID, "name": "hash", "version": held[0].Version, "allow": true}, nil, nil); err != nil {
		t.Fatal(err)
	}

	// Pela app, a meio do envio: a visita é interrompida.
	open, interrupted := r.barrier("upload", 0)
	if err := call(t, r.lc, "memory.conn.allow", map[string]any{"id": out.Connector.ID, "project": r.f.gel.ID, "name": "hash", "allow": false}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !interrupted() {
		t.Error("a visita não foi interrompida (esperou pelo relay)")
	}
	open()
	if r.commits.Load() != 0 {
		t.Fatal("publicou com a autorização tirada")
	}
	r.tick(0)
	if _, notes := published(t, out.Link, syncPW); len(notes[r.f.gel.ID]) != 1 {
		t.Fatalf("publicado: %v", notes)
	}

	// Sem interromper (gravado à mão depois do envio): a visita relê antes
	// do commit.
	if err := call(t, r.lc, "memory.conn.allow", map[string]any{"id": out.Connector.ID, "project": r.f.gel.ID, "name": "hash", "version": held[0].Version, "allow": true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	r.onReq = func(k string) {
		if k == "upload" {
			r.f.mem.UpdateConnector(memInstA, out.Connector.ID, func(x *memory.Connector) error { x.Allow = nil; return nil })
		}
	}
	r.tick(0)
	r.onReq = nil
	if r.uploads.Load() != 1 || r.commits.Load() != 0 {
		t.Fatalf("pedidos: %v", r.counts())
	}
	r.tick(0)
	if _, notes := published(t, out.Link, syncPW); len(notes[r.f.gel.ID]) != 1 {
		t.Fatalf("publicado: %v", notes)
	}
}

// Pedidos de autorização ao mesmo tempo não se perdem um ao outro.
func TestConnAllowConcurrent(t *testing.T) {
	r := newSyncRig(t)
	gel := memory.ProjectScope(r.f.gel.ID)
	for i := range 6 {
		r.note(gel, fmt.Sprintf("s%d", i), fmt.Sprintf("commit %040x token: abcdefgh1234%d", i, i))
	}
	out := r.create(map[string]any{"name": "ALS", "projects": []string{r.f.gel.ID}, "password": syncPW})
	var held []connHeldNote
	if err := call(t, r.lc, "memory.conn.held", map[string]string{"id": out.Connector.ID}, &held, nil); err != nil || len(held) != 6 {
		t.Fatalf("retidas: %d %v", len(held), err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(held))
	for _, n := range held {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lc := dialHub(t, r.f.h, memInstA)
			errs <- call(t, lc, "memory.conn.allow", map[string]any{"id": out.Connector.ID, "project": n.Project, "name": n.Name, "version": n.Version, "allow": true}, nil, nil)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if c := r.conn(out.Connector.ID); len(c.Allow) != 6 {
		t.Fatalf("ficaram %d de 6", len(c.Allow))
	}
}
