// Package server aceita ligações cifradas e executa os comandos recebidos.
package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"app/internal/protocol"
	"app/internal/runner"
	"app/internal/secure"
)

// Config define o comportamento do servidor.
type Config struct {
	Addr             string        // endereço de escuta, ex.: 0.0.0.0:5599
	PSK              []byte        // chave derivada da password
	Allow            []*net.IPNet  // vazio = qualquer IP
	MaxConns         int           // ligações simultâneas, incluindo as não autenticadas
	DefaultShell     string        // shell quando o pedido não indica uma; vazio = padrão do SO
	AllowUpdate      bool          // aceita pedidos de atualização do executável
	UpdateTask       string        // nome da tarefa agendada que aplica a atualização
	Sealed           bool          // executável selado: uma atualização só pode ser outro executável selado
	DefaultTimeout   time.Duration // timeout quando o pedido não indica um
	MaxTimeout       time.Duration // teto para o timeout pedido pelo cliente
	MaxOutput        int           // bytes máximos por stream (stdout e stderr)
	MaxFile          int           // bytes máximos numa transferência de ficheiro (get/put)
	IdleTimeout      time.Duration // fecha ligações sem pedidos durante este tempo
	HandshakeTimeout time.Duration
	FailDelay        time.Duration // espera antes de fechar após password errada
	MaxFails         int           // falhas antes do bloqueio
	FailWindow       time.Duration
	Lockout          time.Duration
	Log              *log.Logger
}

func (c *Config) setDefaults() {
	if c.DefaultShell == "" {
		c.DefaultShell = runner.DefaultShell()
	}
	if c.UpdateTask == "" {
		c.UpdateTask = "controller-update"
	}
	if c.MaxConns <= 0 {
		c.MaxConns = 16
	}
	if c.DefaultTimeout <= 0 {
		c.DefaultTimeout = 60 * time.Second
	}
	if c.MaxTimeout <= 0 {
		c.MaxTimeout = time.Hour
	}
	if c.MaxOutput <= 0 {
		c.MaxOutput = 10 << 20
	}
	if c.MaxFile <= 0 {
		c.MaxFile = 40 << 20 // margem sob o limite de 64 MiB da mensagem, com base64
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 10 * time.Minute
	}
	if c.HandshakeTimeout <= 0 {
		c.HandshakeTimeout = 5 * time.Second
	}
	if c.FailDelay < 0 {
		c.FailDelay = 0
	} else if c.FailDelay == 0 {
		c.FailDelay = time.Second
	}
	if c.MaxFails <= 0 {
		c.MaxFails = 5
	}
	if c.FailWindow <= 0 {
		c.FailWindow = 5 * time.Minute
	}
	if c.Lockout <= 0 {
		c.Lockout = 10 * time.Minute
	}
	if c.Log == nil {
		c.Log = log.New(io.Discard, "", 0)
	}
}

// Server é um servidor controller.
type Server struct {
	cfg    Config
	ln     net.Listener
	ctx    context.Context
	cancel context.CancelFunc
	sem    chan struct{}
	guard  *guard
	active atomic.Int64

	mu    sync.Mutex
	conns map[net.Conn]struct{}
	extra []net.Listener // listeners de relay, fechados em Close
	wg    sync.WaitGroup
}

// New cria um servidor. Chame Listen e depois Serve.
func New(cfg Config) *Server {
	cfg.setDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		cfg:    cfg,
		ctx:    ctx,
		cancel: cancel,
		sem:    make(chan struct{}, cfg.MaxConns),
		guard:  newGuard(cfg.MaxFails, cfg.FailWindow, cfg.Lockout),
		conns:  map[net.Conn]struct{}{},
	}
}

// Listen abre a porta.
func (s *Server) Listen() error {
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return err
	}
	s.ln = ln
	return nil
}

// Addr devolve o endereço efetivo de escuta.
func (s *Server) Addr() net.Addr { return s.ln.Addr() }

// Active devolve o número de sessões autenticadas abertas.
func (s *Server) Active() int64 { return s.active.Load() }

// Serve aceita ligações até Close ser chamado.
func (s *Server) Serve() error {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if s.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			s.cfg.Log.Printf("erro no accept: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		s.wg.Add(1)
		go s.handle(c)
	}
}

// Close para de aceitar ligações, mata os comandos em curso e fecha as sessões.
func (s *Server) Close() {
	s.cancel()
	if s.ln != nil {
		s.ln.Close()
	}
	s.mu.Lock()
	for _, ln := range s.extra {
		ln.Close()
	}
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

func (s *Server) track(c net.Conn, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on {
		s.conns[c] = struct{}{}
	} else {
		delete(s.conns, c)
	}
}

func (s *Server) allowed(ip net.IP) bool {
	if len(s.cfg.Allow) == 0 {
		return true
	}
	for _, n := range s.cfg.Allow {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func (s *Server) handle(c net.Conn) {
	defer s.wg.Done()
	defer c.Close()
	lg := s.cfg.Log

	host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
	ip := net.ParseIP(host)
	if ip == nil || !s.allowed(ip) {
		lg.Printf("recusado %s: fora da lista --allow", host)
		return
	}
	if until, locked := s.guard.locked(host); locked {
		lg.Printf("recusado %s: bloqueado até %s", host, until.Format(time.TimeOnly))
		return
	}
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		lg.Printf("recusado %s: limite de %d ligações atingido", host, s.cfg.MaxConns)
		return
	}
	s.session(c, host)
}

// relayHost é a chave usada no log e no bloqueio por password errada para as
// ligações que chegam pelo relay, onde não há IP de origem.
const relayHost = "relay"

// ServeRelay aceita ligações vindas de um relay (ver internal/relay) até Close
// ser chamado ou ln ser fechado (quando a configuração do relay muda). A lista
// --allow não se aplica: o acesso ao relay é controlado pelo token, e a
// password continua a ser exigida no handshake.
func (s *Server) ServeRelay(ln net.Listener) error {
	s.mu.Lock()
	s.extra = append(s.extra, ln)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.extra = slices.DeleteFunc(s.extra, func(l net.Listener) bool { return l == ln })
		s.mu.Unlock()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if s.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			s.cfg.Log.Printf("erro no accept do relay: %v", err)
			time.Sleep(time.Second)
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer c.Close()
			if until, locked := s.guard.locked(relayHost); locked {
				s.cfg.Log.Printf("recusado relay: bloqueado até %s", until.Format(time.TimeOnly))
				return
			}
			select {
			case s.sem <- struct{}{}:
				defer func() { <-s.sem }()
			default:
				s.cfg.Log.Printf("recusado relay: limite de %d ligações atingido", s.cfg.MaxConns)
				return
			}
			s.session(c, relayHost)
		}()
	}
}

// session autentica a ligação e serve os pedidos até ela fechar.
func (s *Server) session(c net.Conn, host string) {
	lg := s.cfg.Log
	s.track(c, true)
	defer s.track(c, false)

	c.SetDeadline(time.Now().Add(s.cfg.HandshakeTimeout))
	sc, err := secure.Server(c, s.cfg.PSK)
	if err != nil {
		if errors.Is(err, secure.ErrAuth) {
			if s.guard.fail(host) {
				lg.Printf("password errada de %s: IP bloqueado por %s", host, s.cfg.Lockout)
			} else {
				lg.Printf("password errada de %s", host)
			}
			select {
			case <-time.After(s.cfg.FailDelay):
			case <-s.ctx.Done():
			}
		} else if !errors.Is(err, io.EOF) {
			lg.Printf("handshake falhou com %s: %v", host, err)
		}
		return
	}
	s.guard.success(host)
	s.active.Add(1)
	defer s.active.Add(-1)
	lg.Printf("sessão aberta: %s", host)
	defer lg.Printf("sessão fechada: %s", host)

	for {
		c.SetDeadline(time.Now().Add(s.cfg.IdleTimeout))
		var req protocol.Request
		if err := protocol.Recv(sc, &req); err != nil {
			if !errors.Is(err, io.EOF) && s.ctx.Err() == nil {
				lg.Printf("leitura de %s falhou: %v", host, err)
			}
			return
		}
		c.SetDeadline(time.Time{}) // o comando pode demorar o que o timeout permitir
		resp := s.process(req, host)
		c.SetWriteDeadline(time.Now().Add(time.Minute))
		if err := protocol.Send(sc, resp); err != nil {
			lg.Printf("envio para %s falhou: %v", host, err)
			return
		}
	}
}

func (s *Server) process(req protocol.Request, host string) protocol.Response {
	resp := protocol.Response{ID: req.ID}
	switch req.Type {
	case protocol.TypeInfo:
		hn, _ := os.Hostname()
		resp.Info = &protocol.Info{
			Hostname: hn, OS: runtime.GOOS, Arch: runtime.GOARCH,
			Shell: s.cfg.DefaultShell, Shells: runner.Shells(), Version: protocol.Version,
		}
		return resp
	case protocol.TypeUpdate:
		return s.handleUpdate(req, host)
	case protocol.TypeGetFile:
		return s.handleGetFile(req, host)
	case protocol.TypePutFile:
		return s.handlePutFile(req, host)
	case "", protocol.TypeExec:
	default:
		resp.ExitCode = -1
		resp.Error = fmt.Sprintf("tipo de pedido desconhecido: %q", req.Type)
		return resp
	}
	shell := req.Shell
	if shell == "" {
		shell = s.cfg.DefaultShell
	}
	shown := req.Command
	if shell == runner.Direct {
		shown = strings.Join(req.Args, " ")
	}

	timeout := s.cfg.DefaultTimeout
	if req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	}
	timeout = min(timeout, s.cfg.MaxTimeout)

	// O runner valida a shell e o comando; os erros voltam em resp.Error.
	spec := runner.Spec{Shell: shell, Command: req.Command, Args: req.Args}
	r := runner.Run(s.ctx, spec, req.Cwd, timeout, s.cfg.MaxOutput)
	resp.Stdout, resp.Stderr = r.Stdout, r.Stderr
	resp.ExitCode = r.ExitCode
	resp.DurationMs = r.Duration.Milliseconds()
	resp.TimedOut = r.TimedOut
	resp.Truncated = r.Truncated
	if r.Err != nil {
		resp.Error = r.Err.Error()
	}
	if r.TimedOut {
		resp.Error = fmt.Sprintf("timeout de %s excedido; processo terminado", timeout)
	}

	if r.Err != nil {
		s.cfg.Log.Printf("exec %s id=%d shell=%s erro=%q cmd=%q", host, req.ID, shell, r.Err, abbreviate(shown, 300))
		return resp
	}
	s.cfg.Log.Printf("exec %s id=%d shell=%s exit=%d dur=%dms timeout=%v cmd=%q",
		host, req.ID, shell, resp.ExitCode, resp.DurationMs, r.TimedOut, abbreviate(shown, 300))
	return resp
}

func abbreviate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// ParseAllow converte "192.168.1.0/24,10.0.0.5" numa lista de redes.
func ParseAllow(spec string) ([]*net.IPNet, error) {
	var nets []*net.IPNet
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if !strings.Contains(item, "/") {
			ip := net.ParseIP(item)
			if ip == nil {
				return nil, fmt.Errorf("IP inválido em --allow: %q", item)
			}
			bits := 128
			if ip.To4() != nil {
				ip, bits = ip.To4(), 32
			}
			nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		_, n, err := net.ParseCIDR(item)
		if err != nil {
			return nil, fmt.Errorf("CIDR inválido em --allow: %q", item)
		}
		nets = append(nets, n)
	}
	return nets, nil
}
