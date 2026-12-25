// Package sealed é a configuração de um controller-server «selado»: os
// parâmetros, a password e o token do relay vão cifrados dentro do próprio
// executável, e o servidor arranca sem argumentos nem ficheiros de password.
// Depois da instalação só o relay pode mudar, e por um ficheiro cifrado para
// este executável (relaybox.go).
//
// Cada build tem a sua chave, aleatória, que cifra e decifra a configuração e
// vai no mesmo executável (scripts/build-sealed.ps1). Isto tira os valores da
// linha de comando, dos ficheiros e do texto legível do executável; não os
// protege de quem tenha o executável e saiba onde procurar a chave.
//
// Formato: nonce (24 bytes) || XChaCha20-Poly1305(JSON de Config), com a chave
// de 32 bytes; os dois em base64 (URL, sem '='), postos pelo linker com -X.
package sealed

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"

	"golang.org/x/crypto/chacha20poly1305"

	"app/internal/config"
)

// Preenchidas pelo build, com -ldflags -X (ver LDFlags). Vazias num
// executável normal.
var (
	key string
	box string
)

const (
	pkgPath = "app/internal/sealed"
	aad     = "controller-server/sealed/v1"
)

// Config é o que vai cifrado no executável.
type Config struct {
	// Flags são os parâmetros do servidor, pelo nome que têm na linha de
	// comando (sem os traços); só os de Allowed.
	Flags map[string]string `json:"f"`
	// Password é a do servidor (a que o cliente tem de saber).
	Password string `json:"p"`
	// RelayToken é o token do relay, quando há "relay".
	RelayToken string `json:"t,omitempty"`
	// ScreenPassword é a password do link do hub, quando há "screen".
	ScreenPassword string `json:"s,omitempty"`
	// Host, se vier, é o nome da única máquina onde o executável arranca:
	// evita que o de uma máquina vá parar a outra numa atualização.
	Host string `json:"h,omitempty"`
	// RelayKey é a chave privada (X25519) com que este executável abre o
	// relay que o COMPILOT lhe entregar depois da instalação (relaybox.go).
	// Seal gera uma por build.
	RelayKey string `json:"k,omitempty"`
}

// Allowed são os parâmetros que se podem selar. Ficam de fora os que apontam
// para ficheiros com segredos (o conteúdo vai em Config) e os modos internos.
var Allowed = []string{
	"port", "bind", "allow", "shell", "log", "no-tray",
	"max-conns", "timeout", "max-timeout", "max-output", "max-file", "idle-timeout",
	"allow-update", "update-task",
	"relay", "relay-room", "relay-pin",
	"screen", "screen-instance", "screen-room", "screen-hub", "screen-login",
}

var (
	ErrAbsent = errors.New("este executável não é selado")
	ErrOpen   = errors.New("a configuração selada não abre (executável alterado ou mal compilado)")
)

var (
	validInstance = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)
	validHost     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// Present diz se este executável foi compilado selado.
func Present() bool { return key != "" || box != "" }

// Open decifra a configuração deste executável.
func Open() (Config, error) { return open(key, box) }

// OpenWith decifra uma configuração com a chave e a caixa dadas por Seal.
func OpenWith(key, box string) (Config, error) { return open(key, box) }

func open(key, box string) (Config, error) {
	var c Config
	if key == "" && box == "" {
		return c, ErrAbsent
	}
	k, err1 := base64.RawURLEncoding.DecodeString(key)
	b, err2 := base64.RawURLEncoding.DecodeString(box)
	n := chacha20poly1305.NonceSizeX
	if err1 != nil || err2 != nil || len(k) != chacha20poly1305.KeySize || len(b) < n+chacha20poly1305.Overhead {
		return c, ErrOpen
	}
	aead, err := chacha20poly1305.NewX(k)
	if err != nil {
		return c, ErrOpen
	}
	plain, err := aead.Open(nil, b[:n], b[n:], []byte(aad))
	if err != nil {
		return c, ErrOpen
	}
	if err := json.Unmarshal(plain, &c); err != nil {
		return Config{}, ErrOpen
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Seal valida a configuração e cifra-a com uma chave nova, aleatória.
func Seal(c Config) (key, box string, err error) {
	if c.RelayKey, err = newRelayKey(); err != nil {
		return "", "", err
	}
	if err := c.Validate(); err != nil {
		return "", "", err
	}
	plain, err := json.Marshal(c)
	if err != nil {
		return "", "", err
	}
	k := make([]byte, chacha20poly1305.KeySize)
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(k); err != nil {
		return "", "", err
	}
	if _, err := rand.Read(nonce); err != nil {
		return "", "", err
	}
	aead, err := chacha20poly1305.NewX(k)
	if err != nil {
		return "", "", err
	}
	out := aead.Seal(nonce, nonce, plain, []byte(aad))
	return base64.RawURLEncoding.EncodeToString(k), base64.RawURLEncoding.EncodeToString(out), nil
}

// LDFlags são os argumentos do linker que põem a chave e a configuração
// cifrada no executável.
func LDFlags(key, box string) []string {
	return []string{"-X " + pkgPath + ".key=" + key, "-X " + pkgPath + ".box=" + box}
}

// Validate confirma que a configuração está completa: o que faltar aqui
// faltaria ao servidor no arranque, numa máquina onde já não se pode corrigir.
func (c Config) Validate() error {
	allowed := map[string]bool{}
	for _, n := range Allowed {
		allowed[n] = true
	}
	names := make([]string, 0, len(c.Flags))
	for n := range c.Flags {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !allowed[n] {
			return fmt.Errorf("o parâmetro %q não se pode selar", n)
		}
	}
	if c.Host != "" && !validHost.MatchString(c.Host) {
		return errors.New("o nome da máquina não serve (letras, dígitos, '.', '_' e '-')")
	}
	if c.RelayKey != "" {
		if _, err := c.relayKey(); err != nil {
			return errors.New("a chave do relay recebido não serve")
		}
	}
	port, err := strconv.Atoi(c.Flags["port"])
	if err != nil || port <= 0 || port > 65535 {
		return errors.New("falta a porta (1-65535)")
	}
	if len([]rune(c.Password)) < config.MinPasswordLen {
		return fmt.Errorf("a password tem de ter pelo menos %d caracteres", config.MinPasswordLen)
	}
	if c.Flags["relay"] != "" {
		if c.RelayToken == "" {
			return errors.New("com relay falta o token do relay")
		}
		if c.Flags["relay-room"] == "" {
			return errors.New("com relay falta a sala (relay-room)")
		}
	} else if c.RelayToken != "" || c.Flags["relay-room"] != "" || c.Flags["relay-pin"] != "" {
		return errors.New("token, sala ou pin do relay sem o endereço do relay")
	}
	if on(c.Flags["screen"]) {
		if !validInstance.MatchString(c.Flags["screen-instance"]) {
			return errors.New("com o ecrã falta o código da instância (screen-instance)")
		}
		if c.ScreenPassword == "" {
			return errors.New("com o ecrã falta a password do link do hub")
		}
		if c.Flags["relay"] == "" && c.Flags["screen-hub"] == "" {
			return errors.New("com o ecrã falta por onde chegar ao hub: relay ou screen-hub")
		}
	} else {
		if c.ScreenPassword != "" || c.Flags["screen-instance"] != "" || c.Flags["screen-hub"] != "" {
			return errors.New("opções do ecrã sem o ecrã ligado (screen)")
		}
		if on(c.Flags["screen-login"]) {
			return errors.New("screen-login precisa do ecrã ligado (screen)")
		}
	}
	return nil
}

func on(v string) bool {
	b, err := strconv.ParseBool(v)
	return err == nil && b
}

// Secrets são os valores que não devem aparecer em texto em lado nenhum (no
// log, por exemplo): as passwords, o token e o que identifica o relay, a sala
// e a instância. Só os que têm tamanho para não apagar texto ao acaso. As
// redes autorizadas ficam de fora: apagavam do log o endereço de quem se liga.
func (c Config) Secrets() []string {
	var out []string
	add := func(v string) {
		if len(v) >= 6 {
			out = append(out, v)
		}
	}
	add(c.Password)
	add(c.RelayToken)
	add(c.ScreenPassword)
	for _, n := range []string{"relay", "relay-room", "relay-pin", "screen-instance", "screen-room", "screen-hub"} {
		add(c.Flags[n])
	}
	// Um erro de ligação costuma repetir só o nome ou o nome e a porta.
	if u, err := url.Parse(c.Flags["relay"]); err == nil {
		add(u.Host)
		add(u.Hostname())
	}
	// Os mais compridos primeiro: um valor pode conter outro.
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}
