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
	HubAddr  string // host:porta; vazio = pelo relay
	// Relay dá o relay em cada tentativa (o ficheiro de configuração pode mudar).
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
)

var errOldHub = errors.New("este hub ainda não aceita o ecrã pelo controller-server: falta atualizá-lo")

// Serve mantém o ecrã oferecido ao hub até ctx acabar.
func Serve(ctx context.Context, cfg Config) {
	wait, last := retryMin, ""
	for ctx.Err() == nil {
		start := time.Now()
		err := once(ctx, cfg)
		if ctx.Err() != nil {
			return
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

func dial(ctx context.Context, cfg Config) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if cfg.HubAddr != "" {
		return (&net.Dialer{}).DialContext(ctx, "tcp", cfg.HubAddr)
	}
	o, err := cfg.Relay()
	if err != nil {
		return nil, err
	}
	if err := o.Validate(); err != nil {
		return nil, err
	}
	return relay.Dial(ctx, o)
}

// once liga-se, oferece o ecrã e serve os pedidos até a ligação cair.
func once(ctx context.Context, cfg Config) error {
	c, err := dial(ctx, cfg)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(15 * time.Second))
	sc, err := secure.Client(c, cfg.PSK)
	if err != nil {
		return fmt.Errorf("autenticação no hub falhou: %w", err)
	}
	c.SetDeadline(time.Time{})

	lc := link.New(sc)
	for _, m := range []string{"screen.start", "screen.frame", "screen.input", "screen.stop"} {
		lc.Handle(m, func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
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
		return err
	}
	json.Unmarshal(b, &info)
	if !has(info.Features, Feature) {
		return errOldHub
	}
	if err := call("hub.hello", map[string]string{"instance": cfg.Instance}); err != nil {
		return err
	}
	if err := call("screen.offer", map[string]string{"host": cfg.Host}); err != nil {
		return err
	}
	cfg.Logf("ecrã: ligado ao hub; os dispositivos da mesma instância podem ver e controlar o ecrã desta máquina")

	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-done:
			if err == nil {
				err = errors.New("a ligação fechou")
			}
			return err
		case <-t.C:
			if err := call("hub.ping", struct{}{}); err != nil {
				return fmt.Errorf("o hub deixou de responder: %w", err)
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
