package hub

import (
	"strings"
	"testing"
	"time"

	"app/internal/memory"
)

// O módulo Memória da app: criar, alterar, apagar, histórico, lixo,
// procurar e Por rever, sempre dentro da instância da ligação.
func TestMemoryRPC(t *testing.T) {
	f := newMemFixture(t)
	lc := dialHub(t, f.h, memInstA)
	ws := dialHub(t, f.h, memInstB)

	var info struct{ Enabled, External bool }
	if err := call(t, lc, "memory.info", nil, &info, nil); err != nil || !info.Enabled || !info.External {
		t.Fatalf("info %v %v", info, err)
	}

	// Criar na empresa (o utilizador escreve diretamente) e no projeto.
	var n memory.Note
	company := memory.Note{Name: "commits", Description: "commits sem #nº", Type: "feedback", Body: "nunca #1"}
	if err := call(t, lc, "memory.write", map[string]any{"note": company}, &n, nil); err != nil || n.Version == "" {
		t.Fatalf("%+v %v", n, err)
	}
	var pn memory.Note
	if err := call(t, lc, "memory.write", map[string]any{"project": f.gel.ID, "note": memory.Note{Name: "docs", Description: "documentação da .119", Type: "reference", Body: "C:\\git\\controller\\docs\\gel-119"}}, &pn, nil); err != nil {
		t.Fatal(err)
	}
	// Projeto de outra instância: recusado.
	if err := call(t, lc, "memory.list", map[string]any{"project": f.alheio.ID}, nil, nil); err == nil {
		t.Fatal("projeto de outra instância")
	}
	// A WS não vê a memória da ALS.
	var wsNotes []memory.Note
	if err := call(t, ws, "memory.list", nil, &wsNotes, nil); err != nil || len(wsNotes) != 0 {
		t.Fatalf("ws: %+v %v", wsNotes, err)
	}

	// Alterar exige a versão; versão velha dá conflito.
	company.Body = "nunca #1 nem #2"
	if err := call(t, lc, "memory.write", map[string]any{"note": company, "version": "velha"}, nil, nil); err == nil || !strings.Contains(err.Error(), "a nota mudou") {
		t.Fatalf("conflito: %v", err)
	}
	var n2 memory.Note
	if err := call(t, lc, "memory.write", map[string]any{"note": company, "version": n.Version}, &n2, nil); err != nil || n2.Body != company.Body {
		t.Fatalf("%+v %v", n2, err)
	}
	var read memory.Note
	if err := call(t, lc, "memory.read", map[string]any{"name": "commits"}, &read, nil); err != nil || read.Version != n2.Version {
		t.Fatalf("%+v %v", read, err)
	}

	// Histórico da nota e "Hoje".
	var hist []memory.Entry
	empty := ""
	if err := call(t, lc, "memory.journal", map[string]any{"project": &empty, "name": "commits"}, &hist, nil); err != nil || len(hist) != 2 || hist[0].Action != memory.ActUpdate {
		t.Fatalf("hist %+v %v", hist, err)
	}
	midnight := time.Now().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	var today []memory.Entry
	if err := call(t, lc, "memory.journal", map[string]any{"since": midnight}, &today, nil); err != nil || len(today) != 3 {
		t.Fatalf("hoje %+v %v", today, err)
	}
	var wsToday []memory.Entry
	if err := call(t, ws, "memory.journal", map[string]any{"since": midnight}, &wsToday, nil); err != nil || len(wsToday) != 0 {
		t.Fatalf("ws hoje %+v %v", wsToday, err)
	}

	// Procurar em todos os scopes da instância.
	var hits []memHit
	if err := call(t, lc, "memory.search", map[string]any{"query": "GEL-119 docs"}, &hits, nil); err != nil || len(hits) != 1 || hits[0].Project != f.gel.ID {
		t.Fatalf("procura %+v %v", hits, err)
	}
	if err := call(t, ws, "memory.search", map[string]any{"query": "gel"}, &hits, nil); err != nil || len(hits) != 0 {
		t.Fatalf("procura ws %+v %v", hits, err)
	}

	// Apagar vai para o lixo, e recupera-se.
	if err := call(t, lc, "memory.delete", map[string]any{"project": f.gel.ID, "name": "docs", "version": pn.Version}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var trash []memory.Entry
	if err := call(t, lc, "memory.trash", nil, &trash, nil); err != nil || len(trash) != 1 {
		t.Fatalf("lixo %+v %v", trash, err)
	}
	var back memory.Note
	if err := call(t, lc, "memory.restore", map[string]any{"id": trash[0].ID}, &back, nil); err != nil || back.Name != "docs" {
		t.Fatalf("recuperar %+v %v", back, err)
	}

	// Por rever: a proposta de um modelo, editada, mudada de scope e aceite;
	// outra rejeitada; aceitar todas.
	o := memory.Origin{Session: "s-gel", Author: "claude"}
	p1, _ := f.mem.Propose(memInstA, memory.Proposal{Scope: memory.Company(), Action: memory.ActCreate, Note: memory.Note{Name: "vpn", Description: "vpn da ALS", Type: "reference", Body: "x"}, Origin: o})
	p2, _ := f.mem.Propose(memInstA, memory.Proposal{Scope: memory.Company(), Action: memory.ActCreate, Note: memory.Note{Name: "lixo", Description: "não interessa", Type: "project", Body: "x"}, Origin: o})
	f.mem.Propose(memInstA, memory.Proposal{Scope: memory.Company(), Action: memory.ActCreate, Note: memory.Note{Name: "fuso", Description: "o hub usa a hora local", Type: "project", Body: "x"}, Origin: o})
	var props []memory.Proposal
	if err := call(t, lc, "memory.review.list", map[string]any{"status": memory.Pending}, &props, nil); err != nil || len(props) != 3 {
		t.Fatalf("propostas %+v %v", props, err)
	}
	if err := call(t, ws, "memory.review.list", map[string]any{"status": memory.Pending}, &props, nil); err != nil || len(props) != 0 {
		t.Fatalf("propostas ws %+v %v", props, err)
	}
	var ed memory.Proposal
	if err := call(t, lc, "memory.review.edit", map[string]any{"id": p1.ID, "project": f.gel.ID, "note": memory.Note{Name: "vpn", Description: "vpn da .119", Type: "reference", Body: "y"}}, &ed, nil); err != nil || ed.Scope.Project != f.gel.ID {
		t.Fatalf("editar %+v %v", ed, err)
	}
	if err := call(t, lc, "memory.review.accept", map[string]any{"id": p1.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if v, err := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), "vpn"); err != nil || v.Body != "y" {
		t.Fatalf("%+v %v", v, err)
	}
	if err := call(t, lc, "memory.review.accept", map[string]any{"id": p1.ID}, nil, nil); err == nil {
		t.Fatal("aceite duas vezes")
	}
	if err := call(t, lc, "memory.review.reject", map[string]any{"id": p2.ID, "why": "ruído"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var all struct {
		Accepted int
		Failed   map[string]string
	}
	if err := call(t, lc, "memory.review.acceptAll", nil, &all, nil); err != nil || all.Accepted != 1 || len(all.Failed) != 0 {
		t.Fatalf("todas %+v %v", all, err)
	}
	if _, err := f.mem.Read(memInstA, memory.Company(), "fuso"); err != nil {
		t.Fatal(err)
	}

	// Uma proposta sobre uma nota que entretanto mudou: aceitar dá conflito,
	// e com "over" (a versão que quem aceita está a ver) substitui-a.
	base, _ := f.mem.Read(memInstA, memory.Company(), "fuso")
	stale := memory.Note{Name: "fuso", Description: "o hub usa UTC", Type: "project", Body: "proposta"}
	sp, err := f.mem.Propose(memInstA, memory.Proposal{Scope: memory.Company(), Action: memory.ActUpdate, Note: stale, Base: base.Version, Origin: o})
	if err != nil {
		t.Fatal(err)
	}
	now, err := f.mem.Update(memInstA, memory.Company(), memory.Note{Name: "fuso", Description: "o hub usa a hora local", Type: "project", Body: "entretanto"}, base.Version, memory.Origin{Author: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if err := call(t, lc, "memory.review.accept", map[string]any{"id": sp.ID}, nil, nil); err == nil || !strings.Contains(err.Error(), "mudou desde que foi lida") {
		t.Fatalf("aceitar sobre a nota mudada: %v", err)
	}
	if err := call(t, lc, "memory.review.accept", map[string]any{"id": sp.ID, "over": base.Version}, nil, nil); err == nil || !strings.Contains(err.Error(), "mudou desde que foi lida") {
		t.Fatalf("over com a versão antiga: %v", err)
	}
	if err := call(t, ws, "memory.review.accept", map[string]any{"id": sp.ID, "over": now.Version}, nil, nil); err == nil {
		t.Fatal("outra instância aceitou a proposta")
	}
	var over memory.Proposal
	if err := call(t, lc, "memory.review.accept", map[string]any{"id": sp.ID, "over": now.Version}, &over, nil); err != nil || over.Status != memory.Accepted {
		t.Fatalf("over com a versão atual: %+v %v", over, err)
	}
	if v, _ := f.mem.Read(memInstA, memory.Company(), "fuso"); v.Body != "proposta" {
		t.Fatalf("a nota ficou %q", v.Body)
	}

	// Sem instância não há memória; sem --memory também não.
	anon := dialHub(t, f.h, "")
	if err := call(t, anon, "memory.list", nil, nil, nil); err == nil {
		t.Fatal("sem instância")
	}
	plain := dialHub(t, New(Config{PSK: testPSK, Store: f.st, Backend: &fakeBackend{}}), memInstA)
	if err := call(t, plain, "memory.info", nil, &info, nil); err != nil || info.Enabled || info.External {
		t.Fatalf("sem --memory: %v %v", info, err)
	}
	if err := call(t, plain, "memory.list", nil, nil, nil); err == nil {
		t.Fatal("sem --memory")
	}
}
