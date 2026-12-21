package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"app/internal/tools"
)

func listFiles(t *testing.T, h *Hub, inst, session string, exists bool) map[string]conversationFile {
	t.Helper()
	req, _ := json.Marshal(map[string]any{"session": session, "exists": exists})
	out, err := h.sessionFiles(inst, req)
	if err != nil {
		t.Fatal(err)
	}
	var list []conversationFile
	if err := json.Unmarshal(out, &list); err != nil {
		t.Fatal(err)
	}
	m := map[string]conversationFile{}
	for _, f := range list {
		m[filepath.Base(f.Path)] = f
	}
	return m
}

// Com "exists", a lista diz quais ficheiros já não existem: os do hub vê-os o
// hub, os de uma máquina pergunta-os a ela sem ler o conteúdo. Uma máquina que
// não deixa, ou desligada, fica por saber.
func TestSessionFilesExists(t *testing.T) {
	h, p, id, root := machineFixture(t)
	here := filepath.Join(root, "fica.ts")
	os.WriteFile(here, []byte("x"), 0600)
	gone := filepath.Join(root, "apagado.ts")
	dir := filepath.Join(root, "pasta")
	os.MkdirAll(dir, 0700)
	outside := filepath.Join(t.TempDir(), "fora.txt")
	os.WriteFile(outside, []byte("fora"), 0600)
	hubDir := t.TempDir()
	hubHere, hubGone := filepath.Join(hubDir, "hub-fica.txt"), filepath.Join(hubDir, "hub-apagado.txt")
	os.WriteFile(hubHere, []byte("h"), 0600)

	d := fileDesk(t, h, p.Instance, Machine{ID: "maq-als-0001", Name: "ALS", Host: "EUPTFWW069", Share: ShareRead}, root)
	l := h.trackFiles(p, id, EngineClaude, false)
	for _, f := range []string{here, gone, dir, outside} {
		l.record(f, "created", "agent", "euptfww069", true, time.Time{})
	}
	l.record(filepath.Join(root, "ja-dito.ts"), "deleted", "agent", "euptfww069", true, time.Time{})
	l.record(hubHere, "created", "claude", "", false, time.Time{})
	l.record(hubGone, "created", "claude", "", false, time.Time{})
	calls := func() int {
		d.mu.Lock()
		defer d.mu.Unlock()
		return len(d.calls)
	}

	// Sem "exists" nada se pergunta.
	for name, f := range listFiles(t, h, p.Instance, id, false) {
		if f.Gone {
			t.Errorf("%s: gone sem exists", name)
		}
	}
	if calls() != 0 {
		t.Fatalf("sem exists chamou a máquina %d vezes", calls())
	}

	got := listFiles(t, h, p.Instance, id, true)
	want := map[string]bool{"fica.ts": false, "apagado.ts": true, "pasta": false, "fora.txt": false,
		"ja-dito.ts": false, "hub-fica.txt": false, "hub-apagado.txt": true}
	for name, g := range want {
		if got[name].Gone != g {
			t.Errorf("%s: gone=%v, queria %v", name, got[name].Gone, g)
		}
	}
	// Quatro perguntas à máquina (o que já estava dado como apagado não conta),
	// todas depois do fim do ficheiro: não vem conteúdo nenhum.
	d.mu.Lock()
	n := len(d.calls)
	for _, c := range d.calls {
		var a tools.TransferArgs
		json.Unmarshal(c.Arguments, &a)
		if c.Name != tools.TransferPrefix+"read" || a.Offset != tools.MaxTransfer || c.Scope != "leitura-ALS" {
			t.Errorf("pergunta à máquina: %s %+v com %q", c.Name, a, c.Scope)
		}
	}
	d.mu.Unlock()
	if n != 4 || len(d.granted()) != 1 {
		t.Fatalf("perguntas = %d, bilhetes = %d; queria 4 e 1", n, len(d.granted()))
	}

	// Logo a seguir vem da memória; passado existKeep, pergunta-se outra vez.
	listFiles(t, h, p.Instance, id, true)
	if calls() != 4 {
		t.Fatalf("a segunda lista voltou a perguntar: %d", calls())
	}
	os.WriteFile(gone, []byte("voltou"), 0600)
	h.exists.mu.Lock()
	for k, e := range h.exists.m {
		e.at = e.at.Add(-2 * existKeep)
		h.exists.m[k] = e
	}
	h.exists.mu.Unlock()
	if got := listFiles(t, h, p.Instance, id, true); got["apagado.ts"].Gone {
		t.Fatal("o ficheiro voltou a existir e continua apagado")
	}

	// Uma máquina que não deixa ler: fica por saber.
	h.exists.mu.Lock()
	h.exists.m = nil
	h.exists.mu.Unlock()
	h.dropFileScope(h.machines.link(machineKey{p.Instance, "maq-als-0001"}), p.ID)
	os.Remove(gone)
	d.mu.Lock()
	d.deny = "esta máquina não aceita pedidos de outros dispositivos"
	d.mu.Unlock()
	if got := listFiles(t, h, p.Instance, id, true); got["apagado.ts"].Gone || !got["hub-apagado.txt"].Gone {
		t.Fatalf("máquina que recusa: %+v / %+v", got["apagado.ts"], got["hub-apagado.txt"])
	}

	// Desligada: também.
	d.lc.Close()
	deadline := time.Now().Add(5 * time.Second)
	for h.machines.link(machineKey{p.Instance, "maq-als-0001"}) != nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := listFiles(t, h, p.Instance, id, true); got["apagado.ts"].Gone {
		t.Fatal("máquina desligada: deu como apagado")
	}
}
