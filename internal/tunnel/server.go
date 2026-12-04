package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"
)

// Policy decide para onde o túnel pode abrir ligações.
type Policy struct {
	// AllowLocal deixa chegar a endereços privados, de loopback e da rede
	// local do hub. Desligado por omissão: sem isto, quem usa o túnel chegava
	// ao router e às outras máquinas da rede de casa.
	AllowLocal bool
	// BlockedPorts são portas recusadas (por omissão a 25, SMTP).
	BlockedPorts map[int]bool
	// Resolve resolve nomes; nil usa o resolvedor do sistema.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial abre a ligação; nil usa net.Dialer.
	Dial func(ctx context.Context, addr string) (net.Conn, error)
}

// DefaultPolicy é a opção «aberta»: qualquer destino público, nada da rede local.
func DefaultPolicy() Policy {
	return Policy{BlockedPorts: map[int]bool{25: true}}
}

var extraBlocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT: costuma ser a rede do operador
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64: esconde um IPv4 qualquer
	netip.MustParsePrefix("2001:db8::/32"),
}

// PublicAddr diz se ip é um endereço público da internet.
func PublicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() || ip == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return false
	}
	for _, p := range extraBlocked {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// targets resolve addr e devolve os IPs a usar, já verificados, pela ordem do
// DNS. Liga-se a esses IPs e não ao nome, para um DNS que mude de resposta não
// trocar o destino entre a verificação e a ligação.
func (p Policy) targets(ctx context.Context, addr string) ([]string, error) {
	host, portS, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("destino inválido %q", addr)
	}
	port, err := strconv.Atoi(portS)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("porta inválida em %q", addr)
	}
	if p.BlockedPorts[port] {
		return nil, fmt.Errorf("a porta %d está bloqueada no túnel", port)
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		resolve := p.Resolve
		if resolve == nil {
			resolve = func(ctx context.Context, h string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip", h)
			}
		}
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		ips, err = resolve(rctx, host)
		cancel()
		if err != nil || len(ips) == 0 {
			return nil, fmt.Errorf("não consegui resolver %s", host)
		}
	}
	var out []string
	for _, ip := range ips {
		if p.AllowLocal || PublicAddr(ip) {
			out = append(out, net.JoinHostPort(ip.Unmap().String(), portS))
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s está na rede local do hub: recusado", host)
	}
	if len(out) > 6 {
		out = out[:6]
	}
	return out, nil
}

// target devolve o primeiro destino permitido (para os testes).
func (p Policy) target(ctx context.Context, addr string) (string, error) {
	t, err := p.targets(ctx, addr)
	if err != nil {
		return "", err
	}
	return t[0], nil
}

// Stats conta o uso de uma ligação de túnel.
type Stats struct {
	Streams, Refused, Up, Down atomic.Int64
}

// Serve atende uma ligação de túnel já autenticada (depois de Magic) até ela
// fechar, e espera que as ligações abertas acabem (para as contas estarem
// certas). logf recebe as recusas e os erros.
func Serve(ctx context.Context, c MsgConn, p Policy, logf func(string, ...any)) (*Stats, error) {
	sess, err := yamux.Server(&streamConn{c: c}, muxConfig())
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	go func() {
		<-ctx.Done()
		sess.Close()
	}()
	st := &Stats{}
	var wg sync.WaitGroup
	for {
		s, err := sess.AcceptStream()
		if err != nil {
			sess.Close() // fecha as streams abertas: os pipes acabam
			wg.Wait()
			if errors.Is(err, yamux.ErrSessionShutdown) || sess.IsClosed() {
				err = nil
			}
			return st, err
		}
		st.Streams.Add(1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.handle(ctx, s, st, logf)
		}()
	}
}

func (p Policy) handle(ctx context.Context, s *yamux.Stream, st *Stats, logf func(string, ...any)) {
	s.SetReadDeadline(time.Now().Add(15 * time.Second))
	line, err := readLine(s)
	if err != nil {
		s.Close()
		return
	}
	s.SetReadDeadline(time.Time{})
	var req openReq
	if err := json.Unmarshal(line, &req); err != nil || req.Addr == "" {
		writeJSONLine(s, openResp{Error: "pedido inválido"})
		s.Close()
		return
	}
	refuse := func(err error) {
		st.Refused.Add(1)
		logf("túnel: %s: %v", req.Addr, err)
		writeJSONLine(s, openResp{Error: err.Error()})
		s.Close()
	}
	addrs, err := p.targets(ctx, req.Addr)
	if err != nil {
		refuse(err)
		return
	}
	dial := p.Dial
	if dial == nil {
		d := net.Dialer{KeepAlive: 30 * time.Second}
		dial = func(ctx context.Context, a string) (net.Conn, error) { return d.DialContext(ctx, "tcp", a) }
	}
	// Tenta os IPs um a um: um site com vários pode ter algum que não responde.
	per := 25 * time.Second / time.Duration(len(addrs))
	if per < 5*time.Second {
		per = 5 * time.Second
	}
	var out net.Conn
	for _, a := range addrs {
		dctx, cancel := context.WithTimeout(ctx, per)
		out, err = dial(dctx, a)
		cancel()
		if err == nil {
			break
		}
	}
	if err != nil {
		refuse(fmt.Errorf("não consegui ligar: %w", err))
		return
	}
	if err := writeJSONLine(s, openResp{OK: true}); err != nil {
		out.Close()
		s.Close()
		return
	}
	up, down := pipe(s, out)
	st.Up.Add(up)
	st.Down.Add(down)
}
