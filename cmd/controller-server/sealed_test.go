package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"app/internal/relay"
	"app/internal/sealed"
)

func TestSealedArgs(t *testing.T) {
	ok := [][]string{
		nil,
		{"sealed-check"},
		{"apply-update"},
		{"apply-update", "apply-target", "apply-server-task"},
		{"apply-target", "apply-update"},
	}
	for _, a := range ok {
		if err := sealedArgs(a, 0); err != nil {
			t.Errorf("%v: %v", a, err)
		}
	}
	bad := [][]string{
		{"port"},
		{"password-file"},
		{"relay-config"},
		{"screen"},
		{"log"},
		{"daemon"},
		{"apply-target"},                 // sem --apply-update não é o modo interno
		{"apply-server-task"},            //
		{"sealed-check", "port"},         // a verificação não aceita mais nada
		{"sealed-check", "apply-update"}, //
		{"apply-update", "port"},         // nem a atualização muda parâmetros
		{"apply-update", "sealed-check"},
	}
	for _, a := range bad {
		if err := sealedArgs(a, 0); err == nil {
			t.Errorf("%v: aceite", a)
		}
	}
	if err := sealedArgs(nil, 1); err == nil {
		t.Error("argumento solto aceite")
	}
}

func TestApplySealed(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	port := fs.Int("port", 0, "")
	relayURL := fs.String("relay", "do-ambiente", "")
	pin := fs.String("relay-pin", "do-ambiente", "")
	room := fs.String("relay-room", "admin", "")
	noTray := fs.Bool("no-tray", false, "")
	c := sealed.Config{Flags: map[string]string{"port": "4100", "no-tray": "true"}}
	if err := applySealed(c, fs.Set); err != nil {
		t.Fatal(err)
	}
	if *port != 4100 || !*noTray {
		t.Fatalf("port=%d no-tray=%v", *port, *noTray)
	}
	// Sem relay selado, o do ambiente não pode valer.
	if *relayURL != "" || *pin != "" {
		t.Fatalf("relay herdado: %q %q", *relayURL, *pin)
	}
	c.Flags["relay"], c.Flags["relay-room"] = "wss://x.exemplo", "sala-um"
	if err := applySealed(c, fs.Set); err != nil {
		t.Fatal(err)
	}
	if *relayURL != "wss://x.exemplo" || *room != "sala-um" || *pin != "" {
		t.Fatalf("relay=%q sala=%q pin=%q", *relayURL, *room, *pin)
	}
}

func TestApplySealedErrorHasNoValue(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(&bytes.Buffer{})
	fs.Int("port", 0, "")
	fs.String("relay", "", "")
	fs.String("relay-pin", "", "")
	err := applySealed(sealed.Config{Flags: map[string]string{"port": "valor-secreto"}}, fs.Set)
	if err == nil {
		t.Fatal("aceite")
	}
	if strings.Contains(err.Error(), "valor-secreto") || !strings.Contains(err.Error(), `"port"`) {
		t.Fatalf("erro: %v", err)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disco cheio") }

func TestRedactor(t *testing.T) {
	var buf bytes.Buffer
	r := &redactor{w: &buf, secrets: []string{"wss://relay.exemplo:8443", "relay.exemplo:8443", "relay.exemplo", "sala-um"}}
	line := []byte("relay: dial tcp relay.exemplo:8443 falhou (wss://relay.exemplo:8443, sala \"sala-um\"); nome relay.exemplo\n")
	n, err := r.Write(line)
	if err != nil || n != len(line) {
		t.Fatalf("n=%d err=%v", n, err)
	}
	got := buf.String()
	if strings.Contains(got, "exemplo") || strings.Contains(got, "sala-um") {
		t.Fatalf("ficou um valor: %s", got)
	}
	if got != "relay: dial tcp *** falhou (***, sala \"***\"); nome ***\n" {
		t.Fatalf("linha: %q", got)
	}
	if string(line[:5]) != "relay" || !bytes.Contains(line, []byte("sala-um")) {
		t.Fatal("alterou a linha de quem chamou")
	}
	buf.Reset()
	r.Write([]byte("uma linha sem nada\n"))
	if buf.String() != "uma linha sem nada\n" {
		t.Fatalf("linha limpa alterada: %q", buf.String())
	}
	if _, err := (&redactor{w: failWriter{}}).Write([]byte("x")); err == nil {
		t.Fatal("erro de escrita engolido")
	}
}

func TestSameHost(t *testing.T) {
	yes := [][2]string{
		{"RafaelDell", ""}, // selado sem máquina: serve em qualquer uma
		{"RafaelDell", "RafaelDell"},
		{"RafaelDell", "RAFAELDELL"},
		{"maquina-de-nome-comprido", "MAQUINA-DE-NOME"}, // o nome curto do Windows
	}
	for _, c := range yes {
		if !sameHost(c[0], c[1]) {
			t.Errorf("%q devia servir para %q", c[0], c[1])
		}
	}
	no := [][2]string{
		{"RafaelDell", "OutraMaquina"},
		{"RafaelDell", "Rafael"},      // um prefixo qualquer não chega
		{"RafaelDell2", "RafaelDell"}, //
		{"", "RafaelDell"},
		{"maquina-de-nome-comprido", "MAQUINA-DE-NOM"},
		{"maquina-de-nomX", "maquina-de-nomY"},
	}
	for _, c := range no {
		if sameHost(c[0], c[1]) {
			t.Errorf("%q não devia servir para %q", c[0], c[1])
		}
	}
}

func TestRedactorAdd(t *testing.T) {
	var buf bytes.Buffer
	r := &redactor{w: &buf, secrets: []string{"sala-um"}}
	r.add("wss://novo.exemplo:8443", "novo.exemplo", "novo.exemplo:8443", "curto", "", "sala-um")
	if len(r.secrets) != 4 {
		t.Fatalf("segredos: %q", r.secrets)
	}
	r.Write([]byte("dial novo.exemplo:8443 (wss://novo.exemplo:8443), sala-um, curto\n"))
	if got := buf.String(); got != "dial *** (***), ***, curto\n" {
		t.Fatalf("linha: %q", got)
	}
}

// overrideFor devolve o relay de um servidor selado, numa pasta nova, e uma
// função que cifra para ele, como o COMPILOT.
func overrideFor(t *testing.T, base relay.Options, log *bytes.Buffer) (*relayOverride, *redactor, func(string) []byte) {
	t.Helper()
	c := sealed.Config{Flags: map[string]string{"port": "3000"}, Password: "uma-password-comprida"}
	key, box, err := sealed.Seal(c)
	if err != nil {
		t.Fatal(err)
	}
	if c, err = sealed.OpenWith(key, box); err != nil {
		t.Fatal(err)
	}
	pub, err := c.RelayPublic()
	if err != nil {
		t.Fatal(err)
	}
	red := &redactor{w: log}
	logf := func(format string, a ...any) { fmt.Fprintf(red, format+"\n", a...) }
	seal := func(plain string) []byte {
		out, err := sealed.SealRelay(pub, []byte(plain))
		if err != nil {
			t.Fatal(err)
		}
		return []byte(out)
	}
	ov := newRelayOverride(c, base, filepath.Join(t.TempDir(), "controller"), red, logf)
	if err := ov.publish(); err != nil {
		t.Fatal(err)
	}
	return ov, red, seal
}

// deliver põe raw em relay.sealed e lê-o, como o servidor faria; diz se o
// ficheiro ficou.
func deliver(t *testing.T, ov *relayOverride, raw []byte) (relay.Options, error, bool) {
	t.Helper()
	if err := os.WriteFile(ov.boxPath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := ov.parse(raw, true)
	_, statErr := os.Stat(ov.boxPath())
	return o, err, statErr == nil
}

func TestRelayOverride(t *testing.T) {
	base := relay.Options{URL: "wss://build.exemplo:8443", Room: "sala-do-build", Token: "token-do-build-0123"}
	var log bytes.Buffer
	ov, _, seal := overrideFor(t, base, &log)
	if !sameRelay(ov.now(), base) {
		t.Fatalf("antes de ler: %+v", ov.now())
	}
	other := seal(`{"url":"wss://novo.exemplo:8443","room":"sala-nova","token":"token-novo-0123456789"}`)
	want := relay.Options{URL: "wss://novo.exemplo:8443", Room: "sala-nova", Token: "token-novo-0123456789"}

	// Sem ficheiro: o relay do executável.
	if got, err := ov.parse(nil, false); err != nil || !sameRelay(got, base) {
		t.Fatalf("sem ficheiro: %+v, %v", got, err)
	}
	// Um ficheiro que não traz um relay diferente não fica a existir.
	for name, raw := range map[string][]byte{
		"vazio": []byte(" \r\n"), "sem endereço": seal(`{}`), "endereço vazio": seal(`{"url":"","room":"x"}`),
		"igual ao do executável":        seal(`{"url":"wss://build.exemplo:8443","room":"sala-do-build","token":"token-do-build-0123"}`),
		"igual, com a sala por omissão": seal(`{"url":"wss://build.exemplo:8443","token":"token-do-build-0123"}`),
	} {
		got, err, stays := deliver(t, ov, raw)
		if err != nil || !sameRelay(got, base) || !sameRelay(ov.now(), base) || stays {
			t.Errorf("%s: %+v, %v, ficou=%v", name, got, err, stays)
		}
	}
	// O relay diferente substitui o do executável, e o ficheiro fica.
	if got, err, stays := deliver(t, ov, other); err != nil || !sameRelay(got, want) || !sameRelay(ov.now(), want) || !stays {
		t.Fatalf("recebido: %+v, %v, ficou=%v", got, err, stays)
	}
	// Basta um campo diferente; sem sala, fica a do executável.
	room := base
	room.Room = "sala-nova"
	if got, err, stays := deliver(t, ov, seal(`{"url":"wss://build.exemplo:8443","room":"sala-nova","token":"token-do-build-0123"}`)); err != nil || !sameRelay(got, room) || !stays {
		t.Fatalf("só a sala: %+v, %v, ficou=%v", got, err, stays)
	}
	noRoom := want
	noRoom.Room = base.Room
	if got, err, stays := deliver(t, ov, seal(`{"url":"wss://novo.exemplo:8443","token":"token-novo-0123456789"}`)); err != nil || !sameRelay(got, noRoom) || !stays {
		t.Fatalf("sem sala: %+v, %v, ficou=%v", got, err, stays)
	}
	deliver(t, ov, other)
	// A meio do serviço, um ficheiro que não abre ou não serve não muda nada.
	for name, raw := range map[string][]byte{
		"cortado": other[:len(other)-6], "texto": []byte(`{"url":"wss://x.exemplo","token":"abcdef"}`),
		"sem token": seal(`{"url":"wss://x.exemplo:8443","room":"sala"}`), "não é JSON": seal(`valor-secreto-123`),
	} {
		_, err, stays := deliver(t, ov, raw)
		if err == nil || !sameRelay(ov.now(), want) || !stays {
			t.Errorf("%s: err=%v, em uso %+v, ficou=%v", name, err, ov.now(), stays)
		} else if strings.Contains(err.Error(), "exemplo") || strings.Contains(err.Error(), "secreto") {
			t.Errorf("%s: o erro repete o conteúdo: %v", name, err)
		}
	}
	// Apagar o ficheiro (ou esvaziá-lo) volta ao do executável.
	os.Remove(ov.boxPath())
	if got, err := ov.parse(nil, false); err != nil || !sameRelay(got, base) {
		t.Fatalf("apagado: %+v, %v", got, err)
	}
	// O log diz de onde vem, uma vez por mudança, sem os valores.
	out := log.String()
	if n := strings.Count(out, "em uso: a do executável"); n != 2 {
		t.Errorf("«a do executável» %d vezes:\n%s", n, out)
	}
	if !strings.Contains(out, "a recebida do COMPILOT") || !strings.Contains(out, "traz o relay do executável: apagado") {
		t.Errorf("log sem a origem:\n%s", out)
	}
	for _, v := range []string{"novo.exemplo", "sala-nova", "token-novo", "x.exemplo", "secreto", "build.exemplo", "token-do-build"} {
		if strings.Contains(out, v) {
			t.Errorf("%q no log:\n%s", v, out)
		}
	}
}

// No arranque, um ficheiro de outro build não deixa o servidor sem relay, e
// sai: este executável nunca o vai conseguir abrir.
func TestRelayOverrideStale(t *testing.T) {
	base := relay.Options{URL: "wss://build.exemplo:8443", Room: "sala-do-build", Token: "token-do-build-0123"}
	var log bytes.Buffer
	ov, _, _ := overrideFor(t, base, &log)
	_, _, otherSeal := overrideFor(t, base, &bytes.Buffer{})
	stale := otherSeal(`{"url":"wss://velho.exemplo:8443","room":"sala-velha","token":"token-velho-0123456789"}`)
	if got, err, stays := deliver(t, ov, stale); err != nil || !sameRelay(got, base) || stays {
		t.Fatalf("de outro build: %+v, %v, ficou=%v", got, err, stays)
	}
	if !strings.Contains(log.String(), "não foi cifrado para este executável: apagado") {
		t.Errorf("log:\n%s", log.String())
	}
}

// Sem relay no executável, o COMPILOT pode dar um; e os valores recebidos
// ficam fora do log.
func TestRelayOverrideWithoutBase(t *testing.T) {
	var log bytes.Buffer
	ov, red, seal := overrideFor(t, relay.Options{}, &log)
	if got, err := ov.parse(nil, false); err != nil || got.Enabled() {
		t.Fatalf("sem nada: %+v, %v", got, err)
	}
	got, err, stays := deliver(t, ov, seal(`{"url":"wss://novo.exemplo:8443","token":"token-novo-0123456789"}`))
	if err != nil || got.URL != "wss://novo.exemplo:8443" || got.Room != hostRoom() || !stays {
		t.Fatalf("recebido: %+v, %v, ficou=%v", got, err, stays)
	}
	fmt.Fprintf(red, "dial tcp novo.exemplo:8443: recusado (token-novo-0123456789, %s)\n", "wss://novo.exemplo:8443")
	if out := log.String(); strings.Contains(out, "novo.exemplo") || strings.Contains(out, "token-novo") {
		t.Errorf("valores recebidos no log:\n%s", out)
	}
}

func TestRelayOverridePublish(t *testing.T) {
	ov, _, _ := overrideFor(t, relay.Options{}, &bytes.Buffer{})
	got, err := os.ReadFile(ov.pubPath())
	pub, _ := ov.seal.RelayPublic()
	if err != nil || strings.TrimSpace(string(got)) != pub {
		t.Fatalf("%q, %v", got, err)
	}
	if strings.Contains(string(got), ov.seal.RelayKey) {
		t.Fatal("a chave privada foi para o ficheiro")
	}
	// A pasta de entrega fica pronta, sem ficheiro lá dentro.
	if d, err := os.ReadDir(filepath.Dir(ov.boxPath())); err != nil || len(d) != 0 {
		t.Fatalf("pasta de entrega: %v, %v", d, err)
	}
	// A chave de um build anterior é substituída.
	if err := os.WriteFile(ov.pubPath(), []byte("chave-de-outro-build\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ov.publish(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(ov.pubPath()); strings.TrimSpace(string(got)) != pub {
		t.Fatalf("não substituiu: %q", got)
	}
}
