package memshare

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

const testConn = "00112233445566778899aabbccddeeff"

// Vetores fixos. Foram conferidos com uma implementação independente (Node:
// crypto.argon2Sync, hkdfSync e chacha20-poly1305 com a subchave HChaCha20):
// mudar a derivação, os dados associados ou o formato parte-os de propósito.
func TestVectors(t *testing.T) {
	secret := bytes.Repeat([]byte{0x42}, SecretSize)
	k := DeriveKeys("correct horse battery staple", secret)
	check := func(name, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
	check("k_cifra", hex.EncodeToString(k.Enc[:]), "53b89002507de5c177b99fdae041c8fb548be7d61c18649b53bc0bd939d566f9")
	check("t_leitura", hex.EncodeToString(k.Read[:]), "2eabd5ce0249e768747cd549805fd67481146d5a6afd43c7ace88871e5fa8066")
	check("hash de t_leitura", TokenHash(k.Read[:]), "224243d60493a623508acea90003b30333c4a3752976a774f5ce66dd1a11a414")
	ad, err := associated(testConn, KindPackage, "proj-1")
	if err != nil {
		t.Fatal(err)
	}
	check("dados associados", hex.EncodeToString(ad), "6d656d636f6e6e2f7631005000112233445566778899aabbccddeeff000670726f6a2d31")
	blob, err := seal(k, testConn, KindPackage, "proj-1", []byte("olá"), bytes.Repeat([]byte{7}, 24))
	if err != nil {
		t.Fatal(err)
	}
	check("blob", hex.EncodeToString(blob), "01070707070707070707070707070707070707070707070707b691c1b33bf205cfe5f489a2ca71fe6592114f84")
	plain, err := Open(k, testConn, KindPackage, "proj-1", blob)
	if err != nil || string(plain) != "olá" {
		t.Fatalf("abrir o vetor: %q %v", plain, err)
	}
}

// Chave errada, blob alterado e dados associados trocados falham.
func TestOpenRejects(t *testing.T) {
	secret := NewSecret()
	k := DeriveKeys("uma password comprida", secret)
	blob, err := Seal(k, testConn, KindPackage, "p1", []byte("notas"))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := Open(k, testConn, KindPackage, "p1", blob); err != nil || string(p) != "notas" {
		t.Fatalf("ida e volta: %q %v", p, err)
	}
	other := DeriveKeys("outra password comprida", secret)
	otherConn := strings.Repeat("ab", IDSize)
	flipped := append([]byte(nil), blob...)
	flipped[len(flipped)-1] ^= 1
	cases := map[string]func() ([]byte, error){
		"password errada": func() ([]byte, error) { return Open(other, testConn, KindPackage, "p1", blob) },
		"segredo errado": func() ([]byte, error) {
			return Open(DeriveKeys("uma password comprida", NewSecret()), testConn, KindPackage, "p1", blob)
		},
		"blob alterado":              func() ([]byte, error) { return Open(k, testConn, KindPackage, "p1", flipped) },
		"manifesto em vez de pacote": func() ([]byte, error) { return Open(k, testConn, KindManifest, "p1", blob) },
		"outro conector":             func() ([]byte, error) { return Open(k, otherConn, KindPackage, "p1", blob) },
		"outro projeto":              func() ([]byte, error) { return Open(k, testConn, KindPackage, "p2", blob) },
		"cortado":                    func() ([]byte, error) { return Open(k, testConn, KindPackage, "p1", blob[:20]) },
	}
	for name, f := range cases {
		if _, err := f(); !errors.Is(err, ErrDecrypt) {
			t.Errorf("%s: %v", name, err)
		}
	}
	v2 := append([]byte{2}, blob[1:]...)
	if _, err := Open(k, testConn, KindPackage, "p1", v2); !errors.Is(err, ErrFormat) {
		t.Errorf("versão desconhecida: %v", err)
	}
	if _, err := Seal(k, "nao-e-hex", KindPackage, "p1", nil); !errors.Is(err, ErrFormat) {
		t.Errorf("id inválido: %v", err)
	}
	// Dois blobs do mesmo texto são diferentes (nonce aleatório).
	again, _ := Seal(k, testConn, KindPackage, "p1", []byte("notas"))
	if bytes.Equal(blob, again) || BlobName(blob) == BlobName(again) {
		t.Fatal("nonce repetido")
	}
}

func TestTokensAndPassword(t *testing.T) {
	tok := NewToken()
	h := TokenHash(tok)
	if !TokenMatches(tok, h) {
		t.Fatal("o token não confere com o seu hash")
	}
	if TokenMatches(NewToken(), h) || TokenMatches(tok, "zz") || TokenMatches(tok, "") {
		t.Fatal("token errado conferiu")
	}
	if len(NewID()) != 2*IDSize || NewID() == NewID() {
		t.Fatal("id")
	}
	if CheckPassword("curta") == nil || CheckPassword("ééééééééééé") == nil || CheckPassword("éééééééééééé") != nil {
		t.Fatal("mínimo da password (em caracteres, não bytes)")
	}
}

func TestLink(t *testing.T) {
	secret := bytes.Repeat([]byte{0xfe}, SecretSize)
	pin := strings.Repeat("a1", 32)
	l := Link{Relay: "https://relay.exemplo:8443/", ID: testConn, Secret: secret, Pin: pin}
	s := l.String()
	if !strings.HasPrefix(s, "https://relay.exemplo:8443/m/"+testConn+"#") || !strings.HasSuffix(s, "&pin="+pin) {
		t.Fatalf("link: %s", s)
	}
	got, err := ParseLink("  " + s + "\n")
	if err != nil || got.Relay != "https://relay.exemplo:8443" || got.ID != testConn || !bytes.Equal(got.Secret, secret) || got.Pin != pin {
		t.Fatalf("ler: %+v %v", got, err)
	}
	noPin := Link{Relay: "http://localhost:9000", ID: testConn, Secret: secret}
	if got, err := ParseLink(noPin.String()); err != nil || got.Pin != "" {
		t.Fatalf("sem pin: %+v %v", got, err)
	}
	bad := []string{
		"",
		"ftp://relay/m/" + testConn + "#x",
		"http://relay.exemplo/m/" + testConn + "#" + b64.EncodeToString(secret),  // http fora de localhost
		"https://relay.exemplo/#" + b64.EncodeToString(secret),                   // link de coworking
		"https://relay.exemplo/s/" + testConn + "#" + b64.EncodeToString(secret), // link antigo de coworking
		"https://relay.exemplo/m/" + strings.ToUpper(testConn) + "#" + b64.EncodeToString(secret),
		"https://relay.exemplo/m/abc#" + b64.EncodeToString(secret),
		"https://relay.exemplo/m/" + testConn + "#curto",
		"https://relay.exemplo/m/" + testConn,
		"https://relay.exemplo/m/" + testConn + "?x=1#" + b64.EncodeToString(secret),
		"https://u:p@relay.exemplo/m/" + testConn + "#" + b64.EncodeToString(secret),
		"https://relay.exemplo/m/" + testConn + "#" + b64.EncodeToString(secret) + "&pin=123",
	}
	for _, s := range bad {
		if _, err := ParseLink(s); !errors.Is(err, ErrLink) {
			t.Errorf("%q devia falhar: %v", s, err)
		}
	}
}
