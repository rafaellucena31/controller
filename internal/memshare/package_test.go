package memshare

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/memory"
)

var testKeys = DeriveKeys("password de teste comprida", bytes.Repeat([]byte{1}, SecretSize))

func note(name, body string) memory.Note {
	n := memory.Note{Name: name, Description: "descrição de " + name, Type: "project", Body: body}
	n.Version = memory.VersionOf(n.Encode())
	return n
}

func TestPackageRoundTrip(t *testing.T) {
	a, b := note("alfa", "corpo a"), note("beta", "corpo b")
	plain1, sum1, err := EncodePackage("a1b2c3d4e5f6", []memory.Note{b, a})
	if err != nil {
		t.Fatal(err)
	}
	plain2, sum2, _ := EncodePackage("a1b2c3d4e5f6", []memory.Note{a, b})
	if !bytes.Equal(plain1, plain2) || sum1 != sum2 {
		t.Fatal("o mesmo conjunto de notas deu bytes diferentes")
	}
	if _, other, _ := EncodePackage("a1b2c3d4e5f6", []memory.Note{a}); other == sum1 {
		t.Fatal("conjuntos diferentes com o mesmo hash")
	}
	blob, err := SealPackage(testKeys, testConn, "a1b2c3d4e5f6", plain1)
	if err != nil {
		t.Fatal(err)
	}
	got, bad, size, err := OpenPackage(testKeys, testConn, "a1b2c3d4e5f6", blob, sum1, MaxConnectorPlain)
	if err != nil || len(bad) != 0 || len(got) != 2 || got[0] != a || got[1] != b || size != int64(len(plain1)) {
		t.Fatalf("%+v %+v %d %v", got, bad, size, err)
	}
	// Vazio e empresa.
	plain, sum, err := EncodePackage(CompanyProject, nil)
	if err != nil || !strings.Contains(string(plain), `"notes":[]`) {
		t.Fatalf("%s %v", plain, err)
	}
	blob, _ = SealPackage(testKeys, testConn, CompanyProject, plain)
	if got, _, _, err := OpenPackage(testKeys, testConn, CompanyProject, blob, sum, MaxConnectorPlain); err != nil || len(got) != 0 {
		t.Fatalf("vazio: %v %v", got, err)
	}
	if _, _, err := EncodePackage("Projeto/Mau", nil); !errors.Is(err, ErrFormat) {
		t.Fatalf("id inválido: %v", err)
	}
}

// sealRaw cifra um pacote montado à mão (como faria um hub com defeito ou
// malicioso), sem passar pela validação.
func sealRaw(t *testing.T, project string, p any) ([]byte, string) {
	t.Helper()
	plain, _ := json.Marshal(p)
	blob, err := SealPackage(testKeys, testConn, project, plain)
	if err != nil {
		t.Fatal(err)
	}
	return blob, Sum(plain)
}

// Notas inválidas, repetidas ou com UTF-8 inválido ficam de fora; as outras
// entram.
func TestPackageRejectsBadNotes(t *testing.T) {
	good := note("boa", "ok")
	multi := note("multi", "x")
	multi.Description = "linha 1\nlinha 2"
	bidi := note("bidi", "x")
	bidi.Description = "parece inocente ‮etoN"
	sep := note("sep", "x")
	sep.Description = "uma duas"
	badVer := note("versao", "x")
	badVer.Version = "nao-hex"
	badUTF := note("utf", "x")
	badUTF.Body = "a\xffb"
	badName := note("Nome Mau", "x")
	big := note("grande", strings.Repeat("x", memory.MaxBody+1))
	dup1, dup2 := note("dup", "um"), note("dup", "dois")
	pkg := Package{V: FormatVersion, Project: "p1", Notes: []memory.Note{good, multi, bidi, sep, badVer, badUTF, badName, big, dup1, dup2}}
	plain, _ := json.Marshal(pkg)
	// json.Marshal troca o byte inválido por \ufffd: repõe-no, como viria de
	// um hub com defeito.
	if !bytes.Contains(plain, []byte("a\ufffdb")) {
		t.Fatal("o teste j\u00e1 n\u00e3o monta o byte inv\u00e1lido")
	}
	plain = bytes.Replace(plain, []byte("a\ufffdb"), []byte("a\xffb"), 1)
	// E uma nota que nem \u00e9 um objeto.
	plain = bytes.Replace(plain, []byte(`"notes":[`), []byte(`"notes":[42,`), 1)
	blob, err := SealPackage(testKeys, testConn, "p1", plain)
	if err != nil {
		t.Fatal(err)
	}
	sum := Sum(plain)
	got, bad, _, err := OpenPackage(testKeys, testConn, "p1", blob, sum, MaxConnectorPlain)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "boa" {
		t.Fatalf("entraram: %+v", got)
	}
	names := map[string]bool{}
	for _, r := range bad {
		names[r.Name] = true
		if r.Reason == "" {
			t.Fatalf("sem motivo: %+v", r)
		}
	}
	for _, n := range []string{"multi", "bidi", "sep", "versao", "utf", "Nome Mau", "grande", "dup"} {
		if !names[n] {
			t.Errorf("%s não ficou de fora: %+v", n, bad)
		}
	}
}

func TestPackageRejectsWholeBlob(t *testing.T) {
	plain, sum, _ := EncodePackage("p1", []memory.Note{note("a", "b")})
	blob, _ := SealPackage(testKeys, testConn, "p1", plain)
	if _, _, _, err := OpenPackage(testKeys, testConn, "p1", blob, strings.Repeat("0", 64), MaxConnectorPlain); !errors.Is(err, ErrSum) {
		t.Fatalf("hash do manifesto diferente: %v", err)
	}
	if _, _, _, err := OpenPackage(testKeys, testConn, "p1", blob, sum, int64(len(plain)-1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("acima do limite: %v", err)
	}
	// O pacote diz ser de outro projeto que não o dos dados associados.
	other, otherSum := sealRaw(t, "p1", Package{V: FormatVersion, Project: "p2"})
	if _, _, _, err := OpenPackage(testKeys, testConn, "p1", other, otherSum, MaxConnectorPlain); !errors.Is(err, ErrFormat) {
		t.Fatalf("outro projeto: %v", err)
	}
	v2, v2Sum := sealRaw(t, "p1", Package{V: 2, Project: "p1"})
	if _, _, _, err := OpenPackage(testKeys, testConn, "p1", v2, v2Sum, MaxConnectorPlain); !errors.Is(err, ErrFormat) {
		t.Fatalf("outra versão: %v", err)
	}
	// Bomba de gzip: 32 MiB de zeros cabem num blob pequeno e são recusados
	// no limite, sem serem lidos até ao fim.
	var z bytes.Buffer
	gz := gzip.NewWriter(&z)
	gz.Write(make([]byte, 32<<20))
	gz.Close()
	bomb, err := Seal(testKeys, testConn, KindPackage, "p1", z.Bytes())
	if err != nil || len(bomb) > 1<<20 {
		t.Fatalf("bomba: %d %v", len(bomb), err)
	}
	if _, _, _, err := OpenPackage(testKeys, testConn, "p1", bomb, sum, 1<<20); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("bomba de gzip: %v", err)
	}
	garbage, _ := Seal(testKeys, testConn, KindPackage, "p1", []byte("não é gzip"))
	if _, _, _, err := OpenPackage(testKeys, testConn, "p1", garbage, sum, MaxConnectorPlain); !errors.Is(err, ErrFormat) {
		t.Fatalf("sem gzip: %v", err)
	}
	if _, _, _, err := OpenPackage(testKeys, testConn, "p1", make([]byte, MaxBlob+1), sum, MaxConnectorPlain); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("blob grande: %v", err)
	}
}

func testManifest() Manifest {
	h := strings.Repeat("ab", 32)
	return Manifest{Seq: 3, Time: time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC), Name: "ALS para a equipa", Projects: []ManifestProject{
		{ID: "a1b2c3d4e5f6", Name: "GelCore", Notes: 12, Blob: h, Size: 900, Sum: h},
		{ID: CompanyProject, Name: "Empresa", Notes: 3, Blob: h, Size: 300, Sum: h},
	}}
}

func TestManifest(t *testing.T) {
	m := testManifest()
	blob, err := SealManifest(testKeys, testConn, m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenManifest(testKeys, testConn, blob)
	if err != nil || got.Seq != 3 || got.Name != m.Name || len(got.Projects) != 2 || !got.Time.Equal(m.Time) {
		t.Fatalf("%+v %v", got, err)
	}
	if p, ok := got.Project(CompanyProject); !ok || p.Notes != 3 {
		t.Fatalf("projeto: %+v", p)
	}
	// Um pacote não passa por manifesto, nem ao contrário.
	if _, err := OpenManifest(testKeys, testConn, mustPackage(t)); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("pacote como manifesto: %v", err)
	}
	broken := map[string]func(*Manifest){
		"sequência 0":           func(m *Manifest) { m.Seq = 0 },
		"nome vazio":            func(m *Manifest) { m.Name = " " },
		"nome com quebra":       func(m *Manifest) { m.Name = "a\nb" },
		"nome bidi":             func(m *Manifest) { m.Projects[0].Name = "x‮y" },
		"projeto repetido":      func(m *Manifest) { m.Projects[1].ID = m.Projects[0].ID },
		"id inválido":           func(m *Manifest) { m.Projects[0].ID = "../x" },
		"hash inválido":         func(m *Manifest) { m.Projects[0].Blob = "xyz" },
		"tamanho 0":             func(m *Manifest) { m.Projects[0].Size = 0 },
		"tamanho grande":        func(m *Manifest) { m.Projects[0].Size = MaxBlob + 1 },
		"notas negativas":       func(m *Manifest) { m.Projects[0].Notes = -1 },
		"notas a mais":          func(m *Manifest) { m.Projects[0].Notes, m.Projects[1].Notes = MaxConnectorNotes, 1 },
		"nome do projeto longo": func(m *Manifest) { m.Projects[0].Name = strings.Repeat("é", MaxProjectName+1) },
	}
	for name, f := range broken {
		m := testManifest()
		f(&m)
		if _, err := SealManifest(testKeys, testConn, m); err == nil {
			t.Errorf("%s: aceite ao cifrar", name)
		}
		// O mesmo manifesto cifrado à mão (um hub com defeito) é recusado à entrada.
		m.V = FormatVersion
		plain, _ := json.Marshal(m)
		blob, _ := Seal(testKeys, testConn, KindManifest, "", plain)
		if _, err := OpenManifest(testKeys, testConn, blob); err == nil {
			t.Errorf("%s: aceite ao decifrar", name)
		}
	}
	// Campos desconhecidos: recusado (outra versão do formato).
	plain, _ := json.Marshal(map[string]any{"v": 1, "seq": 1, "name": "x", "projects": []any{}, "extra": true})
	blob, _ = Seal(testKeys, testConn, KindManifest, "", plain)
	if _, err := OpenManifest(testKeys, testConn, blob); !errors.Is(err, ErrManifest) {
		t.Fatalf("campo desconhecido: %v", err)
	}
}

func mustPackage(t *testing.T) []byte {
	plain, _, _ := EncodePackage("p1", nil)
	blob, err := SealPackage(testKeys, testConn, "p1", plain)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

func TestProtocolErrors(t *testing.T) {
	for c, status := range statusOf {
		rec := httptest.NewRecorder()
		WriteError(rec, c)
		resp := rec.Result()
		if resp.StatusCode != status {
			t.Fatalf("%s: %d", c, resp.StatusCode)
		}
		if e := ReadError(resp); e == nil || e.Code != c || e.Status != status {
			t.Fatalf("%s: %+v", c, e)
		}
	}
	// Sem o cabeçalho (um proxy), ou com um código que não bate com o estado: não é do relay.
	resp := &http.Response{StatusCode: 404, Header: http.Header{}, Body: http.NoBody}
	if ReadError(resp) != nil {
		t.Fatal("404 sem o cabeçalho conta como do relay")
	}
	rec := httptest.NewRecorder()
	rec.Header().Set(HeaderMem, "1")
	rec.WriteHeader(404)
	rec.Write([]byte(`{"error":"revoked"}`))
	if ReadError(rec.Result()) != nil {
		t.Fatal("revoked com 404 aceite")
	}
	rec = httptest.NewRecorder()
	rec.Header().Set(HeaderMem, "1")
	rec.WriteHeader(404)
	rec.Write([]byte(`{"error":"outra_coisa"}`))
	if ReadError(rec.Result()) != nil {
		t.Fatal("código desconhecido aceite")
	}
	// Um intermediário que cola outra coisa ao corpo, ou um corpo enorme: não conta.
	for name, body := range map[string]string{
		"colado":  `{"error":"bad_token"}<html>`,
		"dois":    `{"error":"bad_token"}{"error":"bad_token"}`,
		"chaveta": `{"error":"bad_token"}}`,
		"enorme":  `{"error":"bad_token"}` + strings.Repeat(" ", 5000),
	} {
		rec = httptest.NewRecorder()
		rec.Header().Set(HeaderMem, "1")
		rec.WriteHeader(401)
		rec.Write([]byte(body))
		if ReadError(rec.Result()) != nil {
			t.Fatalf("%s: aceite", name)
		}
	}
	rec = httptest.NewRecorder()
	rec.Header().Set(HeaderMem, "1")
	rec.WriteHeader(401)
	rec.Write([]byte(`{"error":"bad_token"}` + "\n"))
	if ReadError(rec.Result()) == nil {
		t.Fatal("o corpo normal, com a quebra de linha do Encoder, não foi aceite")
	}
}

// O pacote tem de ter as notas que o manifesto declara; elementos a mais são
// recusados sem os ler todos; lixo depois do documento é recusado.
func TestPackageCounts(t *testing.T) {
	seal := func(plain []byte) ([]byte, string) {
		t.Helper()
		blob, err := SealPackage(testKeys, testConn, "p1", plain)
		if err != nil {
			t.Fatal(err)
		}
		return blob, Sum(plain)
	}
	plain, _, _ := EncodePackage("p1", []memory.Note{note("alfa", "a"), note("beta", "b")})
	blob, sum := seal(plain)
	if got, _, _, err := OpenPackageN(testKeys, testConn, "p1", blob, sum, MaxConnectorPlain, 2); err != nil || len(got) != 2 {
		t.Fatalf("certo: %v", err)
	}
	if _, _, _, err := OpenPackageN(testKeys, testConn, "p1", blob, sum, MaxConnectorPlain, 3); !errors.Is(err, ErrSum) {
		t.Fatalf("menos do que o declarado: %v", err)
	}
	if _, _, _, err := OpenPackageN(testKeys, testConn, "p1", blob, sum, MaxConnectorPlain, 1); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("mais do que o declarado: %v", err)
	}
	junk := []byte(`{"v":1,"project":"p1","notes":[` + strings.Repeat(`0,`, MaxConnectorNotes+10) + `0]}`)
	jb, js := seal(junk)
	if _, _, _, err := OpenPackage(testKeys, testConn, "p1", jb, js, MaxConnectorPlain); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("elementos sem fim: %v", err)
	}
	for _, tail := range []string{"]", "}", " x", "{}"} {
		b, s := seal(append(bytes.Clone(plain), tail...))
		if _, _, _, err := OpenPackage(testKeys, testConn, "p1", b, s, MaxConnectorPlain); !errors.Is(err, ErrFormat) {
			t.Errorf("lixo %q no fim: %v", tail, err)
		}
	}
	for _, bad := range []string{`{"v":1,"project":"p1"}`, `{"v":1,"project":"p1","notes":[],"notes":[]}`, `{"v":1,"project":"p1","notes":[],"x":1}`} {
		b, s := seal([]byte(bad))
		if _, _, _, err := OpenPackage(testKeys, testConn, "p1", b, s, MaxConnectorPlain); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestManifestTrailing(t *testing.T) {
	m := Manifest{V: FormatVersion, Seq: 1, Name: "ALS", Projects: []ManifestProject{}}
	plain, _ := json.Marshal(m)
	for _, tail := range []string{"", "}", "]", " {}"} {
		blob, err := Seal(testKeys, testConn, KindManifest, "", append(bytes.Clone(plain), tail...))
		if err != nil {
			t.Fatal(err)
		}
		_, err = OpenManifest(testKeys, testConn, blob)
		if (tail == "") != (err == nil) {
			t.Errorf("fim %q: %v", tail, err)
		}
	}
}
