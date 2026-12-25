package sealed

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func full() Config {
	return Config{
		Flags: map[string]string{
			"port": "3000", "allow": "127.0.0.1,192.168.0.0/16", "shell": "bash", "no-tray": "true",
			"log":   `C:\ProgramData\controller\controller.log`,
			"relay": "wss://relay.exemplo:8443", "relay-room": "maquina-um",
			"screen": "true", "screen-instance": "3fc2b86a-0000-4000-8000-000000000001", "screen-room": "compilot",
			"screen-login": "true",
		},
		Password:       "uma-password-comprida",
		RelayToken:     "token-do-relay-0123456789abcdef",
		ScreenPassword: "password-do-link",
	}
}

func TestSealOpen(t *testing.T) {
	want := full()
	want.Host = "MAQUINA-UM"
	key, box, err := Seal(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := open(key, box)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "MAQUINA-UM" {
		t.Fatalf("máquina: %q", got.Host)
	}
	if got.Password != want.Password || got.RelayToken != want.RelayToken || got.ScreenPassword != want.ScreenPassword {
		t.Fatalf("segredos diferentes: %+v", got)
	}
	if len(got.Flags) != len(want.Flags) {
		t.Fatalf("flags: %v", got.Flags)
	}
	for n, v := range want.Flags {
		if got.Flags[n] != v {
			t.Errorf("%s = %q, queria %q", n, got.Flags[n], v)
		}
	}
}

// Nada do que foi selado se lê na chave nem na caixa, nem em base64.
func TestSealHidesValues(t *testing.T) {
	c := full()
	key, box, err := Seal(c)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(box)
	hay := key + "\n" + box + "\n" + string(raw)
	values := []string{c.Password, c.RelayToken, c.ScreenPassword}
	for _, v := range c.Flags {
		values = append(values, v)
	}
	for _, v := range values {
		if len(v) < 8 { // mais curto do que isto aparece por acaso em bytes aleatórios
			continue
		}
		for _, form := range []string{v, base64.StdEncoding.EncodeToString([]byte(v)), base64.RawURLEncoding.EncodeToString([]byte(v))} {
			if strings.Contains(hay, form) {
				t.Errorf("%q lê-se no que vai para o executável", v)
			}
		}
	}
}

// Cada build tem a sua chave: a mesma configuração dá sempre outra caixa, e
// a chave de um build não abre a caixa de outro.
func TestSealKeyPerBuild(t *testing.T) {
	k1, b1, _ := Seal(full())
	k2, b2, _ := Seal(full())
	if k1 == k2 || b1 == b2 {
		t.Fatal("dois builds com a mesma chave ou a mesma caixa")
	}
	if _, err := open(k1, b2); !errors.Is(err, ErrOpen) {
		t.Fatalf("a chave de um build abriu a caixa de outro: %v", err)
	}
}

func TestOpenRefuses(t *testing.T) {
	key, box, _ := Seal(full())
	raw, _ := base64.RawURLEncoding.DecodeString(box)
	flipped := append([]byte(nil), raw...)
	flipped[len(flipped)-1] ^= 1
	cases := map[string][2]string{
		"caixa alterada":  {key, base64.RawURLEncoding.EncodeToString(flipped)},
		"caixa cortada":   {key, base64.RawURLEncoding.EncodeToString(raw[:30])},
		"caixa em falta":  {key, ""},
		"chave em falta":  {"", box},
		"chave curta":     {key[:20], box},
		"não é base64":    {key, "***"},
		"chave não é b64": {"***", box},
	}
	for name, c := range cases {
		if _, err := open(c[0], c[1]); !errors.Is(err, ErrOpen) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := open("", ""); !errors.Is(err, ErrAbsent) {
		t.Errorf("sem nada: %v", err)
	}
}

func TestValidate(t *testing.T) {
	edit := func(f func(*Config)) Config {
		c := full()
		f(&c)
		return c
	}
	bad := map[string]Config{
		"sem porta":             edit(func(c *Config) { delete(c.Flags, "port") }),
		"porta a mais":          edit(func(c *Config) { c.Flags["port"] = "70000" }),
		"porta não é número":    edit(func(c *Config) { c.Flags["port"] = "tres" }),
		"password curta":        edit(func(c *Config) { c.Password = "curta" }),
		"sem password":          edit(func(c *Config) { c.Password = "" }),
		"ficheiro de password":  edit(func(c *Config) { c.Flags["password-file"] = "x.txt" }),
		"modo interno":          edit(func(c *Config) { c.Flags["apply-update"] = "true" }),
		"relay-config":          edit(func(c *Config) { c.Flags["relay-config"] = "relay.json" }),
		"desconhecido":          edit(func(c *Config) { c.Flags["nao-existe"] = "1" }),
		"máquina com espaços":   edit(func(c *Config) { c.Host = "uma maquina" }),
		"relay sem token":       edit(func(c *Config) { c.RelayToken = "" }),
		"relay sem sala":        edit(func(c *Config) { delete(c.Flags, "relay-room") }),
		"ecrã sem instância":    edit(func(c *Config) { delete(c.Flags, "screen-instance") }),
		"ecrã, instância curta": edit(func(c *Config) { c.Flags["screen-instance"] = "abc" }),
		"ecrã sem password":     edit(func(c *Config) { c.ScreenPassword = "" }),
		"ecrã sem caminho": edit(func(c *Config) {
			delete(c.Flags, "relay")
			delete(c.Flags, "relay-room")
			c.RelayToken = ""
		}),
		"token sem relay": edit(func(c *Config) {
			delete(c.Flags, "relay")
			delete(c.Flags, "relay-room")
			delete(c.Flags, "screen")
			delete(c.Flags, "screen-instance")
			delete(c.Flags, "screen-login")
			c.ScreenPassword = ""
		}),
		"login sem ecrã": edit(func(c *Config) {
			delete(c.Flags, "screen")
			delete(c.Flags, "screen-instance")
			c.ScreenPassword = ""
		}),
		"password do link sem ecrã": edit(func(c *Config) {
			delete(c.Flags, "screen")
			delete(c.Flags, "screen-instance")
			delete(c.Flags, "screen-login")
		}),
	}
	for name, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("%s: aceite", name)
		}
		if _, _, err := Seal(c); err == nil {
			t.Errorf("%s: selado", name)
		}
	}
	good := map[string]Config{
		"completo":        full(),
		"só numa máquina": edit(func(c *Config) { c.Host = "MAQUINA-UM" }),
		"mínimo":          {Flags: map[string]string{"port": "3000"}, Password: "uma-password-comprida"},
		"ecrã direto ao hub": edit(func(c *Config) {
			delete(c.Flags, "relay")
			delete(c.Flags, "relay-room")
			c.RelayToken = ""
			c.Flags["screen-hub"] = "127.0.0.1:5600"
		}),
		"ecrã desligado por extenso": {Flags: map[string]string{"port": "1", "screen": "false", "screen-login": "false"}, Password: "uma-password-comprida"},
	}
	for name, c := range good {
		if err := c.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Uma mensagem de erro não pode repetir um valor.
func TestValidateErrorsHaveNoValues(t *testing.T) {
	c := full()
	c.Password = "curta-x9"
	c.Flags["segredo-inventado"] = "valor-que-nao-deve-sair"
	for _, cfg := range []Config{c, {Flags: map[string]string{"port": "99999999"}, Password: "uma-password-comprida"}} {
		err := cfg.Validate()
		if err == nil {
			t.Fatal("aceite")
		}
		for _, v := range []string{"curta-x9", "valor-que-nao-deve-sair", "99999999"} {
			if strings.Contains(err.Error(), v) {
				t.Errorf("o erro repete %q: %v", v, err)
			}
		}
	}
}

func TestSecrets(t *testing.T) {
	c := full()
	got := c.Secrets()
	for _, want := range []string{c.Password, c.RelayToken, c.ScreenPassword, "wss://relay.exemplo:8443", "relay.exemplo:8443", "relay.exemplo",
		"maquina-um", "3fc2b86a-0000-4000-8000-000000000001", "compilot"} {
		found := false
		for _, g := range got {
			found = found || g == want
		}
		if !found {
			t.Errorf("falta %q", want)
		}
	}
	for _, g := range got {
		if g == c.Flags["allow"] {
			t.Error("as redes autorizadas apagavam do log o endereço de quem se liga")
		}
	}
	for i := 1; i < len(got); i++ {
		if len(got[i]) > len(got[i-1]) {
			t.Fatalf("fora de ordem: %q antes de %q", got[i-1], got[i])
		}
	}
	// Valores curtos apagavam texto ao acaso no log.
	short := Config{Flags: map[string]string{"port": "3000", "relay": "ws://a", "relay-room": "sala"}, Password: "uma-password-comprida", RelayToken: "t"}
	for _, g := range short.Secrets() {
		if len(g) < 6 {
			t.Errorf("valor curto: %q", g)
		}
	}
}

func TestLDFlags(t *testing.T) {
	got := LDFlags("K", "B")
	if len(got) != 2 || got[0] != "-X app/internal/sealed.key=K" || got[1] != "-X app/internal/sealed.box=B" {
		t.Fatal(got)
	}
	key, box, _ := Seal(full())
	if strings.ContainsAny(key+box, " +/=\"'") {
		t.Fatal("a chave ou a caixa têm caracteres que partiam a linha do linker")
	}
}

func TestPresent(t *testing.T) {
	if Present() {
		t.Fatal("os testes não são um build selado")
	}
	defer func() { key, box = "", "" }()
	key, box, _ = Seal(full())
	if !Present() {
		t.Fatal("selado e não diz")
	}
	if c, err := Open(); err != nil || c.Password != full().Password {
		t.Fatalf("Open: %v", err)
	}
	// Só meio selado (um build estragado) não pode passar por executável normal.
	box = ""
	if !Present() {
		t.Fatal("meio selado passava por normal")
	}
	if _, err := Open(); !errors.Is(err, ErrOpen) {
		t.Fatalf("meio selado: %v", err)
	}
}
