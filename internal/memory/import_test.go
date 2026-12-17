package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSrc(t *testing.T, dir, file, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestImport(t *testing.T) {
	s := open(t)
	src := t.TempDir()
	writeSrc(t, src, "MEMORY.md", "- [Docs](gel-119-docs.md) — índice, não é nota\n")
	writeSrc(t, src, "gel-119-docs.md", "---\nname: gel-119-docs\ndescription: pasta com setup e scripts\nmetadata:\n  type: reference\n  originSessionId: x\n---\n\nC:\\git\\controller\\docs\\gel-119\n")
	writeSrc(t, src, "ADO_PAT.md", "---\nname: x\ndescription: \"onde está o PAT\"\ntype: reference\n---\n\nPAT: abcdef0123456789abcdef0123456789abcdef01\n")
	writeSrc(t, src, "sem-descricao.md", "---\nname: y\n---\n\n# Título da nota\n\nTexto.\n")
	writeSrc(t, src, "estragada.md", "sem frontmatter")
	writeSrc(t, src, "notas.txt", "não é .md")

	p := ProjectScope("f8af3da85107")
	imp := Origin{Author: "import"}
	r, err := s.Import(instA, p, src, imp)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Proposed) != 3 || len(r.Skipped) != 1 || len(r.Same) != 0 {
		t.Fatalf("%s: %v", r.Summary(), r.SkippedError())
	}
	byName := map[string]Proposal{}
	for _, pr := range r.Proposed {
		byName[pr.Note.Name] = pr
	}
	docs := byName["gel-119-docs"]
	if docs.Action != ActCreate || docs.Note.Type != "reference" || docs.Scope != p || docs.Origin != imp {
		t.Fatalf("%+v", docs)
	}
	pat := byName["ado-pat"]
	if len(pat.Flags) != 1 || pat.Flags[0] != FlagSecret {
		t.Fatalf("segredo não marcado: %+v", pat)
	}
	if d := byName["sem-descricao"].Note.Description; d != "Título da nota" {
		t.Fatalf("descrição: %q", d)
	}
	if !strings.Contains(r.Summary(), "1 com possível segredo") {
		t.Fatal(r.Summary())
	}
	// Nada foi gravado.
	if list, _ := s.List(instA, p); len(list) != 0 {
		t.Fatalf("%+v", list)
	}

	// Repetir não duplica, mesmo com propostas aceites ou rejeitadas.
	s.Accept(instA, docs.ID)
	s.Reject(instA, pat.ID, "tem o PAT")
	r2, err := s.Import(instA, p, src, imp)
	if err != nil || len(r2.Proposed) != 0 || len(r2.Same) != 3 {
		t.Fatalf("%s %v", r2.Summary(), err)
	}

	// Uma nota que mudou na origem é proposta como alteração da atual.
	writeSrc(t, src, "gel-119-docs.md", "---\nname: gel-119-docs\ndescription: pasta com setup e scripts\nmetadata:\n  type: reference\n---\n\nC:\\git\\controller\\docs\\gel-119 (atualizado)\n")
	r3, _ := s.Import(instA, p, src, imp)
	if len(r3.Proposed) != 1 || r3.Proposed[0].Action != ActUpdate || r3.Proposed[0].Base == "" {
		t.Fatalf("%+v", r3.Proposed)
	}
	if _, err := s.Accept(instA, r3.Proposed[0].ID); err != nil {
		t.Fatal(err)
	}
}

func TestImportName(t *testing.T) {
	for in, want := range map[string]string{"Gel 119_Docs.md": "gel-119-docs", "CON.md": "con-nota", "--x--.md": "x", "MEMORY-old.md": "memory-old"} {
		if got := importName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestLooksSecret(t *testing.T) {
	for _, s := range []string{"password: hunter2hunter2", "token=abcdefgh123", "ghp_0123456789abcdefghijABCD", "AKIAABCDEFGHIJKLMNOP"} {
		if !LooksSecret(s) {
			t.Errorf("%q", s)
		}
	}
	for _, s := range []string{"está na variável ADO_PAT_NEW", "a password está no cofre", "commit a592eef"} {
		if LooksSecret(s) {
			t.Errorf("falso positivo: %q", s)
		}
	}
}
