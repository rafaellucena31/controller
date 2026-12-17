// Package memshare é o contrato da memória externa por conectores: as chaves,
// a cifra, o link, o pacote de cada projeto e o manifesto. Não depende do hub
// nem do relay: o hub que partilha e o que consome usam-no dos dois lados, e o
// relay só vê blobs opacos.
//
// Chaves (formato fixo, com vetores de teste em crypto_test.go):
//
//	K         = Argon2id(password, "memconn/v1/" + segredo)   t=3, 64 MiB, p=4, 32 bytes
//	k_cifra   = HKDF-SHA-256(K, info "memconn/v1/enc")         nunca sai dos hubs
//	t_leitura = HKDF-SHA-256(K, info "memconn/v1/read")        vai ao relay; o relay guarda o SHA-256
//	t_escrita = 32 bytes aleatórios                            só o hub que partilha
//
// Um blob é: versão (1 byte) || nonce (24 bytes) || XChaCha20-Poly1305. Os
// dados associados ligam-no ao conector, ao tipo (pacote ou manifesto) e ao
// projeto: um blob não pode ser trocado por outro.
package memshare

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// FormatVersion é a versão do formato dos blobs e das chaves.
const FormatVersion = 1

const (
	// SecretSize é o tamanho do segredo do link (vai depois do #).
	SecretSize = 32
	// IDSize é o tamanho do id de um conector (em hex no link e no relay).
	IDSize = 16
	// TokenSize é o tamanho dos tokens de leitura e de escrita.
	TokenSize = 32
	// MinPassword é o mínimo de caracteres da password de um conector.
	MinPassword = 12
)

// Kind é o tipo de um blob, nos dados associados.
type Kind byte

const (
	KindPackage  Kind = 'P' // o pacote das notas de um projeto (ou da empresa)
	KindManifest Kind = 'M' // o manifesto do conector
)

var (
	ErrShortPassword = errors.New("memshare: a password tem de ter pelo menos 12 caracteres")
	ErrDecrypt       = errors.New("memshare: o blob não decifra (chave errada, alterado ou trocado)")
	ErrFormat        = errors.New("memshare: formato desconhecido")
)

// Keys são as chaves de um conector, derivadas da password e do segredo.
type Keys struct {
	Enc  [32]byte // k_cifra
	Read [32]byte // t_leitura
}

// CheckPassword confere o mínimo de uma password nova.
func CheckPassword(password string) error {
	if utf8.RuneCountInString(password) < MinPassword {
		return ErrShortPassword
	}
	return nil
}

// DeriveKeys deriva as chaves de um conector. É lenta de propósito (Argon2id):
// quem tem o link sem a password não as consegue experimentar depressa.
func DeriveKeys(password string, secret []byte) Keys {
	salt := append([]byte("memconn/v1/"), secret...)
	k := argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, 32)
	var out Keys
	expand(k, "memconn/v1/enc", out.Enc[:])
	expand(k, "memconn/v1/read", out.Read[:])
	return out
}

func expand(k []byte, info string, dst []byte) {
	if _, err := io.ReadFull(hkdf.New(sha256.New, k, nil, []byte(info)), dst); err != nil {
		panic(err) // só falha a pedir mais de 255*32 bytes
	}
}

// NewSecret, NewID e NewToken geram os valores aleatórios de um conector.
func NewSecret() []byte { return random(SecretSize) }
func NewID() string     { return hex.EncodeToString(random(IDSize)) }
func NewToken() []byte  { return random(TokenSize) }

func random(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

// TokenHash é o que o relay guarda de um token: o SHA-256, em hex.
func TokenHash(token []byte) string {
	h := sha256.Sum256(token)
	return hex.EncodeToString(h[:])
}

// TokenMatches compara um token com o hash guardado, em tempo constante.
func TokenMatches(token []byte, hash string) bool {
	want, err := hex.DecodeString(hash)
	if err != nil || len(want) != sha256.Size {
		return false
	}
	h := sha256.Sum256(token)
	return subtle.ConstantTimeCompare(h[:], want) == 1
}

// associated monta os dados associados de um blob:
//
//	"memconn/v1" 0x00 || tipo (1 byte) || id do conector (16 bytes) || uint16 tamanho || id do projeto
//
// O manifesto leva o projeto vazio.
func associated(conn string, kind Kind, project string) ([]byte, error) {
	id, err := hex.DecodeString(conn)
	if err != nil || len(id) != IDSize {
		return nil, ErrFormat
	}
	if len(project) > 0xffff {
		return nil, ErrFormat
	}
	ad := append([]byte("memconn/v1\x00"), byte(kind))
	ad = append(ad, id...)
	ad = binary.BigEndian.AppendUint16(ad, uint16(len(project)))
	return append(ad, project...), nil
}

// Seal cifra um blob de um conector.
func Seal(k Keys, conn string, kind Kind, project string, plain []byte) ([]byte, error) {
	return seal(k, conn, kind, project, plain, random(chacha20poly1305.NonceSizeX))
}

func seal(k Keys, conn string, kind Kind, project string, plain, nonce []byte) ([]byte, error) {
	ad, err := associated(conn, kind, project)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(k.Enc[:])
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, 1+len(nonce)+len(plain)+aead.Overhead())
	out = append(out, FormatVersion)
	out = append(out, nonce...)
	return aead.Seal(out, nonce, plain, ad), nil
}

// Open decifra um blob e confere que é do conector, do tipo e do projeto
// esperados.
func Open(k Keys, conn string, kind Kind, project string, blob []byte) ([]byte, error) {
	ad, err := associated(conn, kind, project)
	if err != nil {
		return nil, err
	}
	n := chacha20poly1305.NonceSizeX
	if len(blob) < 1+n+chacha20poly1305.Overhead {
		return nil, ErrDecrypt
	}
	if blob[0] != FormatVersion {
		return nil, ErrFormat
	}
	aead, err := chacha20poly1305.NewX(k.Enc[:])
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, blob[1:1+n], blob[1+n:], ad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}

// BlobName é o nome de um blob no relay: o SHA-256 do blob cifrado, em hex.
func BlobName(blob []byte) string {
	h := sha256.Sum256(blob)
	return hex.EncodeToString(h[:])
}
