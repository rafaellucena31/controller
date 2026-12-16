package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rafaellucena31/controller/internal/tools"
)

// Um link de coworking leva dois bilhetes para a pasta do projeto: um com
// escrita e outro só de leitura. A interface não pode pôr lá os seus.
func TestCoworkScopes(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	base, err := tools.New([]string{root, other}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Target: Target{Tools: base, Scopes: &Scopes{}}}
	in, _ := json.Marshal(map[string]any{"id": "x", "root": other, "model": "opus", "scope": "forjado", "read_scope": "forjado"})
	out, release, err := s.coworkScopes(in)
	if err != nil {
		t.Fatal(err)
	}
	var req map[string]string
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatal(err)
	}
	if _, has := req["root"]; has || req["id"] != "x" || req["model"] != "opus" {
		t.Fatalf("pedido ao hub: %s", out)
	}
	full, read := s.Target.Scopes.lookup(req["scope"]), s.Target.Scopes.lookup(req["read_scope"])
	if full == nil || !full.Write || read == nil || read.Write || req["scope"] == req["read_scope"] {
		t.Fatalf("bilhetes: %+v %+v", full, read)
	}
	for _, set := range []*tools.Set{full, read} {
		if len(set.Roots) != 1 || !strings.EqualFold(set.Roots[0], base.Roots[1]) {
			t.Fatalf("pastas do bilhete: %v", set.Roots)
		}
	}

	// Ao revogar (ou ao trocar de bilhetes), deixam de servir os dois.
	s.keepScope("cowork:x", release)
	s.keepScope("cowork:x", nil)
	if s.Target.Scopes.lookup(req["scope"]) != nil || s.Target.Scopes.lookup(req["read_scope"]) != nil {
		t.Fatal("os bilhetes continuam a valer depois de o link acabar")
	}

	// Uma pasta fora das autorizadas não dá bilhetes.
	bad, _ := json.Marshal(map[string]string{"root": t.TempDir()})
	if _, _, err := s.coworkScopes(bad); err == nil {
		t.Fatal("aceitou uma pasta não autorizada")
	}
}
