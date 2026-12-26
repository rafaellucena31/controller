// Package desk deixa o controller-server mostrar o ecrã da máquina a quem usa
// o hub (a app do tablet), sem COMPILOT aberto:
//
//	app ──► hub ──► controller-server ──► ajudante, na sessão do utilizador ──► ecrã
//
// O servidor corre como SYSTEM na sessão 0, que não tem ecrã. Por isso lança o
// ajudante (o mesmo executável, com --screen-helper) na sessão de quem está a
// usar a máquina e com a conta dessa pessoa, sem privilégios de administrador.
// O ajudante não recebe password nenhuma: só fala com o servidor, por pipes.
//
// Com a máquina bloqueada, ou reiniciada e ainda sem ninguém, o ecrã está num
// sítio a que essa conta não chega. Só com --screen-login, e só nesses dois
// casos, o ajudante corre como SYSTEM; mal alguém entra, volta a ser o normal.
package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"app/internal/link"
	"app/internal/relay"
	"app/internal/secure"
)

// Config diz a que hub se oferece o ecrã, e como.
type Config struct {
	PSK      []byte // chave derivada da password do link
	Instance string // só os dispositivos desta instância veem o ecrã
	Host     string // o nome da máquina na rede: é por ele que o hub a reconhece
	// HubAddr é o hub em host:porta, para a ligação direta (a rede local):
	// tenta-se primeiro e, sem alcance, vai-se pelo relay. Vazio = só o relay.
	HubAddr string
	// Relay dá o relay em cada tentativa (o ficheiro de configuração pode
	// mudar). nil = não há relay: só a ligação direta.
	Relay func() (relay.Options, error)
	// Call responde aos pedidos screen.*.
	Call func(ctx context.Context, method string, data []byte) ([]byte, error)
	// Lost é chamado quando a ligação ao hub cai: ninguém fica a ver.
	Lost func()
	Logf func(format string, args ...any)
}

var (
	retryMin  = 2 * time.Second
	retryMax  = time.Minute
	retryOld  = 10 * time.Minute // o hub ainda não sabe o que é screen.offer
	pingEvery = 30 * time.Second
	pingWait  = 15 * time.Second

	// directWait é quanto se espera pela ligação direta antes de ir ao relay.
	directWait = 3 * time.Second
	// directEvery: ligado pelo relay, de quanto em quanto tempo se vê se o hub
	// já está ao alcance (a máquina voltou para a rede dele).
	directEvery = time.Minute
	// directQuiet: só se troca de caminho sem ninguém a ver o ecrã há este tempo.
	directQuiet = 45 * time.Second

	dialRelay = relay.Dial // variável para os testes
)

var errOldHub = errors.New("este hub ainda não aceita o ecrã pelo controller-server: falta atualizá-lo")

// Serve mantém o ecrã oferecido ao hub até ctx acabar.
func Serve(ctx context.Context, cfg Config) {
	wait, last := retryMin, ""
	var next *secure.Conn // a ligação direta que quem estava no relay já abriu
	for ctx.Err() == nil {
		start := time.Now()
		sc, near := next, next != nil
		next = nil
		var err error
		if sc == nil {
			sc, near, err = dial(ctx, cfg)
		}
		if err == nil {
			next, err = once(ctx, cfg, sc, near)
		}
		if ctx.Err() != nil {
			if next != nil {
				next.Close()
			}
			return
		}
		if next != nil { // troca de caminho: sem espera e sem aviso de avaria
			wait, last = retryMin, ""
			continue
		}
		if msg := err.Error(); msg != last { // uma avaria longa não enche o registo
			cfg.Logf("ecrã: sem ligação ao hub: %v", err)
			last = msg
		}
		if time.Since(start) > time.Minute {
			wait, last = retryMin, ""
		}
		pause := wait
		if errors.Is(err, errOldHub) {
			pause = retryOld
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		wait = min(wait*2, retryMax)
	}
}

// handshake abre o canal cifrado numa ligação já feita.
func handshake(c net.Conn, cfg Config) (*secure.Conn, error) {
	c.SetDeadline(time.Now().Add(15 * time.Second))
	sc, err := secure.Client(c, cfg.PSK)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("autenticação no hub falhou: %w", err)
	}
	c.SetDeadline(time.Time{})
	return sc, nil
}

// direct chega ao hub pela rede local, sem relay.
func direct(ctx context.Context, cfg Config) (*secure.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, directWait)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", cfg.HubAddr)
	if err != nil {
		return nil, err
	}
	return handshake(c, cfg)
}

func viaRelay(ctx context.Context, cfg Config) (*secure.Conn, error) {
	o, err := cfg.Relay()
	if err != nil {
		return nil, err
	}
	if err := o.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, err := dialRelay(ctx, o)
	if err != nil {
		return nil, err
	}
	return handshake(c, cfg)
}

// dial chega ao hub: em direto se ele estiver ao alcance (near), senão pelo
// relay. Um hub que atende mas não aceita a password também leva ao relay: no
// endereço da rede local pode estar outra máquina, noutra rede.
func dial(ctx context.Context, cfg Config) (sc *secure.Conn, near bool, err error) {
	if cfg.HubAddr == "" {
		if cfg.Relay == nil {
			return nil, false, errors.New("sem destino: falta o endereço do hub ou o relay")
		}
		sc, err = viaRelay(ctx, cfg)
		return sc, false, err
	}
	sc, derr := direct(ctx, cfg)
	if derr == nil {
		return sc, true, nil
	}
	if cfg.Relay == nil || ctx.Err() != nil {
		return nil, false, derr
	}
	if sc, err = viaRelay(ctx, cfg); err != nil {
		return nil, false, fmt.Errorf("nem em direto (%v) nem pelo relay: %w", derr, err)
	}
	return sc, false, nil
}

// once oferece o ecrã pela ligação dada e serve os pedidos até ela cair. Se
// veio pelo relay e o hub passa a estar ao alcance, devolve a ligação direta
// já aberta (next), para se continuar por ela.
func once(ctx context.Context, cfg Config, sc *secure.Conn, near bool) (next *secure.Conn, err error) {
	lc := link.New(sc)
	var used atomic.Int64 // o último pedido screen.*, para não trocar de caminho a meio
	for _, m := range []string{"screen.start", "screen.frame", "screen.input", "screen.stop"} {
		lc.Handle(m, func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			used.Store(time.Now().UnixNano())
			defer func() { used.Store(time.Now().UnixNano()) }()
			return cfg.Call(ctx, m, data)
		})
	}
	done := make(chan error, 1)
	go func() { done <- lc.Serve() }()
	defer func() {
		lc.Close()
		if cfg.Lost != nil {
			cfg.Lost()
		}
	}()

	call := func(name string, v any) error {
		b, _ := json.Marshal(v)
		ctx, cancel := context.WithTimeout(ctx, pingWait)
		defer cancel()
		_, err := lc.Call(ctx, name, b, nil)
		return err
	}
	var info struct {
		Features []string `json:"features"`
	}
	ictx, cancel := context.WithTimeout(ctx, 30*time.Second)
	b, err := lc.Call(ictx, "hub.info", nil, nil)
	cancel()
	if err != nil {
		return nil, err
	}
	json.Unmarshal(b, &info)
	if !has(info.Features, Feature) {
		return nil, errOldHub
	}
	if err := call("hub.hello", map[string]string{"instance": cfg.Instance}); err != nil {
		return nil, err
	}
	if err := call("screen.offer", map[string]string{"host": cfg.Host}); err != nil {
		return nil, err
	}
	how := "pelo relay"
	if near {
		how = "em direto"
	}
	cfg.Logf("ecrã: ligado ao hub %s; os dispositivos da mesma instância podem ver e controlar o ecrã desta máquina", how)

	t := time.NewTicker(pingEvery)
	defer t.Stop()
	var probe <-chan time.Time
	if !near && cfg.HubAddr != "" {
		p := time.NewTicker(directEvery)
		defer p.Stop()
		probe = p.C
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err := <-done:
			if err == nil {
				err = errors.New("a ligação fechou")
			}
			return nil, err
		case <-t.C:
			if err := call("hub.ping", struct{}{}); err != nil {
				return nil, fmt.Errorf("o hub deixou de responder: %w", err)
			}
		case <-probe:
			if time.Since(time.Unix(0, used.Load())) < directQuiet {
				continue // alguém está a ver: fica para a volta seguinte
			}
			if sc, err := direct(ctx, cfg); err == nil {
				cfg.Logf("ecrã: o hub voltou a estar ao alcance; a passar para a ligação direta")
				return sc, nil
			}
		}
	}
}

// Feature é o nome com que o hub diz, em hub.info, que aceita screen.offer.
const Feature = "screen.offer"

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
