package hub

import (
	"strings"
	"testing"
)

func TestChatOptions(t *testing.T) {
	be := &fakeBackend{}
	lc, _ := startHub(t, be)
	var p Project
	if err := call(t, lc, "project.create", map[string]string{"name": "Opções"}, &p, nil); err != nil {
		t.Fatal(err)
	}

	// Por omissão corre sem pedir autorizações.
	var res TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "ola"}, &res, nil); err != nil {
		t.Fatal(err)
	}
	if got := be.turns[0]; got.PermissionMode != "bypassPermissions" || got.Model != "" || got.Fork {
		t.Fatalf("omissões: %+v", got)
	}

	req := ChatRequest{
		Project: p.ID, Session: res.SessionID, Fork: true, Prompt: "continua",
		Model: "sonnet", Effort: "high", Mode: "plan",
		Attachments: []Attachment{{Name: `C:\tmp\nota.txt`, MediaType: "text/plain", Data: []byte("conteúdo")}},
	}
	if err := call(t, lc, "chat.send", req, &res, nil); err != nil {
		t.Fatal(err)
	}
	got := be.turns[1]
	if got.Model != "sonnet" || got.Effort != "high" || got.PermissionMode != "plan" || !got.Fork || !got.Resume || len(got.Attachments) != 1 {
		t.Fatalf("opções: %+v", got)
	}

	bad := []ChatRequest{
		{Project: p.ID, Prompt: "x", Model: "sonnet --dangerously-skip-permissions"},
		{Project: p.ID, Prompt: "x", Model: "--tools"},
		{Project: p.ID, Prompt: "x", Effort: "enorme"},
		{Project: p.ID, Prompt: "x", Mode: "acceptEdits"},
		{Project: p.ID, Prompt: "x", Fork: true},
		{Project: p.ID, Prompt: "x", Attachments: []Attachment{{Name: "a.bin", MediaType: "application/octet-stream", Data: []byte{0, 1, 2}}}},
		{Project: p.ID, Prompt: "x", Attachments: []Attachment{{Name: "vazio.png", MediaType: "image/png"}}},
	}
	for i, r := range bad {
		if err := call(t, lc, "chat.send", r, nil, nil); err == nil {
			t.Errorf("pedido inválido %d foi aceite", i)
		}
	}
	if len(be.turns) != 2 {
		t.Fatalf("pedidos inválidos chegaram ao Claude: %d turnos", len(be.turns))
	}
}

func TestAttachmentBlocks(t *testing.T) {
	blocks, err := attachmentBlocks([]Attachment{
		{Name: "ecrã.png", MediaType: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}},
		{Name: "doc.pdf", MediaType: "application/pdf", Data: []byte("%PDF-1.4")},
		{Name: `..\..\a"<b>.go`, MediaType: "", Data: []byte("package a")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 3 || blocks[0]["type"] != "image" || blocks[1]["type"] != "document" || blocks[2]["type"] != "text" {
		t.Fatalf("blocos: %v", blocks)
	}
	if txt := blocks[2]["text"].(string); !strings.HasPrefix(txt, `<file name="a__b_.go">`) || !strings.Contains(txt, "package a") {
		t.Fatalf("texto: %q", txt)
	}
	big := make([]byte, maxAttachmentBytes+1)
	if _, err := attachmentBlocks([]Attachment{{Name: "g.png", MediaType: "image/png", Data: big}}); err == nil {
		t.Fatal("anexo acima do limite devia ser recusado")
	}
}
