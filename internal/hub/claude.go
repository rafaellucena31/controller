package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Turn é um pedido do utilizador numa sessão.
type Turn struct {
	Dir       string // pasta de trabalho (a do projeto)
	SessionID string
	Resume    bool // false = sessão nova com este id
	Prompt    string
	ExtraArgs []string // argumentos só deste turno (ex.: configuração MCP)

	// Fork, com Resume, continua a conversa numa sessão nova (o id novo vem no
	// resultado) e deixa a original como estava.
	Fork           bool
	Model          string // vazio = o modelo por omissão do Claude Code
	Effort         string // vazio = o esforço por omissão
	PermissionMode string // vazio = o modo por omissão
	Attachments    []Attachment
	// Inbox, se existir, recebe as mensagens enviadas enquanto o turno corre.
	Inbox *Inbox
}

// Attachment é um ficheiro que acompanha o pedido: imagem, PDF ou texto.
type Attachment struct {
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Data      []byte `json:"data"` // base64 no JSON
}

const (
	maxAttachments     = 10
	maxAttachmentBytes = 12 << 20 // total por pedido
	maxTextAttachment  = 400 << 10
)

var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// attachmentBlocks converte os anexos em blocos de conteúdo da API.
func attachmentBlocks(atts []Attachment) ([]map[string]any, error) {
	if len(atts) > maxAttachments {
		return nil, fmt.Errorf("demasiados anexos (máximo %d)", maxAttachments)
	}
	total := 0
	var blocks []map[string]any
	for _, a := range atts {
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
			return nil, fmt.Errorf("anexos demasiado grandes (máximo %d MB no total)", maxAttachmentBytes>>20)
		}
		if len(a.Data) == 0 {
			return nil, fmt.Errorf("o anexo %s está vazio", name)
		}
		mt := strings.ToLower(strings.TrimSpace(a.MediaType))
		switch {
		case imageTypes[mt]:
			blocks = append(blocks, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": mt, "data": a.Data}})
		case mt == "application/pdf":
			blocks = append(blocks, map[string]any{"type": "document", "title": name, "source": map[string]any{"type": "base64", "media_type": mt, "data": a.Data}})
		default:
			if len(a.Data) > maxTextAttachment || !utf8.Valid(a.Data) || bytes.IndexByte(a.Data, 0) >= 0 {
				return nil, fmt.Errorf("o anexo %s não é suportado: só imagens (PNG, JPEG, GIF, WebP), PDF e ficheiros de texto até %d KB", name, maxTextAttachment>>10)
			}
			blocks = append(blocks, map[string]any{"type": "text", "text": fmt.Sprintf("<file name=%q>\n%s\n</file>", name, a.Data)})
		}
	}
	return blocks, nil
}

// TurnResult é o desfecho de um turno.
type TurnResult struct {
	SessionID string `json:"session_id"`
	Text      string `json:"text"`
	IsError   bool   `json:"is_error"`
}

// Backend executa turnos. emit recebe cada evento à medida que chega.
type Backend interface {
	Run(ctx context.Context, t Turn, emit func(event []byte)) (TurnResult, error)
}

// ClaudeCLI corre o Claude Code em modo headless, um processo por turno. O
// contexto da conversa é mantido pelo próprio Claude Code (--resume).
type ClaudeCLI struct {
	Bin string // executável; vazio = "claude" no PATH
	// Tools é passado em --tools. "" desliga todas as ferramentas embutidas:
	// quem fala com o hub vem de fora, por isso o Claude não deve poder mexer
	// na máquina do hub a menos que isso seja ligado de propósito.
	Tools string
	// ExtraArgs é acrescentado à linha de comandos (ex.: --model, --mcp-config).
	ExtraArgs []string
	// Env são variáveis (NOME=valor) acrescentadas ao ambiente do Claude.
	Env []string
}

// args monta a linha de comandos de um turno, sem o --input-format nem os
// argumentos só do turno (t.ExtraArgs).
func (c ClaudeCLI) args(t Turn) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--tools", c.Tools}
	if t.Resume {
		args = append(args, "--resume", t.SessionID)
		if t.Fork {
			args = append(args, "--fork-session")
		}
	} else {
		args = append(args, "--session-id", t.SessionID)
	}
	args = append(args, c.ExtraArgs...) // antes das opções do turno: estas ganham
	if t.Model != "" {
		args = append(args, "--model", t.Model)
	}
	if t.Effort != "" {
		args = append(args, "--effort", t.Effort)
	}
	if t.PermissionMode != "" {
		args = append(args, "--permission-mode", t.PermissionMode)
	}
	return args
}

func (c ClaudeCLI) bin() string {
	if c.Bin == "" {
		return "claude"
	}
	return c.Bin
}

func (c ClaudeCLI) Run(ctx context.Context, t Turn, emit func([]byte)) (TurnResult, error) {
	bin := c.bin()
	args := c.args(t)

	// O pedido vai por stdin, como mensagem stream-json (texto + anexos): sem
	// problemas de aspas nem de tamanho. Com um Inbox o stdin fica aberto até ao
	// primeiro resultado, para as mensagens enviadas a meio do turno.
	first, err := userMessage(t.Prompt, t.Attachments)
	if err != nil {
		return TurnResult{}, err
	}
	args = append(args, "--input-format", "stream-json")
	args = append(args, t.ExtraArgs...)

	cmd := exec.CommandContext(ctx, resolveBin(bin), args...)
	cmd.Dir = t.Dir
	if len(c.Env) > 0 {
		cmd.Env = append(os.Environ(), c.Env...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return TurnResult{}, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return TurnResult{}, err
	}
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return TurnResult{}, fmt.Errorf("não foi possível lançar o Claude (%s): %w", bin, err)
	}
	inbox := t.Inbox
	if inbox == nil {
		inbox = &Inbox{}
	}
	defer inbox.Close()
	go func() {
		// Numa goroutine: um anexo grande não pode bloquear a leitura do stdout.
		if _, err := stdin.Write(first); err != nil {
			stdin.Close()
			return
		}
		if t.Inbox != nil {
			inbox.open(stdin)
		} else {
			stdin.Close()
		}
	}()

	res := TurnResult{SessionID: t.SessionID}
	gotResult := false
	r := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, rerr := r.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			emit(line)
			var ev struct {
				Type      string   `json:"type"`
				Subtype   string   `json:"subtype"`
				Tools     []string `json:"tools"`
				Result    string   `json:"result"`
				IsError   bool     `json:"is_error"`
				SessionID string   `json:"session_id"`
			}
			if json.Unmarshal(line, &ev) != nil {
				ev.Type = ""
			}
			// Falha fechado: se as ferramentas embutidas deviam estar desligadas
			// e o Claude diz que as tem, o turno é abortado antes de as usar.
			if c.Tools != "default" && ev.Type == "system" && ev.Subtype == "init" {
				if bad := builtinTools(ev.Tools, c.Tools); len(bad) > 0 {
					cmd.Process.Kill()
					cmd.Wait()
					return res, fmt.Errorf("turno abortado: o Claude arrancou com ferramentas embutidas que não foram ligadas (%s)", strings.Join(bad, ", "))
				}
			}
			if ev.Type == "result" {
				// Fim do turno: não aceita mais mensagens. As que já foram escritas
				// ainda são tratadas e dão outro resultado; fica o último.
				inbox.Close()
				gotResult = true
				res.Text, res.IsError = ev.Result, ev.IsError
				if ev.SessionID != "" {
					res.SessionID = ev.SessionID
				}
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				cmd.Process.Kill()
			}
			break
		}
	}
	werr := cmd.Wait()
	if ctx.Err() != nil {
		return res, errors.New("turno cancelado")
	}
	if !gotResult {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" && werr != nil {
			msg = werr.Error()
		}
		if r := []rune(msg); len(r) > 600 {
			msg = string(r[:600]) + "…"
		}
		return res, fmt.Errorf("o Claude terminou sem resultado: %s", msg)
	}
	return res, nil
}

// LiveProc é um processo do Claude que fica vivo entre pedidos: o do controlo
// remoto. As mensagens entram pelo Stdin (stream-json) e os eventos saem pelo
// Stdout, incluindo os dos pedidos feitos no telemóvel.
type LiveProc struct {
	Stdin  io.WriteCloser
	Stdout io.Reader
	Wait   func() error  // espera que o processo acabe
	Kill   func()        // termina-o de imediato
	Stderr func() string // o que o processo escreveu no stderr até agora
	// Tools é a lista dada a --tools: o hub aborta o processo se o Claude
	// arrancar com outras ferramentas embutidas (ver builtinTools).
	Tools string
}

// LiveBackend é um Backend que também sabe manter um processo vivo.
type LiveBackend interface {
	StartLive(ctx context.Context, t Turn) (*LiveProc, error)
}

// StartLive lança o Claude para uma conversa que já existe (t.Resume), com o
// stdin aberto e --replay-user-messages: as mensagens que chegam por outras
// vias (o Remote Control) também aparecem no stdout. ctx termina o processo.
func (c ClaudeCLI) StartLive(ctx context.Context, t Turn) (*LiveProc, error) {
	if !t.Resume || t.Fork {
		return nil, errors.New("o controlo remoto só serve para uma conversa que já existe")
	}
	args := append(c.args(t), "--replay-user-messages", "--input-format", "stream-json")
	args = append(args, t.ExtraArgs...)
	cmd := exec.CommandContext(ctx, resolveBin(c.bin()), args...)
	cmd.Dir = t.Dir
	if len(c.Env) > 0 {
		cmd.Env = append(os.Environ(), c.Env...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("não foi possível lançar o Claude (%s): %w", c.bin(), err)
	}
	return &LiveProc{
		Stdin:  stdin,
		Stdout: stdout,
		Wait:   cmd.Wait,
		Kill:   func() { cmd.Process.Kill() },
		Stderr: stderr.String,
		Tools:  c.Tools,
	}, nil
}

// lockedBuffer guarda o stderr de um processo que corre muito tempo: só os
// últimos 4 KB, e pode ser lido enquanto o processo escreve.
type lockedBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b = append(l.b, p...)
	if len(l.b) > 4<<10 {
		l.b = append([]byte(nil), l.b[len(l.b)-4<<10:]...)
	}
	return len(p), nil
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.TrimSpace(string(l.b))
}

// builtinTools devolve as ferramentas embutidas que o Claude tem e que não
// estão em wanted (a lista dada a --tools). As de servidores MCP têm o prefixo
// "mcp__" e são configuradas à parte.
func builtinTools(tools []string, wanted string) []string {
	ok := map[string]bool{}
	for _, w := range strings.Split(wanted, ",") {
		ok[strings.TrimSpace(w)] = true
	}
	var out []string
	for _, t := range tools {
		if !strings.HasPrefix(t, "mcp__") && !ok[t] {
			out = append(out, t)
		}
	}
	if len(out) > 6 {
		out = append(out[:6], "…")
	}
	return out
}

// resolveBin evita os atalhos .cmd/.ps1 que o npm cria no Windows: passam os
// argumentos por cmd.exe, que deita fora argumentos vazios como o de --tools "".
// Quando o atalho aponta para um claude.exe ao lado, usa esse diretamente.
func resolveBin(bin string) string {
	p, err := exec.LookPath(bin)
	if err != nil {
		return bin
	}
	switch strings.ToLower(filepath.Ext(p)) {
	case ".cmd", ".bat", ".ps1":
		exe := filepath.Join(filepath.Dir(p), "node_modules", "@anthropic-ai", "claude-code", "bin", "claude.exe")
		if st, err := os.Stat(exe); err == nil && !st.IsDir() {
			return exe
		}
	}
	return p
}

// Message é uma mensagem de uma conversa guardada.
type Message struct {
	Role string `json:"role"` // "user" ou "assistant"
	Text string `json:"text"`
	// Time é quando a mensagem foi escrita (vazio nos registos antigos).
	Time time.Time `json:"time,omitzero"`
	// Images são as imagens mostradas ao utilizador antes desta resposta
	// (só em session.history; ver images.go).
	Images []ImageRef `json:"images,omitempty"`
}

// History lê as mensagens de texto de uma sessão a partir do armazenamento do
// Claude Code (~/.claude/projects/<pasta>/<sessão>.jsonl). Ignora chamadas de
// ferramentas e outros registos internos.
func History(projectDir, sessionID string) ([]Message, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(home, ".claude", "projects", encodeDir(projectDir), sessionID+".jsonl"))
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
		if len(bytes.TrimSpace(line)) > 0 {
			var rec struct {
				Type        string    `json:"type"`
				IsSidechain bool      `json:"isSidechain"`
				IsMeta      bool      `json:"isMeta"`
				Timestamp   time.Time `json:"timestamp"`
				Message     struct {
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &rec) == nil && (rec.Type == "user" || rec.Type == "assistant") && !rec.IsSidechain && !rec.IsMeta {
				if txt := contentText(rec.Message.Content); txt != "" {
					out = append(out, Message{Role: rec.Type, Text: txt, Time: rec.Timestamp})
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	return out, nil
}

// contentText extrai o texto de um conteúdo que pode ser string ou lista de blocos.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// encodeDir reproduz o nome de pasta que o Claude Code usa para um diretório:
// cada carácter que não seja letra ou dígito passa a '-'.
func encodeDir(dir string) string {
	var b strings.Builder
	for _, r := range dir {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}
