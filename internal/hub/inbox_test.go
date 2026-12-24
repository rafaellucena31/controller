package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// Com HUB_FAKE_CLAUDE=1 o binário de testes faz de Claude (stream-json no
// stdin): no primeiro pedido espera um pouco por uma mensagem a meio do turno
// e, se ela chegar, junta-a ao mesmo resultado; cada mensagem que chegue depois
// do resultado dá um resultado seu. Sai quando o stdin fecha.
func TestMain(m *testing.M) {
	if out := os.Getenv(envFakeCodex); out != "" {
		fakeCodex(out)
		os.Exit(0)
	}
	if os.Getenv("HUB_FAKE_CLAUDE") == "1" {
		for _, a := range os.Args {
			if a == "--replay-user-messages" {
				fakeLiveClaude()
				os.Exit(0)
			}
		}
		fakeClaude()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeLiveClaude faz de processo vivo do controlo remoto: responde aos pedidos
// de controlo, repete cada mensagem (com o uuid) e responde "eco: <texto>".
// Uma mensagem "telemóvel: X" faz de conta que X foi escrito no telemóvel:
// a repetição vem com origin human e sem o uuid do hub.
func fakeLiveClaude() {
	out := json.NewEncoder(os.Stdout)
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var m struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
				Title   string `json:"title"`
				Model   string `json:"model"`
			} `json:"request"`
			Message struct {
				Content []struct{ Type, Text string }
			}
		}
		json.Unmarshal(sc.Bytes(), &m)
		if m.Type == "control_request" {
			if m.Request.Subtype == "set_model" {
				fmt.Fprintf(os.Stderr, "modelo: %s\n", m.Request.Model)
				if m.Request.Model == "inexistente" {
					out.Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": m.RequestID, "error": "not_found"}})
					continue
				}
			}
			resp := map[string]any{}
			if m.Request.Subtype == "remote_control" {
				resp["session_url"] = "https://claude.ai/code/session_falsa"
			}
			out.Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": m.RequestID, "response": resp}})
			if m.Request.Subtype == "rename_session" {
				fmt.Fprintf(os.Stderr, "renomeada: %s\n", m.Request.Title)
				out.Encode(map[string]any{"type": "system", "subtype": "session_title_changed", "title": m.Request.Title})
			}
			continue
		}
		text := ""
		for _, b := range m.Message.Content {
			if b.Type == "text" {
				text = b.Text
			}
		}
		// "nome no telemóvel: X" faz de conta que a conversa foi renomeada no claude.ai.
		if name, ok := strings.CutPrefix(text, "nome no telemóvel: "); ok {
			out.Encode(map[string]any{"type": "system", "subtype": "session_title_changed", "title": name})
			continue
		}
		replay := map[string]any{"type": "user", "isReplay": true, "uuid": m.UUID, "message": map[string]any{"role": "user", "content": text}}
		if phone, ok := strings.CutPrefix(text, "telemóvel: "); ok {
			text = phone
			replay["uuid"] = "uuid-do-telemovel"
			replay["origin"] = map[string]string{"kind": "human"}
			replay["message"] = map[string]any{"role": "user", "content": text}
		}
		out.Encode(replay)
		out.Encode(map[string]any{"type": "system", "subtype": "init", "tools": []string{}})
		if path, ok := strings.CutPrefix(text, "escrever: "); ok {
			for _, line := range fileEvents("Write", path, false) {
				fmt.Println(line)
			}
		}
		// "ver imagem": o resultado de uma ferramenta com os bytes de uma imagem lá dentro.
		if text == "ver imagem" {
			out.Encode(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []map[string]any{{
				"type": "tool_result", "tool_use_id": "toolu_vivo", "content": []map[string]any{
					{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": strings.Repeat("QUJD", 2000)}},
					{"type": "text", "text": "shown to the user: x.png"},
				}}}}})
		}
		// "demorar: X": o turno leva um bocado (para quem pediu se ir antes do fim).
		if slow, ok := strings.CutPrefix(text, "demorar: "); ok {
			text = slow
			time.Sleep(700 * time.Millisecond)
		}
		out.Encode(map[string]any{"type": "stream_event", "event": map[string]any{"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": "eco: " + text}}})
		out.Encode(map[string]any{"type": "result", "subtype": "success", "result": "eco: " + text, "session_id": "s"})
	}
}

func fakeClaude() {
	// Numa conversa nova o Claude responde com o id que o hub escolheu.
	id := "s"
	for i, a := range os.Args {
		if a == "--session-id" && i+1 < len(os.Args) {
			id = os.Args[i+1]
		}
	}
	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var m struct {
				Message struct {
					Content []struct {
						Type, Text string
					}
				}
			}
			json.Unmarshal(sc.Bytes(), &m)
			text := ""
			for _, b := range m.Message.Content {
				if b.Type == "text" {
					text = b.Text
				}
			}
			lines <- text
		}
		close(lines)
	}()
	out := json.NewEncoder(os.Stdout)
	result := func(text string) {
		out.Encode(map[string]any{"type": "result", "subtype": "success", "result": text, "session_id": id})
	}
	first, ok := <-lines
	if !ok {
		return
	}
	out.Encode(map[string]any{"type": "system", "subtype": "init", "tools": []string{}})
	text := "eco: " + first
	select {
	case extra, ok := <-lines:
		if !ok {
			result(text)
			return
		}
		text += " | vi: " + extra
	case <-time.After(700 * time.Millisecond):
	}
	result(text)
	for extra := range lines {
		result("depois: " + extra)
	}
}

func fakeCLI(t *testing.T) ClaudeCLI {
	t.Helper()
	t.Setenv("HUB_FAKE_CLAUDE", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return ClaudeCLI{Bin: exe}
}

func runWithTimeout(t *testing.T, c ClaudeCLI, turn Turn, emit func([]byte)) TurnResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := c.Run(ctx, turn, emit)
	if ctx.Err() != nil {
		t.Fatal("o turno não acabou: o stdin ficou aberto?")
	}
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestInboxMidTurn(t *testing.T) {
	c := fakeCLI(t)
	in := &Inbox{}
	sent := false
	res := runWithTimeout(t, c, Turn{Dir: t.TempDir(), SessionID: "s", Prompt: "primeira", Inbox: in}, func(ev []byte) {
		if !sent && strings.Contains(string(ev), `"init"`) {
			sent = true
			// O processo já leu a primeira mensagem: o Inbox está (ou fica já) aberto.
			deadline := time.Now().Add(2 * time.Second)
			for {
				err := in.Send("segunda", nil)
				if err == nil {
					return
				}
				if time.Now().After(deadline) {
					panic(fmt.Sprint("Send: ", err))
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
	})
	if res.Text != "eco: primeira | vi: segunda" {
		t.Fatalf("resultado: %q", res.Text)
	}
	if err := in.Send("tarde demais", nil); !errors.Is(err, ErrInboxClosed) {
		t.Fatalf("depois do turno devia recusar: %v", err)
	}
}

func TestInboxNotUsed(t *testing.T) {
	c := fakeCLI(t)
	// Sem Inbox o stdin fecha logo a seguir ao pedido; com Inbox fecha no resultado.
	for _, in := range []*Inbox{nil, {}} {
		res := runWithTimeout(t, c, Turn{Dir: t.TempDir(), SessionID: "s", Prompt: "só esta", Inbox: in}, func([]byte) {})
		if res.Text != "eco: só esta" {
			t.Fatalf("resultado: %q", res.Text)
		}
	}
}

func TestInboxOpenAfterClose(t *testing.T) {
	in := &Inbox{}
	in.Close()
	w := &closeSpy{}
	in.open(w)
	if !w.closed {
		t.Fatal("um open depois do fim tem de fechar o stdin, senão o Claude fica à espera")
	}
	if err := in.Send("x", nil); !errors.Is(err, ErrInboxClosed) {
		t.Fatalf("Send: %v", err)
	}
}

type closeSpy struct{ closed bool }

func (c *closeSpy) Write(p []byte) (int, error) { return len(p), nil }
func (c *closeSpy) Close() error                { c.closed = true; return nil }

// inboxBackend lê do Inbox a mensagem enviada a meio e devolve-a no resultado.
type inboxBackend struct{ started chan string }

func (b *inboxBackend) Run(ctx context.Context, t Turn, emit func([]byte)) (TurnResult, error) {
	r, w := io.Pipe()
	t.Inbox.open(w)
	defer t.Inbox.Close()
	first, _ := json.Marshal(map[string]any{"type": "compilot_test", "session_id": t.SessionID})
	emit(first)
	b.started <- t.SessionID
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil {
		return TurnResult{}, err
	}
	return TurnResult{SessionID: t.SessionID, Text: "recebi " + strings.TrimSpace(line)}, nil
}

func TestChatInject(t *testing.T) {
	be := &inboxBackend{started: make(chan string, 1)}
	lc, _ := startHub(t, be)
	var p Project
	if err := call(t, lc, "project.create", map[string]string{"name": "Injetar"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	var acc map[string]bool
	if err := call(t, lc, "chat.inject", InjectRequest{Session: "nenhuma", Prompt: "x"}, &acc, nil); err != nil || acc["accepted"] {
		t.Fatalf("sem turno a correr devia recusar: %v %v", acc, err)
	}
	done := make(chan TurnResult, 1)
	go func() {
		var r TurnResult
		call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "primeira"}, &r, nil)
		done <- r
	}()
	sid := <-be.started
	if err := call(t, lc, "chat.inject", InjectRequest{Session: sid, Prompt: "segunda"}, &acc, nil); err != nil || !acc["accepted"] {
		t.Fatalf("chat.inject: %v %v", acc, err)
	}
	r := <-done
	if !strings.Contains(r.Text, `"text":"segunda"`) {
		t.Fatalf("a mensagem não chegou ao turno: %q", r.Text)
	}
	if err := call(t, lc, "chat.inject", InjectRequest{Session: sid, Prompt: "tarde"}, &acc, nil); err != nil || acc["accepted"] {
		t.Fatalf("depois do turno devia recusar: %v %v", acc, err)
	}
}
