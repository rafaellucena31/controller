package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"
	"time"
)

// FollowEvery é o intervalo normal entre leituras do ficheiro em Follow.
const FollowEvery = 5 * time.Second

// fileConfig é o conteúdo do ficheiro de configuração do relay. Quem o
// escreve é o instalador ou o COMPILOT (app/src/main/main.ts).
type fileConfig struct {
	URL   string `json:"url"`
	Room  string `json:"room"`
	Token string `json:"token"`
	Pin   string `json:"pin"`
}

// LoadFile lê a configuração do relay de um ficheiro JSON com url, room, token
// e pin. Sem "url", o relay está desligado e as Options vêm vazias. Sem
// "room", vale defaultRoom.
func LoadFile(path, defaultRoom string) (Options, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Options{}, err
	}
	return parseFile(raw, defaultRoom)
}

func parseFile(raw []byte, defaultRoom string) (Options, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")) // BOM do PowerShell
	var c fileConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		return Options{}, fmt.Errorf("JSON inválido: %w", err)
	}
	o := Options{URL: strings.TrimSpace(c.URL), Room: strings.TrimSpace(c.Room), Token: strings.TrimSpace(c.Token), Pin: strings.TrimSpace(c.Pin)}
	if o.URL == "" {
		return Options{}, nil
	}
	if o.Room == "" {
		o.Room = defaultRoom
	}
	return o, o.Validate()
}

// Follow mantém a ligação ao relay de acordo com o ficheiro path, que relê de
// every em every. Sem ficheiro, ou sem "url" nele, não há ligação. Quando a
// configuração muda, fecha o Listener anterior e entrega um novo a serve, numa
// goroutine. Um ficheiro ilegível ou inválido (por exemplo, a meio de ser
// escrito) não muda nada: vale a última configuração boa. As sessões já
// abertas não são cortadas. Bloqueia até ctx terminar.
func Follow(ctx context.Context, path, defaultRoom string, every time.Duration, logf func(format string, a ...any), serve func(net.Listener)) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var (
		cur  Options
		ln   *Listener
		last []byte // conteúdo já tratado
		seen bool   // last é válido (o ficheiro existia)
		note string // último aviso, para não o repetir a cada leitura
	)
	say := func(format string, a ...any) {
		if msg := fmt.Sprintf(format, a...); msg != note {
			note = msg
			logf("%s", msg)
		}
	}
	apply := func(want Options) {
		if !want.Enabled() {
			say("relay desligado: sem endereço em %s", path)
		}
		if want.URL == cur.URL && want.Room == cur.Room && want.Token == cur.Token && want.Pin == cur.Pin {
			return
		}
		if ln != nil {
			ln.Close()
			ln = nil
		}
		cur = want
		if !want.Enabled() {
			return
		}
		l, err := NewListener(want, logf)
		if err != nil { // já validado em parseFile; não deve acontecer
			say("relay: %v", err)
			cur = Options{}
			return
		}
		ln = l
		say("relay ativo: %s, sala %q (de %s)", want.URL, want.Room, path)
		go serve(l)
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		raw, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			seen, last = false, nil
			if ln != nil {
				ln.Close()
				ln = nil
			}
			cur = Options{}
			say("relay: à espera da configuração em %s", path)
		case err != nil:
			say("relay: não consigo ler %s: %v", path, err)
		case seen && bytes.Equal(raw, last):
		default:
			seen, last = true, raw
			want, err := parseFile(raw, defaultRoom)
			if err != nil {
				say("relay: %s ignorado: %v", path, err)
			} else {
				apply(want)
			}
		}
		select {
		case <-ctx.Done():
			if ln != nil {
				ln.Close()
			}
			return
		case <-t.C:
		}
	}
}
