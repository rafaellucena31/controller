package tunnelwire

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/secure"
)

// slowConn atrasa a escrita número slowAt (para um prazo passar a meio de
// uma mensagem do canal).
type slowConn struct {
	net.Conn
	n      atomic.Int32
	slowAt int32
}

func (c *slowConn) Write(p []byte) (int, error) {
	if c.n.Add(1) == c.slowAt {
		time.Sleep(300 * time.Millisecond)
	}
	return c.Conn.Write(p)
}

// pair liga duas Conn por um pipe; a escrita de a passa por slow.
func pair(t *testing.T, slowAt int32) (*Conn, *Conn, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	sa := &slowConn{Conn: a, slowAt: slowAt}
	psk := Key("um-token-qualquer-para-o-teste-0123456789")
	ch := make(chan *secure.Conn, 1)
	go func() {
		sc, err := secure.Server(b, psk)
		if err != nil {
			b.Close()
		}
		ch <- sc
	}()
	sc, err := secure.Client(sa, psk)
	if err != nil {
		t.Fatal(err)
	}
	other := <-ch
	if other == nil {
		t.Fatal("handshake")
	}
	sa.n.Store(0)
	ca, cb := NewConn(sc, sa, nil), NewConn(other, b, nil)
	t.Cleanup(func() { ca.Close(); cb.Close() })
	return ca, cb, b
}

// TestConnReadDeadline: um prazo de leitura que passa a meio de uma
// mensagem não estraga nada: prolonga-se e a mensagem chega inteira.
func TestConnReadDeadline(t *testing.T) {
	a, b, _ := pair(t, 2)                                   // a 2.ª escrita (o 2.º registo) atrasa
	msg := bytes.Repeat([]byte("0123456789abcdef"), 12<<10) // 192 KiB: vários registos
	go a.Write(msg)
	b.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	buf := make([]byte, len(msg))
	n, err := io.ReadFull(b, buf)
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("prazo: %d %v", n, err)
	}
	b.SetReadDeadline(time.Time{})
	if _, err := io.ReadFull(b, buf[n:]); err != nil || !bytes.Equal(buf, msg) {
		t.Fatalf("depois do prazo: %v", err)
	}
	// Um prazo já passado solta logo; tirá-lo deixa ler outra vez.
	b.SetReadDeadline(time.Now().Add(-time.Second))
	if _, err := b.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("prazo passado: %v", err)
	}
	b.SetDeadline(time.Time{})
	go a.Write([]byte("fim"))
	if n, err := b.Read(buf); err != nil || string(buf[:n]) != "fim" {
		t.Fatalf("fim: %q %v", buf[:n], err)
	}
}

// TestConnConcurrentWrites: várias escritas grandes ao mesmo tempo não se
// misturam: cada uma chega inteira, seguida.
func TestConnConcurrentWrites(t *testing.T) {
	a, b, _ := pair(t, 0)
	const writers, size = 8, 6*Chunk + 5
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			<-start
			a.Write(bytes.Repeat([]byte{byte('a' + i)}, size))
		})
	}
	close(start)
	got := make([]byte, writers*size)
	b.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(b, got); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	seen := map[byte]bool{}
	for off := 0; off < len(got); off += size {
		c := got[off]
		if seen[c] || !bytes.Equal(got[off:off+size], bytes.Repeat([]byte{c}, size)) {
			t.Fatalf("as escritas misturaram-se (no byte %d)", off)
		}
		seen[c] = true
	}
}

// TestConnWriteErrorSticks: depois de uma escrita falhar (a meio de uma
// mensagem do canal), a Conn fecha e as escritas seguintes dão o mesmo
// erro.
func TestConnWriteErrorSticks(t *testing.T) {
	a, _, _ := pair(t, 0)
	a.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
	_, err := a.Write(make([]byte, 3*Chunk)) // ninguém lê do outro lado
	if err == nil {
		t.Fatal("escrita sem prazo")
	}
	a.SetWriteDeadline(time.Time{})
	if _, err2 := a.Write([]byte("x")); !errors.Is(err2, err) && err2.Error() != err.Error() {
		t.Fatalf("segunda escrita: %v (primeira: %v)", err2, err)
	}
	if _, err := a.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("leitura depois do fecho: %v", err)
	}
}

// TestConnEOF: o fim da outra ponta chega depois dos dados.
func TestConnEOF(t *testing.T) {
	a, b, braw := pair(t, 0)
	go func() {
		b.Write([]byte("últimos"))
		braw.Close()
	}()
	a.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, err := io.ReadAll(a)
	if string(got) != "últimos" || (err != nil && !errors.Is(err, io.ErrClosedPipe)) {
		t.Fatalf("%q %v", got, err)
	}
}

func TestPacket(t *testing.T) {
	h := Head{ID: 3, Method: "GET", Path: "/x", Max: 10}
	p, err := Encode(h, []byte("corpo"))
	if err != nil {
		t.Fatal(err)
	}
	g, body, err := Decode(p)
	if err != nil || g.ID != 3 || g.Max != 10 || string(body) != "corpo" {
		t.Fatalf("%+v %q %v", g, body, err)
	}
	hb, _ := EncodeHead(h)
	if !bytes.Equal(append(hb, "corpo"...), p) {
		t.Fatal("EncodeHead + corpo não é o pacote")
	}
}
