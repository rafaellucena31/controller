package main

// --guest: entra numa conversa por um link de coworking, como o browser de
// um convidado, faz um pedido e imprime a resposta. Serve para testar o
// coworking de ponta a ponta e para diagnosticar um link sem browser.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/rafaellucena31/controller/internal/link"
	"github.com/rafaellucena31/controller/internal/secure"
)

var guestLinkRE = regexp.MustCompile(`^/s/([0-9a-f]{32})$`)

// guestDoor tira do link (https://relay/s/<id>#<segredo>) a porta do
// websocket e o segredo. O segredo nunca vai ao servidor.
func guestDoor(raw string) (door, secret string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", err
	}
	m := guestLinkRE.FindStringSubmatch(u.Path)
	if m == nil || len(u.Fragment) != 43 {
		return "", "", errors.New("link de coworking inválido: espera-se https://<relay>/s/<id>#<segredo>")
	}
	scheme := "wss"
	if u.Scheme == "http" {
		scheme = "ws"
	}
	return scheme + "://" + u.Host + "/v1/guest/" + m[1], u.Fragment, nil
}

// runGuest faz um pedido pelo link e espera pelo fim dele. mode é "",
// "readonly" ou "plan".
func runGuest(rawLink, password, device, prompt, mode string, raw bool, timeout time.Duration) error {
	door, secret, err := guestDoor(rawLink)
	if err != nil {
		return err
	}
	key := secure.DeriveShareKey(password, secret)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	dctx, dcancel := context.WithTimeout(ctx, 20*time.Second)
	ws, _, err := websocket.Dial(dctx, door, nil)
	dcancel()
	if err != nil {
		return fmt.Errorf("não consegui chegar ao relay: %w", err)
	}
	ws.SetReadLimit(1 << 20)
	typ, data, err := ws.Read(ctx)
	if err != nil || typ != websocket.MessageText || string(data) != "ready" {
		ws.CloseNow()
		if err == nil {
			return fmt.Errorf("o relay não abriu o link: %q", data)
		}
		return fmt.Errorf("o relay não abriu o link: %w", err)
	}
	nc := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	nc.SetDeadline(time.Now().Add(15 * time.Second))
	sc, err := secure.Client(nc, key)
	if err != nil {
		nc.Close()
		return errors.New("password errada (ou link revogado)")
	}
	nc.SetDeadline(time.Time{})
	lc := link.New(sc)
	go lc.Serve()
	defer lc.Close()

	ask := func(ctx context.Context, method string, params any, out any, chunk func([]byte)) error {
		b, _ := json.Marshal(params)
		res, err := lc.Call(ctx, method, b, chunk)
		if err != nil {
			return err
		}
		if out != nil {
			return json.Unmarshal(res, out)
		}
		return nil
	}
	var hello struct {
		Engine string `json:"engine"`
		Level  string `json:"level"`
	}
	if err := ask(ctx, "guest.hello", map[string]string{"device": device}, &hello, nil); err != nil {
		return fmt.Errorf("guest.hello: %w", err)
	}
	fmt.Fprintf(os.Stderr, "[convidado %q: motor %s, nível %s]\n", device, hello.Engine, hello.Level)

	// O watch traz tudo o que acontece na conversa; o pedido feito por este
	// convidado é o primeiro cowork_turn com o prompt dele depois do send.
	type end struct {
		err  string
		text string
	}
	done := make(chan end, 1)
	sent := make(chan struct{})
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	go func() {
		mine := ""
		finished := false
		var text strings.Builder
		err := ask(wctx, "guest.watch", map[string]any{}, nil, func(b []byte) {
			if finished {
				return
			}
			var ev struct {
				Type    string          `json:"type"`
				Turn    string          `json:"turn"`
				Prompt  string          `json:"prompt"`
				By      string          `json:"by"`
				Error   string          `json:"error"`
				Result  json.RawMessage `json:"result"`
				Message struct {
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(b, &ev) != nil {
				return
			}
			select {
			case <-sent:
			default:
				return // ainda não pedimos nada: é o histórico
			}
			if raw && (mine != "" || ev.Type == "cowork_turn") {
				fmt.Println(string(b))
			}
			switch {
			case ev.Type == "cowork_turn" && mine == "" && ev.Prompt == prompt:
				mine = ev.Turn
			case mine == "":
			case ev.Type == "assistant":
				for _, c := range ev.Message.Content {
					if c.Type == "text" {
						text.WriteString(c.Text)
					}
				}
			case ev.Type == "cowork_end" && ev.Turn == mine:
				var r struct {
					Text string `json:"text"`
				}
				json.Unmarshal(ev.Result, &r)
				if r.Text == "" {
					r.Text = text.String()
				}
				finished = true
				done <- end{err: ev.Error, text: r.Text}
				wcancel()
			}
		})
		if err != nil && !finished && wctx.Err() == nil {
			done <- end{err: "watch: " + err.Error()}
		}
	}()

	var started struct {
		Started bool `json:"started"`
	}
	close(sent)
	if err := ask(ctx, "guest.send", map[string]any{"prompt": prompt, "mode": mode}, &started, nil); err != nil {
		return fmt.Errorf("guest.send: %w", err)
	}
	select {
	case e := <-done:
		if e.err != "" {
			return errors.New(e.err)
		}
		fmt.Println(e.text)
		return nil
	case <-ctx.Done():
		return errors.New("o pedido não acabou a tempo")
	}
}
