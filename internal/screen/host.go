package screen

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// Host serve o ecrã desta máquina a outro dispositivo do mesmo utilizador: os
// pedidos screen.start, screen.frame, screen.input e screen.stop. Há uma
// sessão de cada vez, e acaba sozinha se quem vê se calar. Quem o usa (o agent
// e o hub com --screen) decide antes se o pedido se aceita.
//
// O que se escreve no teclado passa por aqui dentro do pedido: nunca vai para
// o registo.
type Host struct {
	// Env dá as chamadas ao sistema e os prazos, lidos em cada pedido. nil =
	// os verdadeiros (DefaultEnv).
	Env func() Env
	// Logf regista quem começou e quem deixou de ver. nil = nada.
	Logf func(format string, args ...any)
	// OnChange avisa de cada sessão que começa ou acaba. nil = nada.
	OnChange func(Status)

	mu    sync.Mutex
	share *Share
	over  string // a última sessão que acabou, e porquê
	why   error
}

// Env é o que o Host usa do sistema.
type Env struct {
	Supported func() bool
	Capture   func(Options) (*Shot, error)
	Send      func([]Event) error
	Idle      time.Duration // quanto dura a sessão sem pedidos de quem vê
	Poll      time.Duration // entre capturas, enquanto o ecrã não muda
	MaxWait   time.Duration // o máximo que um pedido espera por uma mudança
}

// DefaultEnv são as chamadas verdadeiras e os prazos de omissão.
func DefaultEnv() Env {
	return Env{Supported: Supported, Capture: Capture, Send: Send, Idle: 30 * time.Second, Poll: 80 * time.Millisecond, MaxWait: 2 * time.Second}
}

var (
	ErrOver  = errors.New("a sessão do ecrã acabou")
	ErrEnded = errors.New("a partilha do ecrã foi parada nessa máquina")
	ErrIdle  = errors.New("a sessão do ecrã acabou por falta de uso")
	ErrOther = errors.New("outro dispositivo passou a ver o ecrã desta máquina")
)

// Share é uma sessão de ecrã.
type Share struct {
	id     string
	viewer string
	since  time.Time
	last   time.Time // o último pedido de quem vê
	stop   chan struct{}
}

// Status diz se alguém está a ver o ecrã, e quem.
type Status struct {
	Active bool      `json:"active"`
	Viewer string    `json:"viewer,omitempty"`
	Since  time.Time `json:"since,omitempty"`
}

// Frame é a resposta de screen.frame.
type Frame struct {
	// Changed: o ecrã é outro desde a imagem que quem pede já tem ("have").
	// Sem mudança não vem imagem.
	Changed bool   `json:"changed"`
	Sum     uint32 `json:"sum"`
	Width   int    `json:"width,omitempty"`
	Height  int    `json:"height,omitempty"`
	ScreenW int    `json:"screen_w,omitempty"`
	ScreenH int    `json:"screen_h,omitempty"`
	Data    []byte `json:"data,omitempty"` // JPEG
}

func (h *Host) env() Env {
	if h.Env != nil {
		return h.Env()
	}
	return DefaultEnv()
}

func (h *Host) logf(format string, args ...any) {
	if h.Logf != nil {
		h.Logf(format, args...)
	}
}

func (h *Host) changed() {
	if h.OnChange != nil {
		h.OnChange(h.Status())
	}
}

// Status é o estado agora.
func (h *Host) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.share == nil {
		return Status{}
	}
	return Status{Active: true, Viewer: h.share.viewer, Since: h.share.since}
}

// End acaba a sessão em curso, se for a dada (id vazio = qualquer), e guarda
// porquê, para quem estava a ver receber a razão no pedido seguinte.
func (h *Host) End(id string, why error) bool {
	h.mu.Lock()
	sh := h.share
	if sh == nil || (id != "" && sh.id != id) {
		h.mu.Unlock()
		return false
	}
	h.share = nil
	h.over, h.why = sh.id, why
	h.mu.Unlock()
	close(sh.stop)
	h.logf("ecrã: «%s» deixou de ver (%v)", sh.viewer, why)
	h.changed()
	return true
}

// find devolve a sessão com este id e marca-a como usada agora.
func (h *Host) find(id string) (*Share, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.share != nil && h.share.id == id && id != "" {
		h.share.last = time.Now()
		return h.share, nil
	}
	if id != "" && id == h.over && h.why != nil {
		return nil, h.why
	}
	return nil, ErrOver
}

// Call responde a um pedido screen.*, já aceite por quem o recebeu.
func (h *Host) Call(ctx context.Context, method string, data []byte) ([]byte, error) {
	env := h.env()
	if !env.Supported() {
		return nil, ErrUnsupported
	}
	var req struct {
		Session string  `json:"session"`
		Viewer  string  `json:"viewer"`
		Have    *uint32 `json:"have"`
		Side    int     `json:"side"`
		Quality int     `json:"quality"`
		WaitMS  int     `json:"wait_ms"`
		Events  []Event `json:"events"`
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, errors.New("pedido mal formado")
	}
	switch method {
	case "screen.start":
		return h.start(env, req.Viewer)
	case "screen.stop":
		return json.Marshal(map[string]bool{"stopped": req.Session != "" && h.End(req.Session, ErrOver)})
	case "screen.input":
		if _, err := h.find(req.Session); err != nil {
			return nil, err
		}
		if err := env.Send(req.Events); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]int{"sent": len(req.Events)})
	case "screen.frame":
		sh, err := h.find(req.Session)
		if err != nil {
			return nil, err
		}
		return h.frame(ctx, env, sh, req.Have, Options{Side: req.Side, Quality: req.Quality}, time.Duration(req.WaitMS)*time.Millisecond)
	}
	return nil, errors.New("pedido desconhecido: " + method)
}

func (h *Host) start(env Env, viewer string) ([]byte, error) {
	if viewer == "" {
		viewer = "outro dispositivo"
	}
	// Uma captura já: se o ecrã não se deixa copiar, sabe-se antes de abrir.
	shot, err := env.Capture(Options{Side: MinSide})
	if err != nil {
		return nil, err
	}
	h.End("", ErrOther)
	var b [8]byte
	rand.Read(b[:])
	now := time.Now()
	sh := &Share{id: hex.EncodeToString(b[:]), viewer: viewer, since: now, last: now, stop: make(chan struct{})}
	h.mu.Lock()
	h.share = sh
	h.mu.Unlock()
	h.logf("ecrã: «%s» começou a ver", viewer)
	h.changed()
	go h.watch(sh, env.Idle)
	return json.Marshal(map[string]any{"session": sh.id, "screen_w": shot.ScreenW, "screen_h": shot.ScreenH})
}

// watch acaba a sessão quando quem vê se cala (fechou a app, perdeu a rede).
func (h *Host) watch(sh *Share, idle time.Duration) {
	t := time.NewTicker(idle / 6)
	defer t.Stop()
	for {
		select {
		case <-sh.stop:
			return
		case <-t.C:
			h.mu.Lock()
			quiet := h.share == sh && time.Since(sh.last) > idle
			h.mu.Unlock()
			if quiet {
				h.End(sh.id, ErrIdle)
				return
			}
		}
	}
}

// frame dá a imagem do ecrã. Se for igual à que quem pede já tem, espera por
// uma mudança até wait (um pedido de cada vez faz de relógio: o seguinte só
// vem depois de este chegar, por isso uma rede lenta vê menos imagens em vez
// de as ver atrasadas).
func (h *Host) frame(ctx context.Context, env Env, sh *Share, have *uint32, opt Options, wait time.Duration) ([]byte, error) {
	wait = min(max(wait, 0), env.MaxWait)
	deadline := time.Now().Add(wait)
	for {
		shot, err := env.Capture(opt)
		if err != nil {
			return nil, err
		}
		sum := shot.Sum()
		if have == nil || *have != sum {
			data, err := shot.JPEG(opt.Clean().Quality)
			if err != nil {
				return nil, err
			}
			return json.Marshal(Frame{Changed: true, Sum: sum, Width: shot.Width, Height: shot.Height, ScreenW: shot.ScreenW, ScreenH: shot.ScreenH, Data: data})
		}
		left := time.Until(deadline)
		if left <= 0 {
			return json.Marshal(Frame{Sum: sum})
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-sh.stop:
			_, err := h.find(sh.id)
			return nil, err
		case <-time.After(min(left, env.Poll)):
		}
	}
}
