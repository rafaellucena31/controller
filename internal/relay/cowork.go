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
)

// O link https://<relay>/#<segredo> abre a página num único GET /.
// O upgrade em / abre o túnel. A chave derivada do segredo identifica a
// sala de coworking. O hub verifica a password e o segredo do link no
// canal cifrado de ponta a ponta. O fragmento nunca chega ao relay.

const (
	shareRoomPrefix = "cw-"

	// Depois do handshake, os convidados deixam de ocupar uma vaga geral.
	maxGuests      = 64
	maxGuestsPerIP = 12
)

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
	f := h.page
	if f == nil || r.URL.Path != "/" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	hd := w.Header()
	hd.Set("Vary", "Accept-Encoding")
	if !acceptsGzip(r.Header.Values("Accept-Encoding")) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotAcceptable)
		} else {
			http.Error(w, "este browser não aceita gzip", http.StatusNotAcceptable)
		}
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
	if matchesPage(r.Header.Values("If-None-Match"), f.etag) {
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

var qvalue = regexp.MustCompile(`^(0(\.[0-9]{0,3})?|1(\.0{0,3})?)$`)

// A página só existe em gzip. Uma preferência explícita prevalece
// sobre * mesmo quando o seu peso é zero.
func acceptsGzip(values []string) bool {
	wildcard := len(values) == 0
	for _, line := range values {
		for part := range strings.SplitSeq(line, ",") {
			enc, param, has := strings.Cut(part, ";")
			positive := true
			if has {
				k, v, _ := strings.Cut(param, "=")
				v = strings.TrimSpace(v)
				positive = strings.EqualFold(strings.TrimSpace(k), "q") && qvalue.MatchString(v) && strings.Trim(v, "0.") != ""
			}
			switch strings.ToLower(strings.TrimSpace(enc)) {
			case "gzip":
				return positive
			case "*":
				wildcard = positive
			}
		}
	}
	return wildcard
}

func matchesPage(values []string, etag string) bool {
	for _, line := range values {
		start, quoted := 0, false
		for i, ch := range line + "," {
			if ch == '"' {
				quoted = !quoted
			}
			if ch != ',' || quoted {
				continue
			}
			tag := strings.TrimSpace(line[start:i])
			start = i + 1
			if tag == "*" || strings.TrimPrefix(tag, "W/") == etag {
				return true
			}
		}
	}
	return false
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9.\-\[\]:]+$`)

// cspHost não deixa o cabeçalho Host mexer na política de segurança da página.
func cspHost(host string) string {
	if hostRe.MatchString(host) {
		return host
	}
	return "invalid.invalid"
}

// guestLimits conta os convidados ligados, no total e por endereço.
type guestLimits struct {
	mu   sync.Mutex
	n    int
	byIP map[string]int
}

func (d *guestLimits) enter(ip string) (leave func(), ok bool) {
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
