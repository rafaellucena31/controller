package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"app/internal/memory"
	"app/internal/memshare"
	"app/internal/relay"
)

const memRelayToken = "token-do-relay-de-teste-com-24+"

// memRelayTLS arranca um relay com memória externa (ou sem, com mem false)
// em TLS autoassinado e devolve o MemRelay para o hub, com o pin. wrap pode
// pôr-se à frente do relay (para simular falhas de rede).
func memRelayTLS(t *testing.T, mem bool, wrap func(http.Handler) http.Handler) *MemRelay {
	t.Helper()
	cfg := relay.HubConfig{Token: memRelayToken}
	if mem {
		s, err := relay.OpenMem(relay.MemConfig{Dir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		cfg.Mem = s
	}
	cfg.MemWrap = wrap // os pedidos da memória, já fora do túnel
	hub := relay.NewHub(cfg)
	n := new(atomic.Int32)
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == relay.TunnelPath {
			n.Add(1)
		}
		hub.ServeHTTP(w, r)
	}))
	ts.Config = relay.HTTPServer(ts.Config.Handler)
	ts.StartTLS()
	t.Cleanup(ts.Close)
	sum := sha256.Sum256(ts.Certificate().Raw)
	url := strings.Replace(ts.URL, "https://", "wss://", 1)
	relayUpgrades.Store(url, n)
	return &MemRelay{URL: url, Token: memRelayToken, Pin: hex.EncodeToString(sum[:])}
}

// relayUpgrades conta os upgrades do túnel de cada relay de teste (pelo URL).
var relayUpgrades sync.Map

func upgradesOf(url string) int32 {
	n, _ := relayUpgrades.Load(url)
	return n.(*atomic.Int32).Load()
}

type connCreated struct {
	Connector connView
	Link      string
	Password  string
	Generated bool
	Warning   string
}

// openLink confere que o link abre com a password: as chaves derivadas dão
// not_published no manifesto (o relay tem o hash de leitura certo).
func openLink(t *testing.T, link, password string) {
	t.Helper()
	l, err := memshare.ParseLink(link)
	if err != nil {
		t.Fatalf("link: %v", err)
	}
	client, err := relay.MemClientFor(l.Relay, l.Pin, memRelayToken)
	if err != nil {
		t.Fatal(err)
	}
	keys := memshare.DeriveKeys(password, l.Secret)
	_, _, _, err = client.Manifest(context.Background(), l.ID, keys.Read[:], "")
	var pe *memshare.Error
	if !errors.As(err, &pe) || pe.Code != memshare.CodeNotPublished {
		t.Fatalf("o link não abre com a password: %v", err)
	}
}

func TestCompilotLinkRE(t *testing.T) {
	secret := strings.Repeat("aZ_-0", 8) + "ab9"
	id := strings.Repeat("aB", 16)
	for _, path := range []string{"#" + secret, "?#" + secret, "/#" + secret, "/?#" + secret, "/s/" + id + "#x", "/m/" + id + "?#x"} {
		if !compilotLinkRE.MatchString("ver https://relay" + path + ".") {
			t.Errorf("link não detetado: %s", path)
		}
	}
	if compilotLinkRE.MatchString("texto #" + secret) {
		t.Fatal("fragmento sem URL")
	}
	for _, link := range []string{"HTTPS://relay:443%3F%23" + secret, "https%3A%2F%2Frelay%23%61" + secret[1:]} {
		if !strings.Contains(heldReason(memory.Note{Body: link}), "link") {
			t.Errorf("link codificado: %s", link)
		}
	}
	for _, path := range []string{"/#" + secret[:42], "/#" + secret[:42] + "+", "/pagina#" + secret} {
		if compilotLinkRE.MatchString("https://relay" + path) {
			t.Errorf("falso positivo: %s", path)
		}
	}
}

func TestMemConnPreview(t *testing.T) {
	f := newMemFixture(t)
	lc := dialHub(t, f.h, memInstA)
	o := memory.Origin{Author: "user"}
	gel := memory.ProjectScope(f.gel.ID)
	id := strings.Repeat("ab", 16)
	for _, n := range []memory.Note{
		{Name: "docs", Description: "documentação", Type: "reference", Body: "C:\\docs"},
		{Name: "acesso", Description: "acesso ao servidor", Type: "reference", Body: "token: abcdefgh12345"},
		{Name: "sala", Description: "sala", Type: "reference", Body: "https://r.exemplo/s/" + id + "#chave"},
		{Name: "memoria", Description: "memória", Type: "reference", Body: "https://r.exemplo/m/" + id + "?#chave"},
		{Name: "codificado", Description: "x", Type: "reference", Body: "https://r.exemplo/%6d/" + id[:16] + "%61" + id[17:] + "#chave"},
		{Name: "na-descricao", Description: "ver https://r.exemplo/m/" + id + "#k", Type: "reference", Body: "nada"},
	} {
		if _, err := f.mem.Create(memInstA, gel, n, o); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.mem.Create(memInstA, memory.Company(), memory.Note{Name: "regras", Description: "regras", Type: "feedback", Body: "nada"}, o); err != nil {
		t.Fatal(err)
	}

	var pv struct {
		Items  []connPreviewItem
		Future bool
		Relay  string
	}
	if err := call(t, lc, "memory.conn.preview", map[string]any{"projects": []string{f.gel.ID, f.gel.ID}}, &pv, nil); err != nil {
		t.Fatal(err)
	}
	if len(pv.Items) != 1 || pv.Items[0].Notes != 6 || pv.Items[0].Sending != 1 || len(pv.Items[0].Held) != 5 || pv.Future {
		t.Fatalf("pré-visualização: %+v", pv)
	}
	links, secrets := 0, 0
	for _, h := range pv.Items[0].Held {
		switch {
		case strings.Contains(h.Reason, "link do COMPILOT"):
			links++
		case strings.Contains(h.Reason, "segredo"):
			secrets++
		}
	}
	if links != 4 || secrets != 1 {
		t.Fatalf("motivos: %d links, %d segredos: %+v", links, secrets, pv.Items[0].Held)
	}

	// Todos, com a empresa: avisa que inclui os projetos futuros.
	if err := call(t, lc, "memory.conn.preview", map[string]any{"all": true, "company": true}, &pv, nil); err != nil {
		t.Fatal(err)
	}
	if !pv.Future || len(pv.Items) != 4 || pv.Items[0].ID != memshare.CompanyProject || pv.Items[0].Sending != 1 {
		t.Fatalf("todos: %+v", pv)
	}

	for name, req := range map[string]any{
		"projeto de outra instância": map[string]any{"projects": []string{f.alheio.ID}},
		"nada escolhido":             map[string]any{},
		"todos e uma lista":          map[string]any{"all": true, "projects": []string{f.gel.ID}},
	} {
		if err := call(t, lc, "memory.conn.preview", req, nil, nil); err == nil {
			t.Fatalf("%s: aceite", name)
		}
	}
}

func TestMemConnCreate(t *testing.T) {
	f := newMemFixture(t)
	lc := dialHub(t, f.h, memInstA)
	ws := dialHub(t, f.h, memInstB)

	// Sem relay no hub.
	if err := call(t, lc, "memory.conn.create", map[string]any{"name": "ALS", "all": true}, nil, nil); err == nil || !strings.Contains(err.Error(), "relay") {
		t.Fatalf("sem relay: %v", err)
	}

	f.h.cfg.MemRelay = memRelayTLS(t, true, nil)
	var out connCreated
	const pw = "uma-password-bem-longa"
	if err := call(t, lc, "memory.conn.create", map[string]any{"name": "ALS → WS", "projects": []string{f.gel.ID}, "password": pw}, &out, nil); err != nil {
		t.Fatal(err)
	}
	l, err := memshare.ParseLink(out.Link)
	if err != nil || l.ID != out.Connector.ID || l.Pin != f.h.cfg.MemRelay.Pin || !strings.HasPrefix(l.Relay, "https://127.0.0.1:") {
		t.Fatalf("link: id certo %v, pin certo %v, relay %s, %v", l.ID == out.Connector.ID, l.Pin == f.h.cfg.MemRelay.Pin, l.Relay, err)
	}
	if out.Password != pw || out.Generated || out.Warning != "" || out.Connector.State != memory.ConnRegistered ||
		len(out.Connector.Projects) != 1 || out.Connector.Projects[0].Name != "GelCore" {
		t.Fatalf("resposta: estado %s, aviso %q, gerada %v, projetos %+v", out.Connector.State, out.Warning, out.Generated, out.Connector.Projects)
	}
	openLink(t, out.Link, pw)

	// O que ficou guardado bate com a password e o segredo do link, e o token
	// de escrita guardado lê o estado.
	cs, err := f.mem.Connectors(memInstA)
	if err != nil || len(cs) != 1 {
		t.Fatalf("guardado: %d %v", len(cs), err)
	}
	keys := memshare.DeriveKeys(pw, l.Secret)
	if cs[0].EncKey != hex.EncodeToString(keys.Enc[:]) || cs[0].ReadHash != memshare.TokenHash(keys.Read[:]) || cs[0].Instance != memInstA {
		t.Fatal("as chaves guardadas não batem com a password e o link")
	}
	client, err := relay.MemClientFor(l.Relay, l.Pin, memRelayToken)
	if err != nil {
		t.Fatal(err)
	}
	write, _ := hex.DecodeString(cs[0].WriteToken)
	if st, err := client.State(context.Background(), l.ID, write); err != nil || st.Seq != 0 {
		t.Fatalf("estado com o token de escrita guardado: seq %d, %v", st.Seq, err)
	}

	// A lista não leva chaves nem a password; a WS não vê o conector da ALS.
	var raw json.RawMessage
	if err := call(t, lc, "memory.conn.list", nil, &raw, nil); err != nil {
		t.Fatal(err)
	}
	for name, secret := range map[string]string{"chave": cs[0].EncKey, "token de escrita": cs[0].WriteToken,
		"hash de leitura": cs[0].ReadHash, "password": pw, "campo enc_key": "enc_key", "campo write_token": "write_token"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("a lista leva: %s", name)
		}
	}
	var wsList []connView
	if err := call(t, ws, "memory.conn.list", nil, &wsList, nil); err != nil || len(wsList) != 0 {
		t.Fatalf("ws: %d %v", len(wsList), err)
	}

	// Sem password, o hub gera uma de 20; curta ou com nome inválido, recusa.
	if err := call(t, lc, "memory.conn.create", map[string]any{"name": "Empresa", "company": true}, &out, nil); err != nil || !out.Generated || len(out.Password) != 20 {
		t.Fatalf("gerada: %v %d %v", out.Generated, len(out.Password), err)
	}
	openLink(t, out.Link, out.Password)
	if err := call(t, lc, "memory.conn.create", map[string]any{"name": "x", "all": true, "password": "curta"}, nil, nil); err == nil {
		t.Fatal("password curta aceite")
	}
	if err := call(t, lc, "memory.conn.create", map[string]any{"name": "a\nb", "all": true}, nil, nil); err == nil {
		t.Fatal("nome com quebra de linha aceite")
	}
}

func TestMemConnCreateFails(t *testing.T) {
	f := newMemFixture(t)
	lc := dialHub(t, f.h, memInstA)
	count := func() int {
		t.Helper()
		cs, err := f.mem.Connectors(memInstA)
		if err != nil {
			t.Fatal(err)
		}
		return len(cs)
	}

	// Relay sem memória externa: erro claro, nenhum registo.
	f.h.cfg.MemRelay = memRelayTLS(t, false, nil)
	if err := call(t, lc, "memory.conn.create", map[string]any{"name": "ALS", "all": true}, nil, nil); err == nil || !strings.Contains(err.Error(), "não tem memória externa") {
		t.Fatalf("relay sem memória: %v", err)
	}
	if n := count(); n != 0 {
		t.Fatalf("relay sem memória: ficaram %d", n)
	}

	// Token do relay errado: o relay recusa e o conector sai.
	f.h.cfg.MemRelay = memRelayTLS(t, true, nil)
	f.h.cfg.MemRelay.Token = "outro-token-qualquer-com-24+"
	if err := call(t, lc, "memory.conn.create", map[string]any{"name": "ALS", "all": true}, nil, nil); err == nil || !strings.Contains(err.Error(), "token do relay") {
		t.Fatalf("token errado: %v", err)
	}
	if n := count(); n != 0 {
		t.Fatalf("token errado: ficaram %d", n)
	}
	// Até reiniciar (com o token corrigido), nem tenta: cada tentativa conta
	// no limitador do relay.
	if err := call(t, lc, "memory.conn.create", map[string]any{"name": "ALS", "all": true}, nil, nil); err == nil || !strings.Contains(err.Error(), "reinicia o hub") {
		t.Fatalf("token errado, segunda vez: %v", err)
	}
	f.h.conns = newConnSyncer()

	// A rede falha no registo: antes de o POST chegar ao relay (modo 1), ou
	// depois de o relay registar, com a resposta perdida (modo 2). Nos dois,
	// o conector fica «a registar» com o link e a password, e o registo
	// repetido com o que está guardado (como no ciclo) conclui-o.
	var mode atomic.Int32
	f.h.cfg.MemRelay = memRelayTLS(t, true, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if m := mode.Load(); m != 0 && r.Method == http.MethodPost && r.URL.Path == "/v1/mem" {
				if m == 2 {
					next.ServeHTTP(httptest.NewRecorder(), r) // o relay regista…
				}
				conn, _, _ := w.(http.Hijacker).Hijack() // …e a resposta perde-se
				conn.Close()
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	client, err := relay.MemClientFor(f.h.cfg.MemRelay.URL, f.h.cfg.MemRelay.Pin, memRelayToken)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []int32{1, 2} {
		mode.Store(m)
		const pw = "uma-password-bem-longa"
		var out connCreated
		if err := call(t, lc, "memory.conn.create", map[string]any{"name": "ALS", "all": true, "password": pw}, &out, nil); err != nil {
			t.Fatalf("modo %d: %v", m, err)
		}
		if out.Link == "" || out.Password != pw || out.Warning == "" || out.Connector.State != memory.ConnRegistering ||
			!strings.Contains(out.Connector.Error, "por confirmar") {
			t.Fatalf("modo %d: estado %s, erro %q, aviso %q", m, out.Connector.State, out.Connector.Error, out.Warning)
		}
		var c memory.Connector
		cs, err := f.mem.Connectors(memInstA)
		for _, x := range cs {
			if x.ID == out.Connector.ID {
				c = x
			}
		}
		if err != nil || c.State != memory.ConnRegistering {
			t.Fatalf("modo %d: guardado %q, %v", m, c.State, err)
		}
		write, _ := hex.DecodeString(c.WriteToken)
		_, err = client.State(context.Background(), c.ID, write)
		var pe *memshare.Error
		if registered := err == nil; registered != (m == 2) || (m == 1 && !(errors.As(err, &pe) && pe.Code == memshare.CodeUnknownConnector)) {
			t.Fatalf("modo %d: no relay: %v", m, err)
		}

		mode.Store(0)
		if res, _, err := connRegister(context.Background(), client, memRelayToken, c); res != regDone {
			t.Fatalf("modo %d: repetir o registo: %d %v", m, res, err)
		}
		openLink(t, out.Link, pw)
	}

	// Repetir num conector que já lá está: com o token do relay errado, o
	// relay recusa antes de ver o id; com o certo, exists confirma-se pelo
	// estado (é deste hub) e não se apaga nada.
	cs, err := f.mem.Connectors(memInstA)
	if err != nil || len(cs) != 2 {
		t.Fatalf("conectores: %d %v", len(cs), err)
	}
	if res, _, err := connRegister(context.Background(), client, "outro-token-qualquer-com-24+", cs[0]); res != regRelayToken {
		t.Fatalf("token errado na repetição: %d %v", res, err)
	}
	if res, _, err := connRegister(context.Background(), client, memRelayToken, cs[0]); res != regDone {
		t.Fatalf("exists: %d %v", res, err)
	}
}

func TestConnErrText(t *testing.T) {
	leak := errors.New(`resposta estranha: "Authorization: Bearer segredo"`)
	if s := connErrText(leak); strings.Contains(s, "segredo") {
		t.Fatalf("o texto do erro passou: %s", s)
	}
	if s := connErrText(&memshare.Error{Code: memshare.CodeQuota}); !strings.Contains(s, "quota") {
		t.Fatal(s)
	}
}
