package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"app/internal/screen"
)

// O ecrã desta máquina visto noutro dispositivo do mesmo utilizador (a app do
// tablet): o hub passa-nos os pedidos screen.* e é aqui que se decide. Só com
// a opção ligada nas Definições, uma sessão de cada vez, sempre com aviso na
// interface (screen.status), e acaba sozinha se quem vê se calar.

var (
	errNoScreen     = errors.New("esta máquina não deixa ver o ecrã a partir de outros dispositivos (Definições do COMPILOT dessa máquina)")
	errScreenOver   = errors.New("a sessão do ecrã acabou")
	errScreenEnded  = errors.New("a partilha do ecrã foi parada nessa máquina")
	errScreenIdle   = errors.New("a sessão do ecrã acabou por falta de uso")
	errScreenOther  = errors.New("outro dispositivo passou a ver o ecrã desta máquina")
	errScreenLinked = errors.New("a máquina perdeu a ligação ao hub: a sessão do ecrã acabou")
	errScreenNoUI   = errors.New("o COMPILOT dessa máquina não tem a janela aberta: sem o aviso no ecrã dela não há partilha")
)

var (
	// As chamadas ao sistema; os testes trocam-nas.
	screenSupported = screen.Supported
	screenCapture   = screen.Capture
	screenSend      = screen.Send

	// screenIdle é quanto tempo a sessão dura sem pedidos de quem vê.
	screenIdle = 30 * time.Second
	// screenPoll é o intervalo entre capturas enquanto o ecrã não muda, e
	// screenMaxWait o máximo que um pedido espera por uma mudança.
	screenPoll    = 80 * time.Millisecond
	screenMaxWait = 2 * time.Second
)

// screenShare é a sessão de ecrã em curso.
type screenShare struct {
	id     string
	viewer string
	since  time.Time
	last   time.Time // o último pedido de quem vê
	stop   chan struct{}
}

// ScreenStatus é o que a interface sabe da partilha do ecrã (screen.status).
type ScreenStatus struct {
	Active bool      `json:"active"`
	Viewer string    `json:"viewer,omitempty"`
	Since  time.Time `json:"since,omitempty"`
}

func (s *Server) screenStatus() ScreenStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.share == nil {
		return ScreenStatus{}
	}
	return ScreenStatus{Active: true, Viewer: s.share.viewer, Since: s.share.since}
}

// endScreen acaba a sessão em curso, se for a dada (id vazio = qualquer), e
// guarda porquê, para quem estava a ver receber a razão no pedido seguinte.
func (s *Server) endScreen(id string, why error) bool {
	s.mu.Lock()
	sh := s.share
	if sh == nil || (id != "" && sh.id != id) {
		s.mu.Unlock()
		return false
	}
	s.share = nil
	s.shareOver, s.shareWhy = sh.id, why
	s.mu.Unlock()
	close(sh.stop)
	s.Log.Printf("ecrã: «%s» deixou de ver (%v)", sh.viewer, why)
	s.broadcast(event("screen.status", s.screenStatus()))
	return true
}

// screenOf devolve a sessão com este id e marca-a como usada agora.
func (s *Server) screenOf(id string) (*screenShare, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.share != nil && s.share.id == id && id != "" {
		s.share.last = time.Now()
		return s.share, nil
	}
	if id != "" && id == s.shareOver && s.shareWhy != nil {
		return nil, s.shareWhy
	}
	return nil, errScreenOver
}

// screenCall responde aos pedidos screen.* que o hub traz de outro dispositivo.
func (s *Server) screenCall(ctx context.Context, method string, data []byte) ([]byte, error) {
	s.mu.Lock()
	allowed := s.Machine != nil && s.Machine.Screen
	blind := s.screenUI && len(s.subs) == 0
	s.mu.Unlock()
	if !allowed {
		return nil, errNoScreen
	}
	if blind {
		return nil, errScreenNoUI
	}
	if !screenSupported() {
		return nil, screen.ErrUnsupported
	}
	var req struct {
		Session string         `json:"session"`
		Viewer  string         `json:"viewer"`
		Have    *uint32        `json:"have"`
		Side    int            `json:"side"`
		Quality int            `json:"quality"`
		WaitMS  int            `json:"wait_ms"`
		Events  []screen.Event `json:"events"`
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, errors.New("pedido mal formado")
	}
	switch method {
	case "screen.start":
		return s.startScreen(req.Viewer)
	case "screen.stop":
		return json.Marshal(map[string]bool{"stopped": req.Session != "" && s.endScreen(req.Session, errScreenOver)})
	case "screen.input":
		if _, err := s.screenOf(req.Session); err != nil {
			return nil, err
		}
		if err := screenSend(req.Events); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]int{"sent": len(req.Events)})
	case "screen.frame":
		sh, err := s.screenOf(req.Session)
		if err != nil {
			return nil, err
		}
		return s.screenFrame(ctx, sh, req.Have, screen.Options{Side: req.Side, Quality: req.Quality}, time.Duration(req.WaitMS)*time.Millisecond)
	}
	return nil, errors.New("pedido desconhecido: " + method)
}

func (s *Server) startScreen(viewer string) ([]byte, error) {
	if viewer == "" {
		viewer = "outro dispositivo"
	}
	// Uma captura já: se o ecrã não se deixa copiar, sabe-se antes de abrir.
	shot, err := screenCapture(screen.Options{Side: screen.MinSide})
	if err != nil {
		return nil, err
	}
	s.endScreen("", errScreenOther)
	var b [8]byte
	rand.Read(b[:])
	now := time.Now()
	sh := &screenShare{id: hex.EncodeToString(b[:]), viewer: viewer, since: now, last: now, stop: make(chan struct{})}
	s.mu.Lock()
	s.share = sh
	s.mu.Unlock()
	s.Log.Printf("ecrã: «%s» começou a ver", viewer)
	s.broadcast(event("screen.status", s.screenStatus()))
	go s.watchScreen(sh)
	return json.Marshal(map[string]any{"session": sh.id, "screen_w": shot.ScreenW, "screen_h": shot.ScreenH})
}

// watchScreen acaba a sessão quando quem vê se cala (fechou a app, perdeu a rede).
func (s *Server) watchScreen(sh *screenShare) {
	t := time.NewTicker(screenIdle / 6)
	defer t.Stop()
	for {
		select {
		case <-sh.stop:
			return
		case <-t.C:
			s.mu.Lock()
			idle := s.share == sh && time.Since(sh.last) > screenIdle
			s.mu.Unlock()
			if idle {
				s.endScreen(sh.id, errScreenIdle)
				return
			}
		}
	}
}

// ScreenFrame é a resposta de screen.frame.
type ScreenFrame struct {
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

// screenFrame dá a imagem do ecrã. Se for igual à que quem pede já tem,
// espera por uma mudança até wait (um pedido de cada vez faz de relógio: o
// seguinte só vem depois de este chegar, por isso uma rede lenta vê menos
// imagens em vez de as ver atrasadas).
func (s *Server) screenFrame(ctx context.Context, sh *screenShare, have *uint32, opt screen.Options, wait time.Duration) ([]byte, error) {
	wait = min(max(wait, 0), screenMaxWait)
	deadline := time.Now().Add(wait)
	for {
		shot, err := screenCapture(opt)
		if err != nil {
			return nil, err
		}
		sum := shot.Sum()
		if have == nil || *have != sum {
			data, err := shot.JPEG(opt.Clean().Quality)
			if err != nil {
				return nil, err
			}
			return json.Marshal(ScreenFrame{Changed: true, Sum: sum, Width: shot.Width, Height: shot.Height, ScreenW: shot.ScreenW, ScreenH: shot.ScreenH, Data: data})
		}
		left := time.Until(deadline)
		if left <= 0 {
			return json.Marshal(ScreenFrame{Sum: sum})
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-sh.stop:
			_, err := s.screenOf(sh.id)
			return nil, err
		case <-time.After(min(left, screenPoll)):
		}
	}
}
