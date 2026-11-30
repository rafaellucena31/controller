package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T) (*Set, string, string) {
	t.Helper()
	root := t.TempDir()
	outside := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "src", "sub"), 0o755))
	must(os.MkdirAll(filepath.Join(root, "node_modules", "x"), 0o755))
	must(os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("package a\n\nfunc Hello() string { return \"ola\" }\n"), 0o644))
	must(os.WriteFile(filepath.Join(root, "src", "sub", "b.txt"), []byte("linha um\nHello outra vez\nlinha tres\n"), 0o644))
	must(os.WriteFile(filepath.Join(root, "node_modules", "x", "c.go"), []byte("func Hello() {}\n"), 0o644))
	must(os.WriteFile(filepath.Join(root, "bin.dat"), []byte{1, 2, 0, 3}, 0o644))
	must(os.WriteFile(filepath.Join(outside, "segredo.txt"), []byte("nao devia ser lido\n"), 0o644))
	s, err := New([]string{root}, map[string]string{"ok": "echo check-correu", "falha": "exit 3"})
	must(err)
	return s, s.Roots[0], outside
}

func inv(s *Set, name string, args any) (string, bool) {
	b, _ := json.Marshal(args)
	return s.Invoke(context.Background(), name, b)
}

func TestReadFile(t *testing.T) {
	s, root, _ := setup(t)
	out, isErr := inv(s, "read_file", map[string]any{"path": "src/a.go"})
	if isErr || !strings.Contains(out, "     3\tfunc Hello()") {
		t.Fatalf("leitura relativa: %q", out)
	}
	out, isErr = inv(s, "read_file", map[string]any{"path": filepath.Join(root, "src", "sub", "b.txt"), "offset": 2, "limit": 1})
	if isErr || !strings.Contains(out, "     2\tHello outra vez") || strings.Contains(out, "linha um") || !strings.Contains(out, "offset=3") {
		t.Fatalf("offset/limit: %q", out)
	}
	if out, isErr = inv(s, "read_file", map[string]any{"path": "bin.dat"}); !isErr || !strings.Contains(out, "binary") {
		t.Fatalf("binário devia ser recusado: %q", out)
	}
	if out, isErr = inv(s, "read_file", map[string]any{"path": "nao-existe.txt"}); !isErr {
		t.Fatalf("ficheiro inexistente: %q", out)
	}
}

func TestCannotLeaveRoot(t *testing.T) {
	s, root, outside := setup(t)
	secret := filepath.Join(outside, "segredo.txt")
	for _, p := range []string{secret, `..\..\` + filepath.Base(outside) + `\segredo.txt`, filepath.Join(root, "..", filepath.Base(outside), "segredo.txt")} {
		if out, isErr := inv(s, "read_file", map[string]any{"path": p}); !isErr || strings.Contains(out, "nao devia") {
			t.Fatalf("leu fora da pasta com %q: %q", p, out)
		}
	}
	for _, tool := range []string{"list_dir", "grep", "find_files", "git"} {
		args := map[string]any{"path": outside, "pattern": "x", "name": "*", "args": []string{"status"}}
		if out, isErr := inv(s, tool, args); !isErr || !strings.Contains(out, "outside the allowed") {
			t.Fatalf("%s fora da pasta: %q", tool, out)
		}
	}
	// Uma ligação simbólica dentro da pasta não serve para sair dela.
	link := filepath.Join(root, "atalho")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("sem permissão para criar ligações simbólicas: %v", err)
	}
	if out, isErr := inv(s, "read_file", map[string]any{"path": "atalho/segredo.txt"}); !isErr || strings.Contains(out, "nao devia") {
		t.Fatalf("saiu pela ligação simbólica: %q", out)
	}
}

func TestListGrepFind(t *testing.T) {
	s, _, _ := setup(t)
	out, isErr := inv(s, "list_dir", map[string]any{})
	if isErr || !strings.Contains(out, "[dir]  src") || !strings.Contains(out, "bin.dat") {
		t.Fatalf("list_dir: %q", out)
	}
	out, isErr = inv(s, "grep", map[string]any{"pattern": "Hello"})
	if isErr || !strings.Contains(out, "a.go:3:") || !strings.Contains(out, "b.txt:2:") || strings.Contains(out, "node_modules") {
		t.Fatalf("grep: %q", out)
	}
	out, _ = inv(s, "grep", map[string]any{"pattern": "hello", "glob": "*.go", "ignore_case": true})
	if !strings.Contains(out, "a.go:3:") || strings.Contains(out, "b.txt") {
		t.Fatalf("grep com glob: %q", out)
	}
	if out, isErr = inv(s, "grep", map[string]any{"pattern": "("}); !isErr {
		t.Fatalf("padrão inválido: %q", out)
	}
	if out, _ = inv(s, "grep", map[string]any{"pattern": "naoexisteemladonenhum"}); !strings.Contains(out, "no matches") {
		t.Fatalf("sem resultados: %q", out)
	}
	out, isErr = inv(s, "find_files", map[string]any{"name": "*.GO"})
	if isErr || !strings.Contains(out, "a.go") || strings.Contains(out, "node_modules") {
		t.Fatalf("find_files: %q", out)
	}
}

func TestGitReadOnly(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git não instalado")
	}
	s, root, _ := setup(t)
	for _, a := range [][]string{{"init", "-q"}, {"add", "src"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "inicial"}} {
		c := exec.Command("git", append([]string{"-C", root}, a...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("package a\n\nfunc Hello() string { return \"mudou\" }\n"), 0o644)

	out, isErr := inv(s, "git", map[string]any{"args": []string{"diff"}})
	if isErr || !strings.Contains(out, "+func Hello() string { return \"mudou\" }") {
		t.Fatalf("git diff: %q", out)
	}
	if out, isErr = inv(s, "git", map[string]any{"args": []string{"log", "--oneline"}}); isErr || !strings.Contains(out, "inicial") {
		t.Fatalf("git log: %q", out)
	}
	if out, isErr = inv(s, "git", map[string]any{"args": []string{"branch", "--show-current"}}); isErr {
		t.Fatalf("git branch --show-current: %q", out)
	}
	for _, bad := range [][]string{
		{"commit", "-am", "x"}, {"checkout", "."}, {"reset", "--hard"}, {"push"}, {"config", "user.name", "x"},
		{"branch", "novo"}, {"branch", "-D", "master"}, {"diff", "--output=fora.txt"}, {"log", "--ext-diff"},
	} {
		if out, isErr := inv(s, "git", map[string]any{"args": bad}); !isErr {
			t.Fatalf("git %v devia ser recusado: %q", bad, out)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, "src", "a.go")); !strings.Contains(string(b), "mudou") {
		t.Fatal("a árvore de trabalho foi alterada")
	}
}

func TestRunCheck(t *testing.T) {
	s, _, _ := setup(t)
	out, isErr := inv(s, "run_check", map[string]any{"name": "ok"})
	if isErr || !strings.Contains(out, "exit code: 0") || !strings.Contains(out, "check-correu") {
		t.Fatalf("check ok: %q", out)
	}
	if out, _ = inv(s, "run_check", map[string]any{"name": "falha"}); !strings.Contains(out, "exit code: 3") {
		t.Fatalf("check falha: %q", out)
	}
	// Só nomes pré-definidos: não aceita comandos.
	if out, isErr = inv(s, "run_check", map[string]any{"name": "echo pwned"}); !isErr {
		t.Fatalf("comando arbitrário devia ser recusado: %q", out)
	}
}

func TestListAndNoRoots(t *testing.T) {
	s, _, _ := setup(t)
	names := map[string]bool{}
	for _, sp := range s.List() {
		names[sp.Name] = true
		var schema map[string]any
		if json.Unmarshal(sp.InputSchema, &schema) != nil || schema["type"] != "object" {
			t.Fatalf("schema inválido em %s: %s", sp.Name, sp.InputSchema)
		}
	}
	for _, n := range []string{"list_dir", "read_file", "grep", "find_files", "git", "run_check"} {
		if !names[n] {
			t.Fatalf("falta a ferramenta %s", n)
		}
	}
	empty, _ := New(nil, nil)
	if len(empty.List()) != 0 {
		t.Fatal("sem pastas não devia haver ferramentas")
	}
	if _, isErr := inv(empty, "read_file", map[string]any{"path": `C:\Windows\win.ini`}); !isErr {
		t.Fatal("sem pastas, nada pode ser lido")
	}
	if _, isErr := inv(s, "apagar_tudo", nil); !isErr {
		t.Fatal("ferramenta desconhecida devia falhar")
	}
}
