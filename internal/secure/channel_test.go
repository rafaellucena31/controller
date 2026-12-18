package secure

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"slices"
	"testing"
)

func pair(t *testing.T, clientPW, serverPW string) (*Conn, *Conn, error, error) {
	t.Helper()
	a, b := net.Pipe()
	type res struct {
		c   *Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := Server(b, DeriveKey(serverPW))
		if err != nil {
			b.Close()
		}
		ch <- res{c, err}
	}()
	cc, cerr := Client(a, DeriveKey(clientPW))
	s := <-ch
	return cc, s.c, cerr, s.err
}

func TestRoundTrip(t *testing.T) {
	c, s, cerr, serr := pair(t, "uma-password-longa", "uma-password-longa")
	if cerr != nil || serr != nil {
		t.Fatalf("handshake: client=%v server=%v", cerr, serr)
	}
	for _, size := range []int{0, 1, maxChunk, maxChunk + 1, 300_000} {
		msg := make([]byte, size)
		rand.Read(msg)
		errc := make(chan error, 1)
		go func() { errc <- c.WriteMessage(msg) }()
		got, err := s.ReadMessage()
		if err != nil || <-errc != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if !bytes.Equal(got, msg) {
			t.Fatalf("size %d: conteúdo diferente", size)
		}
	}
}

func TestWrongPassword(t *testing.T) {
	_, _, cerr, serr := pair(t, "password-errada-123", "uma-password-longa")
	if !errors.Is(serr, ErrAuth) {
		t.Fatalf("servidor devia rejeitar com ErrAuth, veio %v", serr)
	}
	if !errors.Is(cerr, ErrRejected) && !errors.Is(cerr, ErrAuth) {
		t.Fatalf("cliente devia falhar, veio %v", cerr)
	}
}

func TestServerAny(t *testing.T) {
	keys := [][]byte{DeriveKey("chave-a-longa"), DeriveKey("chave-b-longa"), DeriveKey("chave-c-longa")}
	for want, k := range keys {
		a, b := net.Pipe()
		type res struct {
			c   *Conn
			i   int
			err error
		}
		ch := make(chan res, 1)
		go func() { c, i, err := ServerAny(b, keys); ch <- res{c, i, err} }()
		cc, err := Client(a, k)
		s := <-ch
		if err != nil || s.err != nil || s.i != want {
			t.Fatalf("chave %d: cliente %v, servidor %d %v", want, err, s.i, s.err)
		}
		go cc.WriteMessage([]byte("olá"))
		if m, err := s.c.ReadMessage(); err != nil || string(m) != "olá" {
			t.Fatalf("chave %d: %q %v", want, m, err)
		}
		go s.c.WriteMessage([]byte("volta"))
		if m, err := cc.ReadMessage(); err != nil || string(m) != "volta" {
			t.Fatalf("chave %d, volta: %q %v", want, m, err)
		}
		a.Close()
	}
	a, b := net.Pipe()
	go Client(a, DeriveKey("outra-chave-longa"))
	if _, i, err := ServerAny(b, keys); !errors.Is(err, ErrAuth) || i != -1 {
		t.Fatalf("chave desconhecida: %d %v", i, err)
	}
	a.Close()
}

func TestWriteMessageVAndCharge(t *testing.T) {
	c, s, cerr, serr := pair(t, "uma-password-longa", "uma-password-longa")
	if cerr != nil || serr != nil {
		t.Fatal(cerr, serr)
	}
	full := make([]byte, 3*maxChunk+77)
	rand.Read(full)
	cuts := [][]byte{full[:3], full[3:3], full[3 : maxChunk+5], full[maxChunk+5:]}
	before := slices.Clone(cuts)
	wrote := make(chan error, 1)
	go func() { wrote <- c.WriteMessageV(cuts...) }()
	var charged int
	got, err := s.ReadMessageCharged(func(n int) error { charged += n; return nil })
	if err != nil || !bytes.Equal(got, full) {
		t.Fatalf("partes: %v, %d bytes", err, len(got))
	}
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
	for i := range cuts { // as partes de quem chama ficam como estavam
		if len(cuts[i]) != len(before[i]) || (len(cuts[i]) > 0 && &cuts[i][0] != &before[i][0]) {
			t.Fatalf("a parte %d mudou: %d bytes (eram %d)", i, len(cuts[i]), len(before[i]))
		}
	}
	if charged != cap(got) {
		t.Fatalf("descontado %d, capacidade %d", charged, cap(got))
	}
	if cap(got) > 2*len(full) {
		t.Fatalf("capacidade %d para %d bytes", cap(got), len(full))
	}
	go func() { c.WriteMessageV() }()
	if got, err := s.ReadMessage(); err != nil || len(got) != 0 {
		t.Fatalf("vazia: %v %d", err, len(got))
	}
}

// firstWrite deixa passar a primeira escrita (um registo) e fecha a seguir.
type firstWrite struct {
	net.Conn
	n int
}

func (c *firstWrite) Write(p []byte) (int, error) {
	if c.n++; c.n > 1 {
		c.Conn.Close()
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

// TestEOFMidMessage: a ligação que acaba entre os registos de uma mensagem
// dá io.ErrUnexpectedEOF (não um fim limpo); entre mensagens, io.EOF.
func TestEOFMidMessage(t *testing.T) {
	c, s, cerr, serr := pair(t, "uma-password-longa", "uma-password-longa")
	if cerr != nil || serr != nil {
		t.Fatal(cerr, serr)
	}
	c.raw = &firstWrite{Conn: c.raw}
	go c.WriteMessage(make([]byte, 2*maxChunk)) // dois registos: só o primeiro sai
	if _, err := s.ReadMessage(); err != io.ErrUnexpectedEOF {
		t.Fatalf("fim a meio: %v", err)
	}
	c2, s2, _, _ := pair(t, "uma-password-longa", "uma-password-longa")
	go func() { c2.WriteMessage([]byte("x")); c2.raw.Close() }()
	if m, err := s2.ReadMessage(); err != nil || string(m) != "x" {
		t.Fatal(m, err)
	}
	if _, err := s2.ReadMessage(); err != io.EOF {
		t.Fatalf("fim entre mensagens: %v", err)
	}
	// Só o cabeçalho de um registo, e o fim.
	c3, s3, _, _ := pair(t, "uma-password-longa", "uma-password-longa")
	go func() { c3.raw.Write([]byte{0, 40}); c3.raw.Close() }()
	if _, err := s3.ReadMessage(); err != io.ErrUnexpectedEOF {
		t.Fatalf("fim depois do cabeçalho: %v", err)
	}
}

func TestServerAnyLength(t *testing.T) {
	for _, n := range []int{0, 47, 49, 65535} {
		a, b := net.Pipe()
		go func() { defer a.Close(); a.Write([]byte{byte(n >> 8), byte(n)}) }()
		// Uma chave de comprimento inválido denunciaria a entrada no ciclo.
		_, i, err := ServerAny(b, [][]byte{nil})
		b.Close()
		if i != -1 || !errors.Is(err, ErrAuth) {
			t.Fatalf("%d: %d %v", n, i, err)
		}
	}
}
