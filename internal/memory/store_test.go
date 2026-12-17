package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const instA = "3fc2b86a-ef42-4cac-803a-a0bea30f9ec4"

var me = Origin{Session: "s1", Author: "user"}

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func note(name string) Note {
	return Note{Name: name, Description: "uma descrição", Type: "project", Body: "corpo de " + name}
}

func TestValidName(t *testing.T) {
	for _, bad := range []string{"", "..", `..\x`, "a/b", "a:b", "x.", "Memory", "MEMORY", "memory", "con", "nul", "com1", "lpt9", "-a", "a b", "ação", strings.Repeat("a", 65)} {
		if ValidName(bad) == nil {
			t.Errorf("ValidName(%q) aceitou", bad)
		}
	}
	for _, good := range []string{"a", "gel-119-docs", "0x", "com10", strings.Repeat("a", 64)} {
		if err := ValidName(good); err != nil {
			t.Errorf("ValidName(%q): %v", good, err)
		}
	}
}

func TestValidate(t *testing.T) {
	cases := map[string]func(*Note){
		"descrição vazia":     func(n *Note) { n.Description = "  " },
		"descrição com linha": func(n *Note) { n.Description = "a\nb" },
		"descrição longa":     func(n *Note) { n.Description = strings.Repeat("é", MaxDescription+1) },
		"tipo":                func(n *Note) { n.Type = "outro" },
		"corpo grande":        func(n *Note) { n.Body = strings.Repeat("x", MaxBody+1) },
	}
	for name, mut := range cases {
		n := note("x")
		mut(&n)
		if err := n.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	n := note("x")
	n.Description = strings.Repeat("é", MaxDescription)
	n.Body = strings.Repeat("x", MaxBody)
	if err := n.Validate(); err != nil {
		t.Errorf("no limite: %v", err)
	}
}

// Uma nota escrita pelo Claude Code (campos a mais em metadata) lê-se bem.
func TestDecodeClaudeCode(t *testing.T) {
	src := "---\r\nname: gel-119-docs\r\ndescription: \"pasta com setup e scripts\"\r\nmetadata:\r\n  type: reference\r\n  originSessionId: abc\r\n  modified: 2026-12-01\r\n---\r\n\r\nLinha 1\r\n\r\nLinha 2\r\n"
	n, err := Decode([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if n.Name != "gel-119-docs" || n.Description != "pasta com setup e scripts" || n.Type != "reference" || n.Body != "Linha 1\n\nLinha 2" {
		t.Fatalf("%+v", n)
	}
	if _, err := Decode([]byte("sem frontmatter")); err == nil {
		t.Fatal("aceitou sem frontmatter")
	}
	// Encode e Decode dão a mesma nota.
	m, err := Decode(n.Encode())
	if err != nil || m.Name != n.Name || m.Description != n.Description || m.Type != n.Type || m.Body != n.Body {
		t.Fatalf("ida e volta: %+v %v", m, err)
	}
}

func TestCreateReadUpdateDelete(t *testing.T) {
	s := open(t)
	p := ProjectScope("f8af3da85107")
	n, err := s.Create(instA, p, note("build"), me)
	if err != nil {
		t.Fatal(err)
	}
	if n.Version == "" || n.Body != "corpo de build" {
		t.Fatalf("%+v", n)
	}
	if _, err := s.Create(instA, p, note("build"), me); !errors.Is(err, ErrExists) {
		t.Fatalf("criar de novo: %v", err)
	}
	got, err := s.Read(instA, p, "build")
	if err != nil || got.Version != n.Version {
		t.Fatalf("%+v %v", got, err)
	}
	upd := note("build")
	upd.Body = "novo"
	if _, err := s.Update(instA, p, upd, "", me); !errors.Is(err, ErrInvalid) {
		t.Fatalf("sem versão: %v", err)
	}
	if _, err := s.Update(instA, p, upd, "velha", me); !errors.Is(err, ErrConflict) {
		t.Fatalf("versão errada: %v", err)
	}
	if got, _ := s.Read(instA, p, "build"); got.Body != "corpo de build" {
		t.Fatal("o conflito mudou a nota")
	}
	n2, err := s.Update(instA, p, upd, n.Version, me)
	if err != nil || n2.Version == n.Version {
		t.Fatalf("%+v %v", n2, err)
	}
	if _, err := s.Update(instA, p, note("outra"), n2.Version, me); !errors.Is(err, ErrNotFound) {
		t.Fatalf("alterar inexistente: %v", err)
	}
	if _, err := s.Delete(instA, p, "build", n.Version, me); !errors.Is(err, ErrConflict) {
		t.Fatalf("apagar com versão velha: %v", err)
	}
	old, err := s.Delete(instA, p, "build", n2.Version, me)
	if err != nil || old.Body != "novo" {
		t.Fatalf("%+v %v", old, err)
	}
	if _, err := s.Read(instA, p, "build"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("depois de apagar: %v", err)
	}
}

func TestListAndIndex(t *testing.T) {
	s := open(t)
	for _, name := range []string{"zeta", "alfa"} {
		if _, err := s.Create(instA, Company(), note(name), me); err != nil {
			t.Fatal(err)
		}
	}
	// Lixo na pasta não aparece.
	key, _ := InstanceKey(instA)
	dir := filepath.Join(s.root, "instances", key, "empresa")
	os.WriteFile(filepath.Join(dir, "Mau Nome.md"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "solto.md"), []byte("sem frontmatter"), 0o600)
	os.WriteFile(filepath.Join(dir, "x.txt"), []byte("x"), 0o600)
	list, err := s.List(instA, Company())
	if err != nil || len(list) != 2 || list[0].Name != "alfa" || list[0].Body != "" || list[0].Version == "" {
		t.Fatalf("%+v %v", list, err)
	}
	if got := Index(list); got != "- alfa — uma descrição\n- zeta — uma descrição\n" {
		t.Fatalf("%q", got)
	}
	if list, err := s.List(instA, ProjectScope("vazio")); err != nil || len(list) != 0 {
		t.Fatalf("projeto sem notas: %v %v", list, err)
	}
}

func TestInstances(t *testing.T) {
	s := open(t)
	if _, err := s.Create("", Company(), note("a"), me); !errors.Is(err, ErrNoInstance) {
		t.Fatalf("instância vazia: %v", err)
	}
	if _, err := s.List("", Company()); !errors.Is(err, ErrNoInstance) {
		t.Fatalf("instância vazia: %v", err)
	}
	// Códigos que só diferem em maiúsculas ficam separados.
	if _, err := s.Create("ABCDEFGH", Company(), note("a"), me); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read("abcdefgh", Company(), "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("maiúsculas partilharam a memória: %v", err)
	}
	// Projeto com id inválido não chega a um caminho.
	if _, err := s.Create(instA, ProjectScope(`..\x`), note("a"), me); !errors.Is(err, ErrInvalid) {
		t.Fatalf("projeto inválido: %v", err)
	}
	// Empresa e projeto são memórias diferentes.
	if _, err := s.Create(instA, Company(), note("a"), me); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(instA, ProjectScope("p1"), "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empresa e projeto misturados: %v", err)
	}
}

func TestParallelCreates(t *testing.T) {
	s := open(t)
	p := ProjectScope("p1")
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.Create(instA, p, note(fmt.Sprintf("n%02d", i)), me)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if list, _ := s.List(instA, p); len(list) != 20 {
		t.Fatalf("%d notas", len(list))
	}
}

// Duas alterações a partir da mesma versão: uma passa, a outra é recusada.
func TestSameVersionRace(t *testing.T) {
	s := open(t)
	p := ProjectScope("p1")
	n, _ := s.Create(instA, p, note("x"), me)
	var wg sync.WaitGroup
	res := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			u := note("x")
			u.Body = fmt.Sprint("versão ", i)
			_, err := s.Update(instA, p, u, n.Version, me)
			res <- err
		}(i)
	}
	wg.Wait()
	close(res)
	ok, conflict := 0, 0
	for err := range res {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrConflict):
			conflict++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("ok=%d conflito=%d", ok, conflict)
	}
}

// Leituras e escritas em paralelo nunca veem um ficheiro a meio nem falham.
func TestReadersDuringWrites(t *testing.T) {
	s := open(t)
	p := ProjectScope("p1")
	n, _ := s.Create(instA, p, note("x"), me)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				got, err := s.Read(instA, p, "x")
				if err != nil || !strings.HasPrefix(got.Body, "corpo") {
					t.Errorf("leitura: %+v %v", got, err)
					return
				}
			}
		}()
	}
	for i := 0; i < 300; i++ {
		u := note("x")
		u.Body = fmt.Sprint("corpo ", i)
		var err error
		if n, err = s.Update(instA, p, u, n.Version, me); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
}

// Um processo de fora com a nota aberta atrasa a escrita mas não a faz falhar.
func TestRenameWhileOpenOutside(t *testing.T) {
	s := open(t)
	p := ProjectScope("p1")
	n, _ := s.Create(instA, p, note("x"), me)
	key, _ := InstanceKey(instA)
	path, _ := s.notePath(key, p, "x")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(60 * time.Millisecond)
		f.Close()
	}()
	u := note("x")
	u.Body = "depois"
	if _, err := s.Update(instA, p, u, n.Version, me); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Read(instA, p, "x"); got.Body != "depois" {
		t.Fatalf("%q", got.Body)
	}
}
