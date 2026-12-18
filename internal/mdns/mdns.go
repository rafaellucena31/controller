// Package mdns anuncia um nome .local na rede local. Responde por mDNS
// (RFC 6762) a quem pergunta pelos endereços desse nome, com os endereços
// da interface que está na rede de quem perguntou. Serve para os COMPILOT
// chegarem ao hub por um nome escolhido, sem saberem o IP.
package mdns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

const (
	port = 5353
	ttl  = 120
	// O bit de cima da classe: «responde em unicast» nas perguntas e
	// «substitui o que tinhas» nas respostas.
	top      = dnsmessage.Class(1 << 15)
	typeNSEC = dnsmessage.Type(47)
)

var group = net.IPv4(224, 0, 0, 251)

// Name valida e normaliza o nome a anunciar: uma só palavra e ".local".
func Name(s string) (string, error) {
	n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "."))
	label, ok := strings.CutSuffix(n, ".local")
	if !ok || label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" ||
		label[0] == '-' || label[len(label)-1] == '-' {
		return "", fmt.Errorf("nome mDNS inválido %q: uma só palavra (letras, algarismos e hífen) seguida de .local, ex.: hub.local", s)
	}
	return n, nil
}

// answer devolve a resposta a uma mensagem mDNS, ou nil se ela não pergunta
// pelos endereços do nome. addr só é chamada quando há resposta a dar e
// devolve o IPv4 e o IPv6 de ligação local (este pode faltar). legacy: a
// pergunta veio de uma porta que não a 5353 (RFC 6762, 6.7) e a resposta
// repete o id e as perguntas, como no DNS normal.
//
// A resposta leva sempre os dois endereços: o pedido nas respostas e o outro
// nos adicionais. O Windows pergunta pelos dois e, sem o IPv6, espera um
// segundo inteiro antes de devolver o IPv4.
func answer(name string, query []byte, legacy bool, addr func() (ip4, ip6 net.IP)) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(query)
	if err != nil || h.Response || h.OpCode != 0 {
		return nil
	}
	var want4, want6 bool
	var asked []dnsmessage.Question
	for {
		q, err := p.Question()
		if err == dnsmessage.ErrSectionDone {
			break
		}
		if err != nil {
			return nil
		}
		class := q.Class &^ top
		if class != dnsmessage.ClassINET && class != dnsmessage.ClassANY ||
			!strings.EqualFold(strings.TrimSuffix(q.Name.String(), "."), name) {
			continue
		}
		switch q.Type {
		case dnsmessage.TypeA:
			want4 = true
		case dnsmessage.TypeAAAA:
			want6 = true
		case dnsmessage.TypeALL:
			want4, want6 = true, true
		default:
			continue
		}
		q.Class = class
		asked = append(asked, q)
	}
	if !want4 && !want6 {
		return nil
	}
	ip4, ip6 := addr()
	if ip4 = ip4.To4(); ip4 == nil {
		return nil
	}

	out := dnsmessage.Header{Response: true, Authoritative: true}
	hdr := dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(name + "."), Class: dnsmessage.ClassINET | top, TTL: ttl}
	if legacy {
		out.ID = h.ID
		hdr.Class, hdr.TTL = dnsmessage.ClassINET, 10
	}
	b := dnsmessage.NewBuilder(nil, out)
	b.EnableCompression()
	if legacy {
		if b.StartQuestions() != nil {
			return nil
		}
		for _, q := range asked {
			if b.Question(q) != nil {
				return nil
			}
		}
	}
	add4 := func() error {
		var a dnsmessage.AResource
		copy(a.A[:], ip4)
		return b.AResource(hdr, a)
	}
	add6 := func() error {
		if ip6 = ip6.To16(); ip6 == nil || ip6.To4() != nil {
			// NSEC: o nome só tem IPv4 (tipo 1 no mapa de tipos).
			return b.UnknownResource(hdr, dnsmessage.UnknownResource{Type: typeNSEC, Data: append(wire(name), 0, 1, 0x40)})
		}
		var a dnsmessage.AAAAResource
		copy(a.AAAA[:], ip6)
		return b.AAAAResource(hdr, a)
	}
	var answers, extra []func() error
	for _, r := range []struct {
		want bool
		add  func() error
	}{{want4, add4}, {want6, add6}} {
		if r.want {
			answers = append(answers, r.add)
		} else {
			extra = append(extra, r.add)
		}
	}
	if b.StartAnswers() != nil {
		return nil
	}
	for _, add := range answers {
		if add() != nil {
			return nil
		}
	}
	if len(extra) > 0 && b.StartAdditionals() != nil {
		return nil
	}
	for _, add := range extra {
		if add() != nil {
			return nil
		}
	}
	msg, err := b.Finish()
	if err != nil {
		return nil
	}
	return msg
}

// wire é o nome no formato do DNS, sem compressão.
func wire(name string) []byte {
	var out []byte
	for _, label := range strings.Split(name, ".") {
		out = append(out, byte(len(label)))
		out = append(out, label...)
	}
	return append(out, 0)
}

// local devolve a interface desta máquina que está na rede de src, com o
// IPv4 dela e o IPv6 de ligação local (nil se não tiver).
func local(src net.IP) (ifi *net.Interface, ip4, ip6 net.IP) {
	ifs, _ := net.Interfaces()
	for i := range ifs {
		addrs, _ := ifs[i].Addrs()
		ip4, ip6 = nil, nil
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if v4 := n.IP.To4(); v4 != nil {
				if ip4 == nil && n.Contains(src) {
					ip4 = v4
				}
			} else if ip6 == nil && n.IP.IsLinkLocalUnicast() {
				ip6 = n.IP
			}
		}
		if ip4 != nil {
			return &ifs[i], ip4, ip6
		}
	}
	return nil, nil, nil
}

// Serve anuncia o nome até ctx terminar. Partilha a porta 5353 com quem já
// responde por mDNS nesta máquina (o próprio sistema).
func Serve(ctx context.Context, name string, logf func(string, ...any)) error {
	name, err := Name(name)
	if err != nil {
		return err
	}
	conn, err := net.ListenMulticastUDP("udp4", nil, &net.UDPAddr{IP: group, Port: port})
	if err != nil {
		return err
	}
	defer conn.Close()
	p := ipv4.NewPacketConn(conn)
	// As interfaces mudam (Wi-Fi, cabo, VPN): voltar a juntar-se ao grupo
	// em todas, de tempos a tempos. Repetir numa já junta não faz mal.
	join := func() {
		ifs, _ := net.Interfaces()
		for i := range ifs {
			const want = net.FlagUp | net.FlagMulticast
			if ifs[i].Flags&want == want && ifs[i].Flags&net.FlagLoopback == 0 {
				p.JoinGroup(&ifs[i], &net.UDPAddr{IP: group})
			}
		}
	}
	join()
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				conn.Close()
				return
			case <-t.C:
				join()
			}
		}
	}()
	logf("mDNS: a anunciar %s na rede local", name)
	buf := make([]byte, 9000)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			// No Windows, um envio recusado pelo destino aparece aqui.
			time.Sleep(100 * time.Millisecond)
			continue
		}
		var ifi *net.Interface
		legacy := src.Port != port
		msg := answer(name, buf[:n], legacy, func() (ip4, ip6 net.IP) {
			ifi, ip4, ip6 = local(src.IP)
			return ip4, ip6
		})
		if msg == nil {
			continue
		}
		if legacy {
			conn.WriteToUDP(msg, src)
			continue
		}
		p.SetMulticastInterface(ifi)
		conn.WriteToUDP(msg, &net.UDPAddr{IP: group, Port: port})
	}
}
