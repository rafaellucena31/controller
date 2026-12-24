package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"app/internal/link"
)

// Conversas com o Codex: o segundo motor do hub. Cada pedido é um `codex exec`
// (o primeiro cria a conversa no Codex CLI, os seguintes retomam-na com
// `codex exec resume`). O Codex chega ao projeto pelas ferramentas remotas do
// pedido, tal como o Claude, e na máquina do hub segue as mesmas regras dos
// agentes do Codex (ver codex.go).
//
// Para a interface não precisar de dois leitores, os eventos do Codex saem
// daqui com a forma dos do Claude Code: texto em stream_event, ferramentas em
// assistant/tool_use.
//
// O que estas conversas não têm: controlo remoto, mensagens a meio do pedido,
// bifurcação, artefactos e conectores do claude.ai.

// CodexInfo é a resposta de codex.info: o que a interface precisa para
// oferecer o Codex como motor de uma conversa.
type CodexInfo struct {
	Version string           `json:"version"`
	Default string           `json:"default"` // o modelo usado em «omissão»
	Models  []CodexModelInfo `json:"models"`
}

// CodexModelInfo é um modelo do Codex tal como a interface o mostra.
type CodexModelInfo struct {
	Slug          string   `json:"slug"`
	Description   string   `json:"description"`
	DefaultEffort string   `json:"default_effort"`
	Efforts       []string `json:"efforts"`
}

func (h *Hub) codexInfo(ctx context.Context) ([]byte, error) {
	if h.cfg.Codex == nil {
		return nil, errors.New("este hub não tem o Codex ligado (--codex)")
	}
	v, err := h.cfg.Codex.Version(ctx)
	if err != nil {
		return nil, fmt.Errorf("o Codex CLI não responde: %w", err)
	}
	inf := CodexInfo{Version: v, Default: h.cfg.Codex.Model, Models: []CodexModelInfo{}}
	for _, m := range h.cfg.Codex.Models(ctx) {
		if inf.Default == "" {
			inf.Default = m.Slug
		}
		inf.Models = append(inf.Models, CodexModelInfo{Slug: m.Slug, Description: m.Description, DefaultEffort: m.DefaultEffort, Efforts: m.Efforts})
	}
	return reply(inf)
}

// codexPath é o ficheiro onde o hub guarda as mensagens de uma conversa do
// Codex, para as mostrar quando ela é reaberta. O Codex CLI guarda a conversa
// à maneira dele; este registo não depende desse formato.
func (h *Hub) codexPath(session string) string {
	return filepath.Join(h.cfg.Store.dir, "codex", session+".jsonl")
}

func (h *Hub) codexAppend(session string, msgs ...Message) {
	if len(msgs) == 0 {
		return
	}
	path := h.codexPath(session)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		h.cfg.Log.Printf("registo da conversa: %v", err)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		h.cfg.Log.Printf("registo da conversa: %v", err)
		return
	}
	defer f.Close()
	for _, m := range msgs {
		if b, err := json.Marshal(m); err == nil {
			f.Write(append(b, '\n'))
		}
	}
}

func (h *Hub) codexHistory(session string) ([]Message, error) {
	f, err := os.Open(h.codexPath(session))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []Message
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, rerr := r.ReadBytes('\n')
		var m Message
		if len(bytes.TrimSpace(line)) > 0 && json.Unmarshal(line, &m) == nil && (m.Role == "user" || m.Role == "assistant") && m.Text != "" {
			out = append(out, m)
		}
		if rerr != nil {
			break
		}
	}
	return out, nil
}

var codexThreadRe = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// codexForget apaga uma conversa do Codex: o registo que o hub guardava e a
// conversa no histórico do Codex CLI. Como numa conversa do Claude, não tem volta.
func (h *Hub) codexForget(s Session) {
	os.Remove(h.codexPath(s.ID))
	if h.cfg.Codex == nil || !codexThreadRe.MatchString(s.Thread) {
		return
	}
	bin, err := h.cfg.Codex.bin()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "delete", "--force", s.Thread)
	hideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.cfg.Log.Printf("apagar a conversa no Codex CLI: %v: %s", err, lastLines(string(out), 200))
	}
}

// codexAttachments prepara os anexos de um pedido: as imagens vão para
// ficheiros (o Codex recebe-as com --image) e os de texto seguem dentro do
// pedido. O Codex CLI não recebe PDFs.
func codexAttachments(atts []Attachment) (text string, images []string, cleanup func(), err error) {
	cleanup = func() {}
	if len(atts) == 0 {
		return "", nil, cleanup, nil
	}
	if len(atts) > maxAttachments {
		return "", nil, cleanup, fmt.Errorf("demasiados anexos (máximo %d)", maxAttachments)
	}
	dir := ""
	total := 0
	var sb strings.Builder
	for i, a := range atts {
		name := strings.Map(func(r rune) rune {
			if r < 0x20 || r == '"' || r == '<' || r == '>' {
				return '_'
			}
			return r
		}, filepath.Base(strings.ReplaceAll(a.Name, "\\", "/")))
		if name == "" || name == "." {
			name = "anexo"
		}
		total += len(a.Data)
		if total > maxAttachmentBytes {
			cleanup()
			return "", nil, func() {}, fmt.Errorf("anexos demasiado grandes (máximo %d MB no total)", maxAttachmentBytes>>20)
		}
		mt := strings.ToLower(strings.TrimSpace(a.MediaType))
		switch {
		case len(a.Data) == 0:
			cleanup()
			return "", nil, func() {}, fmt.Errorf("o anexo %s está vazio", name)
		case imageTypes[mt]:
			if dir == "" {
				if dir, err = os.MkdirTemp("", "compilot-codex-img-*"); err != nil {
					return "", nil, func() {}, err
				}
				d := dir
				cleanup = func() { os.RemoveAll(d) }
			}
			path := filepath.Join(dir, fmt.Sprintf("%d.%s", i+1, strings.TrimPrefix(mt, "image/")))
			if err := os.WriteFile(path, a.Data, 0o600); err != nil {
				cleanup()
				return "", nil, func() {}, err
			}
			images = append(images, path)
		case mt == "application/pdf":
			cleanup()
			return "", nil, func() {}, fmt.Errorf("o anexo %s é um PDF: numa conversa com o Codex só seguem imagens e ficheiros de texto", name)
		default:
			if len(a.Data) > maxTextAttachment || !utf8.Valid(a.Data) || bytes.IndexByte(a.Data, 0) >= 0 {
				cleanup()
				return "", nil, func() {}, fmt.Errorf("o anexo %s não é suportado: numa conversa com o Codex só seguem imagens (PNG, JPEG, GIF, WebP) e ficheiros de texto até %d KB", name, maxTextAttachment>>10)
			}
			fmt.Fprintf(&sb, "\n\n<file name=%q>\n%s\n</file>", name, a.Data)
		}
	}
	return sb.String(), images, cleanup, nil
}

// codexChat trata um chat.send de uma conversa do Codex. s é a conversa, se já
// existir.
func (h *Hub) codexChat(ctx context.Context, lc *link.Conn, inst string, p Project, s *Session, req ChatRequest, stream func([]byte) error) ([]byte, error) {
	cli := h.cfg.Codex
	if cli == nil {
		return nil, errors.New("este hub não tem o Codex ligado (--codex)")
	}
	if req.Fork {
		return nil, errors.New("uma conversa com o Codex não pode ser bifurcada")
	}
	if req.Model != "" && !codexModelRe.MatchString(req.Model) {
		return nil, errors.New("modelo inválido")
	}
	if req.Effort != "" && !codexEffortRe.MatchString(req.Effort) {
		return nil, errors.New("esforço inválido")
	}
	mode, ok := modes[req.Mode]
	if !ok {
		return nil, errors.New("modo inválido: use bypassPermissions ou plan")
	}
	if len(req.Scope) > 128 {
		return nil, errors.New("scope inválido")
	}
	if utf8.RuneCountInString(req.TitlePrefix) > maxPrefix {
		return nil, fmt.Errorf("prefixo do título demasiado longo (máximo %d caracteres)", maxPrefix)
	}
	model := req.Model
	if model == "" {
		model = cli.Model
	}
	models := cli.Models(ctx)
	if msg := (&codexRunner{cli: *cli, models: models}).check(codexCall{Model: model, Effort: req.Effort}); msg != "" {
		return nil, errors.New(codexCheckPT(msg))
	}
	id, thread := NewSessionID(), ""
	if s != nil {
		id, thread = s.ID, s.Thread
		if thread == "" {
			return nil, errors.New("esta conversa com o Codex ficou sem registo no Codex CLI: começa uma nova")
		}
	}
	h.mcpOnce.Do(func() { h.mcp, h.mcpErr = newMCPServer(h.cfg.Log.Printf) })
	if h.mcpErr != nil {
		return nil, fmt.Errorf("servidor MCP indisponível: %w", h.mcpErr)
	}
	extra, images, cleanImages, err := codexAttachments(req.Attachments)
	if err != nil {
		return nil, err
	}

	// Como no Claude: o pedido corre à parte de quem o fez e, com "detach",
	// sobrevive à ligação (ver detach.go). Sem inbox: o Codex não recebe
	// mensagens a meio do pedido (a interface guarda-as para o seguinte).
	run := newTurnRun(id, inst, p.ID, EngineCodex, req.Prompt, req.Detach)
	run.key = req.Key
	run.by = req.by
	if req.via != nil {
		run.via = req.via.m.ID
	}
	run.home = homeOf(s, req.home)
	tctx, cancel := h.turnContext(ctx, req.Detach)
	if err := h.startRun(run, runningTurn{cancel: cancel}); err != nil {
		cancel()
		cleanImages()
		return nil, err
	}
	x := codexExec{
		Dir: p.Dir, Thread: thread, Model: model, Effort: req.Effort, Images: images, Prompt: req.Prompt + extra,
		// Como o Claude: só age na máquina do hub se o hub o permitir e o pedido não for de planeamento.
		Open: h.cfg.LocalTools && mode == "bypassPermissions",
	}
	names := []string(nil)
	files, err := h.hubFiles(p.Dir, mode)
	if err != nil {
		cancel()
		cleanImages()
		h.endRun(run, nil, err)
		return nil, err
	}
	x.changes = h.trackFiles(p, id, EngineCodex, false)
	x.changes.watch(run.emit)
	if list, n := agentTools(tctx, lc, req.Scope, files != nil); len(n) > 0 {
		sess := &mcpSession{tools: list, files: files, patient: req.Detach, wait: req.wait}
		sess.changes = x.changes
		sess.retarget(lc, req.Scope)
		x.Remote, names = sess, n
		run.write.Store(hasName(n, "write_file"))
		run.tools = sess
	}
	x.Instructions = codexInstructions(x.Open, x.Remote)
	if x.Open && req.by == "" {
		x.Instructions += skillGuidance
	}
	if away := req.via.away(); away != "" && x.Remote == nil {
		x.Instructions += " " + away
	}
	var initial *[]string
	if s == nil {
		initial = req.MemoryFrom
	}
	if x.Memory = h.chatMemory(p, id, EngineCodex, req, mode, initial); x.Memory != nil {
		if req.by != "" {
			x.Memory.taint(guestOf(req), "")
			h.guestWrote(p.Instance, id, req.guestTrusted)
		}
		// O Codex não tem a fotografia num ficheiro: vai nas instruções, com
		// as regras (que o Claude recebe no initialize do servidor).
		x.Instructions += "\n\n" + memoryInstructions + "\n\n" + x.Memory.snapshot()
	}
	if mode == "plan" {
		x.Instructions += " Plan mode: do not change any file or run commands that change anything. Investigate as needed and answer with the plan only."
	}

	first := map[string]any{"type": "compilot_session", "session_id": id, "remote_tools": len(names), "engine": EngineCodex}
	if run.keep {
		first["turn"] = run.id
	}
	if req.via != nil {
		first["machine"] = req.via.info()
	}
	ev, _ := json.Marshal(first)
	run.emit(ev)

	go func() {
		defer cancel()
		defer cleanImages()
		out, err := h.codexTurn(tctx, cli, run, p, s, req, x, model, mode, len(names))
		if x.Remote != nil {
			x.Remote.endCopies()
		}
		if x.Memory != nil && s == nil && initial != nil {
			h.settleMemory(inst, id, initial)
		}
		h.endRun(run, out, err)
	}()
	return h.followRun(ctx, run, stream)
}

// codexTurn corre o pedido no Codex até ao fim e devolve o que chat.send
// responde. tctx é o contexto do pedido (cancelado = pedido cancelado).
func (h *Hub) codexTurn(tctx context.Context, cli *CodexCLI, run *turnRun, p Project, s *Session, req ChatRequest, x codexExec, model, mode string, tools int) ([]byte, error) {
	id := run.session
	start := time.Now()
	st := &codexChatState{emit: run.emit}
	stderr, werr := cli.exec(tctx, h.mcp, x, st.see)
	// O id já é definitivo. Espera pelas marcas antes de publicar a conversa.
	x.Memory.close()
	text, failure, said := st.result()

	// A conversa fica no índice assim que o Codex a criou, mesmo que o pedido
	// tenha falhado ou sido cancelado: o que já foi dito continua lá.
	if th := st.threadID(); th != "" || s != nil {
		if err := h.cfg.Store.TouchCodexSession(id, p.ID, req.Prompt, req.TitlePrefix, th); err != nil {
			h.cfg.Log.Printf("gravar índice: %v", err)
		}
		h.tagMachine(id, req.home)
		msgs := []Message{{Role: "user", Text: req.Prompt, Time: start}}
		if said != "" {
			msgs = append(msgs, Message{Role: "assistant", Text: said, Time: time.Now()})
		}
		h.codexAppend(id, msgs...)
		// O uso da conta do Codex está no registo da conversa.
		if th == "" && s != nil {
			th = s.Thread
		}
		h.accounts.seeCodexThread(th)
	}

	outcome := "ok"
	switch {
	case tctx.Err() != nil:
		outcome = "cancelado"
	case failure != "" || text == "":
		outcome = "falhou"
	}
	h.cfg.Log.Printf("turno Codex: projeto=%s sessão=%s modelo=%s esforço=%s modo=%s anexos=%d ferramentas=%d dur=%s %s", p.Name, id, orDefault(model), orDefault(req.Effort), mode, len(req.Attachments), tools, time.Since(start).Round(time.Millisecond), outcome)
	switch outcome {
	case "cancelado":
		return nil, errors.New("turno cancelado")
	case "falhou":
		if failure == "" {
			failure = lastLines(stderr, 600)
		}
		if failure == "" && werr != nil {
			failure = werr.Error()
		}
		if failure == "" {
			failure = "terminou sem resposta"
		}
		return nil, fmt.Errorf("o Codex falhou: %s", failure)
	}
	return reply(TurnResult{SessionID: id, Text: text})
}

// codexCheckPT passa para português os erros de check (escritos em inglês
// porque também vão para o Claude).
func codexCheckPT(msg string) string {
	if rest, ok := strings.CutPrefix(msg, "unknown model "); ok {
		name, list, _ := strings.Cut(rest, ": use one of ")
		return "o Codex não tem o modelo " + name + ". Modelos: " + list
	}
	if rest, ok := strings.CutPrefix(msg, "model "); ok {
		name, tail, _ := strings.Cut(rest, " does not accept effort ")
		effort, list, _ := strings.Cut(tail, ": use one of ")
		return "o modelo " + name + " não aceita o esforço " + effort + ". Aceita: " + list
	}
	return msg
}

// codexChatState lê os eventos de um pedido de uma conversa do Codex e
// passa-os à interface com a forma dos do Claude Code.
type codexChatState struct {
	emit func([]byte)

	mu      sync.Mutex
	thread  string
	texts   []string // tudo o que o Codex escreveu no pedido
	final   string   // a última mensagem
	failure string
	shown   map[string]bool // ferramentas já mostradas
}

func (s *codexChatState) threadID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.thread
}

// result devolve a resposta final, a falha (se houve) e tudo o que foi escrito.
func (s *codexChatState) result() (final, failure, said string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.final, s.failure, strings.Join(s.texts, "\n\n")
}

func (s *codexChatState) send(v any) {
	if b, err := json.Marshal(v); err == nil {
		s.emit(b)
	}
}

func (s *codexChatState) see(line []byte) {
	var ev struct {
		Type     string          `json:"type"`
		ThreadID string          `json:"thread_id"`
		Item     json.RawMessage `json:"item"`
		Message  string          `json:"message"`
		Error    *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	switch ev.Type {
	case "thread.started":
		s.mu.Lock()
		s.thread = ev.ThreadID
		s.mu.Unlock()
	case "item.started", "item.updated", "item.completed":
		s.item(ev.Item, ev.Type == "item.completed")
	case "turn.failed":
		if ev.Error != nil && ev.Error.Message != "" {
			s.fail(ev.Error.Message)
		}
	case "error":
		if ev.Message != "" {
			s.fail(ev.Message)
		}
	}
}

func (s *codexChatState) fail(msg string) {
	s.mu.Lock()
	s.failure = lastLines(msg, 600)
	s.mu.Unlock()
}

func (s *codexChatState) item(raw json.RawMessage, done bool) {
	var it codexItem
	if json.Unmarshal(raw, &it) != nil {
		return
	}
	if it.Type == "agent_message" {
		if !done || strings.TrimSpace(it.Text) == "" {
			return
		}
		s.mu.Lock()
		s.texts = append(s.texts, it.Text)
		s.final = it.Text
		s.mu.Unlock()
		// Cada mensagem do Codex chega inteira: abre um parágrafo e segue como texto.
		s.send(map[string]any{"type": "stream_event", "event": map[string]any{"type": "message_start"}})
		s.send(map[string]any{"type": "stream_event", "event": map[string]any{"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": it.Text}}})
		return
	}
	var name string
	input := map[string]any{}
	switch it.Type {
	case "mcp_tool_call":
		name = it.Tool
		// Só os campos que identificam o alvo; o conteúdo de um ficheiro não segue.
		var args map[string]any
		json.Unmarshal(it.Arguments, &args)
		for _, k := range []string{"name", "pattern", "path", "file_path", "glob", "command", "url", "query"} {
			if v, _ := args[k].(string); v != "" {
				input[k] = oneLine(v, 300)
			}
		}
	case "command_execution":
		name = "shell"
		input["command"] = oneLine(shellCommand(it.Command), 300)
	case "web_search":
		name = "web_search"
		input["query"] = oneLine(it.Query, 300)
	case "file_change":
		name = "edit"
		var fc struct {
			Changes []struct {
				Path string `json:"path"`
			} `json:"changes"`
		}
		json.Unmarshal(raw, &fc)
		if len(fc.Changes) > 0 {
			path := fc.Changes[0].Path
			if n := len(fc.Changes); n > 1 {
				path += fmt.Sprintf(" (+%d)", n-1)
			}
			input["path"] = path
		}
	default:
		return // raciocínio, listas de tarefas, ...
	}
	if it.ID == "" || name == "" {
		return
	}
	s.mu.Lock()
	if s.shown == nil {
		s.shown = map[string]bool{}
	}
	seen := s.shown[it.ID]
	s.shown[it.ID] = true
	s.mu.Unlock()
	if seen {
		return
	}
	s.send(map[string]any{"type": "assistant", "message": map[string]any{"content": []map[string]any{{"type": "tool_use", "id": "codex_" + it.ID, "name": name, "input": input}}}})
}
