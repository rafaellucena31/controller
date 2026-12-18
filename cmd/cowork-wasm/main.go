//go:build js && wasm

// cowork-wasm é a parte de baixo da página dos links de coworking: deriva a
// chave, abre o canal cifrado até ao hub (o mesmo Noise do COMPILOT) e fala o
// protocolo do link. A interface, em app/src/cowork, só vê pedidos e respostas.
//
// Fica em globalThis.coworkReady(api) com:
//
//	api.derive(password, segredo)      -> Promise<chave>   (um número, não a chave)
//	api.connect(url, chave, apresentação, prazoMS) -> Promise<ligação>
//	api.forget(chave)
//	ligação.call(método, json, onChunk) -> Promise<json>
//	ligação.close()
//
// A chave nunca passa para o JavaScript: fica aqui, para religar sem voltar a
// pedir a password, e é eliminada ao sair.
package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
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
	codeNoLink    = "sem-link" // ninguém à espera na sala: revogado, ou o hub desligado
	codePassword  = "password" // fecho sem resposta do hub
	codeAmbiguous = "incerta"
	codeFull      = "cheia"
	codeNetwork   = "rede"
)

type coded struct {
	code string
	msg  string
}

func (e coded) Error() string { return e.msg }

type guestKey struct {
	secret string
	hub    []byte
	cancel context.CancelFunc
	dial   *relay.BrowserDial
	wire   int
	lc     *link.Conn
}

var (
	mu   sync.Mutex
	keys = map[int]*guestKey{}
	next int
	// As duas funções são partilhadas por todas as ligações. Um objeto
	// antigo só tem números e nunca pode usar uma ligação posterior.
	wireCall, wireClose js.Func
)

func main() {
	wireCall = js.FuncOf(func(this js.Value, a []js.Value) any {
		lc := connection(this, false)
		if lc == nil {
			return js.Global().Get("Promise").Call("reject", js.Global().Get("Error").New("A ligação está fechada."))
		}
		return call(lc, a)
	})
	wireClose = js.FuncOf(func(this js.Value, _ []js.Value) any {
		if lc := connection(this, true); lc != nil {
			lc.Close()
		}
		return nil
	})
	api := map[string]any{"derive": js.FuncOf(derive), "connect": js.FuncOf(connect), "forget": js.FuncOf(forget)}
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
		next++
		keys[next] = &guestKey{secret: secret, hub: k}
		return next, nil
	})
}

func connection(this js.Value, closeWire bool) *link.Conn {
	n, id := this.Get("key").Int(), this.Get("id").Int()
	mu.Lock()
	defer mu.Unlock()
	k := keys[n]
	if k == nil || k.wire != id {
		return nil
	}
	lc := k.lc
	if closeWire {
		k.lc = nil
	}
	return lc
}

func forget(_ js.Value, args []js.Value) any {
	n := args[0].Int()
	mu.Lock()
	k := keys[n]
	if k == nil {
		mu.Unlock()
		return nil
	}
	delete(keys, n)
	clear(k.hub)
	k.secret = ""
	cancel, dial, lc := k.cancel, k.dial, k.lc
	mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// pagehide não dá tempo para esperar pela goroutine do RoomEnd.
	if dial != nil {
		dial.Close()
	}
	if lc != nil {
		lc.Close()
	}
	return nil
}

func connect(_ js.Value, args []js.Value) any {
	url, n, hello := args[0].String(), args[1].Int(), args[2].String()
	timeout := time.Duration(args[3].Int()) * time.Millisecond
	return promise(func() (any, error) {
		mu.Lock()
		k := keys[n]
		if k == nil || k.lc != nil || k.cancel != nil {
			mu.Unlock()
			return nil, errors.New("chave desconhecida ou em uso")
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		dial := new(relay.BrowserDial)
		k.cancel, k.dial = cancel, dial
		secret, hub := k.secret, bytes.Clone(k.hub)
		mu.Unlock()
		defer cancel()
		defer clear(hub)
		lc, out, err := open(ctx, dial, url, secret, hub, hello)
		mu.Lock()
		k.cancel = nil
		if err != nil || keys[n] != k {
			// Só uma sessão que já entrou conserva a chave para religar.
			if k.wire == 0 && keys[n] == k {
				delete(keys, n)
				clear(k.hub)
				k.secret = ""
			}
			mu.Unlock()
			if lc != nil {
				lc.Close()
			}
			if err == nil {
				err = context.Canceled
			}
			return nil, err
		}
		next++
		id := next
		k.wire, k.lc = id, lc
		mu.Unlock()
		return js.ValueOf(map[string]any{"id": id, "key": n, "hello": out, "call": wireCall, "close": wireClose}), nil
	})
}

func open(ctx context.Context, dial *relay.BrowserDial, url, secret string, hub []byte, hello string) (*link.Conn, string, error) {
	nc, err := dial.Dial(ctx, url, secret)
	switch {
	case errors.Is(err, relay.ErrGuestAuth):
		return nil, "", coded{codeNoLink, "Link indisponível ou password errada."}
	case errors.Is(err, relay.ErrNoListener):
		return nil, "", coded{codeNoLink, "Este link não está disponível."}
	case errors.Is(err, relay.ErrRoomFull):
		return nil, "", coded{codeFull, "Não há vaga para esta ligação. Tenta mais tarde."}
	case err != nil:
		if dial.Unanswered() {
			return nil, "", coded{codeAmbiguous, "Link indisponível ou password errada."}
		}
		return nil, "", networkError(ctx, err)
	}
	stop := context.AfterFunc(ctx, func() { dial.Close(); nc.Close() })
	defer stop()
	sc, err := secure.Client(nc, hub)
	if err != nil {
		nc.Close()
		if ctx.Err() == nil && (errors.Is(err, secure.ErrRejected) || errors.Is(err, secure.ErrAuth)) {
			return nil, "", coded{codePassword, "Link indisponível ou password errada."}
		}
		// O hub pode ter contado a password antes da queda.
		e := networkError(ctx, err)
		e.code = codeAmbiguous
		return nil, "", e
	}
	lc := link.New(sc)
	go func() { lc.Serve(); lc.Close() }()
	out, err := lc.Call(ctx, "guest.hello", []byte(hello), nil)
	if !stop() || ctx.Err() != nil || err != nil {
		lc.Close()
		if ctx.Err() != nil || errors.Is(err, tunnelwire.ErrDropped) || errors.Is(err, net.ErrClosed) {
			return nil, "", networkError(ctx, err)
		}
		select {
		case <-lc.Done():
			return nil, "", coded{codeNetwork, "A ligação caiu."}
		default:
			return nil, "", err
		}
	}
	return lc, string(out), nil
}

func networkError(ctx context.Context, err error) coded {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return coded{codeNetwork, "O servidor não respondeu a tempo."}
	}
	if errors.Is(err, tunnelwire.ErrDropped) || errors.Is(err, net.ErrClosed) {
		return coded{codeNetwork, "A ligação caiu."}
	}
	return coded{codeNetwork, "Não consegui chegar ao servidor."}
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
