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
	"os"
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

func testWebPage(t *testing.T, content string) *webPage {
	t.Helper()
	var gz bytes.Buffer
	z := gzip.NewWriter(&gz)
	if _, err := io.WriteString(z, "<style>a{}</style>"+content+"<script>f()</script>"); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return makeWebPage(gz.Bytes())
}

// Mesmo com --legacy-rooms e a página instalada, os caminhos antigos
// não se distinguem de uma rota desconhecida.
func TestOldGuestRoutes(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		h := NewHub(HubConfig{Token: testToken, LegacyRooms: legacy})
		h.page = testWebPage(t, "página")
		for _, upgrade := range []bool{false, true} {
			request := func(path string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodGet, path, nil)
				if upgrade {
					r.Header.Set("Connection", "Upgrade")
					r.Header.Set("Upgrade", "websocket")
					r.Header.Set("Sec-WebSocket-Version", "13")
					r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			want := request("/desconhecido")
			if want.Code != http.StatusNotFound {
				t.Fatalf("rota desconhecida: %d", want.Code)
			}
			for _, path := range []string{"/s/" + testShare, "/s/app.js", "/s/app.css", "/s/app.wasm", "/v1/guest/" + testShare} {
				got := request(path)
				if got.Code != want.Code || !reflect.DeepEqual(got.Header(), want.Header()) || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
					t.Errorf("%s (legacy=%t, upgrade=%t): %v, queria %v", path, legacy, upgrade, got, want)
				}
			}
		}
	}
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
		h.page = testWebPage(t, content)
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
	for encoding, want := range map[string]int{
		"": 406, "gzip;q=1.0": 200, "gzip;q=1.": 200, "gzip;q=0.001": 200,
		"gzip;q=1e-1": 406, "gzip;q=0.1234": 406, "gzip;q=.5": 406,
		"gzip;q=0, *": 406, "*;q=0": 406, "br, *": 200, "*;q=0, Gzip; q=0.1": 200,
	} {
		w := request("HEAD", root, encoding)
		if w.Code != want || w.Body.Len() != 0 {
			t.Errorf("%q: %d, %d bytes", encoding, w.Code, w.Body.Len())
		}
	}
	if matchesPage([]string{`"a,*,b"`}, etag) {
		t.Fatal("asterisco dentro de aspas")
	}
	for _, v := range []string{"*", "W/" + etag, `"outro", W/` + etag, etag + `, "outro"`} {
		r := httptest.NewRequest("GET", root, nil)
		r.Header.Set("If-None-Match", v)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 304 || w.Body.Len() != 0 {
			t.Errorf("%s: %d", v, w.Code)
		}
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
	for _, p := range []string{"/s/", "/s/curto", "/s/index.html", "/s/index.html.gz", "/s/LEIA-ME.txt", "/s/../hub.go", "/s/app.js/" + testShare} {
		if w := request("GET", p, ""); w.Code != http.StatusNotFound {
			t.Errorf("%s = %d", p, w.Code)
		}
	}
	if _, err := webFiles.ReadFile("web/index.html.gz"); err != nil {
		if w := request("GET", "/", ""); w.Code != 404 {
			t.Errorf("/ sem página = %d", w.Code)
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
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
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
	limit, over := control(roomFrame), control(roomFrame+1)
	cut, _ := fakeTunnelServer(t, func(_ *websocket.Conn, raw net.Conn) {
		io.ReadFull(raw, make([]byte, 50)) // corte depois da primeira mensagem
	})
	l := listen(t, o)
	done := make(chan error, 1)
	go func() {
		dl, _ := ctx.Deadline()
		// Cinco fechos limpos, uma queda, dois hello sem resposta, uma escrita presa e uma saída.
		for i := range 10 {
			c, err := l.Accept()
			if err != nil {
				done <- err
				return
			}
			c.SetDeadline(dl)
			sc, err := secure.Server(c, key)
			if err != nil {
				c.Close()
				done <- err
				return
			}
			lc := link.New(sc)
			lc.Handle("guest.hello", func(ctx context.Context, b []byte, _ func([]byte) error) ([]byte, error) {
				if string(b) == "espera" {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return b, nil
			})
			lc.Handle("guest.watch", func(context.Context, []byte, func([]byte) error) ([]byte, error) {
				time.Sleep(650 * time.Millisecond) // para além do prazo da abertura
				return []byte("{}"), nil
			})
			err = lc.Serve()
			c.Close()
			if i < 5 && err != nil {
				done <- err
				return
			}
		}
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
const [glue, url, secret, limit, over, cut, closedError] = process.argv.slice(1);
// Os temporizadores pendentes do runtime Go não prolongam o teste.
const keepAlive = setInterval(() => {}, 1000);
const timer = globalThis.setTimeout;
globalThis.setTimeout = (...args) => timer(...args).unref();
let closed, socket, blocked = false;
const pause = ms => new Promise(resolve => timer(resolve, ms));
globalThis.WebSocket = class extends WebSocket {
    send(data) {
        super.send(data);
        this.writes = (this.writes || 0) + 1;
    }
    get bufferedAmount() { return blocked ? 1<<20 : super.bufferedAmount; }
    close(code, reason) {
        this.requested = [code, reason];
        super.close(code, reason);
    }
    constructor(address) {
        assert.ok([url, limit, over, cut].some(base => address === base.replace("http:", "ws:") + "/"));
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
    const derive = () => api.derive("teste", secret);
    const open = (address, k, hello="{}", ms=5000) => api.connect(address, k, hello, ms);
    await assert.rejects(open(limit, await derive()), {code:"sem-link"});
    await closed;
    await assert.rejects(open(over, await derive()), {code:"incerta"});
    await closed;
    await assert.rejects(open(cut, await derive()), {code:"incerta"});
    await closed;
    // Antes do primeiro send, um prazo é uma falha de rede.
    blocked = true;
    await assert.rejects(open(cut, await derive(), "{}", 200), {code:"rede",message:/a tempo/});
    await closed;
    // O handshake ainda não lê: 32 mensagens enchem 1 MiB.
    const queued = open(cut, await derive());
    await new Promise(resolve => socket.addEventListener("open", resolve));
    for (let i=0; i<32; i++) socket.onmessage({data:new ArrayBuffer(32768)});
    assert.equal(socket.readyState, 1);
    socket.onmessage({data:new ArrayBuffer(1)});
    assert.deepEqual(socket.requested, [1000,""]);
    await assert.rejects(queued, {code:"rede"});
    await closed;
    blocked = false;
    const bad = await api.derive("teste", "b".repeat(43));
    await assert.rejects(open(url, bad), {code:"sem-link"});
    await assert.rejects(open(url, bad), /chave desconhecida/);
    const key = await derive();
    let prev;
    for (let i=0; i<5; i++) {
        const c = await open(url, key, "{}", i===0 ? 500 : 5000);
        assert.equal(c.hello,"{}");
        if (!i) assert.equal(await c.call("guest.watch","{}"),"{}");
        if (prev) {
            assert.equal(prev.call, c.call);
            prev.close();
            await assert.rejects(prev.call("guest.hello","{}"));
        }
        blocked = true;
        let sent = false;
        const call = c.call("guest.hello", "{}").then(x => {sent=true;return x});
        await pause(40);
        assert.equal(sent,false);
        blocked = false;
        assert.equal(await call,"{}");
        c.close();
        c.close();
        await closed;
        assert.deepEqual(socket.requested,[1000,""]);
        assert.equal(socket.onmessage,null);
        await assert.rejects(c.call("guest.hello", "{}"));
        prev = c;
    }
    const dropped = await open(url, key);
    socket.close(1000);
    await assert.rejects(dropped.call("guest.hello", "{}"), {message:closedError});
    await closed;
    dropped.close();
    await assert.rejects(open(url, key, "espera", 500), {code:"rede",message:/a tempo/});
    await closed;
    const cancelled = await derive();
    const opening = open(url, cancelled, "espera");
    // O handshake exterior, o interior e o pedido de apresentação.
    while (socket.writes !== 3) await pause(5);
    api.forget(cancelled);
    assert.deepEqual(socket.requested,[1000,""]);
    await assert.rejects(opening);
    await closed;
    const stalled = await open(url, key);
    blocked = true;
    const stuck = stalled.call("guest.hello","{}");
    const behind = stalled.call("guest.watch","{}");
    await Promise.all([assert.rejects(stuck), assert.rejects(behind)]);
    assert.deepEqual(socket.requested,[1000,""]);
    await closed;
    stalled.close();
    blocked = false;
    const last = await open(url, key);
    blocked=true;
    const pending = last.call("guest.hello","{}");
    await pause(40);
    api.forget(key);
    api.forget(key);
    assert.deepEqual(socket.requested,[1000,""]);
    await assert.rejects(pending);
    await closed;
    blocked=false;
    await assert.rejects(open(url, key), /chave desconhecida/);
    const wrong = await api.derive("errada", secret);
    await assert.rejects(open(url, wrong), {code:"password", message:/indisponível ou password errada/});
    await assert.rejects(open(url, wrong), /chave desconhecida/);
    const full = await api.derive("teste",secret);
    await assert.rejects(open(url, full), {code:"cheia"});
    api.forget(full);
    await closed;
    clearInterval(keepAlive);
})().catch(err => { console.error(err); process.exit(1); });
`
	glue := filepath.Join(runtime.GOROOT(), "lib", "wasm", "wasm_exec.js")
	cmd := exec.CommandContext(ctx, node, "-e", script, glue, tr.ts.URL, secret, limit, over, cut.URL, net.ErrClosed.Error())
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
	if n := tr.upgrades.Load(); n != 24 {
		t.Fatalf("%d upgrades, queria onze escutas, dez entradas e três recusas", n)
	}
}

func TestCoworkSession(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("sem Node")
	}
	if exec.Command(node, "--experimental-strip-types", "-e", "").Run() != nil {
		t.Skip("Node sem suporte para TypeScript")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--experimental-strip-types", "cowork.test.mjs")
	cmd.Dir = "../../app"
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestRelayUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("sem Node")
	}
	check := exec.Command(node, "-e", `for (const name of ["typescript","react","react-dom"]) require.resolve(name)`)
	check.Dir = "../../app"
	if check.Run() != nil {
		t.Skip("sem dependências da app")
	}
	for _, file := range []string{"relay.test.mjs", "memconnectors.test.mjs", "projects.test.mjs"} {
		t.Run(file, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, node, file)
			cmd.Dir = check.Dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}

// Compilar a partir das fontes para testar também alterações ainda fora da página embebida.
func TestCoworkWASMSources(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil || exec.Command(node, "-e", "process.exit(typeof WebSocket === 'function' ? 0 : 1)").Run() != nil {
		t.Skip("sem Node com WebSocket")
	}
	ts, _ := fakeTunnelServer(t, func(_ *websocket.Conn, raw net.Conn) {
		sc, err := secure.Server(raw, tunnelwire.GuestKey("teste"))
		if err == nil {
			err = sc.WriteMessage(tunnelwire.RoomControl(404))
		}
		if err != nil {
			t.Errorf("resposta do túnel: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	wasmGo := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v: %v: %s", args, err, out)
		}
		return out
	}
	// Os testes nativos do relay usam opções de WebSocket ausentes em js.
	files := strings.Fields(string(wasmGo("list", "-f", `{{join .GoFiles " "}}`, ".")))
	for _, pkg := range [][]string{append(files, "roomtunnel_js_test.go"), {"../../cmd/cowork-wasm"}} {
		wasm := filepath.Join(t.TempDir(), "test.wasm")
		wasmGo(append([]string{"test", "-c", "-o", wasm}, pkg...)...)
		const script = `
require(process.argv[1]);
setInterval(() => {}, 1000);
const go = new Go();
go.argv = ["test.wasm", "-test.v", "-test.timeout=10s"];
go.env.TEST_RELAY_URL = process.argv[3];
go.exit = code => process.exit(code);
WebAssembly.instantiate(require("node:fs").readFileSync(process.argv[2]),go.importObject)
  .then(({instance}) => go.run(instance));
`
		glue := filepath.Join(runtime.GOROOT(), "lib", "wasm", "wasm_exec.js")
		cmd := exec.CommandContext(ctx, node, "-e", script, glue, wasm, ts.URL)
		if out, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("PASS")) {
			t.Fatalf("testes WASM: %v: %s", err, out)
		}
	}
}
