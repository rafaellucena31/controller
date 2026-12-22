package mobilecore

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

func TestStartValidationErrors(t *testing.T) {
	cases := map[string]Config{
		"sem password":       {RelayURL: "wss://exemplo"},
		"sem hub ou relay":   {Password: "segredo"},
		"instância inválida": {Password: "segredo", RelayURL: "wss://exemplo", Instance: "x"},
	}
	for name, cfg := range cases {
		if _, err := Start(cfg); err == nil {
			t.Errorf("%s: esperava erro, não houve", name)
		}
	}
}

// Start abre o WebSocket local sem ligar ao hub: dá para confirmar que a porta
// fica à escuta e que devolve url+token, mesmo sem relay acessível.
func TestStartOpensLocalWS(t *testing.T) {
	c, err := Start(Config{Password: "segredo", RelayURL: "wss://exemplo-inacessivel"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer c.Stop()

	if c.Token == "" {
		t.Error("token vazio")
	}
	if !strings.HasPrefix(c.URL, "ws://127.0.0.1:") || !strings.HasSuffix(c.URL, "/ui") {
		t.Errorf("URL inesperado: %q", c.URL)
	}

	addr := strings.TrimSuffix(strings.TrimPrefix(c.URL, "ws://"), "/ui")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("a porta local não está à escuta: %v", err)
	}
	conn.Close()
}

func TestStartJSON(t *testing.T) {
	defer StopAll()
	out := StartJSON(`{"password":"segredo","relay":"wss://exemplo"}`)
	var r startResult
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("resposta ilegível: %v (%s)", err, out)
	}
	if r.Error != "" {
		t.Fatalf("erro inesperado: %s", r.Error)
	}
	if r.URL == "" || r.Token == "" {
		t.Fatalf("faltou url ou token: %s", out)
	}

	bad := StartJSON(`{isto não é json}`)
	if !strings.Contains(bad, "ilegível") {
		t.Errorf("esperava erro de JSON ilegível, veio: %s", bad)
	}
}

// Vários hubs ao mesmo tempo: arrancar um núcleo não para os outros, e parar um
// também não.
func TestSeveralCores(t *testing.T) {
	defer StopAll()
	start := func(relay string) startResult {
		t.Helper()
		var r startResult
		if err := json.Unmarshal([]byte(StartJSON(`{"password":"segredo","label":"Casa","relay":"`+relay+`"}`)), &r); err != nil || r.Error != "" {
			t.Fatalf("StartJSON: %v %s", err, r.Error)
		}
		return r
	}
	up := func(r startResult) bool {
		addr := strings.TrimSuffix(strings.TrimPrefix(r.URL, "ws://"), "/ui")
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return false
		}
		c.Close()
		return true
	}
	down := func(r startResult) bool {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if !up(r) {
				return true
			}
		}
		return false
	}

	a, b := start("wss://a.exemplo"), start("wss://b.exemplo")
	if a.Token == b.Token || !up(a) || !up(b) {
		t.Fatal("os dois núcleos têm de ficar à escuta, cada um com o seu token")
	}
	StopJSON("outro") // um token que não existe não faz nada
	StopJSON(a.Token)
	if !down(a) {
		t.Error("o núcleo parado continua à escuta")
	}
	if !up(b) {
		t.Error("parar um núcleo parou o outro")
	}
	StopAll()
	if !down(b) {
		t.Error("StopAll deixou um núcleo a correr")
	}
}
