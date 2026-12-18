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
	"strings"
	"time"

	"app/internal/agent"
	"app/internal/link"
	"app/internal/relay"
	"app/internal/secure"
)

// guestDoor separa o endereço do relay do segredo, que nunca vai no upgrade.
func guestDoor(raw string) (door, secret string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || !agent.ShareRoot(u) {
		return "", "", errors.New("link de coworking inválido: espera-se https://<relay>/#<segredo> (os links antigos com /s/ já não abrem)")
	}
	return "wss://" + u.Host, u.Fragment, nil
}

func guestOptions(door string, configured relay.Options) relay.Options {
	o := relay.Options{URL: door}
	// Sem --relay, um --relay-pin aplica-se ao relay do próprio link.
	if configured.URL == "" || relay.SameRelay(door, "", configured.URL, "") {
		o.Pin = configured.Pin
	}
	return o
}

var guestOpenTimeout = 30 * time.Second

// runGuest faz um pedido pelo link e espera pelo fim dele. mode é "",
// "readonly" ou "plan".
func runGuest(rawLink string, configured relay.Options, password, device, prompt, mode string, raw bool, timeout time.Duration) error {
	door, secret, err := guestDoor(rawLink)
	if err != nil {
		return err
	}
	key := secure.DeriveShareKey(password, secret)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	opening, finish := context.WithTimeout(ctx, guestOpenTimeout)
	defer finish()
	nc, err := relay.DialGuest(opening, guestOptions(door, configured), secret)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("o relay não abriu o link a tempo: %w", err)
	}
	if err != nil {
		return fmt.Errorf("o relay não abriu o link: %w", err)
	}
	// O processo sai logo a seguir ao pedido. Dar tempo ao fim autenticado
	// para sair, mesmo se a autenticação no hub falhar.
	defer func() {
		end, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if room, ok := nc.(interface{ CloseWait(context.Context) error }); ok {
			room.CloseWait(end)
		} else {
			nc.Close()
		}
	}()
	stop := context.AfterFunc(opening, func() { nc.Close() })
	defer stop()
	deadline, _ := opening.Deadline()
	if limit := time.Now().Add(15 * time.Second); limit.Before(deadline) {
		deadline = limit
	}
	nc.SetDeadline(deadline)
	sc, err := secure.Client(nc, key)
	if err != nil {
		return guestHandshakeError(opening, err)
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
	err = ask(opening, "guest.hello", map[string]string{"device": device}, &hello, nil)
	if !stop() || opening.Err() != nil {
		return fmt.Errorf("a abertura do link não terminou a tempo: %w", opening.Err())
	}
	finish()
	if err != nil {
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
	history := make(chan struct{})
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	go func() {
		ready := history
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
			switch ev.Type {
			case "cowork_history":
				if ready != nil {
					close(ready)
					ready = nil
				}
				return
			case "cowork_error":
				finished = true
				done <- end{err: ev.Error}
				wcancel()
				return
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
	// Um pedido rápido pode acabar antes de o watch começar e ficar
	// apenas no histórico, sem o cowork_end que esperamos.
	select {
	case <-history:
	case e := <-done:
		return fmt.Errorf("guest.watch: %s", e.err)
	case <-ctx.Done():
		return ctx.Err()
	}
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

func guestHandshakeError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("o hub não respondeu a tempo: %w", err)
	}
	if errors.Is(err, secure.ErrAuth) || errors.Is(err, secure.ErrRejected) {
		return errors.New("link indisponível ou password errada")
	}
	return fmt.Errorf("a ligação ao hub caiu: %w", err)
}
