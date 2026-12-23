package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"app/internal/hub"
	"app/internal/screen"
)

// Esta máquina vista pelo hub (ver internal/hub/machines.go). O COMPILOT
// apresenta-se com um id estável e o nome das definições. Se as definições o
// permitirem, um pedido feito noutro dispositivo (a app móvel) pode usar as
// ferramentas desta máquina: o hub pede um bilhete com machine.grant e é aqui
// que se decide o que ele permite.

var errNoSharing = errors.New("esta máquina não aceita pedidos de outros dispositivos (Definições do COMPILOT)")

// maxVia é quantos bilhetes dados a outros dispositivos ficam em vigor: ao
// passar disso saem os mais antigos.
const maxVia = 64

// setMachine trata ui.machine: guarda a máquina e as pastas dos projetos e,
// com a ligação aberta, volta a apresentar-se ao hub.
func (s *Server) setMachine(params json.RawMessage) error {
	var p struct {
		hub.Machine
		// Folders: a pasta principal de cada projeto nesta máquina. Um pedido
		// de outro dispositivo parte dela (ou da primeira das definições).
		Folders map[string]string `json:"folders"`
		// Root: a pasta por omissão dos projetos sem pasta própria (a primeira
		// das definições).
		Root string `json:"root"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return errors.New("pedido mal formado")
	}
	if p.Kind == "" {
		p.Kind = hub.KindDesktop
	}
	s.mu.Lock()
	var drop []func()
	if p.ID == "" {
		s.Machine = nil
	} else {
		m := p.Machine
		s.Machine = &m
	}
	if s.Machine == nil || s.Machine.Share == "" {
		drop, s.via = s.via, nil // deixou de aceitar: os bilhetes dados acabam já
	}
	screenOff := s.Machine == nil || !s.Machine.Screen
	s.folders, s.defRoot = p.Folders, p.Root
	s.mu.Unlock()
	if screenOff {
		s.screenHost().End("", screen.ErrEnded) // desligado nas Definições: quem via deixa de ver já
	}
	for _, release := range drop {
		release()
	}
	s.helloMachine()
	return nil
}

// helloMachine volta a dizer ao hub quem esta máquina é, se houver ligação.
func (s *Server) helloMachine() {
	s.mu.Lock()
	lc := s.lc
	var m *hub.Machine
	if s.Machine != nil {
		c := *s.Machine
		m = &c
	}
	s.mu.Unlock()
	if lc == nil || m == nil || s.Target.Instance == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := Hello(ctx, lc, s.Target.Instance, m); err != nil {
		s.Log.Printf("o hub não aceitou a máquina: %v", err)
	}
}

// grantMachine responde a machine.grant: emite um bilhete para um pedido do
// projeto feito noutro dispositivo, com o que as definições desta máquina
// permitem (nada, só leitura, ou escrita se o pedido a quiser).
func (s *Server) grantMachine(data []byte) ([]byte, error) {
	var ask struct {
		Project string `json:"project"`
		Session string `json:"session"`
		Write   bool   `json:"write"`
	}
	if err := json.Unmarshal(data, &ask); err != nil {
		return nil, errors.New("pedido mal formado")
	}
	s.mu.Lock()
	share := ""
	if s.Machine != nil {
		share = s.Machine.Share
	}
	root := s.folders[ask.Project]
	if root == "" {
		root = s.defRoot
	}
	s.mu.Unlock()
	if root == "" {
		// Sem interface a dizer as pastas: a primeira das autorizadas.
		if roots := s.roots(); len(roots) > 0 {
			root = roots[0]
		}
	}
	if share == "" {
		return nil, errNoSharing
	}
	write := ask.Write && share == hub.ShareWrite
	grant := func(root string) (string, func(), error) {
		params, _ := json.Marshal(map[string]any{"write": write, "root": root})
		out, release, err := s.scopeChat(params)
		if err != nil {
			return "", nil, err
		}
		var r struct {
			Scope string `json:"scope"`
		}
		json.Unmarshal(out, &r)
		return r.Scope, release, nil
	}
	scope, release, err := grant(root)
	if err != nil && root != "" {
		// A pasta do projeto já não serve (apagada, ou fora das autorizadas):
		// o pedido parte da pasta por omissão.
		scope, release, err = grant("")
	}
	if err != nil {
		return nil, err
	}
	g := hub.MachineGrant{Scope: scope, Write: write && scope != "", TitlePrefix: s.titlePrefix()}
	if scope != "" {
		s.mu.Lock()
		s.via = append(s.via, release)
		var old []func()
		if n := len(s.via) - maxVia; n > 0 {
			old = append(old, s.via[:n]...)
			s.via = append([]func(){}, s.via[n:]...)
		}
		s.mu.Unlock()
		for _, r := range old {
			r()
		}
	}
	s.Log.Printf("bilhete para um pedido de outro dispositivo: projeto=%s escrita=%v", ask.Project, g.Write)
	return json.Marshal(g)
}

// Connect liga ao hub sem esperar pela interface e, se não conseguir, fica a
// tentar como depois de uma queda. Serve a uma máquina sem interface aberta.
func (s *Server) Connect(ctx context.Context) {
	if err := s.connect(ctx); err != nil {
		s.Log.Printf("não ligou ao hub: %v", err)
		s.mu.Lock()
		s.want = true
		s.mu.Unlock()
		s.startRetry(err)
	}
}
