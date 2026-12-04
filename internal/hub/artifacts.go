package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Cópias locais dos artefactos do claude.ai, para o COMPILOT os mostrar sem a
// rede da máquina dele: os ficheiros chegam pelo relay.
//
// Um artefacto entra na cache de duas maneiras:
//   - quando o Claude de um turno o publica: o hub vê a chamada à ferramenta
//     Artifact e o resultado com o link, e copia os ficheiros publicados (não
//     gasta tokens);
//   - a pedido (artifact.fetch): um turno curto do Claude lê o artefacto para
//     a cache. Serve para os que foram feitos noutro sítio.

var artifactURLRe = regexp.MustCompile(`https://claude\.ai/(?:code/)?artifact/([A-Za-z0-9-]{8,64})`)

const maxArtifactFile = 15 << 20

// ArtifactMeta descreve uma cópia na cache.
type ArtifactMeta struct {
	ID      string         `json:"id"`
	URL     string         `json:"url"`
	Title   string         `json:"title,omitempty"`
	Updated time.Time      `json:"updated"`
	Source  string         `json:"source"` // "publish" ou "fetch"
	Files   []ArtifactFile `json:"files,omitempty"`
}

// ArtifactFile é um ficheiro de uma cópia.
type ArtifactFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type artifactCache struct {
	dir string

	mu       sync.Mutex
	fetching map[string]*sync.Mutex
}

func newArtifactCache(dir string) *artifactCache {
	return &artifactCache{dir: dir, fetching: map[string]*sync.Mutex{}}
}

// ArtifactID tira o id de um link de artefacto do claude.ai, ou aceita o id.
func ArtifactID(s string) (id, url string, ok bool) {
	s = strings.TrimSpace(s)
	if m := artifactURLRe.FindStringSubmatch(s); m != nil {
		return m[1], "https://claude.ai/artifact/" + m[1], true
	}
	if regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`).MatchString(s) {
		return s, "https://claude.ai/artifact/" + s, true
	}
	return "", "", false
}

func (c *artifactCache) base(id string) string  { return filepath.Join(c.dir, id) }
func (c *artifactCache) files(id string) string { return filepath.Join(c.dir, id, "files") }

// safeRel valida o caminho publicado de um ficheiro: relativo, sem "..".
func safeRel(p string) (string, error) {
	p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	p = strings.TrimPrefix(p, "./")
	clean := path.Clean(p)
	if p == "" || clean == "." || path.IsAbs(clean) || strings.HasPrefix(clean, "../") || clean == ".." || strings.Contains(clean, ":") {
		return "", fmt.Errorf("caminho de ficheiro inválido: %q", p)
	}
	return clean, nil
}

func (c *artifactCache) readMeta(id string) (ArtifactMeta, error) {
	b, err := os.ReadFile(filepath.Join(c.base(id), "meta.json"))
	if err != nil {
		return ArtifactMeta{}, err
	}
	var m ArtifactMeta
	err = json.Unmarshal(b, &m)
	return m, err
}

func (c *artifactCache) writeMeta(m ArtifactMeta) error {
	m.Files = nil
	b, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(filepath.Join(c.base(m.ID), "meta.json"), b, 0o600)
}

// Meta devolve a cópia com a lista de ficheiros. fs.ErrNotExist se não há.
func (c *artifactCache) Meta(id string) (ArtifactMeta, error) {
	m, err := c.readMeta(id)
	if err != nil {
		return ArtifactMeta{}, err
	}
	root := c.files(id)
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		m.Files = append(m.Files, ArtifactFile{Path: filepath.ToSlash(rel), Size: info.Size()})
		return nil
	})
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	return m, nil
}

// List devolve as cópias, da mais recente para a mais antiga.
func (c *artifactCache) List() []ArtifactMeta {
	entries, _ := os.ReadDir(c.dir)
	out := []ArtifactMeta{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if m, err := c.readMeta(e.Name()); err == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	return out
}

// File lê um ficheiro de uma cópia.
func (c *artifactCache) File(id, rel string) ([]byte, string, error) {
	rel, err := safeRel(rel)
	if err != nil {
		return nil, "", err
	}
	p := filepath.Join(c.files(id), filepath.FromSlash(rel))
	st, err := os.Stat(p)
	if err != nil {
		return nil, "", fmt.Errorf("o ficheiro %s não está na cópia", rel)
	}
	if st.Size() > maxArtifactFile {
		return nil, "", fmt.Errorf("%s é grande demais (%d MB)", rel, st.Size()>>20)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, "", err
	}
	mt := mime.TypeByExtension(path.Ext(rel))
	if mt == "" {
		mt = "application/octet-stream"
	}
	return data, mt, nil
}

// Put grava ficheiros publicados (caminho publicado -> ficheiro local) e tira
// os de remove. Os outros ficam: uma republicação só muda o que nomeia.
func (c *artifactCache) Put(id, url, title, source string, files map[string]string, remove []string) error {
	dir := c.files(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for pub, src := range files {
		rel, err := safeRel(pub)
		if err != nil {
			return err
		}
		st, err := os.Stat(src)
		if err != nil || st.IsDir() || st.Size() > maxArtifactFile {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			continue
		}
		dest := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(dest, data, 0o600); err != nil {
			return err
		}
	}
	for _, pub := range remove {
		if rel, err := safeRel(pub); err == nil {
			os.Remove(filepath.Join(dir, filepath.FromSlash(rel)))
		}
	}
	m, err := c.readMeta(id)
	if err != nil {
		m = ArtifactMeta{ID: id}
	}
	m.URL, m.Source, m.Updated = url, source, time.Now().UTC()
	if title != "" {
		m.Title = title
	}
	if m.Title == "" {
		if b, err := os.ReadFile(filepath.Join(dir, "index.html")); err == nil {
			m.Title = htmlTitle(b)
		}
	}
	return c.writeMeta(m)
}

var titleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

func htmlTitle(b []byte) string {
	if m := titleRe.FindSubmatch(b); m != nil {
		return strings.TrimSpace(string(m[1]))
	}
	return ""
}

// lock serializa o trabalho sobre um artefacto (busca ou gravação).
func (c *artifactCache) lock(id string) func() {
	c.mu.Lock()
	m, ok := c.fetching[id]
	if !ok {
		m = &sync.Mutex{}
		c.fetching[id] = m
	}
	c.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// ------------------------------------------------------------ captura

// publishCall é uma chamada à ferramenta Artifact que publica a partir de
// ficheiros locais.
type publishCall struct {
	title  string
	files  map[string]string // caminho publicado -> ficheiro local
	remove []string
}

// artifactWatcher lê os eventos de um turno e, quando uma publicação tem
// sucesso, copia os ficheiros publicados para a cache.
type artifactWatcher struct {
	cache   *artifactCache
	dir     string // pasta de trabalho do turno (base dos caminhos relativos)
	log     func(string, ...any)
	pending map[string]publishCall
}

func (w *artifactWatcher) see(line []byte) {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Content []json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &ev) != nil || (ev.Type != "assistant" && ev.Type != "user") {
		return
	}
	for _, raw := range ev.Message.Content {
		var b struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
		}
		if json.Unmarshal(raw, &b) != nil {
			continue
		}
		switch {
		case b.Type == "tool_use" && b.Name == "Artifact":
			if pc, ok := w.parsePublish(b.Input); ok {
				if w.pending == nil {
					w.pending = map[string]publishCall{}
				}
				w.pending[b.ID] = pc
			}
		case b.Type == "tool_result":
			pc, ok := w.pending[b.ToolUseID]
			if !ok {
				continue
			}
			delete(w.pending, b.ToolUseID)
			if b.IsError {
				continue
			}
			m := artifactURLRe.FindStringSubmatch(resultText(b.Content))
			if m == nil {
				continue
			}
			id, url := m[1], "https://claude.ai/artifact/"+m[1]
			unlock := w.cache.lock(id)
			err := w.cache.Put(id, url, pc.title, "publish", pc.files, pc.remove)
			unlock()
			if err != nil {
				w.log("artefacto %s: não consegui guardar a cópia: %v", id, err)
			} else {
				w.log("artefacto %s: cópia atualizada (%d ficheiro(s))", id, len(pc.files))
			}
		}
	}
}

func (w *artifactWatcher) parsePublish(input json.RawMessage) (publishCall, bool) {
	var in struct {
		Action   string                     `json:"action"`
		FilePath string                     `json:"file_path"`
		Files    map[string]json.RawMessage `json:"files"`
		Root     string                     `json:"root"`
		Title    string                     `json:"title"`
		TypeURL  string                     `json:"type_url"`
		Asset    bool                       `json:"asset"`
	}
	if json.Unmarshal(input, &in) != nil {
		return publishCall{}, false
	}
	if (in.Action != "" && in.Action != "publish") || in.Asset || in.TypeURL != "" {
		return publishCall{}, false
	}
	abs := func(base, p string) string {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(base, p)
	}
	pc := publishCall{title: in.Title, files: map[string]string{}}
	if in.FilePath != "" {
		pc.files["index.html"] = abs(w.dir, in.FilePath)
	}
	root := w.dir
	if in.Root != "" {
		root = abs(w.dir, in.Root)
	}
	for pub, v := range in.Files {
		var s string
		var obj struct {
			From string `json:"from"`
		}
		switch {
		case string(v) == "null":
			pc.remove = append(pc.remove, pub)
		case json.Unmarshal(v, &s) == nil && s != "":
			pc.files[pub] = abs(root, s)
		case json.Unmarshal(v, &obj) == nil && obj.From != "":
			pc.files[pub] = abs(root, obj.From)
		}
	}
	return pc, len(pc.files) > 0 || len(pc.remove) > 0
}

// resultText junta o texto de um tool_result (string ou lista de blocos).
func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	json.Unmarshal(raw, &blocks)
	var b strings.Builder
	for _, x := range blocks {
		b.WriteString(x.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

// ------------------------------------------------------------ busca

// fetch lê um artefacto do claude.ai para a cache com um turno curto do
// Claude (só com a ferramenta Artifact, modelo barato).
func (c *artifactCache) fetch(ctx context.Context, be Backend, id, url string) error {
	unlock := c.lock(id)
	defer unlock()
	if err := os.MkdirAll(c.base(id), 0o700); err != nil {
		return err
	}
	incoming, err := os.MkdirTemp(c.base(id), "incoming-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(incoming)
	empty := filepath.Join(c.dir, "empty-mcp.json")
	if err := os.WriteFile(empty, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		return err
	}

	prompt := "Use only the Artifact tool and do nothing else.\n" +
		"1. Call Artifact with action \"list\", scope \"files\" and url " + url + ".\n" +
		"2. Call Artifact with action \"read\", url " + url + ", paths set to every path from step 1 (always include \"index.html\"), and out_dir " + incoming + ".\n" +
		"Then reply with the single word DONE, or with the error if a step failed."
	t := Turn{
		Dir:            c.dir,
		SessionID:      NewSessionID(),
		Prompt:         prompt,
		Model:          "haiku",
		PermissionMode: "bypassPermissions",
		ExtraArgs:      []string{"--mcp-config", empty, "--strict-mcp-config"},
	}
	fctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	res, err := be.Run(fctx, t, func([]byte) {})
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(incoming, "index.html")); err != nil {
		msg := strings.TrimSpace(res.Text)
		if r := []rune(msg); len(r) > 300 {
			msg = string(r[:300]) + "…"
		}
		return fmt.Errorf("não consegui ler o artefacto: %s", msg)
	}
	files := map[string]string{}
	filepath.WalkDir(incoming, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(incoming, p)
			files[filepath.ToSlash(rel)] = p
		}
		return nil
	})
	os.RemoveAll(c.files(id)) // uma busca traz a versão inteira
	return c.Put(id, url, "", "fetch", files, nil)
}

// ------------------------------------------------------------ pedidos

func (h *Hub) artifactList(_ string, _ []byte) ([]byte, error) {
	return reply(map[string]any{"artifacts": h.arts.List(), "fetch": h.cfg.ArtifactBackend != nil})
}

func (h *Hub) artifactFiles(_ string, data []byte) ([]byte, error) {
	var req struct {
		URL string `json:"url"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	id, _, ok := ArtifactID(req.URL)
	if !ok {
		return nil, errors.New("não é um link de artefacto do claude.ai")
	}
	m, err := h.arts.Meta(id)
	if errors.Is(err, fs.ErrNotExist) {
		return reply(map[string]any{"id": id, "cached": false, "fetch": h.cfg.ArtifactBackend != nil})
	}
	if err != nil {
		return nil, err
	}
	return reply(map[string]any{"id": id, "cached": true, "artifact": m})
}

func (h *Hub) artifactFile(_ string, data []byte) ([]byte, error) {
	var req struct {
		ID   string `json:"id"`
		Path string `json:"path"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	id, _, ok := ArtifactID(req.ID)
	if !ok {
		return nil, errors.New("id de artefacto inválido")
	}
	b, mt, err := h.arts.File(id, req.Path)
	if err != nil {
		return nil, err
	}
	return reply(map[string]any{"media_type": mt, "data": b})
}

func (h *Hub) artifactFetch(ctx context.Context, data []byte) ([]byte, error) {
	if h.cfg.ArtifactBackend == nil {
		return nil, errors.New("o hub não está a correr com --artifacts")
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	id, url, ok := ArtifactID(req.URL)
	if !ok {
		return nil, errors.New("não é um link de artefacto do claude.ai")
	}
	start := time.Now()
	if err := h.arts.fetch(ctx, h.cfg.ArtifactBackend, id, url); err != nil {
		h.cfg.Log.Printf("artefacto %s: busca falhou: %v", id, err)
		return nil, err
	}
	h.cfg.Log.Printf("artefacto %s: buscado em %s", id, time.Since(start).Round(time.Millisecond))
	m, err := h.arts.Meta(id)
	if err != nil {
		return nil, err
	}
	return reply(map[string]any{"id": id, "cached": true, "artifact": m})
}
