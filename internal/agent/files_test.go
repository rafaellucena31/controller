package agent

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"

	"app/internal/hub"
)

type fileBackend struct{}

func (fileBackend) Run(_ context.Context, turn hub.Turn, emit func([]byte)) (hub.TurnResult, error) {
	emit([]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Write","input":{"file_path":"nota.txt"}}]}}`))
	emit([]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"File created successfully at: nota.txt"}]}}`))
	return hub.TurnResult{SessionID: turn.SessionID}, nil
}

// O Electron obtém a lista pelo agent que já está ligado ao hub. A
// instância vem dessa ligação, nunca de um parâmetro da página.
func TestSessionFilesHTTP(t *testing.T) {
	store, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, inst := range []string{"instancia-a", "instancia-b"} {
		p, err := store.CreateProject("projeto", "", inst)
		if err != nil {
			t.Fatal(err)
		}
		ids[inst] = hub.NewSessionID()
		if err := store.TouchSession(ids[inst], p.ID, "conversa"); err != nil {
			t.Fatal(err)
		}
	}
	h := hub.New(hub.Config{PSK: testPSK, Store: store, Backend: fileBackend{}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go h.Serve(ln)
	s := &Server{Target: Target{HubAddr: ln.Addr().String(), PSK: testPSK, Instance: "instancia-a"}}
	addr, token, err := s.Listen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	client := http.Client{Timeout: 5 * time.Second}
	for _, tc := range []struct {
		token, inst string
		status      int
	}{
		{"errado", "instancia-a", http.StatusUnauthorized},
		{token, "instancia-b", http.StatusBadGateway},
		{token, "instancia-a", http.StatusOK},
	} {
		res, err := client.Get("http://" + addr + "/ui/files?token=" + tc.token + "&session=" + ids[tc.inst] + "&details=1")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != tc.status {
			t.Fatalf("%s: %v", tc.inst, res.Status)
		}
		if res.StatusCode == http.StatusOK {
			var list []any
			if err := json.NewDecoder(res.Body).Decode(&list); err != nil || list == nil || len(list) != 0 {
				t.Fatal(err, list)
			}
		}
	}
	id := ids["instancia-a"]
	session, _ := store.Session(id)
	req, _ := json.Marshal(hub.ChatRequest{Project: session.Project, Session: id, Prompt: "criar nota"})
	s.mu.Lock()
	lc := s.lc
	s.mu.Unlock()
	if _, err := lc.Call(t.Context(), "chat.send", req, nil); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "&details=0", "&details=1"} {
		res, err := client.Get("http://" + addr + "/ui/files?token=" + token + "&session=" + id + query)
		if err != nil {
			t.Fatal(err)
		}
		var files []struct{ Info *struct{ Kind string } }
		err = json.NewDecoder(res.Body).Decode(&files)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK || len(files) != 1 {
			t.Fatalf("%q: %s, %v, %d ficheiros", query, res.Status, err, len(files))
		}
		if (files[0].Info != nil) != (query == "&details=1") {
			t.Errorf("%q: info = %+v", query, files[0].Info)
		}
	}
}
