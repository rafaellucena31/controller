package hub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// publishBackend imita um turno em que o Claude escreve uma página e a publica
// com a ferramenta Artifact.
type publishBackend struct{ version string }

func (b *publishBackend) Run(_ context.Context, t Turn, emit func([]byte)) (TurnResult, error) {
	os.MkdirAll(filepath.Join(t.Dir, "css"), 0o700)
	os.WriteFile(filepath.Join(t.Dir, "pagina.html"), []byte("<title>Relatório</title><p>versão "+b.version+"</p>"), 0o600)
	os.WriteFile(filepath.Join(t.Dir, "css", "site.css"), []byte("p{color:red}"), 0o600)
	use, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": "tu1", "name": "Artifact", "input": map[string]any{
			"action": "publish", "file_path": "pagina.html", "files": map[string]any{"css/site.css": "css/site.css"},
		}},
	}}})
	emit(use)
	res, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": "Published pagina.html at https://claude.ai/artifact/AbCdEf123456 (Version 1)"},
	}}})
	emit(res)
	return TurnResult{SessionID: t.SessionID, Text: "publicado"}, nil
}

func TestArtifactCapturedOnPublish(t *testing.T) {
	be := &publishBackend{version: "1"}
	lc, _ := startHub(t, be)
	var p Project
	if err := call(t, lc, "project.create", map[string]string{"name": "Artefactos"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	var before struct {
		Cached bool `json:"cached"`
	}
	if err := call(t, lc, "artifact.files", map[string]string{"url": "https://claude.ai/artifact/AbCdEf123456"}, &before, nil); err != nil || before.Cached {
		t.Fatalf("antes de publicar: %v %+v", err, before)
	}
	var res TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "publica"}, &res, nil); err != nil {
		t.Fatal(err)
	}

	var got struct {
		ID       string       `json:"id"`
		Cached   bool         `json:"cached"`
		Artifact ArtifactMeta `json:"artifact"`
	}
	if err := call(t, lc, "artifact.files", map[string]string{"url": "veja em https://claude.ai/artifact/AbCdEf123456 ."}, &got, nil); err != nil {
		t.Fatal(err)
	}
	if !got.Cached || got.Artifact.Title != "Relatório" || len(got.Artifact.Files) != 2 || got.Artifact.Files[0].Path != "css/site.css" || got.Artifact.Files[1].Path != "index.html" {
		t.Fatalf("cópia: %+v", got)
	}
	var f struct {
		MediaType string `json:"media_type"`
		Data      []byte `json:"data"`
	}
	if err := call(t, lc, "artifact.file", map[string]string{"id": got.ID, "path": "index.html"}, &f, nil); err != nil {
		t.Fatal(err)
	}
	if string(f.Data) != "<title>Relatório</title><p>versão 1</p>" || f.MediaType != "text/html; charset=utf-8" {
		t.Fatalf("index.html: %q %q", f.Data, f.MediaType)
	}
	for _, bad := range []string{"../meta.json", "../../index.json", `C:\Windows\win.ini`, "/etc/passwd"} {
		if err := call(t, lc, "artifact.file", map[string]string{"id": got.ID, "path": bad}, &f, nil); err == nil {
			t.Errorf("%s devia ser recusado", bad)
		}
	}

	// Uma republicação atualiza a cópia.
	be.version = "2"
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Session: res.SessionID, Prompt: "corrige"}, &res, nil); err != nil {
		t.Fatal(err)
	}
	if err := call(t, lc, "artifact.file", map[string]string{"id": got.ID, "path": "index.html"}, &f, nil); err != nil || string(f.Data) != "<title>Relatório</title><p>versão 2</p>" {
		t.Fatalf("depois de republicar: %v %q", err, f.Data)
	}

	var list struct {
		Artifacts []ArtifactMeta `json:"artifacts"`
		Fetch     bool           `json:"fetch"`
	}
	if err := call(t, lc, "artifact.list", nil, &list, nil); err != nil || len(list.Artifacts) != 1 || list.Fetch {
		t.Fatalf("lista: %v %+v", err, list)
	}
	if err := call(t, lc, "artifact.fetch", map[string]string{"url": "https://claude.ai/artifact/AbCdEf123456"}, &got, nil); err == nil {
		t.Fatal("sem backend de busca, artifact.fetch devia falhar")
	}
}

func TestArtifactIDAndSafeRel(t *testing.T) {
	for in, want := range map[string]string{
		"https://claude.ai/artifact/9oN45yBJoVkcEKiUVt7KYC":                    "9oN45yBJoVkcEKiUVt7KYC",
		"https://claude.ai/code/artifact/0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0": "0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0",
		"9oN45yBJoVkcEKiUVt7KYC":                                               "9oN45yBJoVkcEKiUVt7KYC",
	} {
		if id, _, ok := ArtifactID(in); !ok || id != want {
			t.Errorf("%s -> %q %v", in, id, ok)
		}
	}
	for _, bad := range []string{"https://exemplo.com/artifact/x", "abc", "../../x"} {
		if _, _, ok := ArtifactID(bad); ok {
			t.Errorf("%s devia ser recusado", bad)
		}
	}
	for _, bad := range []string{"", ".", "..", "../x", "a/../../x", "/x", `C:\x`} {
		if _, err := safeRel(bad); err == nil {
			t.Errorf("safeRel(%q) devia falhar", bad)
		}
	}
	if r, err := safeRel(`css\site.css`); err != nil || r != "css/site.css" {
		t.Errorf("safeRel: %q %v", r, err)
	}
}
