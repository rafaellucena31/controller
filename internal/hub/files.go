package hub

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"app/internal/tools"
)

type conversationFile struct {
	Info     *fileInfo `json:"info,omitempty"`
	Path     string    `json:"path"`
	Machine  string    `json:"machine"`
	Instance string    `json:"instance,omitempty"`
	Host     string    `json:"host"`
	Action   string    `json:"action"`
	First    time.Time `json:"first"`
	Last     time.Time `json:"last"`
	Count    int       `json:"count"`
	Engine   string    `json:"engine"`
	// Gone: já não existe onde está (só em session.files com "exists"; ver
	// fileexists.go). Falso também quando não se soube.
	Gone bool `json:"gone,omitempty"`
}

// Só há um turno (ou processo vivo) por conversa. As ferramentas MCP
// desse turno podem correr em paralelo com o leitor de eventos do CLI.
type fileLog struct {
	mu      sync.Mutex
	hub     *Hub
	project Project
	session string // vazio enquanto o fork não tem id definitivo
	entries map[string]conversationFile
	pending map[string]fileUse
	// images são as imagens mostradas na conversa e emit leva o aviso de cada
	// uma a quem acompanha o pedido (ver images.go).
	images []ImageRef
	emit   func([]byte)
}

func (h *Hub) filePath(id string) string {
	return filepath.Join(h.cfg.Store.dir, "files", fmt.Sprintf("%x.json", sha256.Sum256([]byte(id))))
}

// O caminho identifica o registo da sessão, separado do lock da memória
// (que pode já estar adquirido ao apagar uma conversa).
func (h *Hub) lockFiles(id string) func() {
	return h.lockConversation("", h.filePath(id))
}

func (h *Hub) forgetFiles(id string) {
	defer h.lockFiles(id)()
	if err := os.Remove(h.filePath(id)); err != nil && !os.IsNotExist(err) {
		h.cfg.Log.Printf("apagar registo de ficheiros: %v", err)
	}
	h.forgetImages(id)
}

func (h *Hub) sessionFiles(inst string, data []byte) ([]byte, error) {
	var req struct {
		Session string `json:"session"`
		Details bool   `json:"details"`
		// Exists: perguntar onde cada ficheiro está se ainda existe (Gone).
		Exists bool `json:"exists"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	s, p, err := h.sessionPlace(req.Session, inst)
	if err != nil {
		return nil, err
	}
	l, err := h.readFiles(p, s)
	if err != nil {
		return nil, err
	}
	out := make([]conversationFile, 0, len(l.entries))
	host, _ := os.Hostname()
	for _, f := range l.entries {
		if req.Details && f.Machine == "hub" && f.Host == host {
			f.Info = hubFileInfo(f.Path)
		}
		out = append(out, f)
	}
	if req.Exists {
		h.markGone(inst, s, out)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Last.Equal(out[j].Last) {
			return out[i].Path < out[j].Path
		}
		return out[i].Last.After(out[j].Last)
	})
	return reply(out)
}

func (h *Hub) readFiles(p Project, s Session) (*fileLog, error) {
	l := &fileLog{hub: h, project: p, entries: map[string]conversationFile{}, pending: map[string]fileUse{}}
	unlock := h.lockFiles(s.ID)
	b, err := os.ReadFile(h.filePath(s.ID))
	l.images = h.readImages(s.ID)
	unlock()
	switch {
	case err == nil:
		err = json.Unmarshal(b, &l.entries)
	case os.IsNotExist(err):
		err = nil
		// O histórico do Codex no hub só contém texto. O do Claude também
		// guarda as chamadas e os resultados, com a data e a pasta originais.
		if s.Engine != EngineCodex {
			l.replay(s.ID)
		}
	}
	l.session = s.ID
	return l, err
}

func (h *Hub) trackFiles(p Project, id, engine string, fork bool) *fileLog {
	l, err := h.readFiles(p, Session{ID: id, Engine: engine})
	if err != nil {
		h.cfg.Log.Printf("ler registo de ficheiros: %v", err)
		return nil
	}
	if fork {
		l.session = ""
	} else {
		l.save() // mesmo vazio, evita reler um turno em curso
	}
	return l
}

func (l *fileLog) save() {
	if l.session == "" {
		return
	}
	path := l.hub.filePath(l.session)
	b, err := json.Marshal(l.entries)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0700)
	}
	if err == nil {
		unlock := l.hub.lockFiles(l.session)
		err = writeFileLog(path, b, os.Rename)
		unlock()
	}
	if err != nil {
		l.hub.cfg.Log.Printf("gravar registo de ficheiros: %v", err)
	}
}

// Como em memory/fs.go, o Windows pode recusar a substituição enquanto
// um indexador ou antivírus tem o destino aberto.
func writeFileLog(path string, data []byte, rename func(string, string) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), "files-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		wait := 5 * time.Millisecond
		for i := range 12 {
			err = rename(tmp, path)
			if err == nil {
				return nil
			}
			if errors.Is(err, os.ErrNotExist) || i == 11 {
				break
			}
			time.Sleep(wait)
			wait = min(2*wait, 200*time.Millisecond)
		}
	}
	os.Remove(tmp)
	return err
}

func (l *fileLog) finish(id string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.session != id {
		l.session = id
		l.save()
		l.saveImages()
	}
}

func (l *fileLog) record(path, action, engine, host string, remote bool, at time.Time) {
	if l == nil || path == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.add(path, action, engine, host, remote, at)
	l.save()
}

func (l *fileLog) add(path, action, engine, host string, remote bool, at time.Time) {
	machine, inst := "hub", ""
	if remote {
		machine, inst = "compilot", l.project.Instance
	} else {
		host, _ = os.Hostname()
		if !filepath.IsAbs(path) {
			path = filepath.Join(l.project.Dir, path)
		}
		var err error
		path, err = filepath.Abs(path)
		if err != nil {
			return
		}
	}
	keyPath := path
	// O agent pode estar em Windows mesmo num hub Linux.
	if len(path) > 2 && path[1] == ':' || strings.HasPrefix(path, "\\\\") {
		keyPath = strings.ToLower(strings.ReplaceAll(path, "\\", "/"))
	}
	key := machine + "\x00" + inst + "\x00" + host + "\x00" + keyPath
	if at.IsZero() {
		at = time.Now().UTC()
	}
	f := l.entries[key]
	if f.Count == 0 {
		f = conversationFile{Path: path, Machine: machine, Instance: inst, Host: host, First: at}
	}
	switch {
	case action == "shared" && f.Count > 0:
		// Partilhar (share_file) não muda o ficheiro: fica como estava, e
		// só sobe para o topo da lista.
		f.Last = at
		l.entries[key] = f
		return
	case f.Action == "shared":
		// Até aqui só tinha sido partilhado: esta é a primeira mudança.
		f.Count = 0
	}
	// Uma edição posterior não tira o ficheiro do filtro «Criados».
	if action != "modified" || f.Action != "created" {
		f.Action = action
	}
	f.Count++
	f.Last, f.Engine = at, engine
	l.entries[key] = f
}

// Resultados de internal/tools/write.go, já com o caminho real resolvido
// na máquina certa. Não usar os argumentos relativos ao bilhete do agent.
func (l *fileLog) tool(name, text, host string, remote bool, at time.Time) {
	if l == nil {
		return
	}
	verb, rest, _ := strings.Cut(text, " ")
	i := strings.LastIndex(rest, " (")
	if i <= 0 {
		return
	}
	action := "modified"
	switch {
	case name == "write_file" && verb == "created":
		action = "created"
	case name == "write_file" && verb == "overwrote", name == "edit_file" && verb == "edited":
	default:
		return
	}
	engine := "claude"
	if remote {
		engine = "agent"
	}
	l.record(rest[:i], action, engine, host, remote, at)
}

func (l *fileLog) copied(out tools.TransferResult, remote bool) {
	action := "created"
	if out.Replaced {
		action = "modified"
	}
	l.record(out.Path, action, "agent", out.Host, remote, time.Time{})
}

type fileUse struct{ name, path string }

func (l *fileLog) replay(id string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	f, err := os.Open(filepath.Join(home, ".claude", "projects", encodeDir(l.project.Dir), id+".jsonl"))
	if err != nil {
		return
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		l.claude(line, true)
		if err != nil {
			break
		}
	}
	clear(l.pending)
}

func (l *fileLog) claude(line []byte, history bool) {
	if l == nil {
		return
	}
	var ev struct {
		Type, Cwd   string
		IsSidechain bool
		Timestamp   time.Time
		Message     struct {
			Content []struct {
				Type, Name, ID string
				ToolID         string `json:"tool_use_id"`
				Failed         bool   `json:"is_error"`
				Input          struct {
					File     string `json:"file_path"`
					Notebook string `json:"notebook_path"`
				}
				Content json.RawMessage
			}
		}
		Result json.RawMessage `json:"tool_use_result"`
		Stored json.RawMessage `json:"toolUseResult"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.IsSidechain || (ev.Type != "assistant" && ev.Type != "user") {
		return
	}
	for _, b := range ev.Message.Content {
		switch b.Type {
		case "tool_use":
			if b.ID == "" {
				continue
			}
			path := b.Input.File
			switch b.Name {
			case "NotebookEdit":
				path = b.Input.Notebook
			case "Write", "Edit", "MultiEdit":
			case "mcp__hub__write_file", "mcp__hub__edit_file", "mcp__remote__write_file", "mcp__remote__edit_file":
				if !history {
					continue // já registado na resposta MCP
				}
			default:
				continue
			}
			if path != "" && !filepath.IsAbs(path) && filepath.IsAbs(ev.Cwd) {
				path = filepath.Join(ev.Cwd, path)
			}
			l.pending[b.ID] = fileUse{b.Name, path}
		case "tool_result":
			u, ok := l.pending[b.ToolID]
			delete(l.pending, b.ToolID)
			if !ok || b.Failed {
				continue
			}
			var info struct{ Type, FilePath string }
			if history {
				ev.Result = ev.Stored
			}
			json.Unmarshal(ev.Result, &info)
			var msg string
			if json.Unmarshal(b.Content, &msg) != nil {
				var blocks []struct{ Text string }
				if json.Unmarshal(b.Content, &blocks) == nil && len(blocks) > 0 {
					msg = blocks[0].Text
				}
			}
			if name, ok := strings.CutPrefix(u.name, "mcp__hub__"); ok {
				l.tool(name, msg, "", false, ev.Timestamp)
				continue
			}
			if name, ok := strings.CutPrefix(u.name, "mcp__remote__"); ok {
				// Nos históricos antigos só se conhece a instância. Sem nome
				// da máquina a app mostra a entrada mas não autoriza edição.
				l.tool(name, msg, "", true, ev.Timestamp)
				continue
			}
			if info.FilePath != "" {
				u.path = info.FilePath
			}
			action := "modified"
			if u.name == "Write" && (info.Type == "create" || strings.HasPrefix(msg, "File created successfully")) {
				action = "created"
			}
			l.record(u.path, action, "claude", "", false, ev.Timestamp)
		}
	}
}

type patchChange struct {
	Path, Kind, Type string
	Move             string `json:"move_path"`
}

func (l *fileLog) codex(line []byte, engine string) {
	if l == nil {
		return
	}
	var ev struct {
		Type string
		Item struct {
			Type, Status string
			Error        any
			Success      *bool
			Changes      json.RawMessage
		}
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "item.completed" {
		return
	}
	it := ev.Item
	if (it.Type != "file_change" && it.Type != "apply_patch") || it.Error != nil || (it.Success != nil && !*it.Success) {
		return
	}
	switch it.Status {
	case "", "completed", "success":
	default:
		return
	}
	var changes []patchChange
	if json.Unmarshal(it.Changes, &changes) != nil {
		var paths map[string]patchChange
		if json.Unmarshal(it.Changes, &paths) != nil {
			return
		}
		for path, c := range paths {
			c.Path = path
			changes = append(changes, c)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	at := time.Now().UTC()
	for _, c := range changes {
		if c.Path == "" {
			continue
		}
		if c.Kind == "" {
			c.Kind = c.Type
		}
		action := "modified"
		switch c.Kind {
		case "add", "create":
			action = "created"
		case "delete", "remove":
			action = "deleted"
		case "update", "modify", "":
		default:
			continue
		}
		if c.Move != "" {
			l.add(c.Move, "created", engine, "", false, at)
			action = "deleted"
		}
		l.add(c.Path, action, engine, "", false, at)
	}
	l.save()
}
