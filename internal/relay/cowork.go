package relay

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Links de coworking: a página que abre uma conversa do COMPILOT no browser, e
// a porta por onde ela entra.
//
// GET / serve a página e o upgrade em / abre o túnel. Durante a transição
// mantêm-se /s/<id> e a porta antiga /v1/guest/<id>.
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

type webPage struct {
	gz                  []byte
	etag, script, style string
}

// O cliente WASM também importa relay. Manter a leitura do embed fora da
// inicialização do pacote para o cliente não incluir a página anterior.
var webOnce sync.Once
var page *webPage

func loadWeb() *webPage {
	webOnce.Do(func() {
		gz, err := webFiles.ReadFile("web/index.html.gz")
		if err != nil {
			return
		}
		page = makeWebPage(gz)
	})
	return page
}

func makeWebPage(gz []byte) *webPage {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil
	}
	defer zr.Close()
	html, err := io.ReadAll(zr)
	if err != nil {
		return nil
	}
	// Hash do texto exato de cada bloco executável do molde. O script
	// com o WASM é só dados, sem permissão para executar.
	hash := func(tag string) string {
		_, rest, ok := bytes.Cut(html, []byte("<"+tag+">"))
		body, _, closed := bytes.Cut(rest, []byte("</"+tag+">"))
		if !ok || !closed || len(body) == 0 {
			return ""
		}
		sum := sha256.Sum256(body)
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	script, style := hash("script"), hash("style")
	if script == "" || style == "" {
		return nil
	}
	sum := sha256.Sum256(gz)
	return &webPage{gz: gz, etag: `"` + hex.EncodeToString(sum[:12]) + `"`, script: script, style: style}
}

// HasCoworkPage diz se este relay foi compilado com a página dos links.
func HasCoworkPage() bool { return loadWeb() != nil }

// O upgrade para o túnel já foi tratado em ServeHTTP.
func (h *Hub) servePage(w http.ResponseWriter, r *http.Request) bool {
	root := r.URL.Path == "/"
	if !root {
		id, ok := strings.CutPrefix(r.URL.Path, "/s/")
		if !ok || !shareIDRe.MatchString(id) {
			return false
		}
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if root {
			return false
		}
		http.Error(w, "método não suportado", http.StatusMethodNotAllowed)
		return true
	}
	f := h.page
	if f == nil {
		if root {
			return false
		}
		http.Error(w, "este relay foi compilado sem a página", http.StatusNotFound)
		return true
	}
	hd := w.Header()
	hd.Set("Vary", "Accept-Encoding")
	if enc := r.Header.Get("Accept-Encoding"); enc != "" && !hasToken(r.Header, "Accept-Encoding", "gzip") {
		http.Error(w, "este browser não aceita gzip", http.StatusNotAcceptable)
		return true
	}
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("X-Robots-Tag", "noindex, nofollow")
	hd.Set("Cache-Control", "private, no-cache")
	hd.Set("ETag", f.etag)
	// Alguns browsers não incluem WebSockets em 'self'.
	connect := "wss://" + cspHost(r.Host)
	if r.TLS == nil {
		// Atrás de um proxy o relay também pode receber HTTP para uma página HTTPS.
		connect += " ws://" + cspHost(r.Host)
	}
	hd.Set("Content-Security-Policy", "default-src 'none'; script-src "+f.script+" 'wasm-unsafe-eval'; style-src "+f.style+"; "+
		"connect-src "+connect+"; img-src data: blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	if r.Header.Get("If-None-Match") == f.etag {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	hd.Set("Content-Encoding", "gzip")
	hd.Set("Content-Length", strconv.Itoa(len(f.gz)))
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
