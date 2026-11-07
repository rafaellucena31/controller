package secure

import (
	"bytes"
	"crypto/rand"
	"errors"
	"net"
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
