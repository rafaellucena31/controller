package hub

import (
	"slices"
	"testing"

	"github.com/rafaellucena31/controller/internal/memory"
)

func TestEnvMentions(t *testing.T) {
	text := "Ler com $env:ADO_PAT_NEW ou %GITHUB_TOKEN%.\n" +
		"[Environment]::GetEnvironmentVariable('HETZNER_PASS','User')\n" +
		"A password está na variável `VPS_RELAY_SSH_PASSWORD`.\n" +
		"O ficheiro `NOT_A_VAR` fica em C:\\x (linha sem a palavra-chave).\n"
	got := envMentions(text)
	want := []string{"ADO_PAT_NEW", "GITHUB_TOKEN", "HETZNER_PASS", "VPS_RELAY_SSH_PASSWORD"}
	if !slices.Equal(got, want) {
		t.Fatalf("menções %v, queria %v", got, want)
	}
	if !refersTo("usar ADO_PAT_NEW aqui", "ADO_PAT_NEW", nil) || refersTo("o MY_ADO_PAT_NEW2", "ADO_PAT_NEW", nil) {
		t.Fatal("palavra inteira")
	}
	// Em caixa diferente só conta se estiver escrita como variável.
	if refersTo("o path do projeto", "PATH", nil) || !refersTo("$env:path", "PATH", map[string]bool{"PATH": true}) {
		t.Fatal("caixa")
	}
}

// memory.envrefs: só nomes entram; diz que notas os referem e que nomes a
// memória refere sem existirem nesta máquina. Não vê outras instâncias.
func TestMemoryEnvRefs(t *testing.T) {
	f := newMemFixture(t)
	lc := dialHub(t, f.h, memInstA)
	ws := dialHub(t, f.h, memInstB)
	write := func(project string, n memory.Note) {
		t.Helper()
		if err := call(t, lc, "memory.write", map[string]any{"project": project, "note": n}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	write("", memory.Note{Name: "ado", Description: "PAT do Azure DevOps", Type: "reference", Body: "Na variável de ambiente `ADO_PAT_NEW` do utilizador. Também $env:JIRA_TOKEN."})
	write(f.gel.ID, memory.Note{Name: "build", Description: "build", Type: "project", Body: "msbuild usa ADO_PAT_NEW e o PATH"})

	var r envRefsReply
	if err := call(t, lc, "memory.envrefs", map[string]any{"names": []string{"ADO_PAT_NEW", "PATH", "TEMP", "bad name"}}, &r, nil); err != nil {
		t.Fatal(err)
	}
	if len(r.Refs["ADO_PAT_NEW"]) != 2 || r.Refs["ADO_PAT_NEW"][0].Project != "" || r.Refs["ADO_PAT_NEW"][1].Project != f.gel.ID {
		t.Fatalf("refs %+v", r.Refs)
	}
	if len(r.Refs["PATH"]) != 1 || len(r.Refs["TEMP"]) != 0 {
		t.Fatalf("PATH/TEMP %+v", r.Refs)
	}
	if len(r.Missing) != 1 || len(r.Missing["JIRA_TOKEN"]) != 1 || r.Missing["JIRA_TOKEN"][0].Note != "ado" {
		t.Fatalf("missing %+v", r.Missing)
	}
	var other envRefsReply
	if err := call(t, ws, "memory.envrefs", map[string]any{"names": []string{"ADO_PAT_NEW"}}, &other, nil); err != nil || len(other.Refs) != 0 || len(other.Missing) != 0 {
		t.Fatalf("outra instância: %+v %v", other, err)
	}
}
