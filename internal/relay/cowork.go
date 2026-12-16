package relay

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Links de coworking: a página que abre uma conversa do COMPILOT no browser, e
// a porta por onde ela entra.
//
//	GET /s/<id>             a página (igual para todos os links)
//	GET /s/app.*            o que ela carrega
//	GET /v1/guest/<id>      o WebSocket do convidado, sem o token do relay
//
// O convidado só consegue chegar a uma sala de coworking, e só se o hub lá
// estiver à espera. O resto da prova (a password e o segredo do link, que vai
// depois do # e nunca chega aqui) é pedido pelo hub, dentro do canal cifrado.

const (
	shareRoomPrefix = "cw-"

	maxGuests      = 64 // convidados ao mesmo tempo; não gastam o limite das outras ligações
	maxGuestsPerIP = 12
	guestDialWait  = 6 * time.Second

	// guestNoHost é o que se diz ao convidado quando o hub não está na sala:
	// link revogado, ou hub desligado.
	guestNoHost = "ausente"
)

var shareIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ShareRoom é a sala de um link de coworking.
func ShareRoom(id string) string { return shareRoomPrefix + id }

// A página é compilada por app/cowork.mjs para internal/relay/web, que não vai
// para o repositório (só o web/LEIA-ME.txt). Sem ela o relay funciona na mesma,
// mas os links de coworking não abrem.
//
//go:embed web
var webFiles embed.FS

var webTypes = map[string]string{
	"index.html": "text/html; charset=utf-8",
	"app.js":     "text/javascript; charset=utf-8",
	"app.css":    "text/css; charset=utf-8",
	"app.wasm":   "application/wasm",
}

// webFile é um ficheiro da página, já comprimido.
type webFile struct {
	gz   []byte
	etag string
}

var loadWeb = sync.OnceValue(func() map[string]webFile {
	out := map[string]webFile{}
	for name := range webTypes {
		b, err := fs.ReadFile(webFiles, "web/"+name+".gz")
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(b)
		out[name] = webFile{gz: b, etag: `"` + hex.EncodeToString(sum[:12]) + `"`}
	}
	return out
})

// HasCoworkPage diz se este relay foi compilado com a página dos links.
func HasCoworkPage() bool { return loadWeb() != nil }

// servePage responde a /s/. Devolve false se o caminho não for da página.
func (h *Hub) servePage(w http.ResponseWriter, r *http.Request) bool {
	name, ok := strings.CutPrefix(r.URL.Path, "/s/")
	if !ok {
		return false
	}
	if shareIDRe.MatchString(name) {
		name = "index.html"
	} else if name == "index.html" {
		return false
	}
	typ, ok := webTypes[name]
	if !ok {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "método não suportado", http.StatusMethodNotAllowed)
		return true
	}
	f, ok := loadWeb()[name]
	if !ok {
		http.Error(w, "este relay foi compilado sem a página", http.StatusNotFound)
		return true
	}
	hd := w.Header()
	hd.Set("Content-Type", typ)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("X-Robots-Tag", "noindex, nofollow")
	hd.Set("Cache-Control", "no-cache") // confirma sempre a versão pelo ETag
	hd.Set("Vary", "Accept-Encoding")
	hd.Set("ETag", f.etag)
	if name == "index.html" {
		// A página só corre o que vem daqui e só fala com este relay. Há browsers
		// que não aceitam WebSockets em 'self', por isso o endereço vai por extenso.
		hd.Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; "+
			"connect-src 'self' ws://"+cspHost(r.Host)+" wss://"+cspHost(r.Host)+"; img-src 'self' data: blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	}
	if r.Header.Get("If-None-Match") == f.etag {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		http.Error(w, "este browser não aceita gzip", http.StatusNotAcceptable)
		return true
	}
	hd.Set("Content-Encoding", "gzip")
	if r.Method == http.MethodGet {
		w.Write(f.gz)
	}
	return true
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9.\-\[\]:]+$`)

// cspHost não deixa o cabeçalho Host mexer na política de segurança da página.
func cspHost(host string) string {
	if hostRe.MatchString(host) {
		return host
	}
	return "invalid.invalid"
}

// guestDoor conta os convidados ligados, no total e por endereço.
type guestDoor struct {
	mu   sync.Mutex
	n    int
	byIP map[string]int
}

func (d *guestDoor) enter(ip string) (leave func(), ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.n >= maxGuests || d.byIP[ip] >= maxGuestsPerIP {
		return nil, false
	}
	if d.byIP == nil {
		d.byIP = map[string]int{}
	}
	d.n++
	d.byIP[ip]++
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.n--
		if d.byIP[ip]--; d.byIP[ip] <= 0 {
			delete(d.byIP, ip)
		}
	}, true
}

// serveGuest liga um convidado à sala do link dele.
func (h *Hub) serveGuest(w http.ResponseWriter, r *http.Request, ip string) bool {
	id, ok := strings.CutPrefix(r.URL.Path, "/v1/guest/")
	if !ok {
		return false
	}
	if !shareIDRe.MatchString(id) {
		http.NotFound(w, r)
		return true
	}
	leave, ok := h.guests.enter(ip)
	if !ok {
		http.Error(w, "demasiadas ligações", http.StatusTooManyRequests)
		return true
	}
	defer leave()
	// websocket.Accept recusa páginas de outros sites (verifica a origem).
	h.attend(w, r, ShareRoom(id), shareRoomPrefix+id[:8]+"…", roleDial, ip, min(guestDialWait, h.cfg.DialWait))
	return true
}
