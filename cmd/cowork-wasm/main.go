//go:build js && wasm

// cowork-wasm é a parte de baixo da página dos links de coworking: deriva a
// chave, abre o canal cifrado até ao hub (o mesmo Noise do COMPILOT) e fala o
// protocolo do link. A interface, em app/src/cowork, só vê pedidos e respostas.
//
// Fica em globalThis.coworkReady(api) com:
//
//	api.derive(password, segredo)      -> Promise<chave>   (um número, não a chave)
//	api.connect(url, chave, onClose)   -> Promise<ligação>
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

	"github.com/coder/websocket"

	"github.com/rafaellucena31/controller/internal/link"
	"github.com/rafaellucena31/controller/internal/secure"
)

// Os erros que a interface distingue vão com um código em error.code.
const (
	codeNoLink   = "sem-link" // ninguém à espera na sala: revogado, ou o hub desligado
	codePassword = "password" // o hub recusou a chave (ou está a obrigar a esperar)
	codeNetwork  = "rede"
)

type coded struct {
	code string
	msg  string
}

func (e coded) Error() string { return e.msg }

var (
	mu   sync.Mutex
	keys [][]byte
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
		keys = append(keys, k)
		return len(keys) - 1, nil
	})
}

func connect(_ js.Value, args []js.Value) any {
	url, n, onClose := args[0].String(), args[1].Int(), args[2]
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
		ws, _, err := websocket.Dial(ctx, url, nil)
		if err != nil {
			return nil, coded{codeNetwork, "não consegui chegar ao servidor"}
		}
		ws.SetReadLimit(1 << 20)
		// O relay diz "ready" quando o hub atende do outro lado.
		typ, data, err := ws.Read(ctx)
		if err != nil || typ != websocket.MessageText || string(data) != "ready" {
			ws.CloseNow()
			// No browser o Read não traz o código de fecho: o relay diz por extenso.
			if err == nil && string(data) == "ausente" {
				return nil, coded{codeNoLink, "este link não está disponível"}
			}
			return nil, coded{codeNetwork, "o servidor não respondeu"}
		}
		nc := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
		nc.SetDeadline(time.Now().Add(15 * time.Second))
		sc, err := secure.Client(nc, key)
		if err != nil {
			nc.Close()
			return nil, coded{codePassword, "password errada"}
		}
		nc.SetDeadline(time.Time{})
		lc := link.New(sc)
		go func() {
			lc.Serve()
			ws.CloseNow()
			onClose.Invoke()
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
