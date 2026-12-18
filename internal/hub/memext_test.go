package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// extRig é o syncRig com a ALS a partilhar (empresa e todos os projetos) e
// a WS a consumir.
type extRig struct {
	*syncRig
	ws   *link.Conn
	link string
}

func newExtRig(t *testing.T) *extRig {
	r := &extRig{syncRig: newSyncRig(t)}
	r.note(memory.Company(), "regras", "R")
	r.note(memory.ProjectScope(r.f.gel.ID), "docs", "C:\\docs")
	r.note(memory.ProjectScope(r.f.quote.ID), "lotes", "cotações em lote")
	out := r.create(map[string]any{"name": "ALS", "all": true, "company": true, "password": syncPW})
	r.tick(0)
	r.link = out.Link
	r.ws = dialHub(t, r.f.h, memInstB)
	return r
}

func (r *extRig) add(links map[string][]string, names map[string]string) (extView, error) {
	var v extView
	err := call(r.t, r.ws, "memory.ext.add", map[string]any{"link": r.link, "password": syncPW, "alias": "als", "links": links, "names": names}, &v, nil)
	return v, err
}

func (r *extRig) ext(id string) memory.External {
	r.t.Helper()
	e, err := r.f.mem.External(memInstB, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return e
}

func (r *extRig) body(id, project, name string) string {
	r.t.Helper()
	notes, _, err := r.f.mem.ExternalNotes(memInstB, id, project)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, n := range notes {
		if n.Name == name {
			return n.Body
		}
	}
	return ""
}

func (r *extRig) sync(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	release, err := r.f.h.exts.lock(ctx, memInstB, id)
	if err != nil {
		return err
	}
	defer release()
	e, err := r.f.mem.External(memInstB, id)
	if err != nil {
		return err
	}
	return r.f.h.extSync(ctx, e, extCycle)
}

// noKeys falha se raw (uma resposta à app) levar as chaves de e.
func noKeys(t *testing.T, what string, raw []byte, e memory.External) {
	t.Helper()
	if strings.Contains(string(raw), e.ReadToken) || strings.Contains(string(raw), e.EncKey) || strings.Contains(string(raw), "token") || strings.Contains(string(raw), "enc_key") {
		t.Fatalf("%s leva chaves: %s", what, raw)
	}
}

func TestMemSearchExternal(t *testing.T) {
	r := newExtRig(t)
	r.f.h.exts.now = r.f.h.conns.now
	q, gel := r.f.quote.ID, r.f.gel.ID
	v, err := r.add(map[string][]string{"*": {q}}, map[string]string{q: "local"})
	if err != nil {
		t.Fatal(err)
	}
	// O de-para mudou antes da descarga. O projeto desligado ainda está no espelho.
	e, err := r.f.mem.UpdateExternal(memInstB, v.ID, func(e *memory.External) error {
		e.Links["*"] = []string{gel}
		e.Names[gel] = "gel"
		e.Rev++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	search := func(lc *link.Conn, query string, external bool) []memHit {
		t.Helper()
		before := r.total.Load()
		var raw json.RawMessage
		if err := call(t, lc, "memory.search", map[string]any{"query": query, "external": external, "sessions": true}, &raw, nil); err != nil {
			t.Fatal(err)
		}
		noKeys(t, "memory.search", raw, e)
		var hits []memHit
		if err := json.Unmarshal(raw, &hits); err != nil || r.total.Load() != before {
			t.Fatalf("procura local: %s, %v", raw, err)
		}
		return hits
	}
	const query = "COTAÇÕES lotes"
	if len(search(r.ws, query, false)) != 0 || len(search(r.ws, "cotações ausente", true)) != 0 || len(search(r.ws, "docs", true)) != 0 {
		t.Fatal("resultado sem todas as palavras, sem espelho ou para uma app antiga")
	}
	if hits := search(r.lc, query, true); len(hits) != 1 || hits[0].External != nil {
		t.Fatalf("a ALS só devia ver a nota própria: %+v", hits)
	}
	hits := search(r.ws, query, true)
	if len(hits) != 1 || hits[0].Project != q || hits[0].Note.Name != "lotes" || hits[0].Note.Body != "" || hits[0].External == nil {
		t.Fatalf("espelho: %+v", hits)
	}
	if s := hits[0].External; s.ID != v.ID || s.Alias != "als" || s.Local != "local" || s.State != memory.ExtCurrent || !s.Checked.Equal(e.Checked) {
		t.Fatalf("origem: %+v", s)
	}
	if err := call(t, r.lc, "memory.conn.revoke", map[string]string{"id": v.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	r.visit(1)
	var read struct {
		memory.Note
		External extNoteSource
	}
	if err := call(t, r.ws, "memory.ext.read", map[string]string{"id": v.ID, "project": q, "name": "lotes"}, &read, nil); err != nil {
		t.Fatal(err)
	}
	s := read.External
	if s.State != memory.ExtFrozen || s.Reason != memory.ExtFrozenRevoked || !s.FrozenAt.Equal(r.clock) || read.Body != "cotações em lote" {
		t.Fatalf("leitura após revogação: %+v", read)
	}
	if hits := search(r.ws, query, true); len(hits) != 1 || hits[0].External == nil || *hits[0].External != s {
		t.Fatalf("procura congelada: %+v", hits)
	}
	r.checkSources("s-alheio")
}

func TestMemSearchExternalLimit(t *testing.T) {
	r := newExtRig(t)
	for i := range 50 {
		r.note(memory.Company(), fmt.Sprintf("nota-%02d", i), "comum cinquenta")
	}
	r.note(memory.ProjectScope(r.f.gel.ID), "extra", "comum")
	r.tick(5 * time.Minute)
	gel := r.f.gel.ID
	if _, err := r.add(map[string][]string{"*": {"empresa", gel}}, map[string]string{gel: "gel"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.f.mem.Create(memInstB, memory.Company(), memory.Note{Name: "minha", Type: "reference", Description: "minha", Body: "comum cinquenta"}, memUser); err != nil {
		t.Fatal(err)
	}
	for query, cut := range map[string]bool{"comum": true, "cinquenta": false} {
		var hits []memHit
		if err := call(t, r.ws, "memory.search", map[string]any{"query": query, "external": true}, &hits, nil); err != nil {
			t.Fatal(err)
		}
		if len(hits) != 51 || hits[0].Note.Name != "minha" || hits[0].External != nil {
			t.Fatalf("%s: esperava uma nota própria e 50 externas, recebi %d", query, len(hits))
		}
		for i, hit := range hits {
			if (hit.External != nil) != (i > 0) || hit.ExternalTruncated != (cut && i == 50) {
				t.Fatalf("%s, resultado %d: %+v", query, i, hit)
			}
		}
	}
}

func TestExtProbe(t *testing.T) {
	r := newExtRig(t)
	var p struct {
		ID, Name string
		Seq      uint64
		Projects []extProjView
		Added    string
		Own      bool
	}
	if err := call(t, r.ws, "memory.ext.probe", map[string]string{"link": r.link, "password": syncPW}, &p, nil); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{memshare.CompanyProject: "empresa", r.f.gel.ID: "gelcore", r.f.quote.ID: "quote", r.f.outro.ID: "outro"}
	if p.Name != "ALS" || p.Seq != 1 || len(p.Projects) != len(want) || p.Own || p.Added != "" {
		t.Fatalf("probe: %+v", p)
	}
	for _, pr := range p.Projects {
		if want[pr.ID] != pr.Suggest {
			t.Errorf("sugestão de %s: %q", pr.Name, pr.Suggest)
		}
	}
	// A ALS a ver o seu próprio conector.
	if err := call(t, r.lc, "memory.ext.probe", map[string]string{"link": r.link, "password": syncPW}, &p, nil); err != nil || !p.Own {
		t.Fatalf("o próprio: %v %v", p.Own, err)
	}
	for what, req := range map[string]map[string]string{
		"password errada": {"link": r.link, "password": "outra password longa"},
		"link":            {"link": "https://relay/s/abc", "password": syncPW},
		"sem password":    {"link": r.link},
	} {
		if err := call(t, r.ws, "memory.ext.probe", req, nil, nil); err == nil {
			t.Errorf("%s: aceite", what)
		}
	}
}

func TestExtAdd(t *testing.T) {
	r := newExtRig(t)
	mine := r.f.alheio.ID
	gel := r.f.gel.ID
	// Pedidos inválidos: nada fica.
	for what, req := range map[string][2]any{
		"sem nome local":      {map[string][]string{mine: {gel}}, map[string]string{}},
		"nome local inválido": {map[string][]string{mine: {gel}}, map[string]string{gel: "Gel Core"}},
		"nome empresa":        {map[string][]string{mine: {gel}}, map[string]string{gel: "empresa"}},
		"projeto da ALS":      {map[string][]string{gel: {gel}}, map[string]string{gel: "gelcore"}},
		"externo que não há":  {map[string][]string{mine: {"abc"}}, map[string]string{"abc": "abc"}},
	} {
		if _, err := r.add(req[0].(map[string][]string), req[1].(map[string]string)); err == nil {
			t.Errorf("%s: aceite", what)
		}
	}
	if es, _ := r.f.mem.Externals(memInstB); len(es) != 0 {
		t.Fatal("ficou uma memória externa de um pedido inválido")
	}

	var rawAdd json.RawMessage
	if err := call(t, r.ws, "memory.ext.add", map[string]any{"link": r.link, "password": syncPW, "alias": "als",
		"links": map[string][]string{mine: {gel}, memory.ExtAll: {memshare.CompanyProject}}, "names": map[string]string{gel: "gelcore"}}, &rawAdd, nil); err != nil {
		t.Fatal(err)
	}
	var v extView
	json.Unmarshal(rawAdd, &v)
	noKeys(t, "add", rawAdd, r.ext(v.ID))
	if v.Alias != "als" || v.Seq != 1 || v.Error != "" || v.Name != "ALS" {
		t.Fatalf("adicionada: %+v", v)
	}
	copied := map[string]int{}
	for _, p := range v.Projects {
		if p.Mirrored {
			copied[p.Local] = p.Copied
		}
	}
	if len(copied) != 2 || copied["gelcore"] != 1 || copied["empresa"] != 1 {
		t.Fatalf("espelho: %v", copied)
	}
	if r.body(v.ID, gel, "docs") != "C:\\docs" || r.body(v.ID, memshare.CompanyProject, "regras") != "R" {
		t.Fatal("o espelho não tem as notas")
	}
	// Só os ligados: o QUOTE não foi descarregado.
	if _, _, err := r.f.mem.ExternalNotes(memInstB, v.ID, r.f.quote.ID); err == nil {
		t.Fatal("descarregou um projeto não ligado")
	}

	// A lista não leva chaves; a ALS não a vê; adicionar de novo é recusado.
	var raw json.RawMessage
	if err := call(t, r.ws, "memory.ext.list", nil, &raw, nil); err != nil {
		t.Fatal(err)
	}
	noKeys(t, "list", raw, r.ext(v.ID))
	if !strings.Contains(string(raw), `"als"`) {
		t.Fatalf("lista: %s", raw)
	}
	var rawProbe json.RawMessage
	if err := call(t, r.ws, "memory.ext.probe", map[string]string{"link": r.link, "password": syncPW}, &rawProbe, nil); err != nil {
		t.Fatal(err)
	}
	noKeys(t, "probe", rawProbe, r.ext(v.ID))
	if es, _ := r.f.mem.Externals(memInstA); len(es) != 0 {
		t.Fatal("a ALS vê a memória externa da WS")
	}
	if _, err := r.add(map[string][]string{mine: {gel}}, map[string]string{gel: "gelcore"}); err == nil {
		t.Fatal("adicionou duas vezes")
	}
	// A ALS não adiciona o que ela própria partilha.
	if err := call(t, r.lc, "memory.ext.add", map[string]any{"link": r.link, "password": syncPW, "alias": "eu",
		"links": map[string][]string{gel: {gel}}, "names": map[string]string{gel: "gel"}}, nil, nil); err == nil {
		t.Fatal("adicionou o próprio conector")
	}
}

func TestExtSetLinks(t *testing.T) {
	r := newExtRig(t)
	mine, gel, quote := r.f.alheio.ID, r.f.gel.ID, r.f.quote.ID
	v, err := r.add(map[string][]string{mine: {gel}}, map[string]string{gel: "gelcore"})
	if err != nil {
		t.Fatal(err)
	}
	// Ligar o QUOTE: um só pedido (o pacote dele), com o manifesto guardado.
	r.total.Store(0)
	set := func(links map[string][]string, names map[string]string) (extView, error) {
		var out extView
		err := call(t, r.ws, "memory.ext.setLinks", map[string]any{"id": v.ID, "links": links, "names": names}, &out, nil)
		return out, err
	}
	var rawSet json.RawMessage
	if err := call(t, r.ws, "memory.ext.setLinks", map[string]any{"id": v.ID, "links": map[string][]string{mine: {gel, quote}},
		"names": map[string]string{quote: "cotacoes", gel: "outro-nome"}}, &rawSet, nil); err != nil {
		t.Fatal(err)
	}
	noKeys(t, "setLinks", rawSet, r.ext(v.ID))
	if n := r.total.Load(); n != 1 {
		t.Fatalf("pedidos ao ligar: %d", n)
	}
	e := r.ext(v.ID)
	if e.Names[gel] != "gelcore" || e.Names[quote] != "cotacoes" || e.Rev != 2 || len(e.Mirror) != 2 {
		t.Fatalf("depois de ligar: %+v %d %d", e.Names, e.Rev, len(e.Mirror))
	}
	if r.body(v.ID, quote, "lotes") != "cotações em lote" {
		t.Fatal("o QUOTE não foi descarregado")
	}
	// Desligar o GelCore: sem pedidos; sai do espelho; o nome local fica.
	r.total.Store(0)
	if _, err := set(map[string][]string{mine: {quote}}, nil); err != nil {
		t.Fatal(err)
	}
	e = r.ext(v.ID)
	if r.total.Load() != 0 || len(e.Mirror) != 1 || e.Names[gel] != "gelcore" {
		t.Fatalf("depois de desligar: %d pedidos, %d no espelho", r.total.Load(), len(e.Mirror))
	}
	if gs, _ := os.ReadDir(filepath.Join(r.f.mem.Root(), "instances", extInstKey(t), "external", v.ID, "mirror")); len(gs) != 1 {
		t.Fatalf("gerações: %d", len(gs))
	}
	// Ligar de novo: volta a descarregar só ele, com o mesmo nome.
	if out, err := set(map[string][]string{mine: {quote, gel}}, nil); err != nil || len(r.ext(v.ID).Mirror) != 2 || out.Error != "" {
		t.Fatalf("ligar de novo: %v %q", err, out.Error)
	}
	// Projeto da ALS, ou externo desconhecido: recusado.
	if _, err := set(map[string][]string{gel: {quote}}, nil); err == nil {
		t.Fatal("ligou a um projeto de outra instância")
	}
}

func extInstKey(t *testing.T) string {
	k, err := memory.InstanceKey(memInstB)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestExtSyncNewGeneration(t *testing.T) {
	r := newExtRig(t)
	mine, gel, quote := r.f.alheio.ID, r.f.gel.ID, r.f.quote.ID
	v, err := r.add(map[string][]string{mine: {gel, quote}}, map[string]string{gel: "gelcore", quote: "quote"})
	if err != nil {
		t.Fatal(err)
	}
	// Nada mudou: o manifesto responde 304.
	r.total.Store(0)
	if err := r.sync(v.ID); err != nil || r.total.Load() != 1 {
		t.Fatalf("304: %v, %d pedidos", err, r.total.Load())
	}
	// A ALS muda uma nota do GelCore: manifesto e só esse pacote.
	r.note(memory.ProjectScope(gel), "docs", "D:\\docs")
	r.tick(5 * time.Minute)
	r.total.Store(0)
	if err := r.sync(v.ID); err != nil {
		t.Fatal(err)
	}
	if e := r.ext(v.ID); e.Seq != 2 || r.total.Load() != 2 || r.body(v.ID, gel, "docs") != "D:\\docs" || r.body(v.ID, quote, "lotes") != "cotações em lote" {
		t.Fatalf("geração 2: seq %d, %d pedidos", e.Seq, r.total.Load())
	}

	// Uma geração mais baixa do que a já vista é recusada; a cópia fica.
	if _, err := r.f.mem.UpdateExternal(memInstB, v.ID, func(x *memory.External) error { x.Seq = 99; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := r.sync(v.ID); err == nil || !strings.Contains(r.ext(v.ID).Error, "anterior") {
		t.Fatalf("geração anterior: %v %q", err, r.ext(v.ID).Error)
	}
	if r.body(v.ID, gel, "docs") != "D:\\docs" {
		t.Fatal("a cópia mudou")
	}
}

// Remover (ou remover e adicionar de novo) durante uma descarga: a descarga
// antiga não repõe nada.
func TestExtRemoveDuringSync(t *testing.T) {
	r := newExtRig(t)
	mine, gel := r.f.alheio.ID, r.f.gel.ID
	v, err := r.add(map[string][]string{mine: {gel}}, map[string]string{gel: "gelcore"})
	if err != nil {
		t.Fatal(err)
	}
	for i, readd := range []bool{false, true} {
		body := fmt.Sprintf("%c:\\docs", 'D'+i)
		r.note(memory.ProjectScope(gel), "docs", body)
		r.tick(5 * time.Minute)
		arrived, gate := make(chan struct{}), make(chan struct{})
		r.onReq = func(k string) {
			if k == "blob" {
				close(arrived)
				<-gate
			}
		}
		done := make(chan error)
		go func() { done <- r.sync(v.ID) }()
		select {
		case <-arrived:
		case err := <-done:
			t.Fatalf("a descarga acabou sem pedir o pacote: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("o pedido do pacote não chegou")
		}
		if err := call(t, r.ws, "memory.ext.remove", map[string]string{"id": v.ID}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if readd {
			r.onReq = nil
			nv, err := r.add(map[string][]string{mine: {gel}}, map[string]string{gel: "gelcore"})
			if err != nil {
				t.Fatal(err)
			}
			// Sem a vez (a descarga antiga tem-na): fica com o manifesto,
			// o GelCore por descarregar (não desaparecido), e o de-para muda.
			if len(nv.Projects) == 0 || nv.Seq == 0 || !slices.ContainsFunc(nv.Projects, func(p extProjView) bool { return p.ID == gel && p.Pending && !p.Gone }) {
				t.Fatalf("adicionada sem a vez: %+v", nv)
			}
			r.mode.Store(rigDown) // a descarga antiga falha: não escreve o erro na nova
		}
		close(gate)
		err := <-done
		r.onReq = nil
		r.mode.Store(rigUp)
		if readd && r.ext(v.ID).Error != "" {
			t.Fatalf("a descarga antiga escreveu na nova: %q", r.ext(v.ID).Error)
		}
		switch {
		case !errors.Is(err, memory.ErrExtChanged):
			t.Fatalf("removida (adicionada de novo: %v): %v", readd, err)
		}
		es, _ := r.f.mem.Externals(memInstB)
		if !readd && len(es) != 0 {
			t.Fatal("reapareceu")
		}
		if readd && len(r.ext(v.ID).Mirror) != 0 {
			t.Fatal("a descarga antiga promoveu na adicionada de novo")
		}
		if readd {
			if err := r.sync(v.ID); err != nil {
				t.Fatal(err)
			}
		}
		if readd && (len(es) != 1 || r.body(v.ID, gel, "docs") != body || len(r.ext(v.ID).Mirror) != 1) {
			t.Fatalf("adicionada de novo: %+v", es)
		}
		if m, _ := filepath.Glob(filepath.Join(r.f.mem.Root(), "tmp", "ext-*")); len(m) != 0 {
			t.Fatal("ficaram gerações em preparação")
		}
		if !readd {
			if _, err := r.add(map[string][]string{mine: {gel}}, map[string]string{gel: "gelcore"}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A ALS e a WS partilham uma com a outra, com o mesmo alias: nada se mistura.
func TestExtSameAliasTwoInstances(t *testing.T) {
	r := newExtRig(t)
	r.f.mem.Create(memInstB, memory.ProjectScope(r.f.alheio.ID), memory.Note{Name: "docs", Description: "docs", Type: "reference", Body: "da WS"}, memory.Origin{Author: "user"})
	var ws connCreated
	if err := call(t, r.ws, "memory.conn.create", map[string]any{"name": "WS", "projects": []string{r.f.alheio.ID}, "password": syncPW}, &ws, nil); err != nil {
		t.Fatal(err)
	}
	r.tick(0)
	gel, archi := r.f.gel.ID, r.f.alheio.ID
	a, err := r.add(map[string][]string{archi: {gel}}, map[string]string{gel: "gel"})
	if err != nil {
		t.Fatal(err)
	}
	var b extView
	if err := call(t, r.lc, "memory.ext.add", map[string]any{"link": ws.Link, "password": syncPW, "alias": "als",
		"links": map[string][]string{gel: {archi}}, "names": map[string]string{archi: "gel"}}, &b, nil); err != nil {
		t.Fatal(err)
	}
	notesA, _, _ := r.f.mem.ExternalNotes(memInstA, b.ID, archi)
	notesB, _, _ := r.f.mem.ExternalNotes(memInstB, a.ID, gel)
	if len(notesA) != 1 || notesA[0].Body != "da WS" || len(notesB) != 1 || notesB[0].Body != "C:\\docs" {
		t.Fatalf("misturou: %v / %v", notesA, notesB)
	}
	if _, _, err := r.f.mem.ExternalNotes(memInstA, a.ID, gel); err == nil {
		t.Fatal("a ALS leu a memória externa da WS")
	}
}

// Sem --memory, os métodos respondem com um erro (sem cair) e sem rede.
func TestExtNoMemory(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lc := dialHub(t, New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}}), memInstA)
	for _, m := range []string{"memory.ext.probe", "memory.ext.add", "memory.ext.list", "memory.ext.remove", "memory.ext.setLinks", "memory.ext.sync"} {
		if err := call(t, lc, m, map[string]string{"id": strings.Repeat("a", 32), "link": "https://x/m/" + strings.Repeat("a", 32) + "#x"}, nil, nil); err == nil {
			t.Errorf("%s sem memória: aceite", m)
		}
	}
}

// Uma descarga que falha depois de o manifesto chegar: a sequência fica
// guardada (nunca recua), o projeto fica por descarregar, e a seguinte
// (mesmo depois de reiniciar) conclui com o manifesto guardado.
func TestExtFailedDownloadKeepsSeq(t *testing.T) {
	r := newExtRig(t)
	mine, gel := r.f.alheio.ID, r.f.gel.ID
	v, err := r.add(map[string][]string{mine: {gel}}, map[string]string{gel: "gelcore"})
	if err != nil {
		t.Fatal(err)
	}
	r.note(memory.ProjectScope(gel), "docs", "D:\\docs")
	r.tick(5 * time.Minute)
	r.onReq = func(k string) {
		if k == "blob" {
			r.mode.Store(rigDown)
		}
	}
	if err := r.sync(v.ID); err == nil {
		t.Fatal("a descarga não falhou")
	}
	r.onReq = nil
	r.mode.Store(rigUp)
	e := r.ext(v.ID)
	if e.Seq != 2 || e.MirrorSeq != 1 || e.Error == "" || r.body(v.ID, gel, "docs") != "C:\\docs" {
		t.Fatalf("depois da falha: seq %d, espelho %d, erro %q", e.Seq, e.MirrorSeq, e.Error)
	}
	if pv := extViewOf(e); !slices.ContainsFunc(pv.Projects, func(p extProjView) bool { return p.ID == gel && p.Pending }) {
		t.Fatalf("vista: %+v", pv.Projects)
	}
	// Desligar tudo é só local: não apaga o erro nem inventa uma verificação.
	set := func(links map[string][]string) {
		t.Helper()
		if err := call(t, r.ws, "memory.ext.setLinks", map[string]any{"id": v.ID, "links": links}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	r.total.Store(0)
	set(map[string][]string{})
	if x := r.ext(v.ID); x.Error != e.Error || !x.Checked.Equal(e.Checked) || len(x.Mirror) != 0 || r.total.Load() != 0 {
		t.Fatalf("desligar: erro %q, verificado %v, %d pedidos", x.Error, x.Checked, r.total.Load())
	}
	// Depois de reiniciar, ligar de novo descarrega com o manifesto guardado
	// (só o pacote): o relay respondeu, o erro sai.
	r.restart()
	r.ws = dialHub(t, r.f.h, memInstB)
	set(map[string][]string{mine: {gel}})
	if e := r.ext(v.ID); e.MirrorSeq != 2 || e.Error != "" || r.body(v.ID, gel, "docs") != "D:\\docs" || r.total.Load() != 1 {
		t.Fatalf("depois: espelho %d, erro %q, %d pedidos", e.MirrorSeq, e.Error, r.total.Load())
	}
	r.total.Store(0)
	if err := r.sync(v.ID); err != nil || r.total.Load() != 1 {
		t.Fatalf("304: %v, %d pedidos", err, r.total.Load())
	}
}

// Um setLinks que espera pela vez enquanto a memória é removida e
// adicionada de novo não se aplica à adição nova.
func TestExtSetLinksEpoch(t *testing.T) {
	r := newExtRig(t)
	mine, gel, quote := r.f.alheio.ID, r.f.gel.ID, r.f.quote.ID
	v, err := r.add(map[string][]string{mine: {gel}}, map[string]string{gel: "gelcore"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := r.f.h.exts.lock(context.Background(), memInstB, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.ws.Call(context.Background(), "memory.ext.setLinks", []byte(`{"id":"`+v.ID+`","links":{"`+mine+`":["`+quote+`"]},"names":{"`+quote+`":"quote"}}`), nil)
		done <- err
	}()
	time.Sleep(200 * time.Millisecond) // o setLinks leu e espera pela vez
	if err := call(t, r.ws, "memory.ext.remove", map[string]string{"id": v.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.add(map[string][]string{mine: {gel}}, map[string]string{gel: "gelcore"}); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-done; err == nil {
		t.Fatal("o setLinks antigo aplicou-se à adição nova")
	}
	if e := r.ext(v.ID); e.Rev != 1 || len(e.Links[mine]) != 1 || e.Links[mine][0] != gel {
		t.Fatalf("a adição nova mudou: %+v rev %d", e.Links, e.Rev)
	}
}

// O mesmo conector, com o mesmo alias, em duas instâncias: de-para e
// espelhos à parte; remover numa não toca na outra.
func TestExtSameConnectorTwoInstances(t *testing.T) {
	r := newExtRig(t)
	const memInstC = "cccccccc-0000-4000-8000-000000000003"
	prov, _ := r.f.st.CreateProject("Prov", "", memInstC)
	r.f.mem.Create(memInstC, memory.ProjectScope(prov.ID), memory.Note{Name: "docs", Description: "docs", Type: "reference", Body: "de C"}, memory.Origin{Author: "user"})
	lcC := dialHub(t, r.f.h, memInstC)
	var c connCreated
	if err := call(t, lcC, "memory.conn.create", map[string]any{"name": "C", "projects": []string{prov.ID}, "password": syncPW}, &c, nil); err != nil {
		t.Fatal(err)
	}
	r.tick(0)
	var a, b extView
	if err := call(t, r.lc, "memory.ext.add", map[string]any{"link": c.Link, "password": syncPW, "alias": "als",
		"links": map[string][]string{r.f.gel.ID: {prov.ID}}, "names": map[string]string{prov.ID: "prov"}}, &a, nil); err != nil {
		t.Fatal(err)
	}
	if err := call(t, r.ws, "memory.ext.add", map[string]any{"link": c.Link, "password": syncPW, "alias": "als",
		"links": map[string][]string{memory.ExtAll: {prov.ID}}, "names": map[string]string{prov.ID: "fornecedor"}}, &b, nil); err != nil {
		t.Fatal(err)
	}
	ea, _ := r.f.mem.External(memInstA, a.ID)
	eb, _ := r.f.mem.External(memInstB, b.ID)
	if a.ID != b.ID || ea.Names[prov.ID] != "prov" || eb.Names[prov.ID] != "fornecedor" || ea.Links[r.f.gel.ID] == nil || eb.Links[memory.ExtAll] == nil {
		t.Fatalf("misturou: %+v / %+v", ea.Names, eb.Names)
	}
	if err := call(t, r.lc, "memory.ext.remove", map[string]string{"id": a.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.f.mem.External(memInstA, a.ID); err == nil {
		t.Fatal("não saiu da ALS")
	}
	if n, _, err := r.f.mem.ExternalNotes(memInstB, b.ID, prov.ID); err != nil || len(n) != 1 || n[0].Body != "de C" {
		t.Fatalf("a WS perdeu a sua: %v", err)
	}
}

// TestExtOtherRelay: um link de outro relay dá um erro claro e não chega a
// ligar: o túnel precisa do token desse relay, e o hub só tem o do seu.
func TestExtOtherRelay(t *testing.T) {
	r := newExtRig(t)
	var hits atomic.Int32 // qualquer pedido, o upgrade incluído
	otherHub := relay.NewHub(relay.HubConfig{Token: memRelayToken})
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		otherHub.ServeHTTP(w, req)
	}))
	ts.Config = relay.HTTPServer(ts.Config.Handler)
	ts.StartTLS()
	defer ts.Close()
	sum := sha256.Sum256(ts.Certificate().Raw)
	other := &MemRelay{URL: strings.Replace(ts.URL, "https://", "wss://", 1), Pin: hex.EncodeToString(sum[:])}
	l, err := memshare.ParseLink(r.link)
	if err != nil {
		t.Fatal(err)
	}
	l.Relay = strings.Replace(other.URL, "wss://", "https://", 1)
	l.Pin = other.Pin
	for _, m := range []string{"memory.ext.probe", "memory.ext.add"} {
		err := call(t, r.ws, m, map[string]any{"link": l.String(), "password": syncPW, "alias": "fora"}, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "outro relay") {
			t.Fatalf("%s: %v", m, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("o hub falou com o outro relay")
	}
}
