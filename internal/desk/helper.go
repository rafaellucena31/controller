package desk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"

	"app/internal/screen"
)

// HelperFlag é o argumento que põe o executável a fazer de ajudante.
const HelperFlag = "--screen-helper"

// Os pedidos entre o servidor e o ajudante: um JSON por linha, nos dois
// sentidos. Uma imagem pode esperar por uma mudança do ecrã, e entretanto o
// rato tem de andar: os pedidos correm em paralelo e respondem fora de ordem.
type pipeCall struct {
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Data   json.RawMessage `json:"data"`
}

type pipeReply struct {
	ID    uint64          `json:"id"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
}

// RunHelper é o ajudante: responde aos pedidos que chegam em in até ele fechar
// (o servidor acabou, ou já não precisa dele).
func RunHelper(in io.Reader, out io.Writer, call func(context.Context, string, []byte) ([]byte, error)) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	enc := json.NewEncoder(out)
	dec := json.NewDecoder(in)
	for {
		var c pipeCall
		if dec.Decode(&c) != nil {
			return
		}
		go func() {
			r := pipeReply{ID: c.ID}
			data, err := call(ctx, c.Method, c.Data)
			if err != nil {
				r.Error = err.Error()
			} else {
				r.Data = data
			}
			mu.Lock()
			defer mu.Unlock()
			enc.Encode(r)
		}()
	}
}

// proc é um ajudante a correr.
type proc struct {
	session uint32 // a sessão do Windows onde está
	in      io.WriteCloser
	out     io.ReadCloser
	kill    func()

	mu   sync.Mutex
	next uint64
	wait map[uint64]chan pipeReply
	dead bool
	used time.Time
}

var errHelper = errors.New("o ecrã desta máquina deixou de responder; tenta outra vez")

func (p *proc) read() {
	dec := json.NewDecoder(p.out)
	for {
		var r pipeReply
		if dec.Decode(&r) != nil {
			break
		}
		p.mu.Lock()
		ch := p.wait[r.ID]
		delete(p.wait, r.ID)
		p.mu.Unlock()
		if ch != nil {
			ch <- r
		}
	}
	p.close()
}

func (p *proc) close() {
	p.mu.Lock()
	if p.dead {
		p.mu.Unlock()
		return
	}
	p.dead = true
	for id, ch := range p.wait {
		delete(p.wait, id)
		ch <- pipeReply{Error: errHelper.Error()}
	}
	p.mu.Unlock()
	p.in.Close()
	p.kill()
}

func (p *proc) alive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.dead
}

func (p *proc) call(ctx context.Context, method string, data []byte) ([]byte, error) {
	ch := make(chan pipeReply, 1)
	p.mu.Lock()
	if p.dead {
		p.mu.Unlock()
		return nil, screen.ErrOver
	}
	p.next++
	id := p.next
	p.wait[id] = ch
	p.used = time.Now()
	b, err := json.Marshal(pipeCall{ID: id, Method: method, Data: data})
	if err == nil {
		_, err = p.in.Write(append(b, '\n'))
	}
	p.mu.Unlock()
	if err != nil {
		p.close()
		return nil, errHelper
	}
	select {
	case r := <-ch:
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
		return r.Data, nil
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.wait, id)
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

// Remote responde aos pedidos screen.* através de um ajudante, que só existe
// enquanto alguém vê o ecrã.
type Remote struct {
	Logf func(format string, args ...any)
	// session dá a sessão do Windows de quem está a usar a máquina, e launch
	// lança lá o ajudante.
	session func() (uint32, error)
	launch  func(session uint32) (*proc, error)
	idle    time.Duration // quanto o ajudante fica sem pedidos

	mu sync.Mutex
	p  *proc
}

// Call responde a um pedido. Só screen.start lança o ajudante; se entretanto
// mudou quem está a usar a máquina, começa outro na sessão certa.
func (r *Remote) Call(ctx context.Context, method string, data []byte) ([]byte, error) {
	r.mu.Lock()
	p := r.p
	if method == "screen.start" {
		s, err := r.session()
		if err != nil {
			r.mu.Unlock()
			return nil, err
		}
		if p != nil && (p.session != s || !p.alive()) {
			p.close()
			p = nil
		}
		if p == nil {
			if p, err = r.launch(s); err != nil {
				r.p = nil
				r.mu.Unlock()
				r.Logf("ecrã: não foi possível lançar o ajudante na sessão %d: %v", s, err)
				return nil, errors.New("não foi possível chegar ao ecrã desta máquina (ver o registo do controller-server)")
			}
			p.wait, p.used = map[uint64]chan pipeReply{}, time.Now()
			go p.read()
			go r.reap(p)
		}
		r.p = p
	}
	r.mu.Unlock()
	if p == nil {
		return nil, screen.ErrOver
	}
	out, err := p.call(ctx, method, data)
	if method == "screen.start" && err == nil {
		var v struct {
			Viewer string `json:"viewer"`
		}
		json.Unmarshal(data, &v)
		r.Logf("ecrã: «%s» começou a ver", v.Viewer)
	}
	return out, err
}

// reap acaba com o ajudante quando já ninguém o usa.
func (r *Remote) reap(p *proc) {
	t := time.NewTicker(r.idle / 4)
	defer t.Stop()
	for range t.C {
		p.mu.Lock()
		dead, quiet := p.dead, time.Since(p.used) > r.idle
		p.mu.Unlock()
		if quiet && !dead {
			p.close()
		}
		if dead || quiet {
			r.Logf("ecrã: ninguém está a ver")
			return
		}
	}
}

// Close acaba já com o ajudante (e com a sessão de quem estivesse a ver).
func (r *Remote) Close() {
	r.mu.Lock()
	p := r.p
	r.p = nil
	r.mu.Unlock()
	if p != nil {
		p.close()
	}
}
