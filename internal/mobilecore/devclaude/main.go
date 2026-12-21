// devclaude faz de Claude Code para um hub de desenvolvimento da app móvel:
// fala stream-json no stdin/stdout como o `claude -p`, mas responde com texto
// fixo, sem rede e sem gastar a conta. Serve para testar a app ponta a ponta
// (ver scripts/mobile-dev-hub.ps1). Não é usado em produção.
//
// O pedido escolhe o guião:
//
//	(nada)        eco do pedido, palavra a palavra
//	"markdown"    resposta com títulos, lista, código e tabela
//	"ferramenta"  duas chamadas de ferramentas antes do texto (de faz-de-conta)
//	"ficheiros"   lista a pasta do projeto com as ferramentas verdadeiras da máquina
//	"escreve"     escreve um ficheiro na máquina e lista a pasta (ver remote.go)
//	"print"       tira uma captura do ecrã da máquina e mostra-a na conversa
//	"imagem X"    mostra na conversa o ficheiro de imagem X da máquina
//	"lento"       resposta longa e devagar (para cancelar, escrever a meio, retomar)
//	"erro"        o pedido acaba com erro
//
// Grava a conversa em ~/.claude/projects/<pasta>/<sessão>.jsonl, que é de onde
// o hub lê o histórico e o uso. O script corre o hub com a pasta pessoal
// apontada para uma pasta temporária, para não tocar na verdadeira.
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

func main() {
	for _, a := range os.Args[1:] {
		if a == "--version" {
			fmt.Println("0.0.0 (devclaude)")
			return
		}
	}
	session := arg("--session-id")
	if session == "" {
		session = arg("--resume")
	}
	if session == "" {
		session = "dev-" + randHex(6)
	}
	model := arg("--model")
	if model == "" {
		model = "devclaude"
	}

	in := make(chan string, 16)
	go readPrompts(in)

	out := &writer{enc: json.NewEncoder(os.Stdout)}
	log := openLog(session)
	defer log.Close()

	first, ok := <-in
	if !ok {
		return
	}
	out.send(obj{"type": "system", "subtype": "init", "session_id": session, "tools": []string{}, "model": model})
	out.send(obj{"type": "rate_limit_event", "rate_limit_info": obj{
		"status": "allowed",
		"unifiedWindows": obj{
			"five_hour": obj{"utilization": 0.42, "resetsAt": time.Now().Add(3 * time.Hour).Unix()},
			"seven_day": obj{"utilization": 0.17, "resetsAt": time.Now().Add(96 * time.Hour).Unix()},
		},
	}})

	prompt := first
	for {
		text, isErr := answer(out, log, session, model, prompt, in)
		out.send(obj{"type": "result", "subtype": "success", "result": text, "is_error": isErr, "session_id": session})
		// Depois do resultado: cada mensagem que ainda chegue dá outro pedido.
		next, more := <-in
		if !more {
			return
		}
		prompt = next
	}
}

type obj = map[string]any

type writer struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func (w *writer) send(v any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.enc.Encode(v)
}

// answer responde a um pedido: transmite o texto aos bocados, grava-o no
// registo e devolve o texto final. Uma mensagem que chegue a meio entra na
// mesma resposta.
func answer(out *writer, log *os.File, session, model, prompt string, in <-chan string) (string, bool) {
	record(log, obj{"type": "user", "timestamp": now(), "sessionId": session,
		"message": obj{"role": "user", "content": prompt}})
	low := strings.ToLower(prompt)
	text := "Eco: " + prompt
	delay := 25 * time.Millisecond
	switch {
	case strings.Contains(low, "markdown"):
		text = markdownSample
	case strings.Contains(low, "lento"):
		words := make([]string, 0, 80)
		for i := 1; i <= 80; i++ {
			words = append(words, fmt.Sprintf("passo-%d", i))
		}
		text, delay = strings.Join(words, " "), 250*time.Millisecond
	case wantsError(low):
		text = "Não consegui fazer o que pediste (erro de teste)."
	}

	msgID := "msg_" + randHex(8)
	out.send(stream(obj{"type": "message_start", "message": obj{"id": msgID}}))

	n := 0
	announce := func(name string, input obj) {
		id := fmt.Sprintf("toolu_%s_%d", randHex(4), n)
		out.send(stream(obj{"type": "content_block_start", "index": n,
			"content_block": obj{"type": "tool_use", "id": id, "name": name}}))
		out.send(obj{"type": "assistant", "message": obj{"id": msgID, "role": "assistant",
			"content": []obj{{"type": "tool_use", "id": id, "name": name, "input": input}}}})
		n++
	}
	if write := strings.Contains(low, "escreve"); write || strings.Contains(low, "ficheiros") {
		text = machineScript(write, announce)
	} else if tool, args := imageAsk(prompt); tool != "" {
		text = imageScript(tool, args, announce)
	}
	if n > 0 {
		out.send(stream(obj{"type": "message_start", "message": obj{"id": msgID + "b"}}))
	}

	if strings.Contains(low, "ferramenta") {
		for i, t := range []struct{ name, key, val string }{
			{"mcp__remote__read_file", "file_path", "C:/projeto/README.md"},
			{"mcp__remote__run", "command", "go test ./..."},
		} {
			id := fmt.Sprintf("toolu_%s_%d", randHex(4), i)
			out.send(stream(obj{"type": "content_block_start", "index": i,
				"content_block": obj{"type": "tool_use", "id": id, "name": t.name}}))
			time.Sleep(150 * time.Millisecond)
			out.send(obj{"type": "assistant", "message": obj{"id": msgID, "role": "assistant",
				"content": []obj{{"type": "tool_use", "id": id, "name": t.name, "input": obj{t.key: t.val}}}}})
			time.Sleep(250 * time.Millisecond)
		}
		out.send(stream(obj{"type": "message_start", "message": obj{"id": msgID + "b"}}))
	}

	var said strings.Builder
	parts := strings.SplitAfter(text, " ")
	for i := 0; i < len(parts); i++ {
		select {
		case extra, ok := <-in:
			if ok {
				// Mensagem a meio do pedido: o Claude lê-a na pausa seguinte.
				record(log, obj{"type": "user", "timestamp": now(), "sessionId": session,
					"message": obj{"role": "user", "content": extra}})
				note := "\n\n(Li a tua mensagem a meio: «" + extra + "».)\n\n"
				out.send(delta(note))
				said.WriteString(note)
			}
		default:
		}
		out.send(delta(parts[i]))
		said.WriteString(parts[i])
		time.Sleep(delay)
	}
	final := said.String()
	usage := obj{"input_tokens": 1200 + len(prompt), "output_tokens": len(final) / 4,
		"cache_read_input_tokens": 30000, "cache_creation_input_tokens": 800}
	msg := obj{"id": msgID, "role": "assistant", "model": model, "usage": usage,
		"content": []obj{{"type": "text", "text": final}}}
	out.send(obj{"type": "assistant", "message": msg})
	record(log, obj{"type": "assistant", "timestamp": now(), "sessionId": session, "message": msg})
	return final, wantsError(low)
}

// wantsError diz se o pedido tem a palavra «erro» (e não só as letras: o
// «continua» automático da app diz «interrompido»).
func wantsError(low string) bool {
	return slices.Contains(strings.FieldsFunc(low, func(r rune) bool { return !unicode.IsLetter(r) }), "erro")
}

func stream(ev obj) obj { return obj{"type": "stream_event", "event": ev} }

func delta(text string) obj {
	return stream(obj{"type": "content_block_delta", "delta": obj{"type": "text_delta", "text": text}})
}

// readPrompts lê as mensagens stream-json do stdin e passa o texto de cada uma.
func readPrompts(in chan<- string) {
	defer close(in)
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 32<<20)
	for sc.Scan() {
		var m struct {
			Message struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		var texts []string
		extra := 0
		for _, b := range m.Message.Content {
			if b.Type == "text" {
				texts = append(texts, b.Text)
			} else {
				extra++
			}
		}
		text := strings.Join(texts, "\n")
		if extra > 0 {
			text += fmt.Sprintf(" [+%d anexo(s)]", extra)
		}
		in <- text
	}
}

// openLog abre o registo da conversa onde o hub o procura.
func openLog(session string) *os.File {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	cwd, _ := os.Getwd()
	dir := filepath.Join(home, ".claude", "projects", encodeDir(cwd))
	if os.MkdirAll(dir, 0o700) != nil {
		return nil
	}
	f, _ := os.OpenFile(filepath.Join(dir, session+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	return f
}

func record(f *os.File, v any) {
	if f == nil {
		return
	}
	b, _ := json.Marshal(v)
	f.Write(append(b, '\n'))
}

// encodeDir é o nome de pasta do Claude Code para um diretório (igual a
// hub.encodeDir): o que não é letra nem dígito passa a '-'.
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

func arg(name string) string {
	for i, a := range os.Args {
		if a == name && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
	}
	return ""
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

const markdownSample = "## Resumo\n\n" +
	"Encontrei **três** pontos a rever no módulo de `ligação`:\n\n" +
	"1. O *timeout* do aperto de mão é curto.\n" +
	"2. Falta um teste para a queda a meio.\n" +
	"3. O registo não diz qual foi o relay.\n\n" +
	"```go\nfunc dial(ctx context.Context) error {\n\tctx, cancel := context.WithTimeout(ctx, 40*time.Second)\n\tdefer cancel()\n\treturn connect(ctx)\n}\n```\n\n" +
	"| Ficheiro | Linhas | Estado |\n|---|---|---|\n| agent.go | 120 | por rever |\n| link.go | 48 | certo |\n\n" +
	"> Nota: nada disto muda o protocolo.\n\n" +
	"Mais em [a documentação](https://example.com/docs)."
