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

// ParseFile lê o conteúdo de um ficheiro de configuração do relay, como
// LoadFile.
func ParseFile(raw []byte, defaultRoom string) (Options, error) { return parseFile(raw, defaultRoom) }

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
	parse := func(raw []byte, exists bool) (Options, error) {
		if !exists {
			logf("relay: à espera da configuração em %s", path)
			return Options{}, nil
		}
		o, err := parseFile(raw, defaultRoom)
		if err == nil && !o.Enabled() {
			logf("relay desligado: sem endereço em %s", path)
		}
		return o, err
	}
	active := func(o Options) { logf("relay ativo: %s, sala %q (de %s)", o.URL, o.Room, path) }
	FollowWith(ctx, path, every, parse, active, logf, serve)
}

// FollowWith é o Follow com outra leitura do ficheiro: parse recebe o conteúdo
// sempre que ele muda (nil e exists=false quando o ficheiro não existe) e diz
// que relay vale; com erro, não muda nada. active é chamada quando uma escuta
// nova fica montada. É o que um servidor selado usa: o ficheiro vem cifrado e,
// sem ele, vale o relay do executável.
func FollowWith(ctx context.Context, path string, every time.Duration, parse func(raw []byte, exists bool) (Options, error), active func(Options), logf func(format string, a ...any), serve func(net.Listener)) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var (
		cur  Options
		ln   *Listener
		last []byte // conteúdo já tratado
		had  bool   // o ficheiro existia nessa leitura
		seen bool   // last e had são válidos
		note string // último aviso, para não o repetir a cada leitura
	)
	say := func(format string, a ...any) {
		if msg := fmt.Sprintf(format, a...); msg != note {
			note = msg
			logf("%s", msg)
		}
	}
	apply := func(want Options) {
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
		if err != nil { // parse já validou; não deve acontecer
			say("relay: %v", err)
			cur = Options{}
			return
		}
		ln = l
		if active != nil {
			active(want)
		}
		go serve(l)
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		raw, err := os.ReadFile(path)
		exists := err == nil
		switch {
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			say("relay: não consigo ler %s: %v", path, err)
		case seen && exists == had && bytes.Equal(raw, last):
		default:
			seen, had, last = true, exists, raw
			note = ""
			want, err := parse(raw, exists)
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
