package hub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"app/internal/memory"
)

// No Windows o ficheiro aberto impede o rename de writeAtomic. Assim
// conseguimos parar uma gravação real entre a leitura da marca e o diário.
func TestConnectorReviewDuringWrite(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	sc := memory.ProjectScope(f.gel.ID)
	n, err := f.mem.Create(memInstA, sc, memory.Note{Name: "sql", Description: "d", Type: "project", Body: "antigo"}, memUser)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := memory.InstanceKey(memInstA)
	file, err := os.Open(filepath.Join(f.mem.Root(), "instances", key, "projects", f.gel.ID, "sql.md"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	raw, _ := json.Marshal(connectorArgs("sql", n.Version))
	written := make(chan string, 1)
	go func() {
		text, _ := m.call(context.Background(), "memory_write", raw)
		written <- text
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tmp, err := os.ReadDir(filepath.Join(f.mem.Root(), "tmp"))
		if err != nil {
			t.Fatal(err)
		}
		if len(tmp) > 0 {
			break
		}
		select {
		case text := <-written:
			t.Fatalf("não esperou pelo rename: %s", text)
		default:
			if time.Now().After(deadline) {
				t.Fatal("não começou a gravar")
			}
			runtime.Gosched()
		}
	}
	marked := make(chan error, 1)
	go func() { marked <- f.h.markConnector(memInstA, "s-gel", []memory.ConnectorSource{sourceB}) }()
	waitConversationLock(t, f.h, marked)
	file.Close()
	if err := <-marked; err != nil {
		t.Fatal(err)
	}
	if text := <-written; !strings.Contains(text, "saved in the project memory") {
		t.Fatal(text)
	}
	cur, err := f.mem.Read(memInstA, sc, n.Name)
	if err != nil || cur.Body != "novo" {
		t.Fatalf("%+v %v", cur, err)
	}
	if text, bad := callMem(t, m, "memory_delete", connectorArgs("sql", cur.Version)); bad {
		t.Fatal(text)
	}
	p := connectorProposals(t, f, 1)[0]
	if p.Action != memory.ActDelete || p.Base != cur.Version || p.Origin.Sources != "c2/dois/empresa" {
		t.Fatalf("%+v", p)
	}
}
