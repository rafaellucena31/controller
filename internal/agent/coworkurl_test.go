package agent

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/rafaellucena31/controller/internal/hub"
	"github.com/rafaellucena31/controller/internal/relay"
	"github.com/rafaellucena31/controller/internal/tunnelwire"
)

func TestShareBase(t *testing.T) {
	for in, want := range map[string]string{
		"wss://feed.exemplo.com":       "https://feed.exemplo.com",
		"wss://feed.exemplo.com:8443/": "https://feed.exemplo.com:8443",
		"ws://127.0.0.1:18080":         "http://127.0.0.1:18080",
		"https://feed.exemplo.com":     "https://feed.exemplo.com",
	} {
		if got := (Target{Relay: relay.Options{URL: in}}).shareBase(); got != want {
			t.Errorf("%s: %q, queria %q", in, got, want)
		}
	}
	// Ligação direta ao hub: não há relay desta máquina para pôr no link.
	if got := (Target{HubAddr: "10.0.0.1:5700", Relay: relay.Options{URL: "wss://feed.exemplo.com"}}).shareBase(); got != "" {
		t.Errorf("direto: %q", got)
	}
	if got := (Target{}).shareBase(); got != "" {
		t.Errorf("sem relay: %q", got)
	}
}

func TestLocalShareURLs(t *testing.T) {
	const base = "https://feed.exemplo.com"
	url := func(raw []byte, path ...string) string {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		for _, p := range path {
			switch x := v.(type) {
			case map[string]any:
				v = x[p]
			case []any:
				v = x[int(p[0]-'0')]
			}
		}
		s, _ := v.(string)
		return s
	}

	// Um link (cowork.create, cowork.attach): muda o endereço, fica o resto.
	one := localShareURLs(base, []byte(`{"id":"abc","url":"https://203-0-113-10.sslip.io/s/abc#seg-redo","level":"write","guests":[]}`))
	if got := url(one, "url"); got != "https://feed.exemplo.com/s/abc#seg-redo" {
		t.Errorf("um link: %q", got)
	}
	if url(one, "id") != "abc" || url(one, "level") != "write" {
		t.Errorf("campos perdidos: %s", one)
	}

	// A lista (cowork.list, cowork.watch).
	list := localShareURLs(base, []byte(`{"enabled":true,"shares":[{"id":"a","url":"https://velho:8443/s/a#1"},{"id":"b","url":"https://feed.exemplo.com/s/b#2"}]}`))
	if got := url(list, "shares", "0", "url"); got != "https://feed.exemplo.com/s/a#1" {
		t.Errorf("lista 0: %q", got)
	}
	if got := url(list, "shares", "1", "url"); got != "https://feed.exemplo.com/s/b#2" {
		t.Errorf("lista 1: %q", got)
	}

	secret := strings.Repeat("a", 41) + "-_"
	link := `{"url":"https://velho:8443/#` + secret + `"}`
	if got := url(localShareURLs(base, []byte(link)), "url"); got != base+"/#"+secret {
		t.Errorf("novo link: %q", got)
	}
	list = localShareURLs(base, []byte(`{"shares":[`+link+`]}`))
	if got := url(list, "shares", "0", "url"); got != base+"/#"+secret {
		t.Errorf("novo link na lista: %q", got)
	}

	// Fica como veio: sem relay, sem links, o que não é um link, o que não é JSON.
	for _, same := range []string{
		`{"enabled":false,"shares":[]}`,
		`{"url":"https://outro.sitio/#capitulo"}`,
		`{"id":"abc","url":"https://outro.sitio/pagina"}`,
		`{"id":"abc","url":"nao-e-um-endereco"}`,
		`{"ok":true}`, `null`, `[1,2]`, `nao e json`,
	} {
		if got := localShareURLs(base, []byte(same)); string(got) != same {
			t.Errorf("%s mudou para %s", same, got)
		}
	}
	in := `{"id":"abc","url":"https://velho/s/abc#x"}`
	if got := localShareURLs("", []byte(in)); string(got) != in {
		t.Errorf("sem base mudou: %s", got)
	}
}

func TestLocalShareURLsRejectsInvalidRoots(t *testing.T) {
	secret := strings.Repeat("a", 43)
	for _, link := range []string{
		"https://relay/?x=1#" + secret,
		"https://relay/?#" + secret,
		"https://eu@relay/#" + secret,
		"https://relay/#%61" + secret[1:],
		"https://relay/outra#" + secret,
	} {
		in := `{"url":"` + link + `"}`
		if got := localShareURLs("https://local", []byte(in)); string(got) != in {
			t.Errorf("%s mudou para %s", in, got)
		}
	}
}

// O hub e o COMPILOT chegam ao mesmo relay por nomes diferentes: o link que a
// interface recebe tem o nome que esta máquina usa, não o do hub.
func TestCoworkLinkUsesOwnRelay(t *testing.T) {
	const token = "token-de-teste-com-tamanho-suficiente"
	ts := httptest.NewUnstartedServer(relay.NewHub(relay.HubConfig{Token: token, DialWait: 2 * time.Second}))
	ts.Config = relay.HTTPServer(ts.Config.Handler)
	ts.Start()
	defer ts.Close()
	hubSide := relay.Options{URL: "ws" + strings.TrimPrefix(ts.URL, "http"), Room: "compilot", Token: token} // ws://127.0.0.1:porta
	mine := hubSide
	mine.URL = strings.Replace(hubSide.URL, "127.0.0.1", "localhost", 1)
	wantBase := "http://" + strings.TrimPrefix(mine.URL, "ws://")

	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Config{PSK: testPSK, Store: st, Backend: echoBackend{}, ShareURL: ts.URL,
		ShareListen: func(id, secret string) (net.Listener, error) {
			o := hubSide
			o.Room = relay.ShareRoom(id)
			o.GuestKey = tunnelwire.GuestKey(secret)
			return relay.Listen(o, nil)
		}})
	ln, err := relay.Listen(hubSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go h.Serve(ln)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &Server{Unrestricted: true, Target: Target{Relay: mine, PSK: testPSK, Scopes: &Scopes{}}}
	addr, uiToken, err := s.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ws, _, err := websocket.Dial(ctx, "ws://"+addr+"/ui?token="+uiToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	u := &ui{t: t, ws: ws}
	u.read() // estado inicial

	if _, f := u.do("link.connect", nil); f.Error != "" {
		t.Fatalf("link.connect: %+v", f)
	}
	_, f := u.do("project.create", map[string]string{"name": "Teste"})
	if f.Error != "" {
		t.Fatal(f.Error)
	}
	var p hub.Project
	json.Unmarshal(f.Result, &p)
	_, f = u.do("chat.send", hub.ChatRequest{Project: p.ID, Prompt: "ola"})
	if f.Error != "" {
		t.Fatal(f.Error)
	}
	var res hub.TurnResult
	json.Unmarshal(f.Result, &res)

	_, f = u.do("cowork.create", map[string]string{"session": res.SessionID, "password": "password-do-link-1", "level": hub.ShareFull})
	if f.Error != "" {
		t.Fatalf("cowork.create: %s", f.Error)
	}
	var one hub.ShareInfo
	json.Unmarshal(f.Result, &one)
	if !strings.HasPrefix(one.URL, wantBase+"/#") || one.ID == "" {
		t.Fatalf("link criado: %q, queria o endereço %s", one.URL, wantBase)
	}

	_, f = u.do("cowork.list", nil)
	var list struct {
		Shares []hub.ShareInfo `json:"shares"`
	}
	json.Unmarshal(f.Result, &list)
	if len(list.Shares) != 1 || list.Shares[0].URL != one.URL {
		t.Fatalf("lista: %s", f.Result)
	}
}
