//go:build js && wasm

// cowork-wasm é a parte de baixo da página dos links de coworking: deriva a
// chave, abre o canal cifrado até ao hub (o mesmo Noise do COMPILOT) e fala o
// protocolo do link. A interface, em app/src/cowork, só vê pedidos e respostas.
//
// Fica em globalThis.coworkReady(api) com:
//
//	api.derive(password, segredo)      -> Promise<chave>   (um número, não a chave)
//	api.connect(url, chave)            -> Promise<ligação>
//	ligação.call(método, json, onChunk) -> Promise<json>
//	ligação.close()
//
// A chave nunca passa para o JavaScript: fica aqui, para religar sem voltar a
// pedir a password, e desaparece com a página.
package main

import (
	"context"
	"errors"
	"sync"
	"syscall/js"
	"time"

	"app/internal/link"
	"app/internal/relay"
	"app/internal/secure"
	"app/internal/tunnelwire"
)

// Os erros que a interface distingue vão com um código em error.code.
const (
	codeNoLink   = "sem-link" // ninguém à espera na sala: revogado, ou o hub desligado
	codePassword = "password" // o hub recusou a chave (ou está a obrigar a esperar)
	codeFull     = "cheia"
	codeNetwork  = "rede"
)

type coded struct {
	code string
	msg  string
}

func (e coded) Error() string { return e.msg }

type guestKey struct {
	secret string
	hub    []byte
}

var (
	mu   sync.Mutex
	keys []guestKey
)

func main() {
	api := map[string]any{"derive": js.FuncOf(derive), "connect": js.FuncOf(connect)}
	js.Global().Call("coworkReady", js.ValueOf(api))
	select {}
}

// promise corre fn fora do ciclo de eventos e devolve uma Promise.
func promise(fn func() (any, error)) js.Value {
	var exec js.Func
	exec = js.FuncOf(func(_ js.Value, args []js.Value) any {
		resolve, reject := args[0], args[1]
		go func() {
			defer exec.Release()
			v, err := fn()
			if err != nil {
				e := js.Global().Get("Error").New(err.Error())
				var c coded
				if errors.As(err, &c) {
					e.Set("code", c.code)
				}
				reject.Invoke(e)
				return
			}
			resolve.Invoke(v)
		}()
		return nil
	})
	return js.Global().Get("Promise").New(exec)
}

func derive(_ js.Value, args []js.Value) any {
	password, secret := args[0].String(), args[1].String()
	return promise(func() (any, error) {
		k := secure.DeriveShareKey(password, secret)
		mu.Lock()
		defer mu.Unlock()
		keys = append(keys, guestKey{secret, k})
		return len(keys) - 1, nil
	})
}

func connect(_ js.Value, args []js.Value) any {
	url, n := args[0].String(), args[1].Int()
	return promise(func() (any, error) {
		mu.Lock()
		if n < 0 || n >= len(keys) {
			mu.Unlock()
			return nil, errors.New("chave desconhecida")
		}
		key := keys[n]
		mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		nc, err := relay.DialGuest(ctx, relay.Options{URL: url}, key.secret)
		switch {
		case errors.Is(err, relay.ErrGuestAuth), errors.Is(err, relay.ErrNoListener):
			return nil, coded{codeNoLink, "Este link não está disponível."}
		case errors.Is(err, relay.ErrRoomFull):
			return nil, coded{codeFull, "A sala está cheia. Tenta mais tarde."}
		case err != nil:
			return nil, coded{codeNetwork, "Não consegui chegar ao servidor."}
		}
		nc.SetDeadline(time.Now().Add(15 * time.Second))
		sc, err := secure.Client(nc, key.hub)
		if err != nil {
			nc.Close()
			if errors.Is(err, tunnelwire.ErrDropped) {
				return nil, coded{codeNetwork, "A ligação caiu."}
			}
			return nil, coded{codePassword, "O computador recusou a ligação. Verifica a password ou tenta mais tarde."}
		}
		nc.SetDeadline(time.Time{})
		lc := link.New(sc)
		go func() {
			lc.Serve()
			lc.Close()
		}()
		return js.ValueOf(map[string]any{
			"call":  js.FuncOf(func(_ js.Value, a []js.Value) any { return call(lc, a) }),
			"close": js.FuncOf(func(js.Value, []js.Value) any { go lc.Close(); return nil }),
		}), nil
	})
}

func call(lc *link.Conn, args []js.Value) any {
	method, params := args[0].String(), []byte(args[1].String())
	var onChunk func([]byte)
	if len(args) > 2 && args[2].Type() == js.TypeFunction {
		fn := args[2]
		onChunk = func(b []byte) { fn.Invoke(string(b)) }
	}
	return promise(func() (any, error) {
		out, err := lc.Call(context.Background(), method, params, onChunk)
		if err != nil {
			return nil, err
		}
		return string(out), nil
	})
}
