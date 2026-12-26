package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"

	"app/internal/config"
	"app/internal/desk"
	"app/internal/relay"
	"app/internal/secure"
)

// validInstance é a regra do hub para o código da instância.
var validInstance = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// screenOptions são as opções de --screen.
type screenOptions struct {
	instance, pwFile, room, hub string
	password                    string // a password do link já lida (executável selado); senão vem de pwFile
	relay                       relay.Options
	relayFile                   string
	relayNow                    func() relay.Options // o relay em uso (executável selado); senão relay ou relayFile
	login                       bool                 // também o ecrã bloqueado e o de início de sessão
	private                     bool                 // o executável é selado: os utilizadores não o podem ler
}

// startScreen oferece o ecrã desta máquina ao hub (ver internal/desk).
func startScreen(o screenOptions, lg *log.Logger) (stop func(), err error) {
	if !validInstance.MatchString(o.instance) {
		return nil, errors.New("falta --screen-instance, com o código da instância")
	}
	if o.pwFile == "" && o.password == "" {
		return nil, errors.New("falta --screen-password-file, com a password do link do hub")
	}
	if o.hub == "" && !o.relay.Enabled() && o.relayFile == "" && o.relayNow == nil {
		return nil, errors.New("falta por onde chegar ao hub: --relay-config, --relay ou --screen-hub")
	}
	pw := o.password
	if pw == "" {
		var err error
		if pw, err = config.LoadPassword(o.pwFile, func(w string) { lg.Printf("AVISO: %s", w) }); err != nil {
			return nil, err
		}
	}
	call, end, err := desk.Local(lg.Printf, o.login, o.private)
	if err != nil {
		return nil, err
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("nome da máquina: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	lg.Printf("AVISO: ecrã ligado: os dispositivos com a password do link e o código da instância podem ver e controlar o ecrã desta máquina")
	if o.login {
		lg.Printf("AVISO: --screen-login: também com a máquina bloqueada ou sem ninguém (quem entra continua a precisar da password do Windows)")
	}
	cfg := desk.Config{
		PSK: secure.DeriveKey(pw), Instance: o.instance, Host: host, HubAddr: o.hub,
		Call: call, Lost: end, Logf: lg.Printf,
	}
	// Com --screen-hub e um relay, o relay fica de reserva: serve quando o hub
	// não está ao alcance (a máquina saiu da rede dele).
	if o.relayNow != nil || o.relay.Enabled() || o.relayFile != "" {
		cfg.Relay = func() (relay.Options, error) {
			if o.relayNow != nil {
				r := o.relayNow()
				if !r.Enabled() {
					return r, errors.New("não há relay configurado")
				}
				r.Room = o.room
				return r, nil
			}
			r := o.relay
			if !r.Enabled() {
				var err error
				if r, err = relay.LoadFile(o.relayFile, o.room); err != nil {
					return r, err
				}
				if !r.Enabled() {
					return r, errors.New("ainda não há relay configurado em " + o.relayFile)
				}
			}
			r.Room = o.room
			return r, nil
		}
	}
	go desk.Serve(ctx, cfg)
	return func() { cancel(); end() }, nil
}
