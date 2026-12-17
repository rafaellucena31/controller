package relay

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/memory"
	"github.com/rafaellucena31/controller/internal/memshare"
)

// memEnv é um relay com memória externa e um conector por registar.
type memEnv struct {
	t     testing.TB
	store *MemStore
	hub   *Hub
	url   string
	dir   string
	id    string
	read  []byte
	write []byte
}

func startMem(t testing.TB, dir string, mod func(*MemConfig)) *memEnv {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	cfg := MemConfig{Dir: dir}
	if mod != nil {
		mod(&cfg)
	}
	s, err := OpenMem(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	hub := NewHub(HubConfig{Token: testToken, Mem: s})
	// O tratamento dos pedidos, sem o túnel: o que o túnel chama depois de
	// decifrar cada pacote (o túnel tem os seus testes em memtunnel_test.go).
	ts := httptest.NewServer(hub.MemHandler())
	t.Cleanup(ts.Close)
	return &memEnv{t: t, store: s, hub: hub, url: ts.URL, dir: dir, id: memshare.NewID(), read: memshare.NewToken(), write: memshare.NewToken()}
}

type memResp struct {
	status int
	code   memshare.Code
	header http.Header
	body   []byte
}

// do faz um pedido; auth é "relay", "read", "write" ou "".
func (e *memEnv) do(method, path, auth string, body []byte, hdr ...string) memResp {
	e.t.Helper()
	req, err := http.NewRequest(method, e.url+path, bytes.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	switch auth {
	case "relay":
		req.Header.Set("Authorization", "Bearer "+testToken)
	case "read":
		req.Header.Set("Authorization", "Bearer "+hex.EncodeToString(e.read))
	case "write":
		req.Header.Set(memWriteHeader, hex.EncodeToString(e.write))
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := memResp{status: resp.StatusCode, header: resp.Header}
	if resp.StatusCode >= 400 {
		if pe := memshare.ReadError(resp); pe != nil {
			out.code = pe.Code
		}
		return out
	}
	out.body, _ = io.ReadAll(resp.Body)
	return out
}

func (e *memEnv) register() memResp {
	b, _ := json.Marshal(map[string]string{"id": e.id, "read": memshare.TokenHash(e.read), "write": memshare.TokenHash(e.write)})
	return e.do("POST", "/v1/mem", "relay", b)
}

func (e *memEnv) put(blob []byte) memResp {
	return e.do("POST", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(blob), "write", blob)
}

func (e *memEnv) commit(seq uint64, manifest []byte, keep ...[]byte) memResp {
	names := []string{}
	for _, b := range keep {
		names = append(names, memshare.BlobName(b))
	}
	body, _ := json.Marshal(map[string]any{"seq": seq, "manifest": manifest, "keep": names})
	return e.do("POST", "/v1/mem/"+e.id+"/commit", "write", body)
}

func (e *memEnv) want(r memResp, status int, code memshare.Code, what string) {
	e.t.Helper()
	if r.status != status || r.code != code {
		e.t.Fatalf("%s: %d %q, quero %d %q", what, r.status, r.code, status, code)
	}
}

// TestMemOff: sem memória, as rotas dão 404 sem o cabeçalho; e de fora (sem
// o túnel) nunca são servidas, mesmo com memória.
func TestMemOff(t *testing.T) {
	s, err := OpenMem(MemConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	on := NewHub(HubConfig{Token: testToken, Mem: s})
	off := NewHub(HubConfig{Token: testToken})
	var ts *httptest.Server
	for _, c := range []struct {
		what string
		h    http.Handler
	}{{"sem memória", off.MemHandler()}, {"de fora, com memória", on}, {"de fora, sem memória", off}} {
		ts = httptest.NewServer(c.h)
		defer ts.Close()
		for _, p := range []string{"/v1/mem", "/v1/mem/" + memshare.NewID() + "/manifest"} {
			resp, err := http.Get(ts.URL + p)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 404 || resp.Header.Get(memshare.HeaderMem) != "" || memshare.ReadError(resp) != nil {
				t.Fatalf("%s, %s: %d, cabeçalho %q", c.what, p, resp.StatusCode, resp.Header.Get(memshare.HeaderMem))
			}
		}
	}
	// O resto do relay não muda.
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz: %v", err)
	}
	resp.Body.Close()
}

// TestMemFlow faz o caminho todo com cifra real: registar, enviar, commit,
// ler o manifesto (e o 304), ler os blobs, e a geração seguinte.
func TestMemFlow(t *testing.T) {
	e := startMem(t, "", nil)

	r := e.do("GET", "/v1/mem", "", nil)
	var caps map[string]int64
	if r.status != 200 || json.Unmarshal(r.body, &caps) != nil || caps["v"] != 1 || caps["max_blob"] != memshare.MaxBlob {
		t.Fatalf("capacidades: %d %s", r.status, r.body)
	}
	if r.header.Get(memshare.HeaderMem) != "1" {
		t.Fatal("capacidades sem o cabeçalho")
	}

	// Registar: token do relay obrigatório, e só uma vez.
	b, _ := json.Marshal(map[string]string{"id": e.id, "read": memshare.TokenHash(e.read), "write": memshare.TokenHash(e.write)})
	e.want(e.do("POST", "/v1/mem", "", b), 401, memshare.CodeBadToken, "registo sem token")
	e.want(e.do("POST", "/v1/mem", "relay", []byte(`{"id":"`+e.id+`","read":"x","write":"y"}`)), 400, memshare.CodeBadRequest, "registo mal formado")
	e.want(e.do("POST", "/v1/mem", "relay", []byte(`{"id":"`+e.id+`","extra":1}`)), 400, memshare.CodeBadRequest, "campo desconhecido")
	e.want(e.register(), 201, "", "registo")
	e.want(e.register(), 409, memshare.CodeExists, "registo repetido")

	e.want(e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil), 404, memshare.CodeNotPublished, "manifesto antes do commit")
	e.want(e.do("GET", "/v1/mem/"+memshare.NewID()+"/manifest", "read", nil), 404, memshare.CodeUnknownConnector, "conector desconhecido")

	// Dois pacotes cifrados a sério.
	keys := memshare.Keys{}
	copy(keys.Enc[:], bytes.Repeat([]byte{7}, 32))
	pkg := func(project, body string) ([]byte, string) {
		plain, sum, err := memshare.EncodePackage(project, []memory.Note{{
			Name: "nota", Description: "uma nota", Type: "project", Body: body, Version: "0123456789abcdef"}})
		if err != nil {
			t.Fatal(err)
		}
		blob, err := memshare.SealPackage(keys, e.id, project, plain)
		if err != nil {
			t.Fatal(err)
		}
		return blob, sum
	}
	blobA, sumA := pkg("aaaa", "corpo A")
	blobB, sumB := pkg("bbbb", "corpo B")

	// Envio: token de escrita, nome igual ao hash.
	e.want(e.do("POST", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(blobA), "read", blobA), 401, memshare.CodeBadToken, "envio com o token de leitura")
	e.want(e.do("POST", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(blobB), "write", blobA), 400, memshare.CodeBadRequest, "nome que não é o hash")
	e.want(e.do("POST", "/v1/mem/"+e.id+"/o/../state.json", "write", blobA), 400, memshare.CodeBadRequest, "nome com caminho")
	e.want(e.put(blobA), 204, "", "envio A")
	e.want(e.put(blobA), 204, "", "envio A repetido")

	man := func(seq uint64, projects ...memshare.ManifestProject) []byte {
		m, err := memshare.SealManifest(keys, e.id, memshare.Manifest{V: 1, Seq: seq, Name: "als", Projects: projects})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	entry := func(id string, blob []byte, sum string) memshare.ManifestProject {
		return memshare.ManifestProject{ID: id, Name: id, Notes: 1, Blob: memshare.BlobName(blob), Size: int64(len(blob)), Sum: sum}
	}

	m1 := man(1, entry("aaaa", blobA, sumA), entry("bbbb", blobB, sumB))
	e.want(e.commit(1, m1, blobA, blobB), 409, memshare.CodeMissingBlob, "commit com um blob em falta")
	e.want(e.put(blobB), 204, "", "envio B")
	e.want(e.commit(0, m1, blobA, blobB), 400, memshare.CodeBadRequest, "sequência 0")
	e.want(e.commit(1, []byte("não é um blob cifrado, de todo, nem perto disso"), blobA), 400, memshare.CodeBadRequest, "manifesto sem formato")
	e.want(e.commit(1, m1, blobA, blobB), 200, "", "commit 1")
	e.want(e.commit(1, m1, blobA, blobB), 200, "", "commit 1 repetido")
	e.want(e.commit(1, man(1), blobA, blobB), 409, memshare.CodeStaleSeq, "mesma sequência, outro manifesto")

	// Leitura: o manifesto decifra e bate; 304 com o mesmo ETag.
	r = e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil)
	if r.status != 200 || !bytes.Equal(r.body, m1) {
		t.Fatalf("manifesto: %d", r.status)
	}
	got, err := memshare.OpenManifest(keys, e.id, r.body)
	if err != nil || got.Seq != 1 || len(got.Projects) != 2 {
		t.Fatalf("manifesto decifrado: %+v %v", got, err)
	}
	etag := r.header.Get("ETag")
	if r = e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil, "If-None-Match", etag); r.status != 304 || len(r.body) != 0 {
		t.Fatalf("If-None-Match: %d", r.status)
	}
	e.want(e.do("GET", "/v1/mem/"+e.id+"/manifest", "write", nil), 401, memshare.CodeBadToken, "manifesto com o token de escrita")

	p, _ := got.Project("aaaa")
	r = e.do("GET", "/v1/mem/"+e.id+"/o/"+p.Blob, "read", nil)
	notes, rej, _, err := memshare.OpenPackage(keys, e.id, "aaaa", r.body, p.Sum, memshare.MaxConnectorPlain)
	if err != nil || len(rej) != 0 || len(notes) != 1 || notes[0].Body != "corpo A" {
		t.Fatalf("pacote A: %v %v %+v", err, rej, notes)
	}

	// Geração 2: A muda, B fica. O A antigo deixa de ser servido e sai do disco.
	blobA2, sumA2 := pkg("aaaa", "corpo A, versão 2")
	e.want(e.put(blobA2), 204, "", "envio A2")
	m2 := man(2, entry("aaaa", blobA2, sumA2), entry("bbbb", blobB, sumB))
	e.want(e.commit(2, m2, blobA2, blobB), 200, "", "commit 2")
	e.want(e.commit(1, m1, blobA, blobB), 409, memshare.CodeStaleSeq, "sequência menor")
	e.want(e.do("GET", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(blobA), "read", nil), 404, memshare.CodeGoneBlob, "blob da geração anterior")
	if _, err := os.Stat(filepath.Join(e.dir, e.id, "o", memshare.BlobName(blobA))); !os.IsNotExist(err) {
		t.Fatalf("o blob antigo ficou no disco: %v", err)
	}
	if r = e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil, "If-None-Match", etag); r.status != 200 || !bytes.Equal(r.body, m2) {
		t.Fatalf("manifesto novo com o ETag antigo: %d", r.status)
	}

	// Estado, para quem publica.
	r = e.do("GET", "/v1/mem/"+e.id+"/state", "write", nil)
	var st struct {
		Seq   uint64   `json:"seq"`
		Sum   string   `json:"sum"`
		Blobs []string `json:"blobs"`
		Bytes int64    `json:"bytes"`
	}
	if json.Unmarshal(r.body, &st) != nil || st.Seq != 2 || len(st.Blobs) != 2 || st.Bytes != int64(len(m2)+len(blobA2)+len(blobB)) {
		t.Fatalf("estado: %s", r.body)
	}
	e.want(e.do("GET", "/v1/mem/"+e.id+"/state", "read", nil), 401, memshare.CodeBadToken, "estado com o token de leitura")

	// B, ainda em vigor, é enviado de novo para a geração 4 antes do commit 3,
	// que o tira: o commit 3 não o apaga e o 4 encontra-o.
	e.want(e.put(blobB), 204, "", "B de novo")
	m3 := man(3, entry("aaaa", blobA2, sumA2))
	e.want(e.commit(3, m3, blobA2), 200, "", "commit 3 sem B")
	e.want(e.do("GET", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(blobB), "read", nil), 404, memshare.CodeGoneBlob, "B fora da geração 3")
	e.want(e.commit(4, m2, blobA2, blobB), 200, "", "commit 4 com B")
}

func TestMemLimits(t *testing.T) {
	e := startMem(t, "", func(c *MemConfig) { c.MaxBlob, c.MaxManifest = 1024, 512 })
	e.want(e.register(), 201, "", "registo")
	big := bytes.Repeat([]byte{1}, 2000)
	e.want(e.put(big), 413, memshare.CodeTooLarge, "blob grande com Content-Length")

	// Sem Content-Length (em blocos): o limite vale na mesma, a ler.
	req, _ := http.NewRequest("POST", e.url+"/v1/mem/"+e.id+"/o/"+memshare.BlobName(big), io.MultiReader(bytes.NewReader(big)))
	req.Header.Set(memWriteHeader, hex.EncodeToString(e.write))
	req.ContentLength = -1
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if pe := memshare.ReadError(resp); pe == nil || pe.Code != memshare.CodeTooLarge {
		t.Fatalf("blob grande em blocos: %d", resp.StatusCode)
	}
	if left, _ := os.ReadDir(filepath.Join(e.dir, e.id, "tmp")); len(left) != 0 {
		t.Fatalf("temporários deixados: %d", len(left))
	}

	small := append([]byte{1}, bytes.Repeat([]byte{2}, 100)...)
	e.want(e.put(small), 204, "", "blob pequeno")
	bigMan := append([]byte{1}, bytes.Repeat([]byte{3}, 600)...)
	e.want(e.commit(1, bigMan, small), 413, memshare.CodeTooLarge, "manifesto grande")
	keep := make([][]byte, 513)
	for i := range keep {
		keep[i] = []byte{byte(i), byte(i >> 8)}
	}
	e.want(e.commit(1, bigMan[:100], keep...), 413, memshare.CodeTooLarge, "demasiados blobs")
}

// TestMemRestart: depois de reabrir a pasta, vale o que foi commitado; um
// envio sem commit não entra na geração.
func TestMemRestart(t *testing.T) {
	e := startMem(t, "", nil)
	e.want(e.register(), 201, "", "registo")
	blob := append([]byte{1}, bytes.Repeat([]byte{9}, 200)...)
	man := append([]byte{1}, bytes.Repeat([]byte{8}, 100)...)
	e.want(e.put(blob), 204, "", "envio")
	e.want(e.commit(1, man, blob), 200, "", "commit")
	loose := append([]byte{1}, bytes.Repeat([]byte{5}, 200)...)
	e.want(e.put(loose), 204, "", "envio sem commit")
	etag := e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil).header.Get("ETag")

	// Um state.json temporário de um commit que caiu a meio não conta.
	os.WriteFile(filepath.Join(e.dir, e.id, "state-123.tmp"), []byte("{meio"), 0o600)

	e2 := startMem(t, e.dir, nil)
	e2.id, e2.read, e2.write = e.id, e.read, e.write
	r := e2.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil, "If-None-Match", etag)
	if r.status != 304 {
		t.Fatalf("manifesto depois de reabrir: %d", r.status)
	}
	if r = e2.do("GET", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(blob), "read", nil); r.status != 200 || !bytes.Equal(r.body, blob) {
		t.Fatalf("blob depois de reabrir: %d", r.status)
	}
	e2.want(e2.do("GET", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(loose), "read", nil), 404, memshare.CodeGoneBlob, "envio sem commit")
	e2.want(e2.register(), 409, memshare.CodeExists, "registo depois de reabrir")
	e2.want(e2.commit(1, man, blob), 200, "", "repetição depois de reabrir")

	// Um state.json estragado deixa esse conector fora de serviço, sem parar o
	// relay; não passa por «desconhecido» (que levaria a um registo novo).
	os.WriteFile(filepath.Join(e.dir, e.id, memStateFile), []byte("{"), 0o600)
	e3 := startMem(t, e.dir, nil)
	e3.id, e3.read = e.id, e.read
	e3.want(e3.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil), 500, memshare.CodeInternal, "estado estragado")
	e3.want(e3.register(), 409, memshare.CodeExists, "registo por cima de uma pasta existente")
}

func TestMemBadPaths(t *testing.T) {
	e := startMem(t, "", nil)
	for _, p := range []string{"/v1/mem/ABC/manifest", "/v1/mem/" + e.id + "/x", "/v1/mem/" + e.id + "/o/" + strings.Repeat("A", 64)} {
		e.want(e.do("GET", p, "read", nil), 400, memshare.CodeBadRequest, p)
	}
	e.want(e.do("PUT", "/v1/mem", "relay", nil), 400, memshare.CodeBadRequest, "método")
	// /v1/memoria não é da memória externa.
	if r := e.do("GET", "/v1/memoria", "", nil); r.status != 404 || r.header.Get(memshare.HeaderMem) != "" {
		t.Fatalf("/v1/memoria: %d", r.status)
	}
}

// blobOf é um blob qualquer com o formato mínimo de um cifrado.
func blobOf(fill byte, n int) []byte {
	return append([]byte{1}, bytes.Repeat([]byte{fill}, n)...)
}

func (e *memEnv) commitRaw(body string) memResp {
	return e.do("POST", "/v1/mem/"+e.id+"/commit", "write", []byte(body))
}

// TestMemCommitKeep: sem «keep» (ou null) o commit é recusado e a geração
// anterior fica inteira; [] é uma geração vazia.
func TestMemCommitKeep(t *testing.T) {
	e := startMem(t, "", nil)
	e.want(e.register(), 201, "", "registo")
	a, m1, m2 := blobOf(1, 100), blobOf(2, 60), blobOf(3, 60)
	e.want(e.put(a), 204, "", "envio")
	e.want(e.commit(1, m1, a), 200, "", "commit 1")
	m2b, _ := json.Marshal(m2)
	for name, body := range map[string]string{
		"sem keep":    `{"seq":2,"manifest":` + string(m2b) + `}`,
		"keep null":   `{"seq":2,"manifest":` + string(m2b) + `,"keep":null}`,
		"lixo depois": `{"seq":2,"manifest":` + string(m2b) + `,"keep":[]}}`,
	} {
		e.want(e.commitRaw(body), 400, memshare.CodeBadRequest, name)
	}
	if r := e.do("GET", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(a), "read", nil); r.status != 200 {
		t.Fatalf("a geração 1 não ficou inteira: %d", r.status)
	}
	e.want(e.commitRaw(`{"seq":2,"manifest":`+string(m2b)+`,"keep":[]}`), 200, "", "geração vazia")
	e.want(e.do("GET", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(a), "read", nil), 404, memshare.CodeGoneBlob, "A depois da geração vazia")
	// Repetição: o mesmo manifesto com outro conjunto de blobs não é a mesma operação.
	e.want(e.put(a), 204, "", "A de novo")
	e.want(e.commit(2, m2, a), 409, memshare.CodeStaleSeq, "mesma sequência e manifesto, outros blobs")
	e.want(e.commit(2, m2), 200, "", "repetição exata")
}

// TestMemReupload: um reenvio é conferido como um envio novo, e repara um
// blob estragado no disco.
func TestMemReupload(t *testing.T) {
	e := startMem(t, "", func(c *MemConfig) { c.MaxBlob = 4096 })
	e.want(e.register(), 201, "", "registo")
	a, b := blobOf(1, 1000), blobOf(2, 1000)
	e.want(e.put(a), 204, "", "envio")
	e.want(e.do("POST", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(a), "write", b), 400, memshare.CodeBadRequest, "reenvio com outro corpo")
	e.want(e.do("POST", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(a), "write", blobOf(1, 5000)), 413, memshare.CodeTooLarge, "reenvio grande")
	e.want(e.commit(1, blobOf(9, 60), a), 200, "", "commit")

	path := filepath.Join(e.dir, e.id, "o", memshare.BlobName(a))
	if err := os.WriteFile(path, a[:300], 0o600); err != nil { // estragado: truncado
		t.Fatal(err)
	}
	e.want(e.put(a), 204, "", "reenvio que repara")
	if got, _ := os.ReadFile(path); !bytes.Equal(got, a) {
		t.Fatalf("o blob não foi reparado: %d bytes", len(got))
	}
}

func TestMemAuthHeaders(t *testing.T) {
	e := startMem(t, "", nil)
	b, _ := json.Marshal(map[string]string{"id": e.id, "read": memshare.TokenHash(e.read), "write": memshare.TokenHash(e.write)})
	e.want(e.do("POST", "/v1/mem", "", b, "Authorization", testToken), 401, memshare.CodeBadToken, "token do relay sem Bearer")
	e.want(e.do("POST", "/v1/mem", "", b, "Authorization", "Basic "+testToken), 401, memshare.CodeBadToken, "token do relay com outro esquema")
	e.want(e.do("POST", "/v1/mem", "", b, "Authorization", "Bearer "+testToken+"x"), 401, memshare.CodeBadToken, "token do relay mais comprido")
	e.want(e.register(), 201, "", "registo")
	m := blobOf(2, 60)
	e.want(e.commit(1, m), 200, "", "commit")

	path := "/v1/mem/" + e.id + "/manifest"
	e.want(e.do("GET", path, "", nil, "Authorization", hex.EncodeToString(e.read)), 401, memshare.CodeBadToken, "leitura sem Bearer")
	e.want(e.do("GET", path, "", nil, memWriteHeader, hex.EncodeToString(e.read)), 401, memshare.CodeBadToken, "leitura no cabeçalho de escrita")
	e.want(e.do("GET", path, "", nil, "Authorization", "Bearer "+hex.EncodeToString(e.write)), 401, memshare.CodeBadToken, "escrita como leitura")
	e.want(e.do("GET", "/v1/mem/"+e.id+"/state", "", nil, "Authorization", "Bearer "+hex.EncodeToString(e.write)), 401, memshare.CodeBadToken, "escrita no Authorization")

	// If-None-Match: comparação fraca, "*" e vários valores.
	etag := e.do("GET", path, "read", nil).header.Get("ETag")
	for _, inm := range []string{"W/" + etag, "*", `"outro", ` + etag} {
		if r := e.do("GET", path, "read", nil, "If-None-Match", inm); r.status != 304 {
			t.Fatalf("If-None-Match %s: %d", inm, r.status)
		}
	}
	if r := e.do("GET", path, "read", nil, "If-None-Match", `"outro"`); r.status != 200 {
		t.Fatalf("If-None-Match diferente: %d", r.status)
	}
}

func setFault(t *testing.T, step string) {
	t.Helper()
	memFault = func(s string) error {
		if s == step {
			return errors.New("falha simulada: " + s)
		}
		return nil
	}
	t.Cleanup(func() { memFault = nil })
}

// TestMemFaults simula falhas em cada passo: ou vale o anterior, ou o novo.
func TestMemFaults(t *testing.T) {
	e := startMem(t, "", nil)
	e.want(e.register(), 201, "", "registo")
	a, b, m1, m2 := blobOf(1, 100), blobOf(2, 100), blobOf(3, 60), blobOf(4, 60)
	e.want(e.put(a), 204, "", "envio A")
	e.want(e.commit(1, m1, a), 200, "", "commit 1")
	e.want(e.put(b), 204, "", "envio B")
	man := func(env *memEnv) []byte { return env.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil).body }

	// Falha antes do rename do state.json: fica a geração 1, também depois de reabrir.
	setFault(t, "state-rename")
	e.want(e.commit(2, m2, b), 500, memshare.CodeInternal, "commit com falha no rename")
	memFault = nil
	if !bytes.Equal(man(e), m1) {
		t.Fatal("a geração mudou com o rename falhado")
	}
	e2 := startMem(t, e.dir, nil)
	e2.id, e2.read, e2.write = e.id, e.read, e.write
	if !bytes.Equal(man(e2), m1) {
		t.Fatal("a geração mudou depois de reabrir")
	}
	if left, _ := filepath.Glob(filepath.Join(e.dir, e.id, "state-*.tmp")); len(left) != 0 {
		t.Fatalf("temporários do estado deixados: %v", left)
	}
	// O arranque apaga os envios sem commit: B tem de ser enviado de novo.
	if _, err := os.Stat(filepath.Join(e.dir, e.id, "o", memshare.BlobName(b))); !os.IsNotExist(err) {
		t.Fatalf("o envio sem commit sobreviveu ao arranque: %v", err)
	}
	e.want(e.put(b), 204, "", "B de novo")

	// Falha depois do rename (sem fsync da pasta): vale a nova, mas nada se
	// apaga, e a repetição dá sucesso.
	setFault(t, "state-sync")
	e.want(e.commit(2, m2, b), 500, memshare.CodeInternal, "commit sem fsync")
	// Enquanto a pasta não se sincroniza, nada é servido e a limpeza guarda a
	// geração anterior (é a que uma falha de energia traria de volta).
	setFault(t, "settle")
	e.want(e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil), 500, memshare.CodeInternal, "manifesto por sincronizar")
	e.want(e.commit(2, m2, b), 500, memshare.CodeInternal, "repetição por sincronizar")
	e.store.sweep(time.Now().Add(2 * time.Hour))
	pathA := filepath.Join(e.dir, e.id, "o", memshare.BlobName(a))
	if _, err := os.Stat(pathA); err != nil {
		t.Fatalf("a limpeza apagou a geração durável: %v", err)
	}
	e.checkTotal(int64(len(a) + len(b) + len(m2)))
	memFault = nil
	e.want(e.commit(2, m2, b), 200, "", "repetição depois de sincronizar")
	if !bytes.Equal(man(e), m2) {
		t.Fatal("a geração nova não ficou em vigor")
	}
	e.checkTotal(int64(len(b) + len(m2)))
	e.store.sweep(time.Now())
	if _, err := os.Stat(pathA); !os.IsNotExist(err) {
		t.Fatalf("depois de sincronizar, a geração anterior ficou: %v", err)
	}

	// Falha a promover um envio: nada fica à espera nem em tmp/.
	c := blobOf(5, 100)
	setFault(t, "blob-rename")
	e.want(e.put(c), 500, memshare.CodeInternal, "envio com falha na promoção")
	memFault = nil
	if left, _ := os.ReadDir(filepath.Join(e.dir, e.id, "tmp")); len(left) != 0 {
		t.Fatalf("temporários deixados: %d", len(left))
	}
	e.want(e.commit(3, blobOf(6, 60), c), 409, memshare.CodeMissingBlob, "commit com o envio falhado")

	// Registo interrompido: o id continua livre, e o arranque limpa o que ficou.
	r := startMem(t, "", nil)
	setFault(t, "reg-rename")
	r.want(r.register(), 500, memshare.CodeInternal, "registo com falha")
	memFault = nil
	if _, err := os.Stat(filepath.Join(r.dir, r.id)); !os.IsNotExist(err) {
		t.Fatalf("pasta do id criada: %v", err)
	}
	os.Mkdir(filepath.Join(r.dir, memRegPrefix+"queda"), 0o700)
	r2 := startMem(t, r.dir, nil)
	r2.id, r2.read, r2.write = r.id, r.read, r.write
	if left, _ := filepath.Glob(filepath.Join(r.dir, memRegPrefix+"*")); len(left) != 0 {
		t.Fatalf("registos a meio deixados: %v", left)
	}
	r2.want(r2.register(), 201, "", "registo depois da falha")
}

// TestMemOverlap: um envio interrompido não deixa nada; uma leitura já aberta
// acaba inteira mesmo que a geração mude a meio.
func TestMemOverlap(t *testing.T) {
	e := startMem(t, "", nil)
	e.want(e.register(), 201, "", "registo")

	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", e.url+"/v1/mem/"+e.id+"/o/"+memshare.BlobName(blobOf(1, 100)), pr)
	req.Header.Set(memWriteHeader, hex.EncodeToString(e.write))
	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	pw.Write(bytes.Repeat([]byte{1}, 50000))
	pw.CloseWithError(errors.New("cliente caiu"))
	<-done
	tmp := filepath.Join(e.dir, e.id, "tmp")
	for i := 0; ; i++ {
		left, _ := os.ReadDir(tmp)
		if len(left) == 0 {
			break
		}
		if i == 100 {
			t.Fatalf("envio interrompido deixou %d temporários", len(left))
		}
		time.Sleep(20 * time.Millisecond)
	}

	a, b := blobOf(7, 4<<20), blobOf(8, 100)
	e.want(e.put(a), 204, "", "envio A")
	e.want(e.commit(1, blobOf(3, 60), a), 200, "", "commit 1")
	rq, _ := http.NewRequest("GET", e.url+"/v1/mem/"+e.id+"/o/"+memshare.BlobName(a), nil)
	rq.Header.Set("Authorization", "Bearer "+hex.EncodeToString(e.read))
	resp, err := http.DefaultClient.Do(rq)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("leitura de A: %v", err)
	}
	defer resp.Body.Close()
	head := make([]byte, 1000)
	if _, err := io.ReadFull(resp.Body, head); err != nil {
		t.Fatal(err)
	}
	e.want(e.put(b), 204, "", "envio B")
	e.want(e.commit(2, blobOf(4, 60), b), 200, "", "commit 2 sem A, com a leitura de A aberta")
	rest, err := io.ReadAll(resp.Body)
	if err != nil || !bytes.Equal(append(head, rest...), a) {
		t.Fatalf("leitura aberta cortada: %d bytes, %v", len(head)+len(rest), err)
	}
}

// other é outro conector no mesmo relay.
func (e *memEnv) other() *memEnv {
	o := *e
	o.id, o.read, o.write = memshare.NewID(), memshare.NewToken(), memshare.NewToken()
	return &o
}

// checkTotal confere que o total do relay é a soma das pegadas.
func (e *memEnv) checkTotal(want int64) {
	e.t.Helper()
	s := e.store
	s.mu.Lock()
	var sum int64
	for _, c := range s.conns {
		c.mu.Lock()
		sum += c.footprint()
		c.mu.Unlock()
	}
	s.mu.Unlock()
	s.qmu.Lock()
	total := s.total
	s.qmu.Unlock()
	if total != sum || (want >= 0 && total != want) {
		e.t.Fatalf("total %d, soma das pegadas %d, quero %d", total, sum, want)
	}
}

func TestMemRevoke(t *testing.T) {
	e := startMem(t, "", func(c *MemConfig) { c.MaxConns = 1 })
	e.want(e.register(), 201, "", "registo")
	a, m := blobOf(1, 100), blobOf(2, 60)
	e.want(e.put(a), 204, "", "envio")
	e.want(e.commit(1, m, a), 200, "", "commit")
	e.want(e.put(blobOf(3, 100)), 204, "", "envio à espera")
	f := e.other()
	e.want(f.register(), 507, memshare.CodeQuota, "segundo conector vivo com MaxConns 1")

	e.want(e.do("POST", "/v1/mem/"+e.id+"/revoke", "read", nil), 401, memshare.CodeBadToken, "revogar com o token de leitura")
	e.want(e.do("POST", "/v1/mem/"+e.id+"/revoke", "write", nil), 200, "", "revogar")
	base := "/v1/mem/" + e.id
	e.want(e.do("GET", base+"/manifest", "read", nil), 410, memshare.CodeRevoked, "manifesto")
	e.want(e.do("GET", base+"/o/"+memshare.BlobName(a), "read", nil), 410, memshare.CodeRevoked, "blob")
	e.want(e.do("GET", base+"/state", "write", nil), 410, memshare.CodeRevoked, "estado")
	e.want(e.put(a), 410, memshare.CodeRevoked, "envio")
	e.want(e.commit(2, m, a), 410, memshare.CodeRevoked, "commit")
	e.want(e.do("POST", base+"/revoke", "write", nil), 410, memshare.CodeRevoked, "revogar de novo")
	e.want(e.register(), 409, memshare.CodeExists, "registar o id revogado")
	if left, _ := os.ReadDir(filepath.Join(e.dir, e.id, "o")); len(left) != 0 {
		t.Fatalf("ficaram %d blobs depois de revogar", len(left))
	}
	e.checkTotal(0)
	e.want(f.register(), 201, "", "o revogado não conta para MaxConns")

	// Depois de reabrir continua revogado, e o estado guardado não tem dados.
	e2 := startMem(t, e.dir, func(c *MemConfig) { c.MaxConns = 1 })
	e2.id, e2.read, e2.write = e.id, e.read, e.write
	e2.want(e2.do("GET", base+"/manifest", "read", nil), 410, memshare.CodeRevoked, "manifesto depois de reabrir")
	e2.want(e2.register(), 409, memshare.CodeExists, "registar o revogado depois de reabrir")
	raw, _ := os.ReadFile(filepath.Join(e.dir, e.id, memStateFile))
	var st memState
	if json.Unmarshal(raw, &st) != nil || !st.Revoked || len(st.Manifest) != 0 || len(st.Blobs) != 0 || st.Seq != 1 {
		t.Fatalf("estado revogado: %s", raw)
	}
}

// TestMemRevokeDuringUpload: um envio que acaba depois da revogação é recusado
// e não deixa nada.
func TestMemRevokeDuringUpload(t *testing.T) {
	e := startMem(t, "", nil)
	e.want(e.register(), 201, "", "registo")
	blob := blobOf(4, 100000)
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", e.url+"/v1/mem/"+e.id+"/o/"+memshare.BlobName(blob), pr)
	req.Header.Set(memWriteHeader, hex.EncodeToString(e.write))
	got := make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			got <- -1
			return
		}
		defer resp.Body.Close()
		if pe := memshare.ReadError(resp); pe != nil && pe.Code == memshare.CodeRevoked {
			got <- 410
			return
		}
		got <- -resp.StatusCode // sem o erro do protocolo
	}()
	pw.Write(blob[:50000])
	waitFiles(t, filepath.Join(e.dir, e.id, "tmp"), 1) // o envio já passou a autorização
	e.want(e.do("POST", "/v1/mem/"+e.id+"/revoke", "write", nil), 200, "", "revogar a meio do envio")
	pw.Write(blob[50000:])
	pw.Close()
	if code := <-got; code != 410 {
		t.Fatalf("envio acabado depois da revogação: %d", code)
	}
	if left, _ := os.ReadDir(filepath.Join(e.dir, e.id, "o")); len(left) != 0 {
		t.Fatalf("o envio deixou %d blobs", len(left))
	}
	e.checkTotal(0)
}

// waitFiles espera até a pasta ter n entradas.
func waitFiles(t *testing.T, dir string, n int) {
	t.Helper()
	for i := 0; ; i++ {
		left, _ := os.ReadDir(dir)
		if len(left) == n {
			return
		}
		if i == 200 {
			t.Fatalf("%s: %d entradas, quero %d", dir, len(left), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestMemQuotas(t *testing.T) {
	e := startMem(t, "", func(c *MemConfig) {
		c.MaxBlob, c.MaxConnBytes, c.MaxPendingBytes, c.MaxPendingBlobs, c.MaxTotal = 1100, 2500, 2500, 3, 5000
	})
	e.want(e.register(), 201, "", "registo")
	a, b, c := blobOf(1, 1000), blobOf(2, 1000), blobOf(3, 1000)
	m := blobOf(9, 60)
	e.want(e.put(a), 204, "", "A")
	e.want(e.put(b), 204, "", "B")
	e.want(e.put(c), 507, memshare.CodeQuota, "C passa a quota dos envios à espera")
	e.want(e.commit(1, m, a, b), 200, "", "commit A+B")
	e.checkTotal(int64(len(a) + len(b) + len(m)))

	// Cheio (2063 de 2500), consegue publicar a geração seguinte: a quota
	// dos envios à espera é à parte.
	c2 := blobOf(4, 1000)
	e.want(e.put(c), 204, "", "C")
	e.want(e.put(c2), 204, "", "C2")
	e.want(e.commit(2, m, a, b, c), 507, memshare.CodeQuota, "geração acima da quota do conector")
	e.want(e.commit(2, m, c, c2), 200, "", "geração seguinte com o conector cheio")
	e.checkTotal(int64(len(c) + len(c2) + len(m)))

	// Em número de envios à espera.
	small := func(i byte) []byte { return blobOf(10+i, 50) }
	for i := byte(0); i < 3; i++ {
		e.want(e.put(small(i)), 204, "", "pequeno")
	}
	e.want(e.put(small(3)), 507, memshare.CodeQuota, "quarto envio à espera com MaxPendingBlobs 3")

	// O total do relay: o outro conector só tem o que sobra, e a reserva
	// conta antes de ler (sem Content-Length reserva MaxBlob).
	f := e.other()
	e.want(f.register(), 201, "", "outro conector")
	e.checkTotal(-1)
	used := e.store.total
	room := e.store.cfg.MaxTotal - used // 5000 - 2063 - 150 = 2787
	e.want(f.put(blobOf(5, 1000)), 204, "", "cabe no total")
	e.want(f.put(blobOf(6, 1000)), 204, "", "cabe no total")
	if room-2002 >= 1001 {
		t.Fatalf("o teste esperava o total quase cheio: sobram %d", room-2002)
	}
	e.want(f.put(blobOf(7, 1000)), 507, memshare.CodeQuota, "passa do total")
	e.checkTotal(-1)
}

func TestMemSweep(t *testing.T) {
	e := startMem(t, "", nil)
	e.want(e.register(), 201, "", "registo")
	a, loose, m := blobOf(1, 100), blobOf(2, 100), blobOf(3, 60)
	e.want(e.put(a), 204, "", "A")
	e.want(e.commit(1, m, a), 200, "", "commit")
	e.want(e.put(loose), 204, "", "envio sem commit")
	dir := filepath.Join(e.dir, e.id)
	orphan := filepath.Join(dir, "o", strings.Repeat("ab", 32))
	os.WriteFile(orphan, []byte("x"), 0o600)
	oldTmp, newTmp := filepath.Join(dir, "tmp", "up-velho"), filepath.Join(dir, "tmp", "up-novo")
	os.WriteFile(oldTmp, []byte("x"), 0o600)
	os.WriteFile(newTmp, []byte("x"), 0o600)
	os.Chtimes(oldTmp, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour))

	// Antes da hora: só saem o órfão e o temporário velho.
	e.store.sweep(time.Now())
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	if exists(orphan) || exists(oldTmp) || !exists(newTmp) || !exists(filepath.Join(dir, "o", memshare.BlobName(loose))) {
		t.Fatal("a limpeza tirou o que não devia, ou deixou o que devia tirar")
	}
	e.checkTotal(int64(len(a) + len(m) + len(loose)))

	// Passada a hora, o envio sem commit sai; a geração em vigor fica.
	e.store.sweep(time.Now().Add(2 * time.Hour))
	if exists(filepath.Join(dir, "o", memshare.BlobName(loose))) || !exists(filepath.Join(dir, "o", memshare.BlobName(a))) {
		t.Fatal("o envio velho ficou, ou a geração em vigor saiu")
	}
	e.checkTotal(int64(len(a) + len(m)))
	e.want(e.commit(2, blobOf(4, 60), a, loose), 409, memshare.CodeMissingBlob, "commit com o envio expirado")
}

// TestMemLimiter: tokens errados bloqueiam o IP na memória, não nas salas.
func TestMemLimiter(t *testing.T) {
	e := startMem(t, "", func(c *MemConfig) { c.MaxFails = 3 })
	e.want(e.register(), 201, "", "registo")
	e.want(e.commit(1, blobOf(1, 60)), 200, "", "commit")
	bad := *e
	bad.read = memshare.NewToken()
	for i := 0; i < 3; i++ {
		bad.want(bad.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil), 401, memshare.CodeBadToken, "token errado")
	}
	r := e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil)
	e.want(r, 503, memshare.CodeBusy, "token certo com o IP bloqueado")
	if r.header.Get("Retry-After") == "" {
		t.Fatal("503 sem Retry-After")
	}
	if r := e.do("GET", "/v1/mem", "", nil); r.status != 200 {
		t.Fatalf("capacidades com o IP bloqueado: %d", r.status)
	}
	if e.hub.fails.locked("127.0.0.1") {
		t.Fatal("o bloqueio da memória chegou às salas")
	}
}

// TestMemBusy: acima de MaxRequests pedidos ao mesmo tempo, busy.
func TestMemBusy(t *testing.T) {
	e := startMem(t, "", func(c *MemConfig) { c.MaxRequests = 1 })
	e.want(e.register(), 201, "", "registo")
	blob := blobOf(5, 1000)
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", e.url+"/v1/mem/"+e.id+"/o/"+memshare.BlobName(blob), pr)
	req.Header.Set(memWriteHeader, hex.EncodeToString(e.write))
	done := make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- -1
			return
		}
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	pw.Write(blob[:10])
	waitFiles(t, filepath.Join(e.dir, e.id, "tmp"), 1)
	e.want(e.do("GET", "/v1/mem/"+e.id+"/state", "write", nil), 503, memshare.CodeBusy, "segundo pedido")
	e.want(e.do("GET", "/v1/mem", "", nil), 503, memshare.CodeBusy, "capacidades também contam")
	pw.Write(blob[10:])
	pw.Close()
	if code := <-done; code != 204 {
		t.Fatalf("o primeiro pedido: %d", code)
	}
	e.want(e.do("GET", "/v1/mem/"+e.id+"/state", "write", nil), 200, "", "depois de acabar")
}

// TestMemConcurrent: envios, commits, leituras e uma revogação ao mesmo
// tempo; no fim o total bate certo e nada fica para trás.
func TestMemConcurrent(t *testing.T) {
	e := startMem(t, "", func(c *MemConfig) { c.MaxRequests = 64 })
	e.want(e.register(), 201, "", "registo")
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				b := blobOf(byte(w*16+i), 2000)
				if e.put(b).status != 204 {
					return // revogado entretanto
				}
				seq := uint64(w*100 + i + 1)
				e.commit(seq, blobOf(byte(i), 60), b)
				e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil)
				e.do("GET", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(b), "read", nil)
			}
		}(w)
	}
	time.Sleep(30 * time.Millisecond)
	e.do("POST", "/v1/mem/"+e.id+"/revoke", "write", nil)
	wg.Wait()
	e.want(e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil), 410, memshare.CodeRevoked, "depois")
	e.checkTotal(0)
	e.store.sweep(time.Now()) // no Windows um blob aberto não se apaga: fica para a limpeza
	if left, _ := os.ReadDir(filepath.Join(e.dir, e.id, "o")); len(left) != 0 {
		t.Fatalf("ficaram %d blobs", len(left))
	}
}

// TestMemRevokeUnsynced: uma revogação sem fsync da pasta só é confirmada
// (revoked) depois de sincronizar; até lá os dados ficam e nada é servido.
func TestMemRevokeUnsynced(t *testing.T) {
	e := startMem(t, "", nil)
	e.want(e.register(), 201, "", "registo")
	a := blobOf(1, 100)
	e.want(e.put(a), 204, "", "envio")
	e.want(e.commit(1, blobOf(2, 60), a), 200, "", "commit")
	setFault(t, "state-sync")
	e.want(e.do("POST", "/v1/mem/"+e.id+"/revoke", "write", nil), 500, memshare.CodeInternal, "revogar sem fsync")
	setFault(t, "settle")
	e.want(e.do("POST", "/v1/mem/"+e.id+"/revoke", "write", nil), 500, memshare.CodeInternal, "repetição por sincronizar")
	e.want(e.do("GET", "/v1/mem/"+e.id+"/o/"+memshare.BlobName(a), "read", nil), 500, memshare.CodeInternal, "blob por sincronizar")
	e.store.sweep(time.Now())
	if left, _ := os.ReadDir(filepath.Join(e.dir, e.id, "o")); len(left) != 1 {
		t.Fatalf("a limpeza apagou dados de uma revogação por confirmar: %d", len(left))
	}
	memFault = nil
	e.want(e.do("POST", "/v1/mem/"+e.id+"/revoke", "write", nil), 410, memshare.CodeRevoked, "repetição depois de sincronizar")
	e.store.sweep(time.Now())
	if left, _ := os.ReadDir(filepath.Join(e.dir, e.id, "o")); len(left) != 0 {
		t.Fatalf("revogado e sincronizado, ficaram %d blobs", len(left))
	}
	e.checkTotal(0)
}

// TestMemAccounting: um blob em vigor e enviado de novo conta uma vez; um
// envio lento não perde o temporário na limpeza.
func TestMemAccounting(t *testing.T) {
	e := startMem(t, "", nil)
	e.want(e.register(), 201, "", "registo")
	a, m := blobOf(1, 1000), blobOf(2, 60)
	e.want(e.put(a), 204, "", "envio")
	e.want(e.commit(1, m, a), 200, "", "commit")
	e.want(e.put(a), 204, "", "A de novo")
	e.checkTotal(int64(len(a) + len(m)))

	slow := blobOf(3, 5000)
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", e.url+"/v1/mem/"+e.id+"/o/"+memshare.BlobName(slow), pr)
	req.Header.Set(memWriteHeader, hex.EncodeToString(e.write))
	req.ContentLength = int64(len(slow))
	done := make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- -1
			return
		}
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	pw.Write(slow[:100])
	tmp := filepath.Join(e.dir, e.id, "tmp")
	waitFiles(t, tmp, 1)
	e.checkTotal(int64(len(a) + len(m) + len(slow))) // a reserva conta
	left, _ := os.ReadDir(tmp)
	old := time.Now().Add(-3 * time.Hour)
	os.Chtimes(filepath.Join(tmp, left[0].Name()), old, old)
	e.store.sweep(time.Now())
	if l, _ := os.ReadDir(tmp); len(l) != 1 {
		t.Fatal("a limpeza apagou o temporário de um envio em curso")
	}
	pw.Write(slow[100:])
	pw.Close()
	if code := <-done; code != 204 {
		t.Fatalf("envio lento: %d", code)
	}
	e.checkTotal(int64(len(a) + len(m) + len(slow)))
}

// TestMemProxyIP: atrás de um proxy de confiança o limitador vê o cliente;
// numa ligação direta, X-Forwarded-For não conta.
func TestMemProxyIP(t *testing.T) {
	s, err := OpenMem(MemConfig{Dir: t.TempDir(), TrustedProxies: []string{"10.0.0.0/8", "127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, c := range []struct{ remote, xff, want string }{
		{"127.0.0.1:1", "1.2.3.4", "1.2.3.4"},
		{"127.0.0.1:1", "9.9.9.9, 1.2.3.4, 10.1.2.3", "1.2.3.4"},
		{"127.0.0.1:1", "", "127.0.0.1"},
		{"127.0.0.1:1", "lixo", "127.0.0.1"},
		{"8.8.8.8:1", "1.2.3.4", "8.8.8.8"},
	} {
		r := httptest.NewRequest("GET", "/v1/mem", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := s.clientIP(r); got != c.want {
			t.Errorf("%s + %q = %s, quero %s", c.remote, c.xff, got, c.want)
		}
	}
	if _, err := OpenMem(MemConfig{Dir: t.TempDir(), TrustedProxies: []string{"não-é-ip"}}); err == nil {
		t.Fatal("proxy inválido aceite")
	}

	// Pelo mesmo proxy, um cliente com tokens errados não bloqueia outro.
	e := startMem(t, "", func(c *MemConfig) { c.MaxFails, c.TrustedProxies = 2, []string{"127.0.0.1"} })
	e.want(e.register(), 201, "", "registo")
	e.want(e.commit(1, blobOf(1, 60)), 200, "", "commit")
	bad := *e
	bad.read = memshare.NewToken()
	for i := 0; i < 2; i++ {
		bad.want(bad.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil, "X-Forwarded-For", "1.1.1.1"), 401, memshare.CodeBadToken, "errado")
	}
	e.want(e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil, "X-Forwarded-For", "1.1.1.1"), 503, memshare.CodeBusy, "o cliente bloqueado")
	if r := e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil, "X-Forwarded-For", "2.2.2.2"); r.status != 200 {
		t.Fatalf("outro cliente pelo mesmo proxy: %d", r.status)
	}
}

func TestMemBadSizes(t *testing.T) {
	e := startMem(t, "", nil)
	e.want(e.register(), 201, "", "registo")
	a := blobOf(1, 100)
	e.want(e.put(a), 204, "", "envio")
	e.want(e.commit(1, blobOf(2, 60), a), 200, "", "commit")
	path := filepath.Join(e.dir, e.id, memStateFile)
	raw, _ := os.ReadFile(path)
	raw = bytes.Replace(raw, []byte(`":`+strconv.Itoa(len(a))+`}`), []byte(`":-1000000}`), 1)
	os.WriteFile(path, raw, 0o600)
	e2 := startMem(t, e.dir, nil)
	e2.id, e2.read = e.id, e.read
	e2.want(e2.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil), 500, memshare.CodeInternal, "tamanho negativo")
	e2.checkTotal(0)
}

func TestFailTableKeepsLock(t *testing.T) {
	ft := newFailTable(2, time.Millisecond, time.Hour)
	ft.fail("1.1.1.1")
	if !ft.fail("1.1.1.1") || !ft.locked("1.1.1.1") {
		t.Fatal("não bloqueou")
	}
	time.Sleep(5 * time.Millisecond) // a janela acabou, o bloqueio não
	ft.fail("1.1.1.1")
	if !ft.locked("1.1.1.1") {
		t.Fatal("uma falha atrasada apagou o bloqueio")
	}
}

// TestMemDeadline: um pedido parado a meio é cortado no prazo e não deixa
// nada; o prazo sai da ligação reutilizada.
func TestMemDeadline(t *testing.T) {
	e := startMem(t, "", func(c *MemConfig) { c.RequestTimeout = 300 * time.Millisecond })
	e.want(e.register(), 201, "", "registo")

	blob := blobOf(1, 1000)
	pr, pw := io.Pipe()
	defer pw.Close()
	req, _ := http.NewRequest("POST", e.url+"/v1/mem/"+e.id+"/o/"+memshare.BlobName(blob), pr)
	req.Header.Set(memWriteHeader, hex.EncodeToString(e.write))
	done := make(chan struct{})
	go func() {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
		close(done)
	}()
	pw.Write(blob[:10]) // e para
	start := time.Now()
	waitFiles(t, filepath.Join(e.dir, e.id, "tmp"), 1)
	waitFiles(t, filepath.Join(e.dir, e.id, "tmp"), 0)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("o envio parado demorou %s a ser cortado", d)
	}
	pw.CloseWithError(errors.New("fim"))
	<-done
	e.checkTotal(0)

	// Dois pedidos na mesma ligação, com uma pausa maior do que o prazo.
	reused := false
	trace := &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { reused = i.Reused }}
	get := func() int {
		r, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), "GET", e.url+"/v1/mem/"+e.id+"/state", nil)
		r.Header.Set(memWriteHeader, hex.EncodeToString(e.write))
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	if get() != 200 {
		t.Fatal("primeiro pedido")
	}
	time.Sleep(600 * time.Millisecond)
	if get() != 200 || !reused {
		t.Fatalf("pedido na ligação reutilizada depois do prazo: reutilizada=%v", reused)
	}
}
