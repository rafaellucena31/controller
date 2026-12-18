package hub

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"app/internal/link"
	"app/internal/memory"
	"app/internal/memshare"
	"app/internal/relay"
)

// syncRig é um hub com um relay real (TLS, com pin) que se pode trocar por
// um vazio, pôr em baixo ou fazer perder respostas; o relógio do ciclo é
// falso e cada volta corre à mão.
type syncRig struct {
	t     *testing.T
	f     *memFixture
	lc    *link.Conn
	relay atomic.Pointer[http.Handler]
	mode  atomic.Int32 // rigUp, rigDown, …
	clock time.Time
	// gate, se não for nil, segura os registos: avisa em arrived e espera
	// que gate feche.
	gate, arrived chan struct{}
	// onUpload corre dentro do handler de cada envio, antes do relay.
	onUpload func()
	// onReq corre dentro do handler de cada pedido (register, upload,
	// commit, state, revoke, manifest, blob), antes do relay: uma barreira
	// a meio de uma visita.
	onReq func(kind string)

	registers, uploads, commits, states, total atomic.Int32
}

const (
	rigUp           = iota
	rigDown         // tudo cai
	rigLoseCommit   // o commit é feito e a resposta perde-se
	rigLoseRegister // o registo é feito e a resposta perde-se
	rigDropCommit   // o commit perde-se antes de chegar ao relay
	rigDropRegister // o registo perde-se antes de chegar ao relay
	rigProxy404     // um proxy responde 404 com um JSON a imitar o relay
	rigStale        // o relay responde sempre stale_seq aos commits
	rigLoseRevoke   // a revogação é feita e a resposta perde-se
)

func newSyncRig(t *testing.T) *syncRig {
	r := &syncRig{t: t, f: newMemFixture(t)}
	r.swapRelay()
	r.f.h.cfg.MemRelay = memRelayTLS(t, false, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			r.total.Add(1)
			p := req.URL.Path
			commit := req.Method == http.MethodPost && strings.HasSuffix(p, "/commit")
			register := req.Method == http.MethodPost && p == "/v1/mem"
			switch {
			case register:
				r.registers.Add(1)
			case req.Method == http.MethodPost && strings.Contains(p, "/o/"):
				r.uploads.Add(1)
			case commit:
				r.commits.Add(1)
			case strings.HasSuffix(p, "/state"):
				r.states.Add(1)
			}
			if g := r.gate; register && g != nil {
				r.arrived <- struct{}{}
				<-g
			}
			if req.Method == http.MethodPost && strings.Contains(p, "/o/") && r.onUpload != nil {
				r.onUpload()
			}
			revoke := req.Method == http.MethodPost && strings.HasSuffix(p, "/revoke")
			if fn := r.onReq; fn != nil {
				switch {
				case register:
					fn("register")
				case req.Method == http.MethodPost && strings.Contains(p, "/o/"):
					fn("upload")
				case commit:
					fn("commit")
				case strings.HasSuffix(p, "/state"):
					fn("state")
				case revoke:
					fn("revoke")
				case req.Method == http.MethodGet && strings.Contains(p, "/o/"):
					fn("blob")
				case req.Method == http.MethodGet && strings.HasSuffix(p, "/manifest"):
					fn("manifest")
				}
			}
			m := r.mode.Load()
			if m == rigStale && commit {
				memshare.WriteError(w, memshare.CodeStaleSeq)
				return
			}
			if m == rigProxy404 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":"unknown_connector"}`))
				return
			}
			if m == rigDown || (m == rigLoseCommit && commit) || (m == rigLoseRegister && register) ||
				(m == rigDropCommit && commit) || (m == rigDropRegister && register) || (m == rigLoseRevoke && revoke) {
				if m == rigLoseCommit || m == rigLoseRegister || m == rigLoseRevoke {
					(*r.relay.Load()).ServeHTTP(httptest.NewRecorder(), req) // o relay faz…
				}
				conn, _, _ := w.(http.Hijacker).Hijack() // …e a resposta perde-se
				conn.Close()
				return
			}
			(*r.relay.Load()).ServeHTTP(w, req)
		})
	})
	r.clock = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	r.f.h.conns.now = func() time.Time { return r.clock }
	r.lc = dialHub(t, r.f.h, memInstA)
	return r
}

// swapRelay põe um relay novo e vazio no mesmo endereço (o relay perdeu
// os dados).
func (r *syncRig) swapRelay() {
	s, err := relay.OpenMem(relay.MemConfig{Dir: r.t.TempDir()})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(s.Close)
	h := relay.NewHub(relay.HubConfig{Token: memRelayToken, Mem: s}).MemHandler()
	r.relay.Store(&h)
}

// restart simula um hub reiniciado: um Hub novo sobre as mesmas pastas,
// com o armazenamento da memória reaberto.
func (r *syncRig) restart() {
	mem, err := memory.Open(r.f.mem.Root())
	if err != nil {
		r.t.Fatal(err)
	}
	cfg := r.f.h.cfg
	cfg.Memory = mem
	r.f.mem = mem
	r.f.h = New(cfg)
	r.f.h.conns.now = func() time.Time { return r.clock }
}

func (r *syncRig) tick(d time.Duration) {
	r.clock = r.clock.Add(d)
	r.registers.Store(0)
	r.uploads.Store(0)
	r.commits.Store(0)
	r.states.Store(0)
	r.total.Store(0)
	r.f.h.connTick(context.Background())
	r.f.h.retryRelayCleanup(context.Background())
}

// counts dá os pedidos da última volta: registos, envios, commits, estados.
func (r *syncRig) counts() [4]int32 {
	return [4]int32{r.registers.Load(), r.uploads.Load(), r.commits.Load(), r.states.Load()}
}

func (r *syncRig) expect(what string, want [4]int32) {
	r.t.Helper()
	if got := r.counts(); got != want {
		r.t.Fatalf("%s: pedidos (registos, envios, commits, estados) %v, esperados %v", what, got, want)
	}
}

func (r *syncRig) create(req map[string]any) connCreated {
	r.t.Helper()
	var out connCreated
	if err := call(r.t, r.lc, "memory.conn.create", req, &out, nil); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *syncRig) conn(id string) memory.Connector {
	r.t.Helper()
	cs, err := r.f.mem.Connectors(memInstA)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, c := range cs {
		if c.ID == id {
			return c
		}
	}
	r.t.Fatalf("conector %s… não existe", id[:8])
	return memory.Connector{}
}

func (r *syncRig) note(sc memory.Scope, name, body string) {
	r.t.Helper()
	n := memory.Note{Name: name, Description: name, Type: "reference", Body: body}
	if old, err := r.f.mem.Read(memInstA, sc, name); err == nil {
		if _, err := r.f.mem.Update(memInstA, sc, n, old.Version, memory.Origin{Author: "user"}); err != nil {
			r.t.Fatal(err)
		}
		return
	}
	if _, err := r.f.mem.Create(memInstA, sc, n, memory.Origin{Author: "user"}); err != nil {
		r.t.Fatal(err)
	}
}

// published lê o que o conector publicou, como quem consome: o manifesto e,
// de cada projeto, os nomes e os corpos das notas.
func published(t *testing.T, link, password string) (memshare.Manifest, map[string]map[string]string) {
	t.Helper()
	l, err := memshare.ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	client, err := relay.MemClientFor(l.Relay, l.Pin, memRelayToken)
	if err != nil {
		t.Fatal(err)
	}
	keys := memshare.DeriveKeys(password, l.Secret)
	ctx := context.Background()
	raw, _, _, err := client.Manifest(ctx, l.ID, keys.Read[:], "")
	if err != nil {
		t.Fatalf("manifesto: %v", err)
	}
	m, err := memshare.OpenManifest(keys, l.ID, raw)
	if err != nil {
		t.Fatalf("manifesto: %v", err)
	}
	out := map[string]map[string]string{}
	for _, p := range m.Projects {
		blob, err := client.Blob(ctx, l.ID, keys.Read[:], p.Blob)
		if err != nil {
			t.Fatalf("blob de %s: %v", p.ID, err)
		}
		notes, rej, _, err := memshare.OpenPackage(keys, l.ID, p.ID, blob, p.Sum, memshare.MaxConnectorPlain)
		if err != nil || len(rej) != 0 || len(notes) != p.Notes {
			t.Fatalf("pacote de %s: %d notas, %d rejeitadas, %v", p.ID, len(notes), len(rej), err)
		}
		out[p.ID] = map[string]string{}
		for _, n := range notes {
			out[p.ID][n.Name] = n.Body
		}
	}
	return m, out
}

const syncPW = "uma-password-bem-longa"

func TestConnSyncPublish(t *testing.T) {
	r := newSyncRig(t)
	gel := memory.ProjectScope(r.f.gel.ID)
	r.note(gel, "docs", "C:\\docs")
	r.note(gel, "acesso", "token: abcdefgh12345") // retida
	r.note(memory.ProjectScope(r.f.quote.ID), "cotacoes", "fora do âmbito")
	r.note(memory.Company(), "regras", "nada de sextas")
	out := r.create(map[string]any{"name": "ALS → WS", "projects": []string{r.f.gel.ID}, "company": true, "password": syncPW})

	// Primeira volta: dois pacotes e um commit; fica publicado.
	r.tick(0)
	r.expect("primeira", [4]int32{0, 2, 1, 0})
	c := r.conn(out.Connector.ID)
	if c.State != memory.ConnPublished || c.Seq != 1 || c.Pending != nil || c.Error != "" || len(c.Blobs) != 2 {
		t.Fatalf("depois da primeira: estado %s, seq %d, pendente %v, erro %q", c.State, c.Seq, c.Pending != nil, c.Error)
	}
	m, notes := published(t, out.Link, syncPW)
	if m.Seq != 1 || m.Name != "ALS → WS" || len(m.Projects) != 2 || m.Projects[0].ID != memshare.CompanyProject || m.Projects[1].Name != "GelCore" {
		t.Fatalf("manifesto: %+v", m)
	}
	if len(notes[r.f.gel.ID]) != 1 || notes[r.f.gel.ID]["docs"] != "C:\\docs" || notes[memshare.CompanyProject]["regras"] != "nada de sextas" {
		t.Fatalf("notas publicadas: %v", notes)
	}

	// Antes dos 5 minutos: nada. Aos 5, sem alterações: nenhum pedido.
	r.tick(time.Minute)
	r.expect("ao minuto", [4]int32{})
	r.tick(4 * time.Minute)
	r.expect("sem alterações", [4]int32{})

	// Uma nota muda: um pacote e um commit.
	r.note(gel, "docs", "D:\\docs")
	r.tick(5 * time.Minute)
	r.expect("uma nota", [4]int32{0, 1, 1, 0})
	if m, notes = published(t, out.Link, syncPW); m.Seq != 2 || notes[r.f.gel.ID]["docs"] != "D:\\docs" {
		t.Fatalf("depois da nota: seq %d, %v", m.Seq, notes)
	}

	// Projeto renomeado: muda o manifesto, nenhum pacote.
	if _, err := r.f.st.RenameProject(r.f.gel.ID, memInstA, "Gel Core"); err != nil {
		t.Fatal(err)
	}
	r.tick(5 * time.Minute)
	r.expect("renomeado", [4]int32{0, 0, 1, 0})
	if m, _ = published(t, out.Link, syncPW); m.Projects[1].Name != "Gel Core" {
		t.Fatalf("nome: %+v", m.Projects)
	}

	// 30 minutos sem alterações: um pedido de estado.
	for range 5 {
		r.tick(5 * time.Minute)
		r.expect("sem alterações", [4]int32{})
	}
	r.tick(5 * time.Minute)
	r.expect("verificação", [4]int32{0, 0, 0, 1})

	// A vista da app mostra o que foi, sem chaves.
	var list []connView
	if err := call(t, r.lc, "memory.conn.list", nil, &list, nil); err != nil || len(list) != 1 {
		t.Fatalf("lista: %d %v", len(list), err)
	}
	if v := list[0]; v.State != memory.ConnPublished || v.Published.IsZero() || len(v.Sent) != 2 || v.Sent[1].Notes != 1 || v.Pending {
		t.Fatalf("vista: %+v", v)
	}
}

func TestConnSyncAllProjects(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.ProjectScope(r.f.gel.ID), "docs", "C:\\docs")
	out := r.create(map[string]any{"name": "tudo", "all": true, "password": syncPW})
	r.tick(0)
	m, _ := published(t, out.Link, syncPW)
	if len(m.Projects) != 3 { // GelCore, QUOTE, Outro; nunca o ArchiPAD (é da WS)
		t.Fatalf("projetos: %+v", m.Projects)
	}

	// Um projeto criado depois entra na volta seguinte.
	novo, err := r.f.st.CreateProject("Novo", "", memInstA)
	if err != nil {
		t.Fatal(err)
	}
	r.note(memory.ProjectScope(novo.ID), "x", "y")
	r.tick(5 * time.Minute)
	r.expect("projeto novo", [4]int32{0, 1, 1, 0})
	if m, notes := published(t, out.Link, syncPW); len(m.Projects) != 4 || notes[novo.ID]["x"] != "y" {
		t.Fatalf("com o novo: %+v", m.Projects)
	}

	// Sem nenhum projeto na instância, o conector continua a ser tratado e
	// fica vazio no relay.
	for _, p := range r.f.st.Projects(memInstA) {
		if _, _, _, err := r.f.st.DeleteProject(p.ID, memInstA); err != nil {
			t.Fatal(err)
		}
	}
	r.tick(5 * time.Minute)
	r.expect("sem projetos", [4]int32{0, 0, 1, 0})
	if m, _ := published(t, out.Link, syncPW); len(m.Projects) != 0 || m.Seq != 3 {
		t.Fatalf("vazio: seq %d, %+v", m.Seq, m.Projects)
	}
}

func TestConnSyncLostResponses(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.ProjectScope(r.f.gel.ID), "docs", "C:\\docs")

	// O registo perde a resposta: fica «a registar»; a volta seguinte
	// confirma-o pelo estado (sem novo registo nem o token do relay) e
	// publica.
	r.mode.Store(rigLoseRegister)
	out := r.create(map[string]any{"name": "ALS", "projects": []string{r.f.gel.ID}, "password": syncPW})
	if out.Connector.State != memory.ConnRegistering {
		t.Fatalf("registo: %s", out.Connector.State)
	}
	r.mode.Store(rigUp)
	r.tick(0)
	r.expect("registo por confirmar", [4]int32{0, 1, 1, 1})
	if c := r.conn(out.Connector.ID); c.State != memory.ConnPublished || c.Seq != 1 {
		t.Fatalf("depois do registo: %s %d", c.State, c.Seq)
	}

	// O commit é aceite e a resposta perde-se; o hub reinicia. A volta
	// seguinte confirma pelo estado, sem novo commit nem nova sequência.
	r.note(memory.ProjectScope(r.f.gel.ID), "docs", "D:\\docs")
	r.mode.Store(rigLoseCommit)
	r.tick(5 * time.Minute)
	c := r.conn(out.Connector.ID)
	if c.Pending == nil || c.Pending.Seq != 2 || c.Seq != 2 || c.Error == "" {
		t.Fatalf("commit sem resposta: pendente %v, seq %d, erro %q", c.Pending != nil, c.Seq, c.Error)
	}
	r.mode.Store(rigUp)
	r.restart()
	r.tick(time.Minute)
	r.expect("confirmar pelo estado", [4]int32{0, 0, 0, 1})
	c = r.conn(out.Connector.ID)
	if c.Pending != nil || c.Seq != 2 || c.Error != "" || c.Sum == "" {
		t.Fatalf("confirmado: pendente %v, seq %d, erro %q", c.Pending != nil, c.Seq, c.Error)
	}
	if m, notes := published(t, out.Link, syncPW); m.Seq != 2 || notes[r.f.gel.ID]["docs"] != "D:\\docs" {
		t.Fatalf("depois de confirmar: seq %d", m.Seq)
	}

	// O relay cai antes do envio; o hub reinicia. A pendente (3) não chegou:
	// deita-se fora e publica-se a 4, inteira só no que mudou.
	r.note(memory.ProjectScope(r.f.gel.ID), "docs", "E:\\docs")
	r.mode.Store(rigDown)
	r.tick(5 * time.Minute)
	if c = r.conn(out.Connector.ID); c.Pending == nil || c.Pending.Seq != 3 {
		t.Fatal("sem publicação pendente depois da queda")
	}
	r.mode.Store(rigUp)
	r.restart()
	r.tick(time.Minute)
	r.expect("pendente deitada fora", [4]int32{0, 1, 1, 1})
	if m, notes := published(t, out.Link, syncPW); m.Seq != 4 || notes[r.f.gel.ID]["docs"] != "E:\\docs" {
		t.Fatalf("depois da queda: seq %d", m.Seq)
	}
}

func TestConnSyncBackoff(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.mode.Store(rigDown)
	r.tick(0) // falha 1
	if c := r.conn(out.Connector.ID); c.Error == "" || c.Pending == nil {
		t.Fatalf("sem rede: erro %q", c.Error)
	}
	// Espera 1, 2, 4 minutos entre tentativas.
	for i, wait := range []int{1, 2, 4} {
		for m := 1; m < wait; m++ {
			r.tick(time.Minute)
			if r.total.Load() != 0 {
				t.Fatalf("tentativa %d: tentou ao minuto %d", i+2, m)
			}
		}
		r.tick(time.Minute)
		if r.total.Load() == 0 {
			t.Fatalf("tentativa %d: não tentou aos %d minutos", i+2, wait)
		}
	}
	r.mode.Store(rigUp)
	r.tick(8 * time.Minute)
	if c := r.conn(out.Connector.ID); c.State != memory.ConnPublished || c.Error != "" || c.Seq != 2 {
		t.Fatalf("depois de voltar: %s, seq %d, erro %q", c.State, c.Seq, c.Error)
	}
}

func TestConnSyncRelayLost(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.ProjectScope(r.f.gel.ID), "docs", "C:\\docs")
	out := r.create(map[string]any{"name": "ALS", "projects": []string{r.f.gel.ID}, "company": true, "password": syncPW})
	r.tick(0)

	// O relay perde tudo, sem nenhuma alteração local: a verificação dos 30
	// minutos dá por isso, regista de novo e publica tudo, acima da sequência.
	r.swapRelay()
	for range 5 {
		r.tick(5 * time.Minute)
	}
	r.tick(5 * time.Minute)
	r.expect("relay vazio", [4]int32{1, 2, 1, 1})
	m, notes := published(t, out.Link, syncPW)
	if m.Seq != 2 || notes[r.f.gel.ID]["docs"] != "C:\\docs" {
		t.Fatalf("publicado de novo: seq %d", m.Seq)
	}

	// Perde tudo outra vez, agora com uma nota alterada: o envio dá
	// unknown_connector, regista de novo e a volta seguinte publica inteira.
	r.swapRelay()
	r.note(memory.ProjectScope(r.f.gel.ID), "docs", "D:\\docs")
	r.tick(5 * time.Minute)
	r.tick(time.Minute)
	if m, notes = published(t, out.Link, syncPW); m.Seq <= 3 || notes[r.f.gel.ID]["docs"] != "D:\\docs" || len(m.Projects) != 2 {
		t.Fatalf("depois da segunda perda: seq %d, %v", m.Seq, notes)
	}
}

func TestConnSyncStops(t *testing.T) {
	r := newSyncRig(t)
	a := r.create(map[string]any{"name": "a", "company": true, "password": syncPW})
	b := r.create(map[string]any{"name": "b", "company": true, "password": syncPW})
	r.tick(0)

	// O relay deixa de aceitar o token de escrita de a (o id foi registado
	// por outro): para, sem insistir.
	r.swapRelay()
	ca := r.conn(a.Connector.ID)
	client, _ := relay.MemClientFor(ca.Relay, ca.Pin, memRelayToken)
	if err := client.RegisterHashed(context.Background(), memRelayToken, ca.ID, ca.ReadHash, memshare.NewToken()); err != nil {
		t.Fatal(err)
	}
	// b é revogado (por este hub, com a resposta perdida).
	cb := r.conn(b.Connector.ID)
	wb, _ := hex.DecodeString(cb.WriteToken)
	if err := client.RegisterHashed(context.Background(), memRelayToken, cb.ID, cb.ReadHash, wb); err != nil {
		t.Fatal(err)
	}
	if err := client.Revoke(context.Background(), cb.ID, wb); err != nil {
		t.Fatal(err)
	}
	r.note(memory.Company(), "regras", "mudou")
	r.tick(5 * time.Minute)
	if ca = r.conn(a.Connector.ID); ca.Halt == "" || !strings.Contains(ca.Error, "token de escrita") {
		t.Fatalf("token recusado: halt %q, erro %q", ca.Halt, ca.Error)
	}
	if cb = r.conn(b.Connector.ID); cb.State != memory.ConnRevoked {
		t.Fatalf("revogado no relay: %s", cb.State)
	}
	for range 12 {
		r.tick(5 * time.Minute)
		if r.total.Load() != 0 {
			t.Fatal("insistiu num conector parado")
		}
	}
	var list []connView
	if err := call(t, r.lc, "memory.conn.list", nil, &list, nil); err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(list, func(v connView) bool { return v.ID == a.Connector.ID }); i < 0 || !list[i].Halted {
		t.Fatal("a vista não mostra o conector parado")
	}
}

func TestConnSyncOtherRelay(t *testing.T) {
	r := newSyncRig(t)
	// Um conector «a registar» de outro relay, que não o conhece: o hub não
	// tem o token desse relay e nunca manda o seu a outro.
	other := memRelayTLS(t, true, nil)
	oc, err := relay.MemClientFor(other.URL, other.Pin, memRelayToken)
	if err != nil {
		t.Fatal(err)
	}
	c := memory.Connector{ID: hexOf(16), Name: "antigo", Instance: memInstA, Relay: oc.Base(), Pin: other.Pin,
		EncKey: hexOf(32), ReadHash: hexOf(32), WriteToken: hexOf(32), Company: true, State: memory.ConnRegistering}
	if err := r.f.mem.AddConnector(memInstA, c); err != nil {
		t.Fatal(err)
	}
	r.tick(0)
	if r.total.Load() != 0 {
		t.Fatal("falou com o relay deste hub por um conector de outro")
	}
	if c = r.conn(c.ID); c.State != memory.ConnRegistering || !strings.Contains(c.Error, "relay de origem") {
		t.Fatalf("outro relay: %s %q", c.State, c.Error)
	}
	write, _ := hex.DecodeString(c.WriteToken)
	if _, err := oc.State(context.Background(), c.ID, write); err == nil {
		t.Fatal("o conector foi registado no outro relay")
	}
}

func hexOf(n int) string { return hex.EncodeToString(memshare.NewToken()[:n]) }

// A criação e o ciclo não se cruzam: enquanto o registo da criação está no
// relay, o ciclo não toca no conector.
func TestConnSyncCreateExclusive(t *testing.T) {
	r := newSyncRig(t)
	gate := make(chan struct{})
	r.gate, r.arrived = gate, make(chan struct{}, 1)
	done := make(chan connCreated, 1)
	go func() {
		var out connCreated
		if err := call(t, r.lc, "memory.conn.create", map[string]any{"name": "ALS", "company": true, "password": syncPW}, &out, nil); err != nil {
			t.Error(err)
		}
		done <- out
	}()
	<-r.arrived
	cs, err := r.f.mem.Connectors(memInstA)
	if err != nil || len(cs) != 1 || cs[0].State != memory.ConnRegistering {
		t.Fatalf("durante a criação: %d %v", len(cs), err)
	}
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	ticked := make(chan struct{})
	go func() { r.tick(0); close(ticked) }()
	select {
	case <-ticked:
	case <-time.After(5 * time.Second):
		t.Fatal("o ciclo ficou à espera de um conector a ser criado")
	}
	if r.total.Load() != 0 {
		t.Fatal("o ciclo mexeu num conector a ser criado")
	}
	close(gate)
	out := <-done
	if out.Connector.State != memory.ConnRegistered {
		t.Fatalf("depois da criação: %s", out.Connector.State)
	}
	r.tick(time.Minute)
	if c := r.conn(out.Connector.ID); c.State != memory.ConnPublished {
		t.Fatalf("depois da volta: %s", c.State)
	}
}

// Um commit perdido antes de chegar, e as notas voltam ao que estava
// publicado: a pendente não confirmada obriga a uma geração nova, acima dela
// (um commit atrasado é recusado pelo relay).
func TestConnSyncLateCommit(t *testing.T) {
	r := newSyncRig(t)
	gel := memory.ProjectScope(r.f.gel.ID)
	r.note(gel, "docs", "A")
	out := r.create(map[string]any{"name": "ALS", "projects": []string{r.f.gel.ID}, "password": syncPW})
	r.tick(0)
	r.note(gel, "docs", "B")
	r.mode.Store(rigDropCommit)
	r.tick(5 * time.Minute)
	r.note(gel, "docs", "A")
	r.mode.Store(rigUp)
	r.restart()
	r.tick(time.Minute)
	r.expect("de volta ao publicado", [4]int32{0, 0, 1, 1})
	if m, notes := published(t, out.Link, syncPW); m.Seq != 3 || notes[r.f.gel.ID]["docs"] != "A" {
		t.Fatalf("seq %d, %v", m.Seq, notes)
	}
}

// O relay vai à frente (outra cópia do hub, ou um estado antigo daqui): o
// commit dá stale_seq e a volta seguinte publica acima da sequência dele.
func TestConnSyncRelayAhead(t *testing.T) {
	r := newSyncRig(t)
	gel := memory.ProjectScope(r.f.gel.ID)
	r.note(gel, "docs", "A")
	out := r.create(map[string]any{"name": "ALS", "projects": []string{r.f.gel.ID}, "password": syncPW})
	r.tick(0)
	c := r.conn(out.Connector.ID)
	client, _ := relay.MemClientFor(c.Relay, c.Pin, memRelayToken)
	write, _ := hex.DecodeString(c.WriteToken)
	if _, err := client.Commit(context.Background(), c.ID, write, 10, append([]byte{memshare.FormatVersion}, make([]byte, 200)...), nil); err != nil {
		t.Fatal(err)
	}
	r.note(gel, "docs", "B")
	r.tick(5 * time.Minute)
	if c = r.conn(out.Connector.ID); c.Pending == nil || !strings.Contains(c.Error, "sequência") {
		t.Fatalf("stale_seq: pendente %v, erro %q", c.Pending != nil, c.Error)
	}
	r.tick(time.Minute) // a repetição é já
	r.expect("acima do relay", [4]int32{0, 1, 1, 1})
	if m, notes := published(t, out.Link, syncPW); m.Seq != 11 || notes[r.f.gel.ID]["docs"] != "B" {
		t.Fatalf("seq %d, %v", m.Seq, notes)
	}
	if c = r.conn(out.Connector.ID); c.Error != "" || c.Seq != 11 {
		t.Fatalf("depois: seq %d, erro %q", c.Seq, c.Error)
	}
}

// Um proxy a responder 404 com um JSON igual ao do relay (sem o cabeçalho)
// nunca leva a registar de novo.
func TestConnSyncProxy(t *testing.T) {
	r := newSyncRig(t)
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.tick(0)
	r.mode.Store(rigProxy404)
	r.note(memory.Company(), "regras", "mudou")
	for range 10 {
		r.tick(5 * time.Minute)
		if r.registers.Load() != 0 {
			t.Fatal("registou de novo por causa de um proxy")
		}
	}
	if c := r.conn(out.Connector.ID); c.State != memory.ConnPublished || !strings.Contains(c.Error, "proxy") {
		t.Fatalf("com o proxy: %s %q", c.State, c.Error)
	}
}

// O relay não tem um blob que se julgava publicado: o commit dá
// missing_blob e a volta seguinte publica tudo.
func TestConnSyncMissingBlob(t *testing.T) {
	r := newSyncRig(t)
	gel := memory.ProjectScope(r.f.gel.ID)
	r.note(gel, "docs", "A")
	r.note(memory.Company(), "regras", "R")
	out := r.create(map[string]any{"name": "ALS", "projects": []string{r.f.gel.ID}, "company": true, "password": syncPW})
	r.tick(0)
	// Um relay novo que conhece o conector (os mesmos tokens) mas não os blobs.
	r.swapRelay()
	c := r.conn(out.Connector.ID)
	client, _ := relay.MemClientFor(c.Relay, c.Pin, memRelayToken)
	write, _ := hex.DecodeString(c.WriteToken)
	if err := client.RegisterHashed(context.Background(), memRelayToken, c.ID, c.ReadHash, write); err != nil {
		t.Fatal(err)
	}
	r.note(gel, "docs", "B") // a empresa não muda: o blob dela seria reaproveitado
	r.tick(5 * time.Minute)
	r.expect("missing_blob", [4]int32{0, 1, 1, 0})
	r.tick(time.Minute)
	r.expect("tudo de novo", [4]int32{0, 2, 1, 1})
	if m, notes := published(t, out.Link, syncPW); len(m.Projects) != 2 || notes[r.f.gel.ID]["docs"] != "B" || notes[memshare.CompanyProject]["regras"] != "R" {
		t.Fatalf("seq %d, %v", m.Seq, notes)
	}
}

// A publicação pendente (sequência, manifesto e mapa dos blobs) está no
// disco antes do primeiro envio.
func TestConnSyncPendingFirst(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "R")
	out := r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	var seen atomic.Bool
	r.onUpload = func() {
		mem, err := memory.Open(r.f.mem.Root()) // o que está no disco
		if err != nil {
			t.Error(err)
			return
		}
		cs, err := mem.Connectors(memInstA)
		if err != nil || len(cs) != 1 {
			t.Errorf("no envio: %d %v", len(cs), err)
			return
		}
		p := cs[0].Pending
		if p == nil || p.Seq != 1 || cs[0].Seq != 1 || p.Sum == "" || p.Hash == "" || len(p.Blobs) != 1 || p.Blobs[0].Blob == "" {
			t.Errorf("no envio, a pendente não estava gravada: %+v", p)
		}
		seen.Store(true)
	}
	r.tick(0)
	if !seen.Load() {
		t.Fatal("não houve envio")
	}
	if c := r.conn(out.Connector.ID); c.State != memory.ConnPublished {
		t.Fatalf("depois: %s", c.State)
	}
}

// Notas a mais para quem consome: nada sai, e a geração anterior fica.
func TestConnSyncTooMuch(t *testing.T) {
	old := connMaxPlain
	t.Cleanup(func() { connMaxPlain = old })
	connMaxPlain = 2000
	r := newSyncRig(t)
	gel := memory.ProjectScope(r.f.gel.ID)
	r.note(gel, "docs", "A")
	out := r.create(map[string]any{"name": "ALS", "projects": []string{r.f.gel.ID}, "password": syncPW})
	r.tick(0)
	r.note(gel, "grande", strings.Repeat("palavra ", 300))
	r.tick(5 * time.Minute)
	if r.total.Load() != 0 {
		t.Fatal("enviou um conector acima do limite")
	}
	if c := r.conn(out.Connector.ID); c.Pending != nil || !strings.Contains(c.Error, "passam do limite") {
		t.Fatalf("acima do limite: pendente %v, erro %q", c.Pending != nil, c.Error)
	}
	if m, notes := published(t, out.Link, syncPW); m.Seq != 1 || len(notes[r.f.gel.ID]) != 1 {
		t.Fatalf("a geração anterior mudou: seq %d", m.Seq)
	}
}

// Uma nota publicada que passa a parecer um segredo sai na volta seguinte;
// mudar só notas retidas não envia nada.
func TestConnSyncHeld(t *testing.T) {
	r := newSyncRig(t)
	gel := memory.ProjectScope(r.f.gel.ID)
	r.note(gel, "docs", "C:\\docs")
	r.note(gel, "build", "msbuild")
	out := r.create(map[string]any{"name": "ALS", "projects": []string{r.f.gel.ID}, "password": syncPW})
	r.tick(0)
	r.note(gel, "docs", "password: hunter2hunter2")
	secret := strings.Repeat("aZ_-0", 8) + "abA"
	for name, link := range map[string]string{"link": "ver https://relay#" + secret, "codificado": "ver https%3A%2F%2Frelay%3F%23" + secret} {
		if memory.LooksSecret(link) {
			t.Fatal("o filtro genérico mascararia a falta do filtro de links")
		}
		r.note(gel, name, link)
	}
	r.tick(5 * time.Minute)
	r.expect("passou a retida", [4]int32{0, 1, 1, 0})
	if _, notes := published(t, out.Link, syncPW); len(notes[r.f.gel.ID]) != 1 || notes[r.f.gel.ID]["build"] != "msbuild" {
		t.Fatalf("publicadas: %v", notes)
	}
	r.note(gel, "docs", "password: outra-coisa-qualquer")
	r.tick(5 * time.Minute)
	r.expect("só retidas mudaram", [4]int32{})
}

// O token do relay recusado num registo do ciclo: os outros registos e as
// criações não o voltam a mandar até reiniciar; os pedidos com o token de
// escrita continuam.
func TestConnSyncRelayToken(t *testing.T) {
	r := newSyncRig(t)
	r.mode.Store(rigDropRegister)
	a := r.create(map[string]any{"name": "a", "company": true, "password": syncPW})
	b := r.create(map[string]any{"name": "b", "company": true, "password": syncPW})
	if a.Connector.State != memory.ConnRegistering || b.Connector.State != memory.ConnRegistering {
		t.Fatal("os registos não ficaram por confirmar")
	}
	r.mode.Store(rigUp)
	r.f.h.cfg.MemRelay.Token = "outro-token-qualquer-com-24+"
	before := upgradesOf(r.f.h.cfg.MemRelay.URL)
	r.tick(0)
	// Com outro token, o túnel não passa do handshake: nenhum pedido chega,
	// e depois da recusa ninguém volta a tentar (cada tentativa conta no
	// limitador do relay).
	r.expect("token recusado", [4]int32{0, 0, 0, 0})
	if n := upgradesOf(r.f.h.cfg.MemRelay.URL) - before; n != 1 {
		t.Fatalf("%d upgrades com o token recusado; quero 1", n)
	}
	for _, x := range []connCreated{a, b} {
		if c := r.conn(x.Connector.ID); c.State != memory.ConnRegistering || !strings.Contains(c.Error, "ligação cifrada") {
			t.Fatalf("com o token errado: %s %q", c.State, c.Error)
		}
	}
	r.registers.Store(0)
	if err := call(t, r.lc, "memory.conn.create", map[string]any{"name": "c", "company": true}, nil, nil); err == nil || !strings.Contains(err.Error(), "reinicia o hub") {
		t.Fatalf("criação com o token recusado: %v", err)
	}
	if r.registers.Load() != 0 {
		t.Fatal("a criação mandou o token recusado")
	}
	if n := upgradesOf(r.f.h.cfg.MemRelay.URL) - before; n != 1 { // nem voltou a tentar o handshake
		t.Fatalf("%d upgrades depois da criação; quero 1", n)
	}
	// Reiniciado com o token certo: os dois registam-se e publicam.
	r.f.h.cfg.MemRelay.Token = memRelayToken
	r.restart()
	r.tick(10 * time.Minute)
	for _, x := range []connCreated{a, b} {
		if c := r.conn(x.Connector.ID); c.State != memory.ConnPublished {
			t.Fatalf("depois de reiniciar: %s %q", c.State, c.Error)
		}
		openLink2(t, x.Link)
	}
}

// openLink2 confere que um link publicado abre com a password dos testes.
func openLink2(t *testing.T, link string) {
	t.Helper()
	if m, _ := published(t, link, syncPW); m.Seq == 0 {
		t.Fatal("sem geração")
	}
}

// Um relay que responde sempre stale_seq: a primeira repetição é logo, as
// seguintes contam como falhas e esperam (1, 2, 4… minutos).
func TestConnSyncAgainLimited(t *testing.T) {
	r := newSyncRig(t)
	r.note(memory.Company(), "regras", "R")
	r.create(map[string]any{"name": "ALS", "company": true, "password": syncPW})
	r.mode.Store(rigStale)
	commits := 0
	r.tick(0)
	commits += int(r.commits.Load())
	for range 6 {
		r.tick(time.Minute)
		commits += int(r.commits.Load())
	}
	// Minutos 0 e 1 (a repetição), 2 (espera 1) e 4 (espera 2).
	if commits != 4 {
		t.Fatalf("%d commits em 7 voltas, esperados 4", commits)
	}
}
