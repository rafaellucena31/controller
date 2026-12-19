package hub

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type contextUsage struct {
	Used      int       `json:"used"`
	Window    int       `json:"window"`
	Compacted bool      `json:"compacted"`
	Pre       int       `json:"pre"`
	At        time.Time `json:"at"`
}

type tokenTotals struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
}

type conversationUsage struct {
	Engine      string         `json:"engine"`
	Context     contextUsage   `json:"context"`
	Total       tokenTotals    `json:"total"`
	Compactions int            `json:"compactions"`
	Accounts    []AccountUsage `json:"accounts"`
}

// Inclui os motores ligados mesmo quando ainda não anunciaram limites.
func (h *Hub) chatAccounts() []AccountUsage {
	out := []AccountUsage{}
	add := func(engine string) {
		u, _ := h.accounts.get(engine)
		u.Engine = engine
		if u.Windows == nil {
			u.Windows = []AccountWindow{}
		}
		out = append(out, u)
	}
	if _, ok := h.cfg.Backend.(ClaudeCLI); ok {
		add(EngineClaude)
	}
	if h.cfg.Codex != nil {
		add(EngineCodex)
	}
	return out
}

// O resultado pode incluir modelos auxiliares. Preferimos o modelo pedido
// e, se não vier identificado, o que processou mais tokens de entrada.
func claudeWindow(line []byte, model string) int {
	if !bytes.Contains(line, []byte(`"modelUsage"`)) {
		return 0
	}
	var ev struct {
		Type       string
		ModelUsage map[string]struct {
			ContextWindow            int
			InputTokens              int
			CacheReadInputTokens     int
			CacheCreationInputTokens int
		}
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "result" {
		return 0
	}
	if n := ev.ModelUsage[model].ContextWindow; n > 0 {
		return n
	}
	var window, most int
	for _, m := range ev.ModelUsage {
		n := m.InputTokens + m.CacheReadInputTokens + m.CacheCreationInputTokens
		if m.ContextWindow > 0 && (n > most || n == most && m.ContextWindow > window) {
			window, most = m.ContextWindow, n
		}
	}
	return window
}

func (h *Hub) sessionUsage(inst string, data []byte) ([]byte, error) {
	var req struct {
		Session string `json:"session"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	// Durante o primeiro pedido ainda pode não haver índice. Num fork o
	// pedido corre com o id da original, mas a janela pertence à cópia.
	h.mu.Lock()
	rt := h.running[req.Session]
	h.mu.Unlock()
	s, p, ok := h.cfg.Store.SessionIn(req.Session, inst)
	if r := rt.run; r != nil && !rt.fork && r.instance == inst {
		if !ok {
			s = Session{ID: r.session, Project: r.project, Engine: r.engine}
			p, ok = h.cfg.Store.Project(r.project, inst)
		}
		if w := r.window.Load(); w > 0 {
			s.ContextWindow = int(w)
		}
	}
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	u := conversationUsage{Engine: EngineClaude}
	var path string
	if s.Engine == EngineCodex {
		u.Engine = EngineCodex
		path = codexLog(s.Thread)
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		path = filepath.Join(home, ".claude", "projects", encodeDir(p.Dir), s.ID+".jsonl")
	}
	if path != "" {
		cached, err := h.usage.read(path, u.Engine)
		if err == nil {
			u = cached
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if u.Engine == EngineClaude {
		u.Context.Window = s.ContextWindow
	}
	u.Accounts = h.chatAccounts()
	return reply(u)
}

const usageCacheLimit = 64

type usageCache struct {
	mu      sync.Mutex
	entries map[string]*usageEntry
	clock   uint64
}

type usageEntry struct {
	lastUsed uint64 // protegido pelo mutex da cache

	mu     sync.Mutex
	info   os.FileInfo
	offset int64 // início da primeira linha ainda por contar
	usage  conversationUsage
	seen   map[string]bool
}

// A leitura de um registo grande não bloqueia as outras conversas.
func (c *usageCache) entry(path string) *usageEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*usageEntry)
	}
	e := c.entries[path]
	if e == nil {
		if len(c.entries) >= usageCacheLimit {
			var oldest string
			minUse := c.clock
			for key, candidate := range c.entries {
				if candidate.lastUsed <= minUse {
					oldest, minUse = key, candidate.lastUsed
				}
			}
			delete(c.entries, oldest)
		}
		e = &usageEntry{}
		c.entries[path] = e
	}
	c.clock++
	e.lastUsed = c.clock
	return e
}

func (c *usageCache) read(path, engine string) (conversationUsage, error) {
	e := c.entry(path)
	e.mu.Lock()
	defer e.mu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		e.info = nil
		return conversationUsage{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return conversationUsage{}, err
	}
	same := e.info != nil && e.usage.Engine == engine && os.SameFile(e.info, info)
	if same && info.Size() == e.info.Size() && info.ModTime().Equal(e.info.ModTime()) {
		return e.usage, nil
	}
	// Só retomamos a leitura se o mesmo ficheiro tiver crescido.
	if !same || info.Size() <= e.info.Size() {
		e.usage = conversationUsage{Engine: engine}
		e.offset = 0
		e.seen = make(map[string]bool)
	}

	// Limita a leitura ao tamanho observado, mesmo que o ficheiro continue a crescer.
	r := bufio.NewReaderSize(io.NewSectionReader(f, e.offset, info.Size()-e.offset), 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			// A última linha pode estar a meio da escrita. Voltamos a lê-la por inteiro.
			e.info = info
			return e.usage, nil
		}
		if err != nil {
			e.info = nil
			return conversationUsage{}, err
		}
		if engine == EngineCodex {
			e.usage.codex(line)
		} else {
			e.usage.claude(line, e.seen)
		}
		e.offset += int64(len(line))
	}
}

func (u *conversationUsage) claude(line []byte, seen map[string]bool) {
	if !bytes.Contains(line, []byte(`"usage"`)) && !bytes.Contains(line, []byte(`"compact_boundary"`)) {
		return
	}
	var rec struct {
		Type, Subtype   string
		Timestamp       time.Time
		IsSidechain     bool
		CompactMetadata struct{ PreTokens, PostTokens int }
		Message         struct {
			ID, Model string
			Usage     *struct {
				Input  int `json:"input_tokens"`
				Output int `json:"output_tokens"`
				Read   int `json:"cache_read_input_tokens"`
				Write  int `json:"cache_creation_input_tokens"`
			}
		}
	}
	if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
		return
	}
	c := &u.Context
	if rec.Type == "system" && rec.Subtype == "compact_boundary" {
		u.Compactions++
		c.Pre, c.Used = rec.CompactMetadata.PreTokens, rec.CompactMetadata.PostTokens
		c.Compacted, c.At = true, rec.Timestamp
		return
	}
	id, m := rec.Message.ID, rec.Message.Usage
	if rec.Type != "assistant" || m == nil || rec.Message.Model == "<synthetic>" || seen[id] {
		return
	}
	if m.Input == 0 && m.Output == 0 && m.Read == 0 && m.Write == 0 {
		return
	}
	if id != "" {
		seen[id] = true
	}
	u.Total.Input += m.Input
	u.Total.Output += m.Output
	u.Total.CacheRead += m.Read
	u.Total.CacheWrite += m.Write
	c.Used, c.Compacted, c.At = m.Input+m.Output+m.Read+m.Write, false, rec.Timestamp
}

type codexTokens struct {
	Input  int `json:"input_tokens"`
	Cached int `json:"cached_input_tokens"`
	Output int `json:"output_tokens"`
	Total  int `json:"total_tokens"`
}

func (u *conversationUsage) codex(line []byte) {
	if !bytes.Contains(line, []byte(`"token_count"`)) && !bytes.Contains(line, []byte(`"compacted"`)) {
		return
	}
	var rec struct {
		Type      string
		Timestamp time.Time
		Payload   struct {
			Type string
			Info *struct {
				Last   *codexTokens `json:"last_token_usage"`
				Total  *codexTokens `json:"total_token_usage"`
				Window int          `json:"model_context_window"`
			}
		}
	}
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	c := &u.Context
	if rec.Type == "compacted" {
		u.Compactions++
		c.Pre, c.Used, c.Compacted, c.At = c.Used, 0, true, rec.Timestamp
		return
	}
	info := rec.Payload.Info
	if rec.Type != "event_msg" || rec.Payload.Type != "token_count" || info == nil || info.Last == nil {
		return
	}
	c.Used, c.Compacted, c.At = info.Last.Total, false, rec.Timestamp
	if info.Window > 0 {
		c.Window = info.Window
	}
	// O Codex já inclui a cache na entrada e o raciocínio na saída.
	// O acumulado evita somar de novo contagens repetidas pelo CLI.
	t := info.Total
	if t != nil && (t.Input > 0 || t.Output > 0) {
		u.Total = tokenTotals{Input: t.Input - t.Cached, CacheRead: t.Cached, Output: t.Output}
	} else {
		t = info.Last
		u.Total.Input += t.Input - t.Cached
		u.Total.CacheRead += t.Cached
		u.Total.Output += t.Output
	}
}
