package memory

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func reopen(t *testing.T, s *Store) *Store {
	t.Helper()
	s2, err := Open(s.root)
	if err != nil {
		t.Fatal(err)
	}
	return s2
}

func TestJournalRecordsEachAction(t *testing.T) {
	s := open(t)
	p := ProjectScope("p1")
	a := Origin{Session: "conv-a", Author: "claude"}
	b := Origin{Session: "conv-b", Author: "codex"}
	n, _ := s.Create(instA, p, note("x"), a)
	u := note("x")
	u.Body = "alterada"
	n2, err := s.Update(instA, p, u, n.Version, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delete(instA, p, "x", n2.Version, a); err != nil {
		t.Fatal(err)
	}
	all, err := s.Journal(instA, Filter{})
	if err != nil || len(all) != 3 {
		t.Fatalf("%d %v", len(all), err)
	}
	// Mais recentes primeiro.
	del, upd, cre := all[0], all[1], all[2]
	if cre.Action != ActCreate || cre.Version != n.Version || cre.Prev != nil {
		t.Fatalf("create: %+v", cre)
	}
	if upd.Action != ActUpdate || upd.PrevVersion != n.Version || upd.Prev == nil || upd.Prev.Body != "corpo de x" || upd.Version != n2.Version {
		t.Fatalf("update: %+v", upd)
	}
	if del.Action != ActDelete || del.Version != "" || del.Prev == nil || del.Prev.Body != "alterada" {
		t.Fatalf("delete: %+v", del)
	}
	// Uma nota tocada por duas conversas aparece nas duas.
	if got, _ := s.Journal(instA, Filter{Session: "conv-a"}); len(got) != 2 {
		t.Fatalf("conv-a: %d", len(got))
	}
	if got, _ := s.Journal(instA, Filter{Session: "conv-b"}); len(got) != 1 || got[0].Origin.Author != "codex" {
		t.Fatalf("conv-b: %+v", got)
	}
	if got, _ := s.Journal(instA, Filter{Scope: &p, Name: "x"}); len(got) != 3 {
		t.Fatalf("histórico da nota: %d", len(got))
	}
	c := Company()
	if got, _ := s.Journal(instA, Filter{Scope: &c}); len(got) != 0 {
		t.Fatalf("empresa: %d", len(got))
	}
}

func TestJournalSince(t *testing.T) {
	s := open(t)
	clock := time.Date(2026, 12, 16, 23, 30, 0, 0, time.Local)
	s.now = func() time.Time { return clock }
	s.Create(instA, Company(), note("ontem"), me)
	clock = clock.Add(time.Hour) // 00:30 do dia seguinte
	s.Create(instA, Company(), note("hoje"), me)
	midnight := time.Date(2026, 12, 17, 0, 0, 0, 0, time.Local)
	got, _ := s.Journal(instA, Filter{Since: midnight})
	if len(got) != 1 || got[0].Name != "hoje" {
		t.Fatalf("%+v", got)
	}
	// Outra instância não aparece.
	if got, _ := s.Journal("outra-instancia", Filter{Since: midnight}); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestJournalTruncatedLine(t *testing.T) {
	s := open(t)
	s.Create(instA, Company(), note("a"), me)
	key, _ := InstanceKey(instA)
	f, _ := os.OpenFile(s.journalPath(key), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"id":"meia","action":"cre`)
	f.Close()
	s2 := reopen(t, s)
	got, err := s2.Journal(instA, Filter{})
	if err != nil || len(got) != 1 || got[0].Name != "a" {
		t.Fatalf("%+v %v", got, err)
	}
	// A linha cortada saiu do ficheiro e as próximas ficam bem.
	s2.Create(instA, Company(), note("b"), me)
	if got, _ := s2.Journal(instA, Filter{}); len(got) != 2 {
		t.Fatalf("%d entradas", len(got))
	}
}

// Notas mudadas por fora do hub (à mão, ou uma falha entre gravar a nota e
// escrever no diário) ficam registadas como external ao reabrir.
func TestReconcileExternal(t *testing.T) {
	s := open(t)
	p := ProjectScope("p1")
	s.Create(instA, p, note("editada"), me)
	s.Create(instA, p, note("apagada"), me)
	key, _ := InstanceKey(instA)
	dir, _ := s.dir(key, p)
	edited := note("editada")
	edited.Body = "à mão"
	os.WriteFile(filepath.Join(dir, "editada.md"), edited.Encode(), 0o600)
	os.Remove(filepath.Join(dir, "apagada.md"))
	// Uma nota que apareceu sem passar pelo hub (como numa falha a meio).
	os.WriteFile(filepath.Join(dir, "nova.md"), note("nova").Encode(), 0o600)

	s2 := reopen(t, s)
	got, err := s2.Journal(instA, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	ext := map[string]Entry{}
	for _, e := range got {
		if e.Action == ActExternal {
			ext[e.Name] = e
		}
	}
	if len(ext) != 3 || ext["editada"].Version != VersionOf(edited.Encode()) || ext["apagada"].Version != "" || ext["nova"].PrevVersion != "" {
		t.Fatalf("%+v", ext)
	}
	// Reabrir outra vez não regista nada de novo.
	s3 := reopen(t, s2)
	again, _ := s3.Journal(instA, Filter{})
	if len(again) != len(got) {
		t.Fatalf("%d -> %d entradas", len(got), len(again))
	}
	// A versão do diário passa a ser a do disco: alterar com ela funciona.
	cur, _ := s3.Read(instA, p, "editada")
	if _, err := s3.Update(instA, p, note("editada"), cur.Version, me); err != nil {
		t.Fatal(err)
	}
}

func TestTrashAndRestore(t *testing.T) {
	s := open(t)
	p := ProjectScope("p1")
	n, _ := s.Create(instA, p, note("x"), me)
	s.Delete(instA, p, "x", n.Version, me)
	trash, err := s.Trash(instA)
	if err != nil || len(trash) != 1 || trash[0].Name != "x" {
		t.Fatalf("%+v %v", trash, err)
	}
	id := trash[0].ID
	// O nome voltou a ser usado: recuperar com o mesmo nome falha.
	s.Create(instA, p, note("x"), me)
	if _, err := s.Restore(instA, id, "", me); !errors.Is(err, ErrExists) {
		t.Fatalf("nome ocupado: %v", err)
	}
	r, err := s.Restore(instA, id, "x-recuperada", me)
	if err != nil || r.Body != "corpo de x" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.Restore(instA, "nao-existe", "", me); !errors.Is(err, ErrNotFound) {
		t.Fatalf("id desconhecido: %v", err)
	}
	// A nota "x" voltou a existir: deixou de estar no lixo.
	if trash, _ := s.Trash(instA); len(trash) != 0 {
		t.Fatalf("%+v", trash)
	}
}

func TestDeleteScopeAndRestore(t *testing.T) {
	s := open(t)
	p := ProjectScope("p1")
	s.Create(instA, p, note("a"), me)
	s.Create(instA, p, note("b"), me)
	s.Create(instA, Company(), note("c"), me)
	n, err := s.DeleteScope(instA, p, Origin{Author: "user"})
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if list, _ := s.List(instA, p); len(list) != 0 {
		t.Fatalf("%+v", list)
	}
	if list, _ := s.List(instA, Company()); len(list) != 1 {
		t.Fatal("apagou a empresa")
	}
	trash, _ := s.Trash(instA)
	if len(trash) != 2 {
		t.Fatalf("%+v", trash)
	}
	for _, e := range trash {
		if _, err := s.Restore(instA, e.ID, "", me); err != nil {
			t.Fatal(err)
		}
	}
	if list, _ := s.List(instA, p); len(list) != 2 {
		t.Fatalf("%+v", list)
	}
}

func TestAliasSession(t *testing.T) {
	s := open(t)
	s.Create(instA, Company(), note("a"), Origin{Session: "fork-1", Author: "claude"})
	if err := s.AliasSession(instA, "fork-1", "sess-real"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Journal(instA, Filter{Session: "sess-real"})
	if len(got) != 1 || got[0].Origin.Session != "sess-real" {
		t.Fatalf("%+v", got)
	}
	if all, _ := s.Journal(instA, Filter{}); len(all) != 1 {
		t.Fatalf("o alias apareceu no diário: %+v", all)
	}
	// Reabrir não acha que o alias é uma nota mudada por fora.
	s2 := reopen(t, s)
	if all, _ := s2.Journal(instA, Filter{}); len(all) != 1 {
		t.Fatalf("%+v", all)
	}
}
