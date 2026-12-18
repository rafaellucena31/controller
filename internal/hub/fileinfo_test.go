package hub

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHubFileInfoSize(t *testing.T) {
	const limit = 2 << 20
	path := filepath.Join(t.TempDir(), "texto.txt")
	for _, tc := range []struct {
		size int
		kind string
	}{{limit, "text"}, {limit + 1, "large"}} {
		if err := os.WriteFile(path, bytes.Repeat([]byte("a"), tc.size), 0600); err != nil {
			t.Fatal(err)
		}
		info := hubFileInfo(path)
		if info.Kind != tc.kind || info.Size == nil || *info.Size != int64(tc.size) {
			t.Errorf("%d bytes: %+v, esperava %s", tc.size, info, tc.kind)
		}
	}
}

func TestHubFileInfoInvalidUTF8(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalido")
	if err := os.WriteFile(path, []byte{'a', 0xff}, 0600); err != nil {
		t.Fatal(err)
	}
	if info := hubFileInfo(path); info.Kind != "binary" {
		t.Fatalf("UTF-8 inválido sem NUL: %+v", info)
	}
}

func TestHubFileInfoNonRegular(t *testing.T) {
	dir := t.TempDir()
	check := func(t *testing.T, path string) {
		t.Helper()
		if info := hubFileInfo(path); info.Kind != "unavailable" || info.Size != nil {
			t.Errorf("%s: %+v", path, info)
		}
	}
	t.Run("pasta", func(t *testing.T) { check(t, dir) })
	t.Run("symlink", func(t *testing.T) {
		target := filepath.Join(dir, "texto")
		if err := os.WriteFile(target, []byte("texto"), 0600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "atalho")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("sem ligações simbólicas: %v", err)
		}
		check(t, link)
	})
}

func writeRepoFile(t *testing.T, dir, name, data string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestFileRepoInvalidBranch(t *testing.T) {
	dir := t.TempDir()
	writeRepoFile(t, dir, ".git/HEAD", "ref: refs/heads/../../x")
	writeRepoFile(t, dir, ".git/x", strings.Repeat("a", 40))
	if repo := findFileRepo(dir); repo != nil {
		t.Fatalf("aceitou um ramo fora de refs/heads: %+v", repo)
	}
}

func TestFileRepoWorktree(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "copia")
	writeRepoFile(t, tree, ".git", "gitdir: ../repo/.git/worktrees/copia")
	writeRepoFile(t, dir, "repo/.git/worktrees/copia/HEAD", "ref: refs/heads/teste")
	writeRepoFile(t, dir, "repo/.git/worktrees/copia/commondir", "../..")
	writeRepoFile(t, dir, "repo/.git/refs/heads/teste", strings.Repeat("b", 40))
	if repo := findFileRepo(tree); repo == nil || repo.Branch != "teste" || repo.Commit != "bbbbbbb" {
		t.Fatalf("ramo na pasta comum: %+v", repo)
	}
}
