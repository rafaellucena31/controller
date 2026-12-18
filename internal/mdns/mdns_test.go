package mdns

import (
	"bytes"
	"net"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func query(t *testing.T, id uint16, qs ...dnsmessage.Question) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: id})
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	for _, q := range qs {
		if err := b.Question(q); err != nil {
			t.Fatal(err)
		}
	}
	msg, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func q(name string, typ dnsmessage.Type, class dnsmessage.Class) dnsmessage.Question {
	return dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: typ, Class: class}
}

var (
	here4 = net.IPv4(192, 168, 68, 109)
	here6 = net.ParseIP("fe80::4cd4:bbb4:3c14:6968")
)

func both() (net.IP, net.IP)    { return here4, here6 }
func only4() (net.IP, net.IP)   { return here4, nil }
func nowhere() (net.IP, net.IP) { return nil, here6 }

func parse(t *testing.T, msg []byte) dnsmessage.Message {
	t.Helper()
	if msg == nil {
		t.Fatal("sem resposta")
	}
	var m dnsmessage.Message
	if err := m.Unpack(msg); err != nil {
		t.Fatal(err)
	}
	return m
}

// kinds diz, por ordem, o que vai numa secção: "A=<ip>", "AAAA=<ip>" ou "NSEC".
func kinds(t *testing.T, rs []dnsmessage.Resource, class dnsmessage.Class, life uint32) []string {
	t.Helper()
	var out []string
	for _, r := range rs {
		if h := r.Header; h.Name.String() != "hub.local." || h.Class != class || h.TTL != life {
			t.Fatalf("cabeçalho do registo errado: %+v", h)
		}
		switch b := r.Body.(type) {
		case *dnsmessage.AResource:
			out = append(out, "A="+net.IP(b.A[:]).String())
		case *dnsmessage.AAAAResource:
			out = append(out, "AAAA="+net.IP(b.AAAA[:]).String())
		case *dnsmessage.UnknownResource:
			// O próprio nome, e um mapa de tipos só com o A (tipo 1).
			if want := append([]byte("\x03hub\x05local\x00"), 0, 1, 0x40); b.Type != typeNSEC || !bytes.Equal(b.Data, want) {
				t.Fatalf("NSEC errado: %d %x", b.Type, b.Data)
			}
			out = append(out, "NSEC")
		default:
			t.Fatalf("registo inesperado: %T", b)
		}
	}
	return out
}

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestName(t *testing.T) {
	for in, want := range map[string]string{"hub.local": "hub.local", " Hub.Local. ": "hub.local", "o-meu-hub2.local": "o-meu-hub2.local"} {
		if got, err := Name(in); err != nil || got != want {
			t.Errorf("Name(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "hub", ".local", "hub.exemplo", "a.b.local", "-hub.local", "hub-.local", "hub_1.local", "olá.local", string(bytes.Repeat([]byte{'a'}, 64)) + ".local"} {
		if got, err := Name(in); err == nil {
			t.Errorf("Name(%q) aceite como %q", in, got)
		}
	}
}

func TestAnswer(t *testing.T) {
	a4, a6 := "A="+here4.String(), "AAAA="+here6.String()
	in := dnsmessage.ClassINET
	for name, c := range map[string]struct {
		qs             []dnsmessage.Question
		addr           func() (net.IP, net.IP)
		answers, extra []string
	}{
		"A":                         {[]dnsmessage.Question{q("hub.local.", dnsmessage.TypeA, in)}, both, []string{a4}, []string{a6}},
		"A em maiúsculas":           {[]dnsmessage.Question{q("HUB.Local.", dnsmessage.TypeA, in)}, both, []string{a4}, []string{a6}},
		"A com resposta em unicast": {[]dnsmessage.Question{q("hub.local.", dnsmessage.TypeA, in|top)}, both, []string{a4}, []string{a6}},
		"A de qualquer classe":      {[]dnsmessage.Question{q("hub.local.", dnsmessage.TypeA, dnsmessage.ClassANY)}, both, []string{a4}, []string{a6}},
		"AAAA":                      {[]dnsmessage.Question{q("hub.local.", dnsmessage.TypeAAAA, in)}, both, []string{a6}, []string{a4}},
		"os dois":                   {[]dnsmessage.Question{q("hub.local.", dnsmessage.TypeA, in), q("hub.local.", dnsmessage.TypeAAAA, in)}, both, []string{a4, a6}, nil},
		"qualquer tipo":             {[]dnsmessage.Question{q("hub.local.", dnsmessage.TypeALL, in)}, both, []string{a4, a6}, nil},
		"entre outras perguntas":    {[]dnsmessage.Question{q("outro.local.", dnsmessage.TypeA, in), q("hub.local.", dnsmessage.TypeA, in)}, both, []string{a4}, []string{a6}},
		"A sem IPv6":                {[]dnsmessage.Question{q("hub.local.", dnsmessage.TypeA, in)}, only4, []string{a4}, []string{"NSEC"}},
		"AAAA sem IPv6":             {[]dnsmessage.Question{q("hub.local.", dnsmessage.TypeAAAA, in)}, only4, []string{"NSEC"}, []string{a4}},
	} {
		m := parse(t, answer("hub.local", query(t, 7, c.qs...), false, c.addr))
		if !m.Response || !m.Authoritative || m.ID != 0 || len(m.Questions) != 0 {
			t.Errorf("%s: cabeçalho errado: %+v", name, m.Header)
		}
		if got := kinds(t, m.Answers, in|top, ttl); !same(got, c.answers) {
			t.Errorf("%s: respostas %v, esperava %v", name, got, c.answers)
		}
		if got := kinds(t, m.Additionals, in|top, ttl); !same(got, c.extra) {
			t.Errorf("%s: adicionais %v, esperava %v", name, got, c.extra)
		}
	}
}

func TestAnswerLegacy(t *testing.T) {
	m := parse(t, answer("hub.local", query(t, 4242, q("hub.local.", dnsmessage.TypeA, dnsmessage.ClassINET|top)), true, both))
	if m.ID != 4242 || len(m.Questions) != 1 || m.Questions[0].Class != dnsmessage.ClassINET || m.Questions[0].Name.String() != "hub.local." {
		t.Fatalf("a resposta em unicast não repete o id e a pergunta: %+v", m)
	}
	if got := kinds(t, m.Answers, dnsmessage.ClassINET, 10); !same(got, []string{"A=" + here4.String()}) {
		t.Fatalf("respostas em unicast: %v", got)
	}
}

func TestAnswerSilent(t *testing.T) {
	called := false
	never := func() (net.IP, net.IP) { called = true; return here4, here6 }
	resp := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true})
	resp.StartQuestions()
	resp.Question(q("hub.local.", dnsmessage.TypeA, dnsmessage.ClassINET))
	isResponse, _ := resp.Finish()
	update := dnsmessage.NewBuilder(nil, dnsmessage.Header{OpCode: 5})
	update.StartQuestions()
	update.Question(q("hub.local.", dnsmessage.TypeA, dnsmessage.ClassINET))
	notQuery, _ := update.Finish()
	for name, msg := range map[string][]byte{
		"outro nome":      query(t, 0, q("outro.local.", dnsmessage.TypeA, dnsmessage.ClassINET)),
		"nome mais longo": query(t, 0, q("x.hub.local.", dnsmessage.TypeA, dnsmessage.ClassINET)),
		"outro tipo":      query(t, 0, q("hub.local.", dnsmessage.TypeTXT, dnsmessage.ClassINET)),
		"outra classe":    query(t, 0, q("hub.local.", dnsmessage.TypeA, dnsmessage.ClassCHAOS)),
		"é uma resposta":  isResponse,
		"não é pergunta":  notQuery,
		"lixo":            {1, 2, 3},
		"vazio":           nil,
	} {
		if got := answer("hub.local", msg, false, never); got != nil || called {
			t.Errorf("%s: respondeu (%x) ou foi ver as interfaces (%v)", name, got, called)
		}
	}
	// Sem IPv4 na rede de quem perguntou, não responde.
	if got := answer("hub.local", query(t, 0, q("hub.local.", dnsmessage.TypeA, dnsmessage.ClassINET)), false, nowhere); got != nil {
		t.Errorf("respondeu sem endereço: %x", got)
	}
}

func TestLocal(t *testing.T) {
	ifs, _ := net.Interfaces()
	for _, ifi := range ifs {
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil {
				continue
			}
			got, ip4, ip6 := local(n.IP)
			if got == nil || !n.Contains(ip4) {
				t.Fatalf("local(%v) = %v, %v", n.IP, got, ip4)
			}
			if ip6 != nil && (ip6.To4() != nil || !ip6.IsLinkLocalUnicast()) {
				t.Fatalf("local(%v): o IPv6 %v não é de ligação local", n.IP, ip6)
			}
		}
	}
	if ifi, ip4, _ := local(net.IPv4(203, 0, 113, 7)); ifi != nil || ip4 != nil {
		t.Skipf("esta máquina tem uma rota direta para 203.0.113.7: %v %v", ifi, ip4)
	}
}
