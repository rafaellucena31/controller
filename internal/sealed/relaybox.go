package sealed

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

// O relay de um servidor selado pode mudar depois da instalação: o COMPILOT da
// máquina entrega o novo num ficheiro cifrado para a chave pública deste
// executável, e só ele o abre (com Config.RelayKey, que vai selada). Nada
// passa em texto, e quem escreve o ficheiro não o consegue ler de volta.
//
// Formato do ficheiro: base64 (URL, sem '=') de
//
//	chave pública efémera (32) || nonce (12) || AES-256-GCM(conteúdo)
//
// com a chave do AES = HKDF-SHA256(X25519(efémera, executável), sal = efémera
// || pública do executável, info = relayInfo) e relayInfo como dados
// associados. O outro lado é app/src/main/sealedrelay.ts.
const relayInfo = "controller-server/relay/v1"

// ErrRelayBox é devolvido quando o ficheiro não foi cifrado para este
// executável (é de outro build, ou está a meio de ser escrito).
var ErrRelayBox = errors.New("não foi cifrado para este executável")

func newRelayKey() (string, error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(k.Bytes()), nil
}

func (c Config) relayKey() (*ecdh.PrivateKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c.RelayKey)
	if err != nil {
		return nil, err
	}
	return ecdh.X25519().NewPrivateKey(raw)
}

// RelayPublic é a chave pública para que se cifra o relay novo deste
// executável. Não é segredo: com ela só se escreve, não se lê.
func (c Config) RelayPublic() (string, error) {
	k, err := c.relayKey()
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

func relayAEAD(shared, eph, pub []byte) (cipher.AEAD, error) {
	salt := append(append([]byte{}, eph...), pub...)
	key, err := hkdf.Key(sha256.New, shared, salt, relayInfo, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// SealRelay cifra plain para o executável com a chave pública pub.
func SealRelay(pub string, plain []byte) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(pub)
	if err != nil {
		return "", errors.New("chave pública inválida")
	}
	to, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return "", errors.New("chave pública inválida")
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	shared, err := eph.ECDH(to)
	if err != nil {
		return "", err
	}
	e := eph.PublicKey().Bytes()
	aead, err := relayAEAD(shared, e, raw)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := append(append([]byte{}, e...), nonce...)
	return base64.RawURLEncoding.EncodeToString(aead.Seal(out, nonce, plain, []byte(relayInfo))), nil
}

// OpenRelay abre o que foi cifrado com SealRelay para este executável.
func (c Config) OpenRelay(box []byte) ([]byte, error) {
	k, err := c.relayKey()
	if err != nil {
		return nil, ErrRelayBox
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(string(box)))
	const head = 32 + 12
	if err != nil || len(b) < head+16 {
		return nil, ErrRelayBox
	}
	from, err := ecdh.X25519().NewPublicKey(b[:32])
	if err != nil {
		return nil, ErrRelayBox
	}
	shared, err := k.ECDH(from)
	if err != nil {
		return nil, ErrRelayBox
	}
	aead, err := relayAEAD(shared, b[:32], k.PublicKey().Bytes())
	if err != nil {
		return nil, ErrRelayBox
	}
	plain, err := aead.Open(nil, b[32:head], b[head:], []byte(relayInfo))
	if err != nil {
		return nil, ErrRelayBox
	}
	return plain, nil
}
