package relay

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/memory"
	"github.com/rafaellucena31/controller/internal/memshare"
)

// memEnv é um relay com memória externa e um conector por registar.
type memEnv struct {
	t     *testing.T
	url   string
	dir   string
	id    string
	read  []byte
	write []byte
}

func startMem(t *testing.T, dir string, mod func(*MemConfig)) *memEnv {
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
	ts := httptest.NewServer(NewHub(HubConfig{Token: testToken, Mem: s}))
	t.Cleanup(ts.Close)
	return &memEnv{t: t, url: ts.URL, dir: dir, id: memshare.NewID(), read: memshare.NewToken(), write: memshare.NewToken()}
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

func TestMemOff(t *testing.T) {
	ts := httptest.NewServer(NewHub(HubConfig{Token: testToken}))
	defer ts.Close()
	for _, p := range []string{"/v1/mem", "/v1/mem/" + memshare.NewID() + "/manifest"} {
		resp, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 || resp.Header.Get(memshare.HeaderMem) != "" || memshare.ReadError(resp) != nil {
			t.Fatalf("%s sem memória: %d, cabeçalho %q", p, resp.StatusCode, resp.Header.Get(memshare.HeaderMem))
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
	keep := make([][]byte, memMaxKeep+1)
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

	// Falha depois do rename (sem fsync da pasta): vale a nova, mas nada se
	// apaga, e a repetição dá sucesso.
	setFault(t, "state-sync")
	e.want(e.commit(2, m2, b), 500, memshare.CodeInternal, "commit sem fsync")
	memFault = nil
	if !bytes.Equal(man(e), m2) {
		t.Fatal("a geração nova não ficou em vigor")
	}
	if _, err := os.Stat(filepath.Join(e.dir, e.id, "o", memshare.BlobName(a))); err != nil {
		t.Fatalf("o blob da geração anterior foi apagado sem fsync: %v", err)
	}
	e.want(e.commit(2, m2, b), 200, "", "repetição depois da falha")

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
