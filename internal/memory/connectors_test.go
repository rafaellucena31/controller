package memory

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func hexN(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func newConn(inst string) Connector {
	return Connector{ID: hexN(16), Name: "partilha", Instance: inst, Relay: "https://relay.exemplo", Pin: hexN(32),
		EncKey: hexN(32), ReadHash: hexN(32), WriteToken: hexN(32), All: true, State: ConnRegistering}
}

func setState(st string) func(*Connector) error {
	return func(x *Connector) error { x.State = st; return nil }
}

func TestConnectors(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const als, ws = "ALS-1", "WS-1"

	c := newConn(als)
	if err := s.AddConnector(als, c); err != nil {
		t.Fatal(err)
	}
	if err := s.AddConnector(als, c); err == nil {
		t.Fatal("id repetido aceite")
	}
	if err := s.AddConnector(ws, newConn(als)); err == nil {
		t.Fatal("conector de outra instância aceite")
	}
	for name, fn := range map[string]func(*Connector){
		"chave curta":       func(x *Connector) { x.EncKey = "curta" },
		"id em maiúsculas":  func(x *Connector) { x.ID = strings.ToUpper(x.ID) },
		"estado errado":     func(x *Connector) { x.State = "registred" },
		"relay sem https":   func(x *Connector) { x.Relay = "http://relay.exemplo" },
		"pin inválido":      func(x *Connector) { x.Pin = "zz" },
		"todos e uma lista": func(x *Connector) { x.Projects = []string{"p"} },
		"âmbito vazio":      func(x *Connector) { x.All = false },
	} {
		bad := newConn(als)
		fn(&bad)
		if err := s.AddConnector(als, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}

	// Até 16 vivos; um revogado não conta.
	for i := 1; i < MaxConnectors; i++ {
		if err := s.AddConnector(als, newConn(als)); err != nil {
			t.Fatalf("conector %d: %v", i+1, err)
		}
	}
	if err := s.AddConnector(als, newConn(als)); !errors.Is(err, ErrConnLimit) {
		t.Fatalf("17.º conector: %v", err)
	}

	// O estado só avança; um revogado é definitivo; a sequência não recua.
	if _, err := s.UpdateConnector(als, c.ID, setState(ConnPublished)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a registar → publicado: %v", err)
	}
	if err := s.RemoveRegistering(als, c.ID); err != nil {
		t.Fatalf("remover a registar: %v", err)
	}
	if err := s.AddConnector(als, c); err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{ConnRegistered, ConnPublished} {
		if _, err := s.UpdateConnector(als, c.ID, setState(st)); err != nil {
			t.Fatalf("→ %s: %v", st, err)
		}
	}
	if _, err := s.UpdateConnector(als, c.ID, func(x *Connector) error { x.Seq = 5; return nil }); err != nil {
		t.Fatal(err)
	}
	for name, fn := range map[string]func(*Connector) error{
		"volta a registado": setState(ConnRegistered),
		"sequência recua":   func(x *Connector) error { x.Seq = 4; return nil },
		"token trocado":     func(x *Connector) error { x.WriteToken = hexN(32); return nil },
		"relay trocado":     func(x *Connector) error { x.Relay = "https://outro.exemplo"; return nil },
		"pin trocado":       func(x *Connector) error { x.Pin = hexN(32); return nil },
		"âmbito vazio":      func(x *Connector) error { x.All = false; return nil },
	} {
		if _, err := s.UpdateConnector(als, c.ID, fn); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := s.RemoveRegistering(als, c.ID); !errors.Is(err, ErrNoConnector) {
		t.Fatalf("removeu um publicado: %v", err)
	}
	for _, st := range []string{ConnRevoking, ConnRevoked} {
		if _, err := s.UpdateConnector(als, c.ID, setState(st)); err != nil {
			t.Fatalf("→ %s: %v", st, err)
		}
	}
	if _, err := s.UpdateConnector(als, c.ID, setState(ConnRevoking)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("revogado ressuscitado: %v", err)
	}
	if err := s.AddConnector(als, newConn(als)); err != nil {
		t.Fatalf("com um revogado: %v", err)
	}

	// Um erro de fn não grava nada.
	if _, err := s.UpdateConnector(als, c.ID, func(x *Connector) error { x.Name = "x"; return errors.New("não") }); err == nil {
		t.Fatal("erro de fn ignorado")
	}
	got, err := s.Connectors(als)
	if err != nil || len(got) != MaxConnectors+1 {
		t.Fatalf("lista: %d %v", len(got), err)
	}
	i := slices.IndexFunc(got, func(x Connector) bool { return x.ID == c.ID })
	if i < 0 || got[i].Name != "partilha" || got[i].State != ConnRevoked || got[i].Seq != 5 {
		t.Fatalf("o revogado não está como devia (índice %d)", i)
	}
	if _, err := s.UpdateConnector(als, hexN(16), func(*Connector) error { return nil }); !errors.Is(err, ErrNoConnector) {
		t.Fatalf("desconhecido: %v", err)
	}

	// A WS não vê os da ALS; AllConnectors vê todos, com a instância certa.
	if wsl, err := s.Connectors(ws); err != nil || len(wsl) != 0 {
		t.Fatalf("ws: %d %v", len(wsl), err)
	}
	w := newConn(ws)
	if err := s.AddConnector(ws, w); err != nil {
		t.Fatal(err)
	}
	all, err := s.AllConnectors()
	if err != nil || len(all) != MaxConnectors+2 {
		t.Fatalf("todos: %d %v", len(all), err)
	}

	// Conectores copiados para a pasta de outra instância (e um estragado)
	// ficam no ficheiro, mas não se veem, não se mudam e não contam.
	alsKey, _ := InstanceKey(als)
	wsKey, _ := InstanceKey(ws)
	wsFile := filepath.Join(s.root, "instances", wsKey, connectorsFile)
	raw, err1 := os.ReadFile(wsFile)
	other, err2 := os.ReadFile(filepath.Join(s.root, "instances", alsKey, connectorsFile))
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	broken := `{"id":"` + hexN(16) + `","instance":"WS-1","state":"registred"},`
	mixed := strings.Replace(string(raw), "[", "["+broken, 1)
	mixed = strings.Replace(mixed, "]", ","+strings.TrimPrefix(string(other), "["), 1)
	if err := os.WriteFile(wsFile, []byte(mixed), 0o600); err != nil {
		t.Fatal(err)
	}
	if all, err = s.AllConnectors(); err != nil || len(all) != MaxConnectors+2 {
		t.Fatalf("conectores fora da sua pasta contaram: %d %v", len(all), err)
	}
	if wsl, err := s.Connectors(ws); err != nil || len(wsl) != 1 || wsl[0].ID != w.ID {
		t.Fatalf("ws depois da mistura: %d %v", len(wsl), err)
	}
	if _, err := s.UpdateConnector(ws, got[1].ID, func(x *Connector) error { x.Name = "roubado"; return nil }); !errors.Is(err, ErrNoConnector) {
		t.Fatalf("a ws mudou um conector da als: %v", err)
	}
	if err := s.RemoveConnector(ws, got[1].ID); !errors.Is(err, ErrNoConnector) {
		t.Fatalf("a ws apagou um conector da als: %v", err)
	}
	// O estragado da WS ocupa uma vaga; os da ALS na pasta da WS não.
	for i := 0; i < MaxConnectors-2; i++ {
		if err := s.AddConnector(ws, newConn(ws)); err != nil {
			t.Fatalf("ws %d: %v", i, err)
		}
	}
	if err := s.AddConnector(ws, newConn(ws)); !errors.Is(err, ErrConnLimit) {
		t.Fatalf("ws cheia: %v", err)
	}
	if raw, err := os.ReadFile(wsFile); err != nil || !strings.Contains(string(raw), "registred") || !strings.Contains(string(raw), got[1].ID) {
		t.Fatal("uma gravação apagou os registos que não são da ws")
	}

	if err := s.RemoveConnector(als, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveConnector(als, c.ID); !errors.Is(err, ErrNoConnector) {
		t.Fatalf("remover de novo: %v", err)
	}
}

func TestExport(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const inst = "ALS-1"
	sc := ProjectScope("abc")
	for _, n := range []Note{
		{Name: "b", Description: "segunda", Type: "project", Body: "corpo b"},
		{Name: "a", Description: "primeira", Type: "project", Body: "corpo a"},
	} {
		if _, err := s.Create(inst, sc, n, Origin{Author: "user"}); err != nil {
			t.Fatal(err)
		}
	}
	notes, err := s.Export(inst, sc)
	if err != nil || len(notes) != 2 || notes[0].Name != "a" || notes[0].Body != "corpo a" || notes[1].Version == "" {
		t.Fatalf("%+v %v", notes, err)
	}
	list, err := s.List(inst, sc)
	if err != nil || len(list) != 2 || list[0].Body != "" {
		t.Fatalf("a lista passou a trazer o corpo: %d %v", len(list), err)
	}
	if empty, err := s.Export(inst, ProjectScope("vazio")); err != nil || len(empty) != 0 {
		t.Fatalf("projeto sem notas: %v %v", empty, err)
	}

	// Uma nota ilegível: a lista salta-a, a exportação recusa.
	key, _ := InstanceKey(inst)
	path, err := s.notePath(key, sc, "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("sem frontmatter"), 0o600); err != nil {
		t.Fatal(err)
	}
	if list, err := s.List(inst, sc); err != nil || len(list) != 1 {
		t.Fatalf("lista com uma ilegível: %d %v", len(list), err)
	}
	if _, err := s.Export(inst, sc); err == nil {
		t.Fatal("exportação incompleta aceite")
	}
}

func TestMoveConnector(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := newConn("ALS-1")
	c.Seq = 7
	if err := s.AddConnector(c.Instance, c); err != nil {
		t.Fatal(err)
	}
	const dest = "https://novo.exemplo"
	got, err := s.MoveConnector(c.Instance, c.ID, dest, "", 3)
	if err != nil || got.Seq != 7 || got.Relay != dest {
		t.Fatalf("geração após mudança: %d, %v", got.Seq, err)
	}
	if _, err := s.UpdateConnector(c.Instance, c.ID, setState(ConnPublished)); err != nil {
		t.Fatal(err)
	}
	got, err = s.MoveConnector(c.Instance, c.ID, dest, "", 3)
	if err != nil || got.State != ConnPublished || got.Seq != 7 {
		t.Fatalf("repetição: %s, %d, %v", got.State, got.Seq, err)
	}
	for _, state := range []string{ConnRevoking, ConnRevoked} {
		if _, err := s.UpdateConnector(c.Instance, c.ID, setState(state)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.MoveConnector(c.Instance, c.ID, c.Relay, c.Pin, 8); !errors.Is(err, ErrNoConnector) {
			t.Fatalf("mudança em %s: %v", state, err)
		}
	}
}
