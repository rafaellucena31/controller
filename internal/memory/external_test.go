package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newExt(alias string) External {
	return External{ID: hexN(16), Alias: alias, Name: "ALS", Relay: "https://relay.exemplo", Pin: hexN(32),
		EncKey: hexN(32), ReadToken: hexN(32)}
}

// stage prepara uma geração com um projeto e uma nota.
func stage(t *testing.T, s *Store, project, body string) (*ExtStaging, ExtProject) {
	t.Helper()
	g, err := s.NewExtStaging()
	if err != nil {
		t.Fatal(err)
	}
	sum := hexN(32)
	n := Note{Name: "docs", Description: "onde estão", Type: "reference", Body: body, Version: hexN(8)}
	if err := g.Put(project, sum, []Note{n}, []ExtRejected{{Name: "x", Reason: "nome repetido"}}); err != nil {
		t.Fatal(err)
	}
	return g, ExtProject{ID: project, Name: "GelCore", Sum: sum, Notes: 1, Rejected: 1, Size: 10}
}

func gens(t *testing.T, s *Store, inst, id string) []string {
	t.Helper()
	key, _ := InstanceKey(inst)
	ents, _ := os.ReadDir(filepath.Join(s.instDir(key), externalDir, id, extMirrorDir))
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func stagingLeft(s *Store) int {
	m, _ := filepath.Glob(filepath.Join(s.root, "tmp", "ext-*"))
	return len(m)
}

func TestExternals(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const als, ws = "ALS-1", "WS-1"
	e := newExt("als")
	e.Links = map[string][]string{"abc123": {"gel"}, ExtAll: {ExtCompany}}
	e.Names = map[string]string{"gel": "gelcore", ExtCompany: ExtCompany}
	got, err := s.AddExternal(ws, e)
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch == "" || got.Rev != 1 || got.Instance != ws {
		t.Fatalf("adicionada: %+v", got)
	}
	// O mesmo conector, ou o mesmo alias, na mesma instância: recusado.
	if _, err := s.AddExternal(ws, e); err == nil {
		t.Fatal("o mesmo conector duas vezes")
	}
	other := newExt("als")
	if _, err := s.AddExternal(ws, other); err == nil {
		t.Fatal("alias repetido")
	}
	// Noutra instância, o mesmo alias e o mesmo conector não se misturam.
	if _, err := s.AddExternal(als, e); err != nil {
		t.Fatal(err)
	}
	if es, _ := s.Externals(als); len(es) != 1 || es[0].Instance != als {
		t.Fatalf("ALS: %+v", es)
	}
	if _, err := s.External(als, other.ID); !errors.Is(err, ErrNoExternal) {
		t.Fatal("viu um de outra instância")
	}

	// Validação: nomes locais, a empresa, o de-para.
	for what, fn := range map[string]func(*External){
		"alias":             func(x *External) { x.Alias = "Als" },
		"nome repetido":     func(x *External) { x.Names = map[string]string{"a": "x", "b": "x"} },
		"empresa noutro":    func(x *External) { x.Names = map[string]string{"gel": ExtCompany} },
		"empresa renomeada": func(x *External) { x.Names = map[string]string{ExtCompany: "firma"} },
		"ligado sem nome":   func(x *External) { x.Links = map[string][]string{ExtAll: {"quote"}} },
		"meu projeto": func(x *External) {
			x.Links = map[string][]string{"../x": {"gel"}}
			x.Names = map[string]string{"gel": "gel"}
		},
		"relay": func(x *External) { x.Relay = "http://relay.exemplo" },
	} {
		x := newExt("x" + hexN(2))
		fn(&x)
		if _, err := s.AddExternal(ws, x); err == nil {
			t.Errorf("%s: aceite", what)
		}
	}

	// Imutáveis; a revisão e a sequência não recuam; o nome local não muda.
	for what, fn := range map[string]func(*External) error{
		"chave":      func(x *External) error { x.ReadToken = hexN(32); return nil },
		"epoch":      func(x *External) error { x.Epoch = hexN(8); return nil },
		"revisão":    func(x *External) error { x.Rev = 0; return nil },
		"nome local": func(x *External) error { x.Names["gel"] = "outro"; return nil },
		"geração":    func(x *External) error { x.Gen = "g" + hexN(8); return nil },
	} {
		if _, err := s.UpdateExternal(ws, e.ID, fn); err == nil {
			t.Errorf("%s: mudou", what)
		}
	}
	if _, err := s.UpdateExternal(ws, e.ID, func(x *External) error { x.Alias = "als2"; x.Rev++; return nil }); err != nil {
		t.Fatal(err)
	}

	// Limite.
	for i := 0; ; i++ {
		_, err := s.AddExternal(ws, newExt("n"+hexN(3)))
		if errors.Is(err, ErrExtLimit) {
			if i != MaxExternals-1 {
				t.Fatalf("limite ao fim de %d", i+1)
			}
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestExternalGenerations(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const ws = "WS-1"
	e, err := s.AddExternal(ws, newExt("als"))
	if err != nil {
		t.Fatal(err)
	}
	set := func(p ExtProject) func(*External) error {
		return func(x *External) error { x.Mirror, x.Seq = []ExtProject{p}, x.Seq+1; return nil }
	}

	g, p := stage(t, s, "gel", "C:\\docs")
	e1, err := s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev, g, set(p))
	if err != nil {
		t.Fatal(err)
	}
	notes, got, err := s.ExternalNotes(ws, e.ID, "gel")
	if err != nil || len(notes) != 1 || notes[0].Body != "C:\\docs" || got != p {
		t.Fatalf("ler: %v %v %+v", err, notes, got)
	}
	if _, rej, _, _ := s.ExternalFile(ws, e.ID, "gel"); len(rej) != 1 {
		t.Fatal("as rejeitadas não ficaram")
	}

	// A geração nova troca de uma vez e a antiga sai.
	g, p = stage(t, s, "gel", "D:\\docs")
	e2, err := s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev, g, set(p))
	if err != nil {
		t.Fatal(err)
	}
	if gs := gens(t, s, ws, e.ID); len(gs) != 1 || gs[0] != e2.Gen || e2.Gen == e1.Gen {
		t.Fatalf("gerações: %v (%s)", gs, e2.Gen)
	}
	if _, err := s.ExternalViewNotes(e1, "gel"); !errors.Is(err, ErrExtChanged) {
		t.Fatalf("vista da geração anterior: %v", err)
	}
	if notes, err := s.ExternalViewNotes(e2, "gel"); err != nil || len(notes) != 1 || notes[0].Body != "D:\\docs" {
		t.Fatalf("vista atual: %v %v", notes, err)
	}

	// O de-para mudou entretanto: nada muda e a geração preparada sai.
	if _, err := s.UpdateExternal(ws, e.ID, func(x *External) error { x.Rev++; return nil }); err != nil {
		t.Fatal(err)
	}
	g, p = stage(t, s, "gel", "E:\\docs")
	if _, err := s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev, g, set(p)); !errors.Is(err, ErrExtChanged) {
		t.Fatalf("rev velha: %v", err)
	}
	if n, _, _ := s.ExternalNotes(ws, e.ID, "gel"); n[0].Body != "D:\\docs" || stagingLeft(s) != 0 {
		t.Fatal("promoveu com o de-para mudado")
	}
	// fn a recusar, ou a deixar um espelho inválido: nada muda.
	g, p = stage(t, s, "gel", "F:\\docs")
	if _, err := s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev+1, g, func(x *External) error { x.Mirror = nil; x.Seq = 0; return nil }); err == nil {
		t.Fatal("a sequência recuou")
	}
	if gs := gens(t, s, ws, e.ID); len(gs) != 1 {
		t.Fatalf("ficou uma geração a mais: %v", gs)
	}

	// Removida durante uma sincronização: não reaparece.
	g, p = stage(t, s, "gel", "G:\\docs")
	if err := s.RemoveExternal(ws, e.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev+1, g, set(p)); !errors.Is(err, ErrNoExternal) {
		t.Fatalf("depois de remover: %v", err)
	}
	key, _ := InstanceKey(ws)
	if _, err := os.Stat(filepath.Join(s.instDir(key), externalDir, e.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a pasta reapareceu")
	}
	// Adicionada de novo: uma sincronização de antes não promove.
	g, p = stage(t, s, "gel", "H:\\docs")
	again, err := s.AddExternal(ws, func() External { x := newExt("als"); x.ID = e.ID; return x }())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PromoteExternal(ws, e.ID, e.Epoch, again.Rev, g, set(p)); !errors.Is(err, ErrExtChanged) {
		t.Fatalf("epoch velha: %v", err)
	}
	if stagingLeft(s) != 0 {
		t.Fatal("ficaram gerações em preparação")
	}
}

func TestCleanExternals(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const ws = "WS-1"
	e, _ := s.AddExternal(ws, newExt("als"))
	g, p := stage(t, s, "gel", "x")
	e, err = s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev, g, func(x *External) error { x.Mirror = []ExtProject{p}; return nil })
	if err != nil {
		t.Fatal(err)
	}
	key, _ := InstanceKey(ws)
	root := filepath.Join(s.instDir(key), externalDir)
	orphanGen := filepath.Join(root, e.ID, extMirrorDir, "g"+hexN(8))
	orphanDir := filepath.Join(root, hexN(16), extMirrorDir, "g"+hexN(8))
	reads := filepath.Join(root, "reads")
	for _, d := range []string{orphanGen, orphanDir, reads} {
		os.MkdirAll(d, 0o700)
	}
	if _, err := s.NewExtStaging(); err != nil {
		t.Fatal(err)
	}
	if err := s.CleanExternals(); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{orphanGen, filepath.Dir(filepath.Dir(orphanDir))} {
		if _, err := os.Stat(d); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("ficou %s", strings.TrimPrefix(d, root))
		}
	}
	if _, err := os.Stat(reads); err != nil || stagingLeft(s) != 0 {
		t.Fatal("apagou o que não devia, ou deixou a preparação")
	}
	if n, _, err := s.ExternalNotes(ws, e.ID, "gel"); err != nil || len(n) != 1 {
		t.Fatalf("a geração em uso: %v", err)
	}
}

// Um conn.json que não se lê: ocupa a vaga, não se apaga, e não deixa
// adicionar (não se pode confirmar o alias nem o id).
func TestExternalUnreadable(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const ws = "WS-1"
	e, _ := s.AddExternal(ws, newExt("als"))
	g, p := stage(t, s, "gel", "x")
	if _, err := s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev, g, func(x *External) error { x.Mirror = []ExtProject{p}; return nil }); err != nil {
		t.Fatal(err)
	}
	key, _ := InstanceKey(ws)
	conn := filepath.Join(s.instDir(key), externalDir, e.ID, extConnFile)
	good, _ := os.ReadFile(conn)
	os.WriteFile(conn, []byte("{estragado"), 0o600)
	if _, err := s.AddExternal(ws, newExt("outra")); err == nil {
		t.Fatal("adicionou com uma ilegível na instância")
	}
	again := newExt("als")
	again.ID = e.ID
	if _, err := s.AddExternal(ws, again); err == nil {
		t.Fatal("adicionou por cima da ilegível")
	}
	if err := s.CleanExternals(); err != nil {
		t.Fatal(err)
	}
	if gs := gens(t, s, ws, e.ID); len(gs) != 1 {
		t.Fatal("apagou o espelho de uma ilegível")
	}
	os.WriteFile(conn, good, 0o600)
	if n, _, err := s.ExternalNotes(ws, e.ID, "gel"); err != nil || len(n) != 1 {
		t.Fatalf("depois de reparar: %v", err)
	}
	// Remover só a adição que se leu.
	if err := s.RemoveExternal(ws, e.ID, hexN(8)); !errors.Is(err, ErrExtChanged) {
		t.Fatalf("remover outra adição: %v", err)
	}
}

// A geração tem de ser o espelho que vai descrever; nomes de dispositivo do
// Windows servem de id.
func TestExternalPromoteChecks(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const ws = "WS-1"
	e, _ := s.AddExternal(ws, newExt("als"))
	g, p := stage(t, s, "gel", "x")
	other := p
	other.ID = "quote"
	if _, err := s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev, g, func(x *External) error { x.Mirror = []ExtProject{p, other}; return nil }); err == nil {
		t.Fatal("promoveu um espelho com um projeto sem ficheiro")
	}
	g, p = stage(t, s, "gel", "x")
	p.Sum = hexN(32)
	if _, err := s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev, g, func(x *External) error { x.Mirror = []ExtProject{p}; return nil }); err == nil {
		t.Fatal("promoveu com outro sum")
	}
	// Um ficheiro a mais na geração (um projeto que o espelho não diz).
	g, p = stage(t, s, "gel", "x")
	if err := g.Put("quote", hexN(32), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev, g, func(x *External) error { x.Mirror = []ExtProject{p}; return nil }); err == nil {
		t.Fatal("promoveu uma geração com um ficheiro a mais")
	}
	if gs := gens(t, s, ws, e.ID); len(gs) != 0 || stagingLeft(s) != 0 {
		t.Fatalf("sobrou: %v", gs)
	}
	for _, id := range []string{"nul", "con", "com1", "aux"} {
		g, p = stage(t, s, id, "corpo de "+id)
		if _, err := s.PromoteExternal(ws, e.ID, e.Epoch, e.Rev, g, func(x *External) error { x.Mirror = []ExtProject{p}; return nil }); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if n, _, err := s.ExternalNotes(ws, e.ID, id); err != nil || n[0].Body != "corpo de "+id {
			t.Fatalf("%s: %v", id, err)
		}
	}
}
