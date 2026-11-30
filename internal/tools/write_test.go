package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func invoke(s *Set, name string, args any) (string, bool) {
	b, _ := json.Marshal(args)
	return s.Invoke(context.Background(), name, b)
}

func TestWriteTools(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	ro, err := New([]string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range ro.List() {
		if sp.Name == "write_file" || sp.Name == "edit_file" || sp.Name == "run_command" {
			t.Fatalf("o conjunto de leitura oferece %s", sp.Name)
		}
	}
	if out, isErr := invoke(ro, "write_file", map[string]string{"path": "a.txt", "content": "x"}); !isErr {
		t.Fatalf("escreveu em modo de leitura: %s", out)
	}

	rw, _ := New([]string{root}, nil)
	rw.Write = true
	if out, isErr := invoke(rw, "write_file", map[string]string{"path": "sub/dir/a.txt", "content": "um\r\ndois\r\ntres\r\n"}); isErr {
		t.Fatal(out)
	}
	// Num ficheiro CRLF, o texto pedido com \n tem de bater e manter os fins de linha.
	if out, isErr := invoke(rw, "edit_file", map[string]any{"path": "sub/dir/a.txt", "old_string": "um\ndois", "new_string": "um\n2"}); isErr {
		t.Fatal(out)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "sub", "dir", "a.txt")); string(b) != "um\r\n2\r\ntres\r\n" {
		t.Fatalf("conteúdo = %q", b)
	}
	if out, isErr := invoke(rw, "edit_file", map[string]any{"path": "sub/dir/a.txt", "old_string": "nada", "new_string": "x"}); !isErr {
		t.Fatalf("editou texto inexistente: %s", out)
	}

	for _, p := range []string{filepath.Join(outside, "x.txt"), "../fora.txt", ".git/hooks/pre-commit", "sub/.GIT/config", ".controller/project.json"} {
		if out, isErr := invoke(rw, "write_file", map[string]string{"path": p, "content": "x"}); !isErr {
			t.Errorf("escreveu em %s: %s", p, out)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "x.txt")); err == nil {
		t.Error("ficheiro criado fora da pasta autorizada")
	}

	out, isErr := invoke(rw, "run_command", map[string]string{"command": "echo ola-do-comando"})
	if isErr || !strings.Contains(out, "ola-do-comando") || !strings.Contains(out, "exit code: 0") {
		t.Errorf("run_command: %v %s", isErr, out)
	}
	if out, isErr := invoke(rw, "run_command", map[string]string{"command": "echo x", "path": outside}); !isErr {
		t.Errorf("correu um comando fora da pasta: %s", out)
	}
}

func TestUnrestricted(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(other, "fora.txt"), []byte("conteudo de fora\n"), 0o644)

	// ReadAnywhere: lê fora, mas não escreve fora.
	ra := &Set{Roots: []string{root}, Write: true, ReadAnywhere: true}
	if out, isErr := invoke(ra, "read_file", map[string]string{"path": filepath.Join(other, "fora.txt")}); isErr || !strings.Contains(out, "conteudo de fora") {
		t.Errorf("ReadAnywhere não leu fora: %s", out)
	}
	if out, isErr := invoke(ra, "write_file", map[string]string{"path": filepath.Join(other, "novo.txt"), "content": "x"}); !isErr {
		t.Errorf("ReadAnywhere escreveu fora: %s", out)
	}

	// Unrestricted: a pasta é só o ponto de partida.
	un := &Set{Roots: []string{root}, Write: true, Unrestricted: true}
	if out, isErr := invoke(un, "write_file", map[string]string{"path": filepath.Join(other, "novo.txt"), "content": "x"}); isErr {
		t.Errorf("Unrestricted não escreveu fora: %s", out)
	}
	if out, isErr := invoke(un, "write_file", map[string]string{"path": "rel.txt", "content": "x"}); isErr {
		t.Error(out)
	}
	if _, err := os.Stat(filepath.Join(root, "rel.txt")); err != nil {
		t.Error("o caminho relativo não partiu da pasta do projeto")
	}
	if out, isErr := invoke(un, "write_file", map[string]string{"path": filepath.Join(other, ".git", "config"), "content": "x"}); !isErr {
		t.Errorf("Unrestricted escreveu em .git: %s", out)
	}
}
