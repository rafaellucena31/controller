package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rafaellucena31/controller/internal/memory"
)

const (
	testPAT  = "ghp_Ab3dEf6hIj9lMn2pQr5tUv8xYz1bCd4fGh7k"
	testPass = "Xk9-2fq!w"
)

func secretNotes(t *testing.T, f *memFixture) {
	t.Helper()
	o := memory.Origin{Author: "user"}
	f.mem.Create(memInstA, memory.Scope{}, memory.Note{Name: "github", Description: "token do GitHub", Type: "reference", Body: "token: " + testPAT + "\nconta rafael"}, o)
	f.mem.Create(memInstA, memory.ProjectScope(f.gel.ID), memory.Note{Name: "relay", Description: "acesso ao relay", Type: "reference", Body: "password: " + testPass + "\nTambém em $env:RELAY_X."}, o)
	f.mem.Create(memInstA, memory.ProjectScope(f.quote.ID), memory.Note{Name: "copia", Description: "cópia", Type: "project", Body: "o mesmo token " + testPAT}, o)
	f.mem.Create(memInstA, memory.ProjectScope(f.gel.ID), memory.Note{Name: "limpa", Description: "sem segredos", Type: "project", Body: "a password está na variável `RELAY_PASSWORD`"}, o)
}

func TestSecretsScanTakeApply(t *testing.T) {
	f := newMemFixture(t)
	secretNotes(t, f)
	lc := dialHub(t, f.h, memInstA)
	ws := dialHub(t, f.h, memInstB)

	var r secretScanReply
	if err := call(t, lc, "memory.secrets.scan", nil, &r, nil); err != nil {
		t.Fatal(err)
	}
	if r.Notes != 4 || len(r.Findings) != 3 || r.Engine != "" {
		t.Fatalf("procura: %+v", r)
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), testPAT) || strings.Contains(string(b), testPass) {
		t.Fatal("o segredo saiu na procura")
	}
	var gh, relay *secretFinding
	for i := range r.Findings {
		switch x := &r.Findings[i]; {
		case x.Note == "github":
			gh = x
		case x.Note == "relay":
			relay = x
		}
	}
	if gh == nil || relay == nil || gh.Var != "GITHUB_GITHUB_TOKEN" || relay.Project != f.gel.ID || !strings.Contains(relay.Body, "na variável de ambiente `RELAY_PASSWORD`") || !strings.Contains(relay.Context, "password:") {
		t.Fatalf("achados: %+v", r.Findings)
	}
	// O mesmo segredo noutra nota fica com o mesmo nome de variável.
	for _, x := range r.Findings {
		if x.Note == "copia" && x.Var != gh.Var {
			t.Fatalf("mesmo segredo, nomes diferentes: %+v", x)
		}
	}
	// Só esta instância vê os achados.
	if err := call(t, ws, "memory.secrets.take", map[string]any{"id": gh.ID}, nil, nil); err == nil {
		t.Fatal("outra instância leu o segredo")
	}
	var v struct{ Value string }
	if err := call(t, lc, "memory.secrets.take", map[string]any{"id": gh.ID}, &v, nil); err != nil || v.Value != testPAT {
		t.Fatalf("take %+v %v", v, err)
	}
	if err := call(t, lc, "memory.secrets.apply", map[string]any{"id": gh.ID, "var": "mau nome"}, nil, nil); err == nil {
		t.Fatal("nome inválido aceite")
	}
	var res struct {
		Redacted memory.RedactResult `json:"redacted"`
	}
	if err := call(t, lc, "memory.secrets.apply", map[string]any{"id": gh.ID, "var": "GITHUB_TOKEN"}, &res, nil); err != nil {
		t.Fatal(err)
	}
	n, _ := f.mem.Read(memInstA, memory.Scope{}, "github")
	if n.Body != "token: na variável de ambiente `GITHUB_TOKEN`\nconta rafael" {
		t.Fatalf("nota: %q", n.Body)
	}
	c, _ := f.mem.Read(memInstA, memory.ProjectScope(f.quote.ID), "copia")
	if strings.Contains(c.Body, testPAT) || !strings.Contains(c.Body, "[segredo → variável de ambiente GITHUB_TOKEN]") || len(res.Redacted.Notes) != 1 {
		t.Fatalf("cópia: %q %+v", c.Body, res)
	}
	hist, _ := f.mem.Journal(memInstA, memory.Filter{Name: "github"})
	if len(hist) != 2 || hist[0].Origin.Author != AuthorAssessment || strings.Contains(hist[0].Prev.Body, testPAT) {
		t.Fatalf("histórico: %+v", hist)
	}
	// A lista já não tem o resolvido nem a cópia (o mesmo segredo).
	var left struct{ Findings []secretFinding }
	if err := call(t, lc, "memory.secrets.list", nil, &left, nil); err != nil || len(left.Findings) != 1 || left.Findings[0].Note != "relay" {
		t.Fatalf("lista: %+v %v", left, err)
	}
	// O achado resolvido desaparece; o mesmo id já não serve.
	if err := call(t, lc, "memory.secrets.take", map[string]any{"id": gh.ID}, nil, nil); err == nil {
		t.Fatal("achado resolvido ainda existe")
	}

	// A nota mudou depois da procura: conflito, nada muda.
	f.mem.Update(memInstA, memory.ProjectScope(f.gel.ID), memory.Note{Name: "relay", Description: "acesso ao relay", Type: "reference", Body: "password: " + testPass + "\nmudou"}, relay.Version, memory.Origin{Author: "user"})
	if err := call(t, lc, "memory.secrets.apply", map[string]any{"id": relay.ID, "var": "RELAY_PASSWORD"}, nil, nil); err == nil || !strings.Contains(err.Error(), "mudou") {
		t.Fatalf("conflito: %v", err)
	}
	// Um corpo escrito à mão que ainda tem o segredo é recusado.
	call(t, lc, "memory.secrets.scan", nil, &r, nil)
	for _, x := range r.Findings {
		if x.Note == "relay" {
			body := "ainda " + testPass
			if err := call(t, lc, "memory.secrets.apply", map[string]any{"id": x.ID, "var": "RELAY_PASSWORD", "body": body}, nil, nil); err == nil {
				t.Fatal("corpo com o segredo aceite")
			}
		}
	}
}

// O modelo encontra o que as regras não veem e dá nomes melhores; o que
// inventa (um segredo que não está na nota) é ignorado. Com o Claude a
// falhar, lê o Codex.
func TestSecretsModel(t *testing.T) {
	f := newMemFixture(t)
	secretNotes(t, f)
	f.mem.Create(memInstA, memory.Scope{}, memory.Note{Name: "wifi", Description: "rede do escritório", Type: "reference", Body: "rede ALS-Guest, chave do wifi verde-montanha-azul"}, memory.Origin{Author: "user"})
	lc := dialHub(t, f.h, memInstA)
	reply := `{"secrets": [
		{"project": "", "note": "wifi", "secret": "verde-montanha-azul", "kind": "password", "var": "ALS_WIFI_PASSWORD", "reason": "chave da rede"},
		{"project": "", "note": "github", "secret": "` + testPAT + `", "kind": "token", "var": "github_token_rafael"},
		{"project": "", "note": "wifi", "secret": "inventado-123", "kind": "other", "var": "X_Y"}]}`
	var prompt string
	f.h.cfg.Backend = backendFunc(func(tn Turn) TurnResult { prompt = tn.Prompt; return TurnResult{Text: reply} })
	var r secretScanReply
	if err := call(t, lc, "memory.secrets.scan", map[string]any{"engine": "claude"}, &r, nil); err != nil || r.Engine != EngineClaude || r.ModelError != "" {
		t.Fatalf("%+v %v", r, err)
	}
	if !strings.Contains(prompt, `<note project="" name="wifi">`) || !strings.Contains(prompt, "Do not use any tools") {
		t.Fatalf("prompt: %s", prompt)
	}
	got := map[string]secretFinding{}
	for _, x := range r.Findings {
		got[x.Note] = x
	}
	if w := got["wifi"]; w.Var != "ALS_WIFI_PASSWORD" || w.Source != EngineClaude || w.Reason != "chave da rede" || len(r.Findings) != 4 {
		t.Fatalf("wifi: %+v (%d achados)", w, len(r.Findings))
	}
	if g := got["github"]; g.Var != "GITHUB_TOKEN_RAFAEL" || g.Source != "rules+claude" {
		t.Fatalf("github: %+v", g)
	}
	if c := got["copia"]; c.Var != "GITHUB_TOKEN_RAFAEL" {
		t.Fatalf("o mesmo segredo noutra nota: %+v", c)
	}

	// Claude a falhar: lê o Codex.
	rec := filepath.Join(t.TempDir(), "codex.json")
	t.Setenv(envFakeCodex, rec)
	t.Setenv(envFakeCodexReply, reply)
	f.h.cfg.Codex = &CodexCLI{Bin: os.Args[0]}
	f.h.cfg.Backend = backendFunc(func(Turn) TurnResult { return TurnResult{Text: "limite atingido", IsError: true} })
	if err := call(t, lc, "memory.secrets.scan", map[string]any{"engine": "claude"}, &r, nil); err != nil || r.Engine != EngineCodex || r.ModelError != "" || len(r.Findings) != 4 {
		t.Fatalf("recurso ao Codex: %+v %v", r, err)
	}
	// Só regras: sem modelo.
	f.h.cfg.Backend = backendFunc(func(Turn) TurnResult { t.Fatal("chamou o modelo"); return TurnResult{} })
	r = secretScanReply{}
	if err := call(t, lc, "memory.secrets.scan", map[string]any{}, &r, nil); err != nil || r.Engine != "" || len(r.Findings) != 3 {
		t.Fatalf("só regras: %+v %v", r, err)
	}
}

// Apagar um projeto manda as notas dele para o lixo; as que ficaram de
// projetos apagados antes vão para o lixo quando o hub arranca.
func TestProjectDeleteNotes(t *testing.T) {
	f := newMemFixture(t)
	o := memory.Origin{Author: "user"}
	f.mem.Create(memInstA, memory.ProjectScope(f.outro.ID), memory.Note{Name: "a", Description: "a", Type: "project", Body: "a"}, o)
	f.mem.Create(memInstA, memory.ProjectScope(f.quote.ID), memory.Note{Name: "b", Description: "b", Type: "project", Body: "b"}, o)
	lc := dialHub(t, f.h, memInstA)
	if err := call(t, lc, "project.delete", map[string]string{"project": f.outro.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if ns, _ := f.mem.List(memInstA, memory.ProjectScope(f.outro.ID)); len(ns) != 0 {
		t.Fatalf("notas do projeto apagado: %+v", ns)
	}
	trash, _ := f.mem.Journal(memInstA, memory.Filter{Name: "a"})
	if len(trash) != 2 || trash[0].Action != memory.ActDelete || !strings.Contains(trash[0].Origin.Why, "Outro") {
		t.Fatalf("lixo: %+v", trash)
	}
	// Um projeto apagado sem passar pelo hub novo: as notas ficam órfãs até
	// ao próximo arranque.
	f.st.DeleteProject(f.quote.ID, memInstA)
	New(Config{PSK: testPSK, Store: f.st, Backend: &fakeBackend{}, Memory: f.mem})
	if ns, _ := f.mem.List(memInstA, memory.ProjectScope(f.quote.ID)); len(ns) != 0 {
		t.Fatalf("órfãs: %+v", ns)
	}
}
