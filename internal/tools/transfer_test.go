package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testID = "00112233445566778899aabbccddeeff"

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func op(s *Set, name string, a TransferArgs) (TransferResult, string) {
	out, isErr := invoke(s, TransferPrefix+name, a)
	var res TransferResult
	if isErr {
		return res, out
	}
	json.Unmarshal([]byte(out), &res)
	return res, ""
}

// temps devolve os temporários de cópias que existem em dir.
func temps(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, TransferTempGlob))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func has(s *Set, name string) bool {
	for _, sp := range s.List() {
		if sp.Name == name {
			return true
		}
	}
	return false
}

func TestTransferListed(t *testing.T) {
	ro := &Set{Roots: []string{t.TempDir()}}
	rw := &Set{Roots: ro.Roots, Write: true}
	if !has(ro, DownloadTool) || has(ro, UploadTool) || !has(rw, DownloadTool) || !has(rw, UploadTool) {
		t.Fatal("download_file devia existir sempre, upload_file só com escrita")
	}
	for _, sp := range rw.List() {
		if strings.HasPrefix(sp.Name, TransferPrefix) {
			t.Fatalf("a operação interna %s aparece na lista", sp.Name)
		}
		if !json.Valid(sp.InputSchema) {
			t.Fatalf("esquema de %s ilegível", sp.Name)
		}
	}
	// Um hub antigo reencaminha a chamada: o erro diz o que fazer.
	if out, isErr := invoke(rw, UploadTool, map[string]string{}); !isErr || !strings.Contains(out, "updated") {
		t.Fatalf("upload_file no agent = %q", out)
	}
}

func TestTransferReadOnly(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "a.bin"), []byte{0, 1, 2}, 0o644)
	ro := &Set{Roots: []string{root}}
	if res, msg := op(ro, "stat", TransferArgs{Path: "a.bin"}); msg != "" || res.Size != 3 || res.SHA256 != sum([]byte{0, 1, 2}) {
		t.Fatalf("stat = %+v %s", res, msg)
	}
	for _, name := range []string{"begin", "write", "commit", "abort"} {
		if _, msg := op(ro, name, TransferArgs{Path: "b.bin", ID: testID}); !strings.Contains(msg, "read-only") {
			t.Errorf("%s num pedido só de leitura = %q", name, msg)
		}
	}
	if len(temps(t, root)) != 0 {
		t.Error("ficou um temporário")
	}
}

func TestTransferPaths(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(outside, "x.bin"), []byte("x"), 0o644)
	s, err := New([]string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Write = true
	for _, p := range []string{filepath.Join(outside, "x.bin"), "../x.bin"} {
		if _, msg := op(s, "stat", TransferArgs{Path: p}); msg == "" {
			t.Errorf("leu %s", p)
		}
		if _, msg := op(s, "read", TransferArgs{Path: p}); msg == "" {
			t.Errorf("leu um bloco de %s", p)
		}
	}
	for _, set := range []*Set{s, {Roots: s.Roots, Write: true, Unrestricted: true}} {
		for _, p := range []string{".git/hooks/pre-commit", "sub/.GIT/config", ".controller/project.json"} {
			if _, msg := op(set, "begin", TransferArgs{Path: p, ID: testID}); !strings.Contains(msg, "protected") {
				t.Errorf("begin em %s = %q", p, msg)
			}
		}
	}
	if _, msg := op(s, "begin", TransferArgs{Path: filepath.Join(outside, "y.bin"), ID: testID}); !strings.Contains(msg, "outside") {
		t.Errorf("begin fora da pasta = %q", msg)
	}
	for _, id := range []string{"", "../../x", strings.Repeat("g", 32), testID + "0"} {
		if _, msg := op(s, "begin", TransferArgs{Path: "a", ID: id}); !strings.Contains(msg, "invalid transfer id") {
			t.Errorf("id %q = %q", id, msg)
		}
	}
	if _, msg := op(s, "begin", TransferArgs{Path: ".", ID: testID}); !strings.Contains(msg, "directory") {
		t.Errorf("begin numa pasta = %q", msg)
	}
	if _, msg := op(s, "stat", TransferArgs{Path: "."}); !strings.Contains(msg, "directory") {
		t.Errorf("stat numa pasta = %q", msg)
	}
}

func TestTransferCommit(t *testing.T) {
	root := t.TempDir()
	s := &Set{Roots: []string{root}, Write: true}
	dst := filepath.Join(root, "a.bin")
	data := []byte("novo\x00conteúdo")
	fill := func(over bool) {
		t.Helper()
		if _, msg := op(s, "begin", TransferArgs{Path: "a.bin", ID: testID, Size: int64(len(data)), Overwrite: over}); msg != "" {
			t.Fatal(msg)
		}
		// Repetir um bloco não estraga nada.
		for range 2 {
			if _, msg := op(s, "write", TransferArgs{Path: "a.bin", ID: testID, Data: data}); msg != "" {
				t.Fatal(msg)
			}
		}
	}
	good := TransferArgs{Path: "a.bin", ID: testID, Size: int64(len(data)), SHA256: sum(data)}

	// SHA-256 errado: nada no destino e o temporário vai-se.
	fill(false)
	bad := good
	bad.SHA256 = sum([]byte("outro"))
	if _, msg := op(s, "commit", bad); !strings.Contains(msg, "does not match") {
		t.Fatalf("commit com o SHA-256 errado = %q", msg)
	}
	if _, err := os.Stat(dst); err == nil || len(temps(t, root)) != 0 {
		t.Fatal("ficou o destino ou o temporário")
	}

	// O destino aparece a meio da cópia: sem overwrite fica como está.
	fill(false)
	os.WriteFile(dst, []byte("de outro"), 0o644)
	if _, msg := op(s, "commit", good); !strings.Contains(msg, "already exists") {
		t.Fatalf("commit por cima = %q", msg)
	}
	if _, msg := op(s, "begin", TransferArgs{Path: "a.bin", ID: testID}); !strings.Contains(msg, "already exists") {
		t.Fatalf("begin por cima = %q", msg)
	}
	if b, _ := os.ReadFile(dst); string(b) != "de outro" {
		t.Fatalf("o destino mudou: %q", b)
	}

	// Com overwrite, substitui; abort pode repetir-se.
	fill(true)
	over := good
	over.Overwrite = true
	if res, msg := op(s, "commit", over); msg != "" || res.SHA256 != good.SHA256 {
		t.Fatalf("commit = %+v %s", res, msg)
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, data) {
		t.Fatalf("destino = %q", b)
	}
	if _, msg := op(s, "abort", good); msg != "" {
		t.Fatal(msg)
	}
	if len(temps(t, root)) != 0 {
		t.Fatal("ficou um temporário")
	}
}

func TestTransferLimits(t *testing.T) {
	root := t.TempDir()
	s := &Set{Roots: []string{root}, Write: true}
	big := filepath.Join(root, "grande.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	f.Truncate(MaxTransfer + 1)
	f.Close()
	if _, msg := op(s, "stat", TransferArgs{Path: big}); !strings.Contains(msg, "too large") {
		t.Errorf("stat acima do limite = %q", msg)
	}
	if _, msg := op(s, "begin", TransferArgs{Path: "x", ID: testID, Size: MaxTransfer + 1}); !strings.Contains(msg, "too large") {
		t.Errorf("begin acima do limite = %q", msg)
	}
	op(s, "begin", TransferArgs{Path: "x", ID: testID})
	for _, a := range []TransferArgs{
		{Offset: -1, Data: []byte("x")}, {Offset: MaxTransfer, Data: []byte("x")}, {Data: make([]byte, TransferBlock+1)},
	} {
		a.Path, a.ID = "x", testID
		if _, msg := op(s, "write", a); !strings.Contains(msg, "invalid block") {
			t.Errorf("bloco inválido em %d (%d bytes) = %q", a.Offset, len(a.Data), msg)
		}
	}
}

// Só os temporários velhos, e do mesmo destino, são apagados: um novo pode ser
// de outra cópia em curso.
func TestTransferStale(t *testing.T) {
	root := t.TempDir()
	s := &Set{Roots: []string{root}, Write: true}
	mk := func(dst, id string, age time.Duration) string {
		p := filepath.Join(root, tempPrefix(dst)+strings.Repeat(id, 32)+".part")
		os.WriteFile(p, []byte("meio"), 0o644)
		os.Chtimes(p, time.Now().Add(-age), time.Now().Add(-age))
		return p
	}
	old, recent, other := mk("a.bin", "a", 2*time.Hour), mk("a.bin", "b", time.Minute), mk("b.bin", "c", 2*time.Hour)
	if _, msg := op(s, "begin", TransferArgs{Path: "a.bin", ID: testID}); msg != "" {
		t.Fatal(msg)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("o temporário antigo ficou")
	}
	for _, p := range []string{recent, other} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("apagou %s", filepath.Base(p))
		}
	}
}
