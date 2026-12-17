package hub

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/rafaellucena31/controller/internal/memory"
)

// backendFunc é um Backend feito de uma função (para simular respostas).
type backendFunc func(t Turn) TurnResult

func (f backendFunc) Run(_ context.Context, t Turn, _ func([]byte)) (TurnResult, error) {
	return f(t), nil
}

func TestMemoryCorrect(t *testing.T) {
	f := newMemFixture(t)
	var got Turn
	var mcpCfg string
	reply := `Aqui está:
` + "```json" + `
{"action": "update", "description": "documentação da .119 (pasta nova)", "type": "reference", "body": "Está em D:\\docs\\gel-119.", "reason": "Mudei a pasta, como pediste."}
` + "```"
	f.h.cfg.Backend = backendFunc(func(tn Turn) TurnResult {
		got = tn
		if i := slices.Index(tn.ExtraArgs, "--mcp-config"); i >= 0 {
			b, _ := os.ReadFile(tn.ExtraArgs[i+1])
			mcpCfg = string(b)
		}
		return TurnResult{Text: reply}
	})
	lc := dialHub(t, f.h, memInstA)
	n, _ := f.mem.Create(memInstA, memory.ProjectScope(f.gel.ID), memory.Note{Name: "docs", Description: "documentação da .119", Type: "reference", Body: "Está em C:\\docs."}, memUser)

	var c Correction
	if err := call(t, lc, "memory.correct", map[string]any{"project": f.gel.ID, "name": "docs", "version": n.Version, "instruction": "a pasta passou para D:\\docs\\gel-119"}, &c, nil); err != nil {
		t.Fatal(err)
	}
	if c.Action != "update" || c.Base != n.Version || c.Note.Name != "docs" || c.Note.Body != `Está em D:\docs\gel-119.` || c.Reason == "" {
		t.Fatalf("%+v", c)
	}
	// O turno: modelo barato, só leitura da memória, nada mais.
	args := strings.Join(got.ExtraArgs, " ")
	if got.Model != correctModel || got.PermissionMode != "dontAsk" || !strings.Contains(args, "--strict-mcp-config") ||
		!strings.Contains(args, "mcp__memory__memory_read") || strings.Contains(args, "memory_write") || strings.Contains(args, "memory_delete") {
		t.Fatalf("turno: %+v", got)
	}
	if !strings.Contains(got.Prompt, "a pasta passou para") || !strings.Contains(got.Prompt, `Está em C:\docs.`) || !strings.Contains(got.Prompt, "GelCore") {
		t.Fatalf("prompt: %s", got.Prompt)
	}
	if !strings.Contains(mcpCfg, `"alwaysLoad":true`) || strings.Contains(mcpCfg, `"remote"`) {
		t.Fatalf("mcp: %s", mcpCfg)
	}
	// Nada foi gravado: a nota continua igual até o utilizador aplicar.
	if cur, _ := f.mem.Read(memInstA, memory.ProjectScope(f.gel.ID), "docs"); cur.Version != n.Version {
		t.Fatal("a correção gravou sozinha")
	}
	// Aplicar é um memory.write com a base.
	if err := call(t, lc, "memory.write", map[string]any{"project": f.gel.ID, "note": c.Note, "version": c.Base}, nil, nil); err != nil {
		t.Fatal(err)
	}

	// Versão velha: conflito, sem chamar o Claude.
	got = Turn{}
	if err := call(t, lc, "memory.correct", map[string]any{"project": f.gel.ID, "name": "docs", "version": n.Version, "instruction": "x"}, nil, nil); err == nil || got.SessionID != "" {
		t.Fatalf("conflito: %v", err)
	}
	// Sem pedido, recusado.
	if err := call(t, lc, "memory.correct", map[string]any{"project": f.gel.ID, "name": "docs", "instruction": "  "}, nil, nil); err == nil {
		t.Fatal("pedido vazio")
	}
	// Outra instância não corrige notas desta.
	ws := dialHub(t, f.h, memInstB)
	if err := call(t, ws, "memory.correct", map[string]any{"project": f.gel.ID, "name": "docs", "instruction": "x"}, nil, nil); err == nil {
		t.Fatal("outra instância")
	}
	// Empresa também.
	f.mem.Create(memInstA, memory.Company(), memory.Note{Name: "vpn", Description: "vpn", Type: "reference", Body: "a"}, memUser)
	if err := call(t, lc, "memory.correct", map[string]any{"name": "vpn", "instruction": "x"}, &c, nil); err != nil || !strings.Contains(got.Prompt, "company memory") {
		t.Fatalf("empresa: %v", err)
	}
}

func TestParseCorrection(t *testing.T) {
	cur := memory.Note{Name: "docs", Description: "d", Type: "reference", Body: "b", Version: "v1"}
	for name, tc := range map[string]struct {
		text   string
		action string
		ok     bool
	}{
		"apagar":       {`{"action":"delete","reason":"já não vale"}`, "delete", true},
		"nada":         {`{"action":"none","reason":"já está certa"}`, "none", true},
		"sem tipo":     {`{"action":"update","description":"d2","body":"b2","reason":"r"}`, "update", true},
		"ação errada":  {`{"action":"rename"}`, "", false},
		"sem JSON":     {`não consigo`, "", false},
		"desc. longa":  {`{"action":"update","description":"` + strings.Repeat("x", 151) + `","type":"reference","body":"b"}`, "", false},
		"tipo errado":  {`{"action":"update","description":"d","type":"outro","body":"b"}`, "", false},
		"JSON partido": {`{"action":"update",`, "", false},
	} {
		c, err := parseCorrection(tc.text, cur)
		if (err == nil) != tc.ok || (tc.ok && c.Action != tc.action) {
			t.Errorf("%s: %+v %v", name, c, err)
		}
		if tc.ok && c.Base != "v1" {
			t.Errorf("%s: base %q", name, c.Base)
		}
		if name == "sem tipo" && (c.Note.Type != "reference" || c.Note.Name != "docs") {
			t.Errorf("sem tipo: %+v", c.Note)
		}
	}
}
