package relay

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/html"

	"app/internal/link"
	"app/internal/secure"
	"app/internal/tunnelwire"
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

func TestCoworkPageHTTP(t *testing.T) {
	h := NewHub(HubConfig{Token: testToken})
	request := func(method, url, encoding string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, url, nil)
		r.Header.Set("Accept-Encoding", encoding)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	// Muda só o texto, mantendo os mesmos hashes de script e estilo.
	const root = "https://relay.example:8443/"
	var etag string
	for _, content := range []string{"abc", "xyz"} {
		var gz bytes.Buffer
		z := gzip.NewWriter(&gz)
		if _, err := io.WriteString(z, "<style>a{}</style>"+content+"<script>f()</script>"); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		h.page = makeWebPage(gz.Bytes())
		w := request("GET", root, "gzip")
		next := w.Header().Get("ETag")
		if w.Code != 200 || next == "" || next == etag {
			t.Fatalf("GET /: %d, ETag %q, anterior %q", w.Code, next, etag)
		}
		etag = next
	}
	if w := request("GET", root, "identity"); w.Code != http.StatusNotAcceptable {
		t.Errorf("identity = %d", w.Code)
	}
	post := request("POST", root, "gzip")
	unknown := request("POST", root+"desconhecido", "gzip")
	if post.Code != unknown.Code || !reflect.DeepEqual(post.Header(), unknown.Header()) || !bytes.Equal(post.Body.Bytes(), unknown.Body.Bytes()) {
		t.Errorf("POST / difere de uma rota desconhecida: %v, %v", post, unknown)
	}
	for scheme, want := range map[string]string{
		"http":  "wss://relay.example:8443 ws://relay.example:8443",
		"https": "wss://relay.example:8443",
	} {
		w := request("GET", scheme+"://relay.example:8443/", "gzip")
		csp := w.Header().Get("Content-Security-Policy")
		if w.Code != 200 || !strings.Contains(csp, "connect-src "+want+";") {
			t.Errorf("%s: %d, CSP = %q", scheme, w.Code, csp)
		}
	}
}

func TestCoworkPage(t *testing.T) {
	h := NewHub(HubConfig{Token: testToken})
	request := func(method, path, etag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://relay.example:8443"+path, nil)
		r.Header.Set("Accept-Encoding", "gzip")
		r.Header.Set("If-None-Match", etag)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, p := range []string{"/s/", "/s/curto", "/s/index.html", "/s/index.html.gz", "/s/LEIA-ME.txt", "/s/../hub.go", "/s/app.js/" + testShare, "/s/app.js", "/s/app.css", "/s/app.wasm"} {
		if w := request("GET", p, ""); w.Code != http.StatusNotFound {
			t.Errorf("%s = %d", p, w.Code)
		}
	}
	if _, err := webFiles.ReadFile("web/index.html.gz"); err != nil {
		for _, p := range []string{"/", "/s/" + testShare} {
			if w := request("GET", p, ""); w.Code != 404 {
				t.Errorf("%s sem página = %d", p, w.Code)
			}
		}
		return
	}
	w := request("GET", "/", "")
	hd := w.Header()
	if w.Code != 200 || !HasCoworkPage() {
		t.Fatalf("GET / = %d", w.Code)
	}
	etag := hd.Get("ETag")
	if len(etag) < 3 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		t.Fatalf("ETag inválido: %q", etag)
	}
	for k, v := range map[string]string{
		"Content-Encoding": "gzip", "Content-Type": "text/html; charset=utf-8",
		"Content-Length": strconv.Itoa(w.Body.Len()), "Cache-Control": "private, no-cache",
		"Vary": "Accept-Encoding", "Referrer-Policy": "no-referrer",
		"X-Content-Type-Options": "nosniff", "X-Robots-Tag": "noindex, nofollow",
	} {
		if hd.Get(k) != v {
			t.Errorf("%s = %q, esperava %q", k, hd.Get(k), v)
		}
	}
	if old := request("GET", "/s/"+testShare, ""); old.Code != 200 || !bytes.Equal(old.Body.Bytes(), w.Body.Bytes()) {
		t.Error("a rota antiga deixou de servir a página")
	}
	head := request("HEAD", "/", "")
	if head.Code != 200 || head.Body.Len() != 0 {
		t.Errorf("HEAD = %d, %d bytes", head.Code, head.Body.Len())
	}
	for k := range hd {
		if head.Header().Get(k) != hd.Get(k) {
			t.Errorf("HEAD diverge no cabeçalho %s", k)
		}
	}
	for _, method := range []string{"GET", "HEAD"} {
		again := request(method, "/", etag)
		if again.Code != 304 || again.Body.Len() != 0 || again.Header().Get("ETag") != etag {
			t.Errorf("%s com ETag = %d, %d bytes", method, again.Code, again.Body.Len())
		}
	}
	if stale := request("GET", "/", `"velho"`); stale.Code != 200 || stale.Body.Len() == 0 {
		t.Error("não atualizou página antiga")
	}
	body, js, css, wasm := pageBlocks(t, w.Body)
	if strings.Contains(strings.ToLower(body), "compilot") {
		t.Error("nome da aplicação no HTML ou JS")
	}
	lowerJS := strings.ToLower(js)
	for _, escaped := range []string{`\x63ompilot`, `\u0063ompilot`, `\x43ompilot`, `\u0043ompilot`} {
		if strings.Contains(lowerJS, escaped) {
			t.Errorf("nome da aplicação disfarçado no JS: %s", escaped)
		}
	}
	if strings.Contains(body, "/s/app.") || strings.Contains(body, "/v1/guest/") || !strings.Contains(js, "WebAssembly.instantiate") {
		t.Error("a página ainda depende dos caminhos antigos ou não instancia o WASM")
	}
	b, err := base64.StdEncoding.DecodeString(wasm)
	if err != nil || !bytes.HasPrefix(b, []byte("\x00asm")) || bytes.Contains(b, []byte("web/index.html.gz")) {
		t.Fatalf("WASM inválido ou com a página anterior embutida: %v", err)
	}
	lowerWASM := bytes.ToLower(b)
	for _, marker := range []string{"compilot", "rafael" + "lucena31", "vcs.revision", `c:\`, "/users/", "/home/"} {
		if bytes.Contains(lowerWASM, []byte(marker)) {
			t.Errorf("WASM contém %q", marker)
		}
	}
	hash := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	csp := hd.Get("Content-Security-Policy")
	want := "default-src 'none'; script-src " + hash(js) + " 'wasm-unsafe-eval'; style-src " + hash(css) + "; " +
		"connect-src wss://relay.example:8443; img-src data: blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	if csp != want {
		t.Errorf("CSP = %s, esperava %s", csp, want)
	}
}

// Ler o texto como o browser, independentemente do cálculo dos hashes no relay.
func pageBlocks(t *testing.T, r io.Reader) (body, js, css, wasm string) {
	t.Helper()
	zr, err := gzip.NewReader(r)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	data, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "script", "style":
			if n.FirstChild == nil || n.FirstChild.Type != html.TextNode {
				t.Fatalf("%s sem conteúdo embutido", n.Data)
			}
			attrs := map[string]string{}
			for _, a := range n.Attr {
				attrs[a.Key] = a.Val
			}
			switch {
			case n.Data == "style" && css == "":
				css = n.FirstChild.Data
			case n.Data == "script" && len(attrs) == 0 && js == "":
				js = n.FirstChild.Data
			case n.Data == "script" && attrs["type"] == "application/octet-stream" && attrs["id"] == "wasm" && wasm == "":
				wasm = n.FirstChild.Data
			default:
				t.Fatal("bloco inesperado na página")
			}
		case "link":
			for _, a := range n.Attr {
				if a.Key == "href" && !strings.HasPrefix(a.Val, "data:") {
					t.Errorf("recurso externo %q", a.Val)
				}
			}
		}
	}
	if css == "" || js == "" || wasm == "" {
		t.Fatal("página incompleta")
	}
	return string(data), js, css, wasm
}

// Junta a resposta do handshake e o controlo numa única mensagem WebSocket.
type guestReply struct {
	net.Conn
	buf bytes.Buffer
}

func (r *guestReply) Write(b []byte) (int, error) { return r.buf.Write(b) }

// O WebSocket do Node permite executar o próprio cliente js/wasm sem browser.
// Um relay local, uma escuta e o canal do hub, incluindo o fim autenticado.
func TestCoworkWASM(t *testing.T) {
	if !HasCoworkPage() {
		t.Skip("sem página compilada")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("sem Node")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if exec.CommandContext(ctx, node, "-e", "process.exit(typeof WebSocket === 'function' ? 0 : 1)").Run() != nil {
		t.Skip("Node sem WebSocket")
	}
	tr := startTunnel(t, HubConfig{})
	_, _, _, wasm := pageBlocks(t, bytes.NewReader(tr.hub.page.gz))
	secret := strings.Repeat("a", 43)
	key := secure.DeriveShareKey("teste", secret)
	o := Options{URL: tr.ts.URL, Room: ShareRoom(testShare), Token: testToken, GuestKey: tunnelwire.GuestKey(secret)}
	// Com uma chave aceite mas sem escuta, o relay manda 404. Exatamente
	// no limite o cliente lê esse código. Com mais um byte tem de cortar
	// antes de o ler, mesmo sendo válido o início da trama.
	control := func(size int) string {
		ts, _ := fakeTunnelServer(t, func(ws *websocket.Conn, raw net.Conn) {
			reply := &guestReply{Conn: raw}
			sc, err := secure.Server(reply, o.GuestKey)
			if err == nil {
				err = sc.WriteMessage(tunnelwire.RoomControl(http.StatusNotFound))
			}
			if err != nil {
				t.Errorf("resposta do túnel: %v", err)
				return
			}
			frame := make([]byte, size)
			copy(frame, reply.buf.Bytes())
			if err := ws.Write(ctx, websocket.MessageBinary, frame); err != nil {
				t.Errorf("envio da trama: %v", err)
				return
			}
			if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
				t.Errorf("fecho após %d bytes: %v", size, err)
			}
		})
		return ts.URL
	}
	limit, over := control(maxFrame), control(maxFrame+1)
	l := listen(t, o)
	done := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			done <- err
			return
		}
		defer c.Close()
		dl, _ := ctx.Deadline()
		c.SetDeadline(dl)
		sc, err := secure.Server(c, key)
		if err != nil {
			done <- err
			return
		}
		lc := link.New(sc)
		lc.Handle("guest.hello", func(_ context.Context, b []byte, _ func([]byte) error) ([]byte, error) { return b, nil })
		if err := lc.Serve(); err != nil {
			done <- err
			return
		}
		c.Close()
		// Outra ligação perde o transporte antes de tentar escrever.
		dropped, err := l.Accept()
		if err != nil {
			done <- err
			return
		}
		defer dropped.Close()
		dropped.SetDeadline(dl)
		second, err := secure.Server(dropped, key)
		if err != nil {
			done <- err
			return
		}
		if _, err := second.ReadMessage(); err == nil {
			done <- errors.New("chegou uma escrita depois do fecho")
			return
		}
		dropped.Close()
		// Entrada com o segredo certo mas password errada.
		bad, err := l.Accept()
		if err != nil {
			done <- err
			return
		}
		defer bad.Close()
		bad.SetDeadline(dl)
		_, err = secure.Server(bad, key)
		if !errors.Is(err, secure.ErrAuth) {
			done <- errors.New("esperava uma password errada")
			return
		}
		// A tentativa seguinte encontra o relay cheio.
		tr.hub.guests.mu.Lock()
		tr.hub.guests.n += maxGuests
		tr.hub.guests.mu.Unlock()
		done <- nil
	}()
	waitGuestRoom(t, tr.hub, o.Room, 1)
	const script = `
const assert = require("node:assert/strict");
const [glue, url, secret, limit, over, closedError] = process.argv.slice(1);
// Os temporizadores pendentes do runtime Go não prolongam o teste.
const keepAlive = setInterval(() => {}, 1000);
const timer = globalThis.setTimeout;
globalThis.setTimeout = (...args) => timer(...args).unref();
let closed, socket;
globalThis.WebSocket = class extends WebSocket {
    constructor(address) {
        assert.ok([url, limit, over].some(base => address === base.replace("http:", "ws:") + "/"));
        super(address);
        socket = this;
        closed = new Promise(resolve => this.addEventListener("close", resolve));
    }
};
require(glue);
const go = new Go();
const ready = new Promise(resolve => globalThis.coworkReady = resolve);
(async () => {
    const bytes = require("node:fs").readFileSync(0);
    const {instance} = await WebAssembly.instantiate(bytes, go.importObject);
    void go.run(instance);
    const api = await ready;
    const key = await api.derive("teste", secret);
    await assert.rejects(api.connect(limit, key), {code:"sem-link"});
    await closed;
    await assert.rejects(api.connect(over, key), {code:"rede"});
    await closed;
    const bad = await api.derive("teste", "b".repeat(43));
    await assert.rejects(api.connect(url, bad), {code:"sem-link"});
    const c = await api.connect(url, key);
    assert.equal(await c.call("guest.hello", "{}"), "{}");
    c.close();
    await closed;
    await assert.rejects(c.call("guest.hello", "{}"));
    const dropped = await api.connect(url, key);
    // Antes do evento close, a chamada ainda chega ao Write do transporte.
    socket.close(1000);
    await assert.rejects(dropped.call("guest.hello", "{}"), {message:closedError});
    await closed;
    const wrong = await api.derive("errada", secret);
    await assert.rejects(api.connect(url, wrong), {code:"password"});
    await assert.rejects(api.connect(url, key), {code:"cheia"});
    await closed;
    clearInterval(keepAlive);
})().catch(err => { console.error(err); process.exit(1); });
`
	glue := filepath.Join(runtime.GOROOT(), "lib", "wasm", "wasm_exec.js")
	cmd := exec.CommandContext(ctx, node, "-e", script, glue, tr.ts.URL, secret, limit, over, net.ErrClosed.Error())
	cmd.Stdin = base64.NewDecoder(base64.StdEncoding, strings.NewReader(wasm))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cliente WASM: %v: %s", err, out)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("canal do hub: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if n := tr.upgrades.Load(); n != 8 {
		t.Fatalf("%d upgrades, queria três escutas, duas entradas e três recusas", n)
	}
}
