package memory

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestConnectorMarkStore(t *testing.T) {
	s := open(t)
	a := ConnectorSource{"c1", "als", "gel"}
	b := ConnectorSource{"c1", "als", "empresa"}
	c := ConnectorSource{"c2", "als", "gel"}
	d := ConnectorSource{"c1", "novo", "gel"}
	for _, sources := range [][]ConnectorSource{{a, b, a}, {b, c, d}} {
		if err := s.MarkConnector(instA, "s1", ConnectorMark{Sources: sources}); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(s.Root())
	if err != nil {
		t.Fatal(err)
	}
	if m := s.ConnectorMark(instA, "s1"); !m.Marked() || m.Unknown || !slices.Equal(m.Sources, []ConnectorSource{a, b, c, d}) {
		t.Fatalf("fontes: %+v", m)
	}
	if s.ConnectorMark("outra", "s1").Marked() || s.ConnectorMark(instA, "s2").Marked() {
		t.Fatal("misturou instâncias ou conversas")
	}
	if err := s.MarkConnectorUnknown(instA, "s1"); err != nil {
		t.Fatal(err)
	}
	if m := s.ConnectorMark(instA, "s1"); !m.Unknown || len(m.Sources) != 4 {
		t.Fatalf("perdeu fontes: %+v", m)
	}
	if err := s.ForgetConnector(instA, "s1"); err != nil || s.ConnectorMark(instA, "s1").Marked() {
		t.Fatalf("esquecer: %v", err)
	}
}

func TestConnectorMarkUnknown(t *testing.T) {
	s := open(t)
	key, _ := InstanceKey(instA)
	path := s.connectorFile(key, "s1")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if m := s.ConnectorMark(instA, "s1"); !m.Unknown || !m.Marked() {
		t.Fatalf("erro de leitura: %+v", m)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"{", "null", "{}", `{"sources":[{}]}`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if m := s.ConnectorMark(instA, "s1"); !m.Unknown || !m.Marked() {
			t.Fatalf("%q: %+v", bad, m)
		}
	}
	add := ConnectorMark{Sources: []ConnectorSource{{"c1", "als", "gel"}}}
	if err := s.MarkConnector(instA, "s1", add); err != nil {
		t.Fatal(err)
	}
	if m := s.ConnectorMark(instA, "s1"); !m.Unknown || !slices.Equal(m.Sources, add.Sources) {
		t.Fatalf("reparação: %+v", m)
	}
	if err := s.MarkConnector(instA, "../x", add); err == nil || !s.ConnectorMark(instA, "../x").Unknown {
		t.Fatal("id inválido")
	}
}

func TestConnectorMarkAtomic(t *testing.T) {
	s := open(t)
	a := ConnectorSource{"c1", "als", "gel"}
	if err := s.MarkConnector(instA, "s1", ConnectorMark{Sources: []ConnectorSource{a}}); err != nil {
		t.Fatal(err)
	}
	// Impede a criação do temporário. A primeira marca tem de ficar intacta.
	if err := os.Remove(filepath.Join(s.Root(), "tmp")); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkConnector(instA, "s1", ConnectorMark{Sources: []ConnectorSource{{"c2", "abc", "p"}}}); err == nil {
		t.Fatal("sucesso sem gravar")
	}
	if m := s.ConnectorMark(instA, "s1"); m.Unknown || !slices.Equal(m.Sources, []ConnectorSource{a}) {
		t.Fatalf("marca alterada: %+v", m)
	}
}
