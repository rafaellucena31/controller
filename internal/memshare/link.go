package memshare

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
)

// Link é o que quem partilha dá a quem consome, com a password à parte:
//
//	https://<relay>/m/<id>#<segredo>[&pin=<sha256 do certificado>]
//
// O segredo vai depois do #, por isso não chega ao relay nem a proxies. O
// relay não serve nada em /m/: o link é só para colar no COMPILOT.
type Link struct {
	Relay  string // https://host[:porta], sem barra no fim
	ID     string // id do conector, 32 caracteres hex
	Secret []byte // 32 bytes
	Pin    string // SHA-256 do certificado do relay, se for autoassinado
}

var ErrLink = errors.New("memshare: link de memória inválido (esperado https://<relay>/m/<id>#<segredo>)")

var b64 = base64.RawURLEncoding

// String escreve o link.
func (l Link) String() string {
	s := strings.TrimRight(l.Relay, "/") + "/m/" + l.ID + "#" + b64.EncodeToString(l.Secret)
	if l.Pin != "" {
		s += "&pin=" + l.Pin
	}
	return s
}

// ParseLink lê um link colado (aceita espaços à volta). Só aceita https, ou
// http para localhost (testes).
func ParseLink(raw string) (Link, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return Link{}, ErrLink
	}
	switch u.Scheme {
	case "https":
	case "http":
		if h := u.Hostname(); h != "localhost" && h != "127.0.0.1" && h != "::1" {
			return Link{}, ErrLink
		}
	default:
		return Link{}, ErrLink
	}
	id, ok := strings.CutPrefix(u.Path, "/m/")
	if !ok || !ValidID(id) {
		return Link{}, ErrLink
	}
	frag, pin, _ := strings.Cut(u.Fragment, "&")
	secret, err := b64.DecodeString(frag)
	if err != nil || len(secret) != SecretSize {
		return Link{}, ErrLink
	}
	l := Link{Relay: u.Scheme + "://" + u.Host, ID: id, Secret: secret}
	if pin != "" {
		p, ok := strings.CutPrefix(pin, "pin=")
		if b, err := hex.DecodeString(p); !ok || err != nil || len(b) != 32 {
			return Link{}, ErrLink
		}
		l.Pin = strings.ToLower(p)
	}
	return l, nil
}

// ValidID diz se id é o id de um conector: 16 bytes em hex minúsculo. Os ids
// vindos de fora são conferidos antes de entrarem num caminho.
func ValidID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == IDSize && id == strings.ToLower(id)
}

// ValidHash diz se h é um SHA-256 em hex minúsculo (nome de um blob, Sum).
func ValidHash(h string) bool { return hashRE.MatchString(h) }
