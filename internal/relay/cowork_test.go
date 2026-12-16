package relay

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const testShare = "0123456789abcdef0123456789abcdef"

// guestDial abre a porta de um convidado, sem token nem cabeçalhos.
func guestDial(t *testing.T, o Options, id string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(ctx, o.URL+"/v1/guest/"+id, nil)
	if err == nil {
		t.Cleanup(func() { ws.CloseNow() })
	}
	return ws, resp, err
}

func TestGuestDoor(t *testing.T) {
	o := startHub(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Sem ninguém à escuta, o convidado fica a sabê-lo.
	ws, _, err := guestDial(t, o, testShare)
	if err != nil {
		t.Fatal(err)
	}
	if _, b, err := ws.Read(ctx); err != nil || string(b) != guestNoHost {
		t.Fatalf("sem hub = %q, %v", b, err)
	}
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != statusNoListener {
		t.Fatalf("fecho = %v", err)
	}

	// Com o hub na sala do link, os bytes passam nos dois sentidos.
	room := o
	room.Room = ShareRoom(testShare)
	l := listen(t, room)
	go func() {
		c, err := l.Accept()
		if err == nil {
			io.Copy(c, c)
		}
	}()
	ws, _, err = guestDial(t, o, testShare)
	if err != nil {
		t.Fatal(err)
	}
	if _, b, err := ws.Read(ctx); err != nil || string(b) != readyMsg {
		t.Fatalf("ready = %q, %v", b, err)
	}
	ws.Write(ctx, websocket.MessageBinary, []byte("olá"))
	if _, b, err := ws.Read(ctx); err != nil || string(b) != "olá" {
		t.Fatalf("eco = %q, %v", b, err)
	}
}

// Sem o token só se chega às salas dos links: nunca à do COMPILOT nem à de
// administração, por mais voltas que o endereço dê.
func TestGuestOnlyReachesShares(t *testing.T) {
	o := startHub(t, nil)
	listen(t, o)
	for _, id := range []string{"sala", "", "cw-" + testShare, testShare + "0", strings.ToUpper(testShare), "../room/sala", "..%2Froom%2Fsala", testShare + "?role=listen&x=/"} {
		ws, resp, err := guestDial(t, o, id)
		if err != nil {
			if resp == nil || resp.StatusCode < 400 {
				t.Errorf("%q: %v", id, err)
			}
			continue
		}
		// O último é um id válido: entra como convidado, e nunca como quem escuta.
		_, b, _ := ws.Read(context.Background())
		if string(b) != guestNoHost {
			t.Errorf("%q entrou e recebeu %q", id, b)
		}
	}
	// A página de outro site não abre a porta.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, resp, err := websocket.Dial(ctx, o.URL+"/v1/guest/"+testShare, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://outro.exemplo"}}}); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("outra origem = %v, %v", resp, err)
	}
}

func TestGuestLimitPerIP(t *testing.T) {
	o := startHub(t, func(c *HubConfig) { c.DialWait = 3 * time.Second; c.MaxWaiting = 100 })
	for i := 0; i < maxGuestsPerIP; i++ {
		if _, _, err := guestDial(t, o, testShare); err != nil {
			t.Fatalf("convidado %d: %v", i, err)
		}
	}
	if _, resp, err := guestDial(t, o, testShare); err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("acima do limite = %v, %v", resp, err)
	}
	// Os convidados não gastam o lugar do COMPILOT.
	l := listen(t, o)
	go l.Accept()
	dialT(t, o)
}

func TestCoworkPage(t *testing.T) {
	o := startHub(t, nil)
	base := "http" + strings.TrimPrefix(o.URL, "ws")
	get := func(path string, h http.Header) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		req.Header = h
		resp, err := (&http.Transport{DisableCompression: true}).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	gz := http.Header{"Accept-Encoding": {"gzip"}}
	for _, p := range []string{"/s/", "/s/curto", "/s/index.html", "/s/index.html.gz", "/s/LEIA-ME.txt", "/s/../hub.go", "/s/app.js/" + testShare, "/"} {
		if r := get(p, gz); r.StatusCode != http.StatusNotFound {
			t.Errorf("%s = %d", p, r.StatusCode)
		}
	}
	if !HasCoworkPage() {
		if r := get("/s/"+testShare, gz); r.StatusCode != http.StatusNotFound {
			t.Errorf("sem página = %d", r.StatusCode)
		}
		t.Skip("a página não foi compilada (npm run cowork)")
	}
	r := get("/s/"+testShare, gz)
	zr, err := gzip.NewReader(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	html, _ := io.ReadAll(zr)
	if r.StatusCode != http.StatusOK || !strings.Contains(string(html), `src="/s/app.js"`) || strings.Contains(strings.ToLower(string(html)), "compilot") {
		t.Errorf("página = %d %s", r.StatusCode, html)
	}
	csp := r.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self' 'wasm-unsafe-eval';", "frame-ancestors 'none'", "wss://" + strings.TrimPrefix(base, "http://")} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP sem %q: %s", want, csp)
		}
	}
	if r.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Error("o endereço do link podia ir no Referer")
	}
	for _, p := range []string{"app.js", "app.css", "app.wasm"} {
		r := get("/s/"+p, gz)
		if r.StatusCode != http.StatusOK || r.Header.Get("Content-Type") != webTypes[p] {
			t.Errorf("%s = %d %s", p, r.StatusCode, r.Header.Get("Content-Type"))
		}
		again := http.Header{"Accept-Encoding": {"gzip"}, "If-None-Match": {r.Header.Get("ETag")}}
		if r := get("/s/"+p, again); r.StatusCode != http.StatusNotModified {
			t.Errorf("%s outra vez = %d", p, r.StatusCode)
		}
	}
}
