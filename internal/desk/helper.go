package desk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"app/internal/screen"
)

// HelperFlag é o argumento que põe o executável a fazer de ajudante.
const HelperFlag = "--screen-helper"

// LoginFlag é o do ajudante do ecrã bloqueado e do início de sessão.
const LoginFlag = "--screen-helper-login"

// Os pedidos entre o servidor e o ajudante: um JSON por linha, nos dois
// sentidos. Uma imagem pode esperar por uma mudança do ecrã, e entretanto o
// rato tem de andar: os pedidos correm em paralelo e respondem fora de ordem.
type pipeCall struct {
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Data   json.RawMessage `json:"data"`
}

type pipeReply struct {
	ID   uint64          `json:"id"`
	Data json.RawMessage `json:"data,omitempty"`
	// Raw é uma resposta que não é JSON (uma imagem em bruto, ver
	// screen.EncodeRaw): vai à parte, em vez de Data.
	Raw   []byte `json:"raw,omitempty"`
	Error string `json:"error,omitempty"`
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
			} else if screen.IsRaw(data) {
				r.Raw = data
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
	at   place
	in   io.WriteCloser
	out  io.ReadCloser
	kill func()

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

// quiet diz se há mais de d que ninguém lhe pede nada.
func (p *proc) quiet(d time.Duration) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Since(p.used) > d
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
		if r.Raw != nil {
			return r.Raw, nil
		}
		return r.Data, nil
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.wait, id)
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

// place é onde está o ecrã que se mostra: a sessão do Windows e, com login, o
// ecrã bloqueado ou o de início de sessão, a que só o SYSTEM chega.
type place struct {
	session uint32
	login   bool
}

// Remote responde aos pedidos screen.* através de um ajudante, que só existe
// enquanto alguém vê o ecrã. Se a máquina se bloqueia ou alguém entra a meio, a
// sessão de quem está a ver passa para o ajudante certo sem se notar.
type Remote struct {
	Logf func(format string, args ...any)
	// where diz onde está agora o ecrã, e launch lança lá o ajudante.
	where  func() (place, error)
	launch func(place) (*proc, error)
	idle   time.Duration // quanto o ajudante fica sem pedidos

	mu     sync.Mutex
	p      *proc
	viewer json.RawMessage // o nome de quem está a ver, para o ajudante seguinte
	shown  string          // o id da sessão, tal como quem está a ver o conhece
	inner  string          // o id dela no ajudante de agora
	moves  atomic.Int64    // quantas vezes se trocou de ajudante
}

// oldProc é quanto o ajudante anterior ainda dura depois da troca, para
// acabar o pedido que tivesse a meio.
const oldProc = 4 * time.Second

// switchWait é quanto se insiste a passar para o outro ajudante: enquanto se
// entra ou se bloqueia, o ecrã pode não se deixar copiar por um instante.
var switchWait = 12 * time.Second

const retryPause = 300 * time.Millisecond

func (r *Remote) spawn(at place) (*proc, error) {
	p, err := r.launch(at)
	if err != nil {
		r.Logf("ecrã: não foi possível lançar o ajudante na sessão %d (início de sessão: %v): %v", at.session, at.login, err)
		return nil, errors.New("não foi possível chegar ao ecrã desta máquina (ver o registo do controller-server)")
	}
	p.at, p.wait, p.used = at, map[uint64]chan pipeReply{}, time.Now()
	go p.read()
	go r.reap(p)
	if at.login {
		r.Logf("ecrã: a mostrar o ecrã bloqueado ou de início de sessão (sessão %d)", at.session)
	}
	return p, nil
}

type startReply struct {
	Session string `json:"session"`
}

// start abre a sessão de quem quer ver.
func (r *Remote) start(ctx context.Context, data []byte) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, err := r.where()
	if err != nil {
		return nil, err
	}
	if r.p != nil && (r.p.at != at || !r.p.alive()) {
		r.p.close()
		r.p = nil
	}
	if r.p == nil {
		if r.p, err = r.spawn(at); err != nil {
			return nil, err
		}
	}
	out, err := r.p.call(ctx, "screen.start", data)
	if err != nil {
		return nil, err
	}
	var v struct {
		Viewer json.RawMessage `json:"viewer"`
	}
	json.Unmarshal(data, &v)
	var s startReply
	json.Unmarshal(out, &s)
	r.viewer, r.shown, r.inner = v.Viewer, s.Session, s.Session
	r.Logf("ecrã: %s começou a ver", v.Viewer)
	return out, nil
}

// follow devolve o ajudante e o id da sessão nele, depois de trocar de
// ajudante se o ecrã passou para outro sítio, ou se o de lá morreu com a sessão
// do Windows onde estava (acontece ao entrar, quando ela muda). mine diz se o
// pedido é da sessão em curso.
func (r *Remote) follow(ctx context.Context, session string, stop bool, end time.Time) (p *proc, inner string, mine bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.p == nil || session == "" {
		return nil, "", false, screen.ErrOver
	}
	mine = session == r.shown
	if !mine || stop || r.p.quiet(screen.DefaultEnv().Idle) {
		if mine {
			session = r.inner
			if stop {
				r.shown = "" // acabou: uma troca de ajudante já não a reabre
			}
		}
		return r.p, session, false, nil // o ajudante diz porque é que já não vale
	}
	for {
		at, err := r.where()
		if err == nil && at == r.p.at && r.p.alive() {
			return r.p, r.inner, true, nil
		}
		if err == nil {
			if err = r.move(ctx, at); err == nil {
				return r.p, r.inner, true, nil
			}
		}
		if ctx.Err() != nil || time.Now().After(end) {
			r.Logf("ecrã: não foi possível passar para onde o ecrã está agora: %v", err)
			return nil, "", true, err
		}
		time.Sleep(retryPause)
	}
}

func (r *Remote) move(ctx context.Context, at place) error {
	p, err := r.spawn(at)
	if err != nil {
		return err
	}
	req := map[string]json.RawMessage{}
	if len(r.viewer) > 0 {
		req["viewer"] = r.viewer
	}
	data, _ := json.Marshal(req)
	out, err := p.call(ctx, "screen.start", data)
	if err != nil {
		p.close()
		return err
	}
	var s startReply
	if json.Unmarshal(out, &s); s.Session == "" {
		p.close()
		return errHelper
	}
	old := r.p
	time.AfterFunc(oldProc, old.close)
	r.p, r.inner = p, s.Session
	r.moves.Add(1)
	r.Logf("ecrã: a imagem passou para a sessão %d (início de sessão: %v)", at.session, at.login)
	return nil
}

// Call responde a um pedido. Só screen.start abre uma sessão.
func (r *Remote) Call(ctx context.Context, method string, data []byte) ([]byte, error) {
	if method == "screen.start" {
		return r.start(ctx, data)
	}
	var req map[string]json.RawMessage
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, errors.New("pedido mal formado")
	}
	var session string
	json.Unmarshal(req["session"], &session)
	moves, end := r.moves.Load(), time.Now().Add(switchWait)
	for {
		p, inner, mine, err := r.follow(ctx, session, method == "screen.stop", end)
		if err != nil {
			return nil, err
		}
		if method == "screen.input" && r.moves.Load() != moves {
			// Foi escrito para o ecrã de antes: o resto de uma password não
			// pode ir parar a uma janela do ambiente de trabalho.
			return dropped, nil
		}
		req["session"], _ = json.Marshal(inner)
		body, err := json.Marshal(req)
		if err != nil {
			return nil, err
		}
		out, err := p.call(ctx, method, body)
		if err == nil || !mine || ctx.Err() != nil {
			return out, err
		}
		if p.alive() && final(err) {
			return nil, err
		}
		if method != "screen.frame" { // repetir podia escrever duas vezes
			if at, werr := r.where(); !p.alive() || werr != nil || at != p.at {
				return dropped, nil // o ecrã está a mudar: a imagem seguinte já é a nova
			}
			return nil, err
		}
		if time.Now().After(end) {
			r.Logf("ecrã: sem imagem: %v", err)
			return nil, err
		}
		time.Sleep(retryPause)
	}
}

// dropped é a resposta a gestos que não se entregaram por o ecrã ter mudado.
var dropped = []byte(`{"sent":0}`)

// final diz se a sessão acabou mesmo (do ajudante só vem o texto do erro).
func final(err error) bool {
	for _, e := range []error{screen.ErrOver, screen.ErrEnded, screen.ErrIdle, screen.ErrOther} {
		if err.Error() == e.Error() {
			return true
		}
	}
	return false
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
			r.mu.Lock()
			last := r.p == nil || r.p == p
			r.mu.Unlock()
			if last { // senão, foi só trocado por outro
				r.Logf("ecrã: ninguém está a ver")
			}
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
