package agent

import (
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"

	"app/internal/hub"
)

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
	h := hub.New(hub.Config{PSK: testPSK, Store: store, Backend: echoBackend{}})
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
}
