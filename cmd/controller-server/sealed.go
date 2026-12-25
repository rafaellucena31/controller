package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"app/internal/relay"
	"app/internal/sealed"
	"app/internal/server"
)

// Códigos de saída de --sealed-check, lidos pelo servidor que recebe uma
// atualização, pelo instalador e pelo script de build.
const (
	sealedAbsent  = server.SealedAbsent  // não é um executável selado
	sealedNoShell = server.SealedNoShell // a shell da configuração não existe nesta máquina
	sealedInvalid = server.SealedInvalid // é selado, mas a configuração não abre ou não serve
	sealedOther   = server.SealedOther   // é selado, mas para outra máquina
)

// exit escreve o erro e sai com o código dado, sem caixa de diálogo.
func exit(code int, msg string) {
	fmt.Fprintln(os.Stderr, "erro:", msg)
	os.Exit(code)
}

// sealedArgs diz se um executável selado pode arrancar com estes argumentos.
// Só passam os modos internos: a verificação e a aplicação de uma atualização
// (que a tarefa de atualização lança com o caminho e o nome da tarefa).
func sealedArgs(given []string, positional int) error {
	if positional > 0 {
		return errors.New("executável selado: não aceita argumentos")
	}
	apply := false
	for _, n := range given {
		if n == "apply-update" {
			apply = true
		}
	}
	for _, n := range given {
		switch {
		case n == "sealed-check" && len(given) == 1:
		case apply && (n == "apply-update" || n == "apply-target" || n == "apply-server-task"):
		default:
			return fmt.Errorf("executável selado: não aceita argumentos (--%s); os parâmetros são os do build", n)
		}
	}
	return nil
}

// sameHost diz se esta máquina (have, o nome que o sistema dá) é aquela para
// que o executável foi selado (want). Sem want, serve em qualquer uma. O
// Windows também conhece a máquina pelo nome curto, de 15 caracteres.
func sameHost(have, want string) bool {
	if want == "" || strings.EqualFold(have, want) {
		return true
	}
	return len(want) == 15 && len(have) > 15 && strings.EqualFold(have[:15], want)
}

// applySealed põe os parâmetros selados no lugar das flags. As do relay ficam
// sempre definidas, para não herdarem nada das variáveis de ambiente.
func applySealed(c sealed.Config, set func(name, value string) error) error {
	flags := map[string]string{"relay": "", "relay-pin": ""}
	for n, v := range c.Flags {
		flags[n] = v
	}
	names := make([]string, 0, len(flags))
	for n := range flags {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := set(n, flags[n]); err != nil {
			// Sem o valor: o erro da flag repete-o.
			return fmt.Errorf("executável selado: o valor do parâmetro %q não serve", n)
		}
	}
	return nil
}

// redactor tira do log os valores selados, venham de onde vierem (um erro de
// ligação que repete o endereço do relay, por exemplo). O log escreve uma
// linha inteira de cada vez.
type redactor struct {
	w       io.Writer
	mu      sync.Mutex
	secrets []string
}

// add junta valores a esconder: os do relay recebido depois da instalação.
func (r *redactor) add(values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range values {
		if len(v) < 6 { // como em sealed.Config.Secrets
			continue
		}
		known := false
		for _, s := range r.secrets {
			known = known || s == v
		}
		if !known {
			r.secrets = append(r.secrets, v)
		}
	}
	// Os mais compridos primeiro: um valor pode conter outro.
	sort.SliceStable(r.secrets, func(i, j int) bool { return len(r.secrets[i]) > len(r.secrets[j]) })
}

func (r *redactor) Write(p []byte) (int, error) {
	r.mu.Lock()
	out := p
	for _, s := range r.secrets {
		out = bytes.ReplaceAll(out, []byte(s), []byte("***"))
	}
	r.mu.Unlock()
	if _, err := r.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Ficheiros por onde o COMPILOT desta máquina muda o relay de um servidor
// selado, na pasta que o COMPILOT conhece (app/src/main/main.ts).
const (
	relayPubName = "relay.pub" // o servidor escreve: a chave pública do executável
	// O COMPILOT escreve: o relay novo, cifrado para essa chave. Numa pasta
	// própria, onde só quem usa o COMPILOT pode criar ficheiros.
	relayBoxDir  = "relay"
	relayBoxName = "relay.sealed"
)

func sealedDir() string {
	if runtime.GOOS == "windows" {
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		return filepath.Join(pd, "controller")
	}
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "controller")
}

// relayOverride é o relay de um servidor selado: o do executável, a não ser
// que o COMPILOT tenha entregado outro em relay.sealed. O ficheiro só fica a
// existir enquanto traz um relay diferente do do executável: vazio, igual ou
// de outro build, o servidor apaga-o.
type relayOverride struct {
	seal sealed.Config
	base relay.Options // o relay do executável (pode não ter)
	room string        // a sala de um relay recebido sem sala
	dir  string        // a pasta de sealedDir
	red  *redactor
	logf func(format string, a ...any)

	mu   sync.Mutex
	cur  relay.Options
	used bool   // já houve uma leitura a valer
	from string // a origem dita no log da última vez
}

func newRelayOverride(c sealed.Config, base relay.Options, dir string, red *redactor, logf func(string, ...any)) *relayOverride {
	room := base.Room
	if room == "" {
		room = hostRoom()
	}
	return &relayOverride{seal: c, base: base, room: room, dir: dir, red: red, logf: logf, cur: base}
}

func (r *relayOverride) pubPath() string { return filepath.Join(r.dir, relayPubName) }
func (r *relayOverride) boxPath() string { return filepath.Join(r.dir, relayBoxDir, relayBoxName) }

// publish deixa a chave pública onde o COMPILOT a lê e garante a pasta onde
// ele entrega o relay. Escreve por cima do ficheiro que o instalador criou,
// para lhe manter as permissões.
func (r *relayOverride) publish() error {
	pub, err := r.seal.RelayPublic()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.boxPath()), 0o700); err != nil {
		return err
	}
	if have, err := os.ReadFile(r.pubPath()); err == nil && strings.TrimSpace(string(have)) == pub {
		return nil
	}
	return os.WriteFile(r.pubPath(), []byte(pub+"\n"), 0o644)
}

func sameRelay(a, b relay.Options) bool {
	return a.URL == b.URL && a.Room == b.Room && a.Token == b.Token && a.Pin == b.Pin
}

// parse é a leitura de relay.sealed para relay.FollowWith. Sem ficheiro vale
// o relay do executável: daqui não se desliga o relay. Um ficheiro que não
// traz um relay diferente é apagado; a meio do serviço, um que não abre (pode
// estar a ser escrito) não muda nada.
func (r *relayOverride) parse(raw []byte, exists bool) (relay.Options, error) {
	want, from := r.base, "a do executável"
	if exists {
		r.mu.Lock()
		used := r.used
		r.mu.Unlock()
		drop := ""
		o, err := r.open(raw)
		switch {
		case len(bytes.TrimSpace(raw)) == 0:
			drop = "está vazio"
		case err != nil && used:
			return relay.Options{}, err
		case err != nil:
			drop = err.Error()
		case !o.Enabled():
			drop = "não traz relay"
		case sameRelay(o, r.base):
			drop = "traz o relay do executável"
		default:
			want, from = o, "a recebida do COMPILOT desta máquina"
		}
		if drop != "" {
			if err := os.Remove(r.boxPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
				r.logf("relay: %s %s, mas não o consegui apagar: %v", relayBoxName, drop, err)
			} else {
				r.logf("relay: %s %s: apagado", relayBoxName, drop)
			}
		}
	}
	if !want.Enabled() {
		from = "nenhuma (o executável não traz relay e o COMPILOT não entregou nenhum)"
	}
	r.mu.Lock()
	said := r.from
	r.cur, r.used, r.from = want, true, from
	r.mu.Unlock()
	if from != said {
		r.logf("relay: configuração em uso: %s", from)
	}
	return want, nil
}

// open decifra e valida o relay recebido. Os erros não repetem o conteúdo.
func (r *relayOverride) open(raw []byte) (relay.Options, error) {
	plain, err := r.seal.OpenRelay(raw)
	if err != nil {
		return relay.Options{}, err
	}
	o, err := relay.ParseFile(plain, r.room)
	if err != nil {
		return relay.Options{}, errors.New("abre, mas o conteúdo não serve")
	}
	if o.Enabled() {
		r.red.add(o.URL, o.Room, o.Token, o.Pin)
		if u, err := url.Parse(o.URL); err == nil {
			r.red.add(u.Host, u.Hostname())
		}
	}
	return o, nil
}

// now é o relay em uso neste momento (para o ecrã, que se liga por ele).
func (r *relayOverride) now() relay.Options {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur
}
