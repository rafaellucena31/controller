// Package link multiplexa pedidos sobre um canal já cifrado (internal/secure).
//
// É um RPC simétrico: qualquer das pontas chama métodos da outra e recebe uma
// resposta, que pode vir em pedaços (streaming) antes do resultado final. É o
// que o COMPILOT precisa — o agent pede "chat.send" ao hub e recebe a resposta
// do Claude pedaço a pedaço; o hub pede "tool.invoke" ao agent e recebe o
// resultado de ler um ficheiro ou correr um teste.
//
// Cada mensagem do canal transporta uma Frame em JSON. As chamadas de cada lado
// têm ids próprios; como o Kind distingue o sentido (um Call de A traz Replies
// de B), os dois espaços de ids nunca colidem.
package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/rafaellucena31/controller/internal/secure"
)

// Kind classifica cada frame.
type Kind uint8

const (
	KindCall   Kind = iota // pedido; espera Stream* e depois End ou Error
	KindStream             // um pedaço da resposta a um Call
	KindEnd                // fim da resposta, com o resultado final opcional em Data
	KindError              // fim da resposta por erro
	KindEvent              // mensagem avulsa, sem resposta
)

// Frame é a unidade trocada no canal.
type Frame struct {
	ID   uint64 `json:"id,omitempty"`
	Kind Kind   `json:"k"`
	Name string `json:"n,omitempty"` // método (Call) ou nome do evento (Event)
	Data []byte `json:"d,omitempty"` // bytes arbitrários (base64 no JSON)
	Err  string `json:"e,omitempty"`
}

// Handler trata um Call recebido. Pode enviar pedaços com stream e devolve o
// resultado final (ou erro). ctx é cancelado se a ligação cair.
type Handler func(ctx context.Context, data []byte, stream func(chunk []byte) error) (result []byte, err error)

// EventHandler trata um Event recebido (sem resposta).
type EventHandler func(data []byte)

// Conn é uma ligação de RPC sobre o canal cifrado.
type Conn struct {
	sc     *secure.Conn
	wmu    sync.Mutex
	ctx    context.Context // cancelado quando a ligação fecha
	cancel context.CancelFunc

	mu       sync.Mutex
	nextID   uint64
	pending  map[uint64]*call
	handlers map[string]Handler
	events   map[string]EventHandler
	closed   bool
	closeErr error
}

type call struct {
	onChunk func([]byte)
	done    chan struct{}
	result  []byte
	err     error
}

// New embrulha um canal cifrado. Chame Serve para processar mensagens.
func New(sc *secure.Conn) *Conn {
	ctx, cancel := context.WithCancel(context.Background())
	return &Conn{
		ctx:      ctx,
		cancel:   cancel,
		sc:       sc,
		pending:  map[uint64]*call{},
		handlers: map[string]Handler{},
		events:   map[string]EventHandler{},
	}
}

// Handle regista o tratador de um método. Chamar antes de Serve.
func (c *Conn) Handle(name string, h Handler) { c.handlers[name] = h }

// OnEvent regista o tratador de um evento. Chamar antes de Serve.
func (c *Conn) OnEvent(name string, h EventHandler) { c.events[name] = h }

var errClosed = errors.New("link: ligação fechada")

// Call chama um método da outra ponta. onChunk, se não for nil, recebe cada
// pedaço enviado pelo tratador remoto antes do resultado final.
func (c *Conn) Call(ctx context.Context, name string, data []byte, onChunk func([]byte)) ([]byte, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, c.closeErr
	}
	c.nextID++
	id := c.nextID
	cl := &call{onChunk: onChunk, done: make(chan struct{})}
	c.pending[id] = cl
	c.mu.Unlock()

	if err := c.write(Frame{ID: id, Kind: KindCall, Name: name, Data: data}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}

	select {
	case <-cl.done:
		return cl.result, cl.err
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

// Emit envia um evento sem esperar resposta.
func (c *Conn) Emit(name string, data []byte) error {
	return c.write(Frame{Kind: KindEvent, Name: name, Data: data})
}

func (c *Conn) write(f Frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.sc.WriteMessage(b)
}

// Serve lê e processa frames até a ligação fechar. Devolve o erro que a fechou.
func (c *Conn) Serve() error {
	for {
		b, err := c.sc.ReadMessage()
		if err != nil {
			c.shutdown(err)
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var f Frame
		if err := json.Unmarshal(b, &f); err != nil {
			continue // frame ilegível: ignora em vez de derrubar a ligação
		}
		c.dispatch(f)
	}
}

func (c *Conn) dispatch(f Frame) {
	switch f.Kind {
	case KindCall:
		go c.serveCall(f)
	case KindEvent:
		if h := c.events[f.Name]; h != nil {
			go h(f.Data)
		}
	case KindStream:
		c.mu.Lock()
		cl := c.pending[f.ID]
		c.mu.Unlock()
		if cl != nil && cl.onChunk != nil {
			cl.onChunk(f.Data)
		}
	case KindEnd, KindError:
		c.mu.Lock()
		cl := c.pending[f.ID]
		delete(c.pending, f.ID)
		c.mu.Unlock()
		if cl != nil {
			if f.Kind == KindError {
				cl.err = errors.New(f.Err)
			} else {
				cl.result = f.Data
			}
			close(cl.done)
		}
	}
}

func (c *Conn) serveCall(f Frame) {
	h := c.handlers[f.Name]
	if h == nil {
		c.write(Frame{ID: f.ID, Kind: KindError, Err: fmt.Sprintf("método desconhecido: %q", f.Name)})
		return
	}
	stream := func(chunk []byte) error {
		return c.write(Frame{ID: f.ID, Kind: KindStream, Data: chunk})
	}
	result, err := h(c.ctx, f.Data, stream)
	if err != nil {
		c.write(Frame{ID: f.ID, Kind: KindError, Err: err.Error()})
		return
	}
	c.write(Frame{ID: f.ID, Kind: KindEnd, Data: result})
}

func (c *Conn) shutdown(err error) {
	c.cancel()
	if err == nil || errors.Is(err, io.EOF) {
		err = errClosed
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.closeErr = err
	pend := c.pending
	c.pending = map[uint64]*call{}
	c.mu.Unlock()
	for _, cl := range pend {
		cl.err = err
		close(cl.done)
	}
}

// Done fecha quando a ligação acaba (por qualquer das pontas).
func (c *Conn) Done() <-chan struct{} { return c.ctx.Done() }

// Close fecha o canal subjacente. Serve devolve logo a seguir.
func (c *Conn) Close() error { return c.sc.Close() }
