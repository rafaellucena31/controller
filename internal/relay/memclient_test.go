package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/memshare"
)

func init() { memAllowHTTP = true } // os servidores de teste são http://127.0.0.1

func wantCode(t *testing.T, err error, code memshare.Code, what string) {
	t.Helper()
	var pe *memshare.Error
	if !errors.As(err, &pe) || pe.Code != code {
		t.Fatalf("%s: %v, quero %s", what, err, code)
	}
}

func TestMemClientFlow(t *testing.T) {
	s, err := OpenMem(MemConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := httptest.NewServer(NewHub(HubConfig{Token: testToken, Mem: s}))
	defer ts.Close()
	c, err := MemClientFor(strings.Replace(ts.URL, "http://", "ws://", 1), "") // o endereço do hub também serve
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	caps, err := c.Caps(ctx)
	if err != nil || caps.MaxBlob != memshare.MaxBlob || caps.MaxKeep != 512 {
		t.Fatalf("capacidades: %+v %v", caps, err)
	}
	id, read, write := memshare.NewID(), memshare.NewToken(), memshare.NewToken()
	wantCode(t, c.Register(ctx, "errado", id, read, write), memshare.CodeBadToken, "registo com o token errado")
	if err := c.Register(ctx, testToken, id, read, write); err != nil {
		t.Fatal(err)
	}
	wantCode(t, c.Register(ctx, testToken, id, read, write), memshare.CodeExists, "registo repetido")

	a, m := blobOf(1, 500), blobOf(2, 60)
	if err := c.Upload(ctx, id, write, a); err != nil {
		t.Fatal(err)
	}
	res, err := c.Commit(ctx, id, write, 1, m, []string{memshare.BlobName(a)})
	if err != nil || res.Seq != 1 || res.Sum != sum256(m) {
		t.Fatalf("commit: %+v %v", res, err)
	}
	st, err := c.State(ctx, id, write)
	if err != nil || st.Seq != 1 || len(st.Blobs) != 1 || st.Blobs[0] != memshare.BlobName(a) {
		t.Fatalf("estado: %+v %v", st, err)
	}
	got, etag, nm, err := c.Manifest(ctx, id, read, "")
	if err != nil || nm || !bytes.Equal(got, m) || etag == "" {
		t.Fatalf("manifesto: %v %v", nm, err)
	}
	if got, _, nm, err = c.Manifest(ctx, id, read, etag); err != nil || !nm || got != nil {
		t.Fatalf("manifesto com o ETag: %v %v", nm, err)
	}
	if b, err := c.Blob(ctx, id, read, memshare.BlobName(a)); err != nil || !bytes.Equal(b, a) {
		t.Fatalf("blob: %v", err)
	}
	if _, err := c.Commit(ctx, id, write, 2, blobOf(3, 60), nil); err != nil {
		t.Fatalf("geração vazia: %v", err)
	}
	_, err = c.Blob(ctx, id, read, memshare.BlobName(a))
	wantCode(t, err, memshare.CodeGoneBlob, "blob da geração anterior")
	_, _, _, err = c.Manifest(ctx, id, write, "")
	wantCode(t, err, memshare.CodeBadToken, "manifesto com o token de escrita")

	if err := c.Revoke(ctx, id, write); err != nil {
		t.Fatal(err)
	}
	if err := c.Revoke(ctx, id, write); err != nil {
		t.Fatalf("revogar de novo: %v", err)
	}
	_, _, _, err = c.Manifest(ctx, id, read, "")
	wantCode(t, err, memshare.CodeRevoked, "manifesto revogado")

	if c2, _ := MemClientFor(ts.URL, ""); c2 != c {
		t.Fatal("o cliente não é reaproveitado")
	}
}

func TestMemClientPin(t *testing.T) {
	s, err := OpenMem(MemConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := httptest.NewTLSServer(NewHub(HubConfig{Token: testToken, Mem: s}))
	defer ts.Close()
	sum := sha256.Sum256(ts.Certificate().Raw)
	pin := hex.EncodeToString(sum[:])
	ctx := context.Background()

	c, _ := MemClientFor(ts.URL, pin)
	if _, err := c.Caps(ctx); err != nil {
		t.Fatalf("com o pin certo: %v", err)
	}
	bad, _ := MemClientFor(ts.URL, strings.Repeat("0", 64))
	if _, err := bad.Caps(ctx); err == nil || !strings.Contains(err.Error(), "pin") {
		t.Fatalf("com o pin errado: %v", err)
	}
	none, _ := MemClientFor(ts.URL, "")
	if _, err := none.Caps(ctx); err == nil || errors.Is(err, ErrNoMem) {
		t.Fatalf("sem pin, certificado autoassinado: %v", err)
	}
}

// fakeRelay responde com h a todos os pedidos.
func fakeRelay(t *testing.T, h http.HandlerFunc) *MemClient {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c, err := MemClientFor(ts.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMemClientErrors(t *testing.T) {
	ctx := context.Background()
	id, tok := memshare.NewID(), memshare.NewToken()

	// Relay sem memória externa.
	ts := httptest.NewServer(NewHub(HubConfig{Token: testToken}))
	defer ts.Close()
	c, _ := MemClientFor(ts.URL, "")
	if _, err := c.Caps(ctx); !errors.Is(err, ErrNoMem) {
		t.Fatalf("relay sem memória: %v", err)
	}
	if err := c.Register(ctx, testToken, id, tok, memshare.NewToken()); !errors.Is(err, ErrForeign) {
		t.Fatalf("registo num relay sem memória: %v", err)
	}

	// Um proxy com 401: não é um bad_token do relay.
	c = fakeRelay(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"bad_token"}`, http.StatusUnauthorized)
	})
	_, _, _, err := c.Manifest(ctx, id, tok, "")
	var pe *memshare.Error
	if !errors.Is(err, ErrForeign) || errors.As(err, &pe) {
		t.Fatalf("401 de um proxy: %v", err)
	}

	// O relay ocupado não passa por «sem memória».
	c = fakeRelay(t, func(w http.ResponseWriter, r *http.Request) { memshare.WriteError(w, memshare.CodeBusy) })
	if _, err := c.Caps(ctx); errors.Is(err, ErrNoMem) {
		t.Fatalf("busy nas capacidades: %v", err)
	}

	// Redirecionamento.
	c = fakeRelay(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://outro.exemplo/v1/mem", http.StatusFound)
	})
	if _, err := c.Caps(ctx); !errors.Is(err, ErrRedirect) {
		t.Fatalf("redirecionamento: %v", err)
	}

	// Resposta grande demais, com e sem Content-Length.
	for _, length := range []bool{true, false} {
		c = fakeRelay(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(memshare.HeaderMem, "1")
			big := bytes.Repeat([]byte{1}, memshare.MaxManifest+100)
			if length {
				w.Header().Set("Content-Length", strconv.Itoa(len(big)))
				w.WriteHeader(200)
				w.(http.Flusher).Flush() // só os cabeçalhos: o cliente tem de recusar sem esperar pelo corpo
				time.Sleep(50 * time.Millisecond)
			} else {
				w.Write(big[:10])
				w.(http.Flusher).Flush() // em blocos, sem Content-Length
				big = big[10:]
			}
			w.Write(big)
		})
		if _, _, _, err := c.Manifest(ctx, id, tok, ""); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("manifesto grande (Content-Length %v): %v", length, err)
		}
	}

	// Blob trocado pelo relay.
	c = fakeRelay(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(memshare.HeaderMem, "1")
		w.Write(blobOf(9, 100))
	})
	if _, err := c.Blob(ctx, id, tok, memshare.BlobName(blobOf(1, 100))); !errors.Is(err, ErrBadBlob) {
		t.Fatalf("blob trocado: %v", err)
	}

	// Servidor lento: o prazo corta.
	release := make(chan struct{})
	c = fakeRelay(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.Caps(short); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("servidor lento: %v em %s", err, time.Since(start))
	}
}

func TestMemBase(t *testing.T) {
	for in, want := range map[string]string{
		"https://relay.exemplo":          "https://relay.exemplo",
		"wss://relay.exemplo:8443/x?y=1": "https://relay.exemplo:8443",
		"ws://127.0.0.1:9000":            "http://127.0.0.1:9000",
		"http://localhost:1":             "http://localhost:1",
		"http://relay.exemplo":           "",
		"http://192.168.1.10":            "",
		"https://user@relay.exemplo":     "",
		"ftp://relay.exemplo":            "",
		"relay.exemplo":                  "",
	} {
		got, err := memBase(in)
		if (err != nil) != (want == "") || got != want {
			t.Errorf("%s: %q %v, quero %q", in, got, err, want)
		}
	}
	pin := strings.Repeat("ab", 32)
	a, _ := MemClientFor("https://relay.exemplo", strings.ToUpper(pin))
	b, _ := MemClientFor("https://relay.exemplo", pin)
	c, _ := MemClientFor("https://relay.exemplo", "")
	if a == nil || a != b || a == c {
		t.Fatal("um cliente por relay e pin")
	}
	for _, bad := range []string{"::", " ", "abc", strings.Repeat("z", 64)} {
		if _, err := MemClientFor("https://relay.exemplo", bad); err == nil {
			t.Errorf("pin %q aceite", bad)
		}
	}
	// Em produção nunca há http, nem para localhost; e o erro não repete o endereço.
	memAllowHTTP = false
	defer func() { memAllowHTTP = true }()
	if _, err := MemClientFor("http://127.0.0.1:1", ""); err == nil {
		t.Fatal("http aceite sem ser em testes")
	}
	if _, err := memBase("https://u:segredo@relay.exemplo/m/x#chave"); err == nil || strings.Contains(err.Error(), "segredo") {
		t.Fatalf("erro com o endereço: %v", err)
	}
}

// TestMemClientStrict: só o estado próprio de cada operação, com o cabeçalho,
// conta como sucesso; o resto é ErrForeign (e não confirma nada).
func TestMemClientStrict(t *testing.T) {
	ctx := context.Background()
	id, tok := memshare.NewID(), memshare.NewToken()
	marked := func(status int, body string, hdr ...string) *MemClient {
		return fakeRelay(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(memshare.HeaderMem, "1")
			for i := 0; i+1 < len(hdr); i += 2 {
				w.Header().Set(hdr[i], hdr[i+1])
			}
			w.WriteHeader(status)
			w.Write([]byte(body))
		})
	}
	foreign := func(err error, what string) {
		t.Helper()
		if !errors.Is(err, ErrForeign) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	foreign(marked(200, "<html>").Revoke(ctx, id, tok), "revogar com 200 e uma página")
	foreign(marked(202, `{"revoked":true}`).Revoke(ctx, id, tok), "revogar com 202")
	foreign(marked(200, `{}`).Revoke(ctx, id, tok), "revogar sem confirmação")
	foreign(marked(304, "").Revoke(ctx, id, tok), "revogar com 304")
	foreign(marked(200, `{"id":"`+id+`"}`).Register(ctx, "t", id, tok, memshare.NewToken()), "registo com 200 em vez de 201")
	foreign(marked(201, `{"id":"`+memshare.NewID()+`"}`).Register(ctx, "t", id, tok, memshare.NewToken()), "registo com outro id")
	foreign(marked(200, "").Upload(ctx, id, tok, blobOf(1, 50)), "envio com 200 em vez de 204")
	_, err := marked(200, `{"seq":1,"sum":"`+strings.Repeat("0", 64)+`"}`).Commit(ctx, id, tok, 1, blobOf(2, 60), nil)
	foreign(err, "commit confirmado com outro hash")
	_, err = marked(200, `{}`).State(ctx, id, tok)
	foreign(err, "estado vazio")
	_, _, _, err = marked(304, "", "ETag", `"x"`).Manifest(ctx, id, tok, "")
	foreign(err, "304 sem pedido condicional")
	_, _, _, err = marked(304, "", "ETag", `"y"`).Manifest(ctx, id, tok, `"x"`)
	foreign(err, "304 com outro ETag")
	if _, _, nm, err := marked(304, "", "ETag", `"x"`).Manifest(ctx, id, tok, `"x"`); err != nil || !nm {
		t.Fatalf("304 certo: %v %v", nm, err)
	}
	// O ETag de um 200 é o SHA-256 do manifesto cifrado.
	body := "manifesto cifrado"
	_, _, _, err = marked(200, body, "ETag", `"`+memshare.Sum([]byte("outro"))+`"`).Manifest(ctx, id, tok, "")
	foreign(err, "ETag de outro manifesto")
	if raw, tag, _, err := marked(200, body, "ETag", `"`+memshare.Sum([]byte(body))+`"`).Manifest(ctx, id, tok, ""); err != nil || string(raw) != body || tag == "" {
		t.Fatalf("ETag certo: %v", err)
	}

	// Um 101 que fica pendurado não passa do prazo.
	c := fakeRelay(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(memshare.HeaderMem, "1")
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "x")
		w.WriteHeader(http.StatusSwitchingProtocols)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	start := time.Now()
	_, err = c.Caps(ctx)
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("101: %v em %s", err, time.Since(start))
	}

	// Ids e tokens inválidos não chegam a fazer um pedido.
	ok := marked(200, "{}")
	if err := ok.Upload(ctx, id+"/revoke?", tok, blobOf(1, 50)); err == nil {
		t.Fatal("id com caminho aceite")
	}
	if err := ok.Register(ctx, "t", id, []byte("curto"), tok); err == nil {
		t.Fatal("token curto aceite")
	}
}
