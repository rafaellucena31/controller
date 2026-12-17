package relay

// Medições da memória externa, para acompanhar (não são condições dos
// testes). Volume de referência do plano: um projeto com 500 notas de 2 KB
// (cerca de 1 MB em claro).
//
//	go test ./internal/relay -run '^$' -bench Mem -benchmem

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/rafaellucena31/controller/internal/memory"
	"github.com/rafaellucena31/controller/internal/memshare"
)

func benchEnv(b *testing.B) *memEnv {
	e := startMem(b, "", func(c *MemConfig) { c.MaxRequests = 1024 })
	if r := e.register(); r.status != 201 {
		b.Fatalf("registo: %d", r.status)
	}
	return e
}

// get faz um GET e descarta o corpo, sem os testes de memEnv.do (que lê tudo).
func (e *memEnv) get(b *testing.B, path, inm string) int {
	req, _ := http.NewRequest("GET", e.url+path, nil)
	req.Header.Set("Authorization", "Bearer "+hex.EncodeToString(e.read))
	if inm != "" {
		req.Header.Set("If-None-Match", inm)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

// notes500 são 500 notas de cerca de 2 KB, com texto variado (comprime como texto real, não como zeros).
func notes500() []memory.Note {
	words := strings.Fields("servidor ligação relay pacote nota projeto configuração porta certificado " +
		"utilizador pasta ficheiro serviço chave registo memória conector cliente hub sala")
	notes := make([]memory.Note, 500)
	for i := range notes {
		var body strings.Builder
		for j := 0; body.Len() < 2000; j++ {
			body.WriteString(words[(i*7+j*13)%len(words)])
			body.WriteString(fmt.Sprintf(" %d ", (i*31+j)%997))
		}
		notes[i] = memory.Note{Name: fmt.Sprintf("nota-%03d", i), Description: "nota de medição " + fmt.Sprint(i),
			Type: "project", Body: body.String(), Version: fmt.Sprintf("%016x", i)}
	}
	return notes
}

// BenchmarkMemPublish500: o hub cifra e publica um projeto de 500 notas
// (pacote, envio, manifesto, commit).
func BenchmarkMemPublish500(b *testing.B) {
	e := benchEnv(b)
	var k memshare.Keys
	notes := notes500()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		plain, sum, err := memshare.EncodePackage("proj", notes)
		if err != nil {
			b.Fatal(err)
		}
		blob, err := memshare.SealPackage(k, e.id, "proj", plain)
		if err != nil {
			b.Fatal(err)
		}
		if r := e.put(blob); r.status != 204 {
			b.Fatalf("envio: %d", r.status)
		}
		m, err := memshare.SealManifest(k, e.id, memshare.Manifest{V: 1, Seq: uint64(i + 1), Name: "x",
			Projects: []memshare.ManifestProject{{ID: "proj", Name: "proj", Notes: 500, Blob: memshare.BlobName(blob), Size: int64(len(blob)), Sum: sum}}})
		if err != nil {
			b.Fatal(err)
		}
		if r := e.commit(uint64(i+1), m, blob); r.status != 200 {
			b.Fatalf("commit: %d", r.status)
		}
		if i == 0 {
			b.ReportMetric(float64(len(plain))/1024, "KB-claro")
			b.ReportMetric(float64(len(blob))/1024, "KB-cifrado")
		}
	}
}

// BenchmarkMemConsume500: quem consome descarrega e abre o mesmo projeto
// (manifesto, blob, decifrar, validar as 500 notas).
func BenchmarkMemConsume500(b *testing.B) {
	e := benchEnv(b)
	var k memshare.Keys
	plain, sum, _ := memshare.EncodePackage("proj", notes500())
	blob, _ := memshare.SealPackage(k, e.id, "proj", plain)
	e.put(blob)
	m, _ := memshare.SealManifest(k, e.id, memshare.Manifest{V: 1, Seq: 1, Name: "x",
		Projects: []memshare.ManifestProject{{ID: "proj", Name: "proj", Notes: 500, Blob: memshare.BlobName(blob), Size: int64(len(blob)), Sum: sum}}})
	if r := e.commit(1, m, blob); r.status != 200 {
		b.Fatalf("commit: %d", r.status)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil)
		man, err := memshare.OpenManifest(k, e.id, r.body)
		if err != nil {
			b.Fatal(err)
		}
		p := man.Projects[0]
		r = e.do("GET", "/v1/mem/"+e.id+"/o/"+p.Blob, "read", nil)
		notes, rej, _, err := memshare.OpenPackage(k, e.id, "proj", r.body, p.Sum, memshare.MaxConnectorPlain)
		if err != nil || len(notes) != 500 || len(rej) != 0 {
			b.Fatalf("pacote: %v %d %d", err, len(notes), len(rej))
		}
	}
}

// BenchmarkMemManifest304: a verificação sem alterações (um pedido, da RAM).
func BenchmarkMemManifest304(b *testing.B) {
	e := benchEnv(b)
	e.commit(1, blobOf(1, 64<<10))
	etag := e.do("GET", "/v1/mem/"+e.id+"/manifest", "read", nil).header.Get("ETag")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if c := e.get(b, "/v1/mem/"+e.id+"/manifest", etag); c != 304 {
			b.Fatalf("%d", c)
		}
	}
}

// BenchmarkMemBlob1MiB: servir um blob de 1 MiB.
func BenchmarkMemBlob1MiB(b *testing.B) {
	e := benchEnv(b)
	blob := blobOf(7, 1<<20)
	e.put(blob)
	e.commit(1, blobOf(1, 100), blob)
	b.SetBytes(int64(len(blob)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if c := e.get(b, "/v1/mem/"+e.id+"/o/"+memshare.BlobName(blob), ""); c != 200 {
			b.Fatalf("%d", c)
		}
	}
}

// BenchmarkMemUpload1MiB: receber um blob de 1 MiB (hash, fsync, promoção).
func BenchmarkMemUpload1MiB(b *testing.B) {
	e := benchEnv(b)
	blobs := make([][]byte, 8)
	for i := range blobs {
		blobs[i] = blobOf(byte(i), 1<<20)
	}
	b.SetBytes(1 << 20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if r := e.put(blobs[i%len(blobs)]); r.status != 204 {
			b.Fatalf("%d", r.status)
		}
	}
}

// BenchmarkMemCommit: um commit com 20 blobs (state.json com fsync).
func BenchmarkMemCommit(b *testing.B) {
	e := benchEnv(b)
	var keep [][]byte
	for i := 0; i < 20; i++ {
		x := blobOf(byte(i), 1000)
		e.put(x)
		keep = append(keep, x)
	}
	m := blobOf(1, 4096)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m[1] = byte(i) // outro manifesto em cada geração
		m[2] = byte(i >> 8)
		if r := e.commit(uint64(i+1), bytes.Clone(m), keep...); r.status != 200 {
			b.Fatalf("%d", r.status)
		}
	}
}
