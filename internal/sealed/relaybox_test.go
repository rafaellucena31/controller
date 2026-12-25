package sealed

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func sealedConfig(t *testing.T) Config {
	t.Helper()
	key, box, err := Seal(full())
	if err != nil {
		t.Fatal(err)
	}
	c, err := open(key, box)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSealGivesRelayKey(t *testing.T) {
	a, b := sealedConfig(t), sealedConfig(t)
	if a.RelayKey == "" || a.RelayKey == b.RelayKey {
		t.Fatalf("cada build devia ter a sua chave: %q, %q", a.RelayKey, b.RelayKey)
	}
	pa, err := a.RelayPublic()
	if err != nil || len(pa) != 43 || pa == a.RelayKey {
		t.Fatalf("chave pública %q, %v", pa, err)
	}
	// Uma chave dada de fora não vale: Seal gera sempre uma nova.
	c := full()
	c.RelayKey = a.RelayKey
	key, box, err := Seal(c)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := open(key, box); got.RelayKey == a.RelayKey {
		t.Fatal("Seal reutilizou a chave do relay")
	}
	for _, bad := range []string{"curta", strings.Repeat("!", 43), base64.RawURLEncoding.EncodeToString(make([]byte, 31))} {
		c := full()
		c.RelayKey = bad
		if err := c.Validate(); err == nil || strings.Contains(err.Error(), bad) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestRelayBox(t *testing.T) {
	c := sealedConfig(t)
	pub, err := c.RelayPublic()
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(`{"url":"wss://outro.exemplo:8443","room":"sala-nova","token":"token-novo-0123456789"}`)
	box, err := SealRelay(pub, plain)
	if err != nil {
		t.Fatal(err)
	}
	// O ficheiro pode vir com uma mudança de linha no fim.
	for _, in := range []string{box, box + "\n", " " + box + "\r\n"} {
		got, err := c.OpenRelay([]byte(in))
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("%q: %q, %v", in, got, err)
		}
	}
	// Nada do conteúdo se lê no ficheiro, nem em base64.
	raw, _ := base64.RawURLEncoding.DecodeString(box)
	for _, v := range []string{"outro.exemplo", "sala-nova", "token-novo-0123456789"} {
		for _, hay := range []string{box, string(raw)} {
			if strings.Contains(hay, v) || strings.Contains(hay, base64.RawURLEncoding.EncodeToString([]byte(v))) {
				t.Errorf("%q lê-se no ficheiro", v)
			}
		}
	}
	// Cifrar duas vezes dá ficheiros diferentes.
	if again, _ := SealRelay(pub, plain); again == box {
		t.Error("duas cifras iguais")
	}
	// Outro build não abre; nem a chave pública (quem escreve não lê de volta).
	other := sealedConfig(t)
	if _, err := other.OpenRelay([]byte(box)); !errors.Is(err, ErrRelayBox) {
		t.Errorf("outro build: %v", err)
	}
	if _, err := (Config{RelayKey: pub}).OpenRelay([]byte(box)); !errors.Is(err, ErrRelayBox) {
		t.Errorf("com a chave pública: %v", err)
	}
	// Alterado, cortado ou noutro formato, não abre.
	flip := []byte(box)
	if flip[50] == 'A' {
		flip[50] = 'B'
	} else {
		flip[50] = 'A'
	}
	for name, bad := range map[string]string{
		"alterado": string(flip), "cortado": box[:len(box)-8], "vazio": "", "curto": box[:40],
		"texto": string(plain), "base64 normal": base64.StdEncoding.EncodeToString(raw) + "!",
	} {
		if got, err := c.OpenRelay([]byte(bad)); !errors.Is(err, ErrRelayBox) || got != nil {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	// Sem chave (um executável selado antigo), não abre nada.
	if _, err := (Config{}).OpenRelay([]byte(box)); !errors.Is(err, ErrRelayBox) {
		t.Errorf("sem chave: %v", err)
	}
	if _, err := SealRelay("nao-e-uma-chave", plain); err == nil {
		t.Error("chave pública inválida aceite")
	}
}

// Um ficheiro cifrado pelo COMPILOT (app/src/main/sealedrelay.ts, no Electron
// da app) para a chave de teste 01..20: os dois lados têm de continuar a usar
// o mesmo formato.
func TestRelayBoxFromCompilot(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 1)
	}
	c := Config{RelayKey: base64.RawURLEncoding.EncodeToString(raw)}
	if pub, err := c.RelayPublic(); err != nil || pub != "B6N8vBQgk8i3VdwbEOhstCY3StFqqFPtC9_AsrhtHHw" {
		t.Fatalf("chave pública %q, %v", pub, err)
	}
	const box = "mTczXXYRwSm8tVwXQHTe9vVYID25Lcob0zKHpbFbOzdUBKl3aHzvmkkeite959cywGOAkl2mV52NieK2AOY86-2Xg2El8IjCztPBjgUSUmfQo3KS2jWsH7V1BFVmHYNwWEOsqjoc8cNzt0ZHb7CTijWjr0C4lhpO9IXNXd0GCh2PmRF4dEUKs2FVurM_nOInX5M7baEfVDafZWBZnQ"
	got, err := c.OpenRelay([]byte(box))
	want := `{"url":"wss://compilot.exemplo:8443","room":"sala-do-compilot","token":"token-vindo-do-compilot"}`
	if err != nil || string(got) != want {
		t.Fatalf("%q, %v", got, err)
	}
}
