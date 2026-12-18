package tunnelwire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rafaellucena31/controller/internal/secure"
)

// slowConn parte a escrita número slowAt (um registo do canal) a meio do
// cabeçalho, e atrasa o resto: o prazo passa com o registo por acabar.
type slowConn struct {
	net.Conn
	n         atomic.Int32
	slowAt    int32
	onWrite   func() error
	closeWait time.Duration // Close demora tanto (um fecho limpo lento)
}

func (c *slowConn) Close() error {
	time.Sleep(c.closeWait)
	return c.Conn.Close()
}

func (c *slowConn) Write(p []byte) (int, error) {
	if c.onWrite != nil {
		return 0, c.onWrite()
	}
	if c.n.Add(1) != c.slowAt || len(p) < 2 {
		return c.Conn.Write(p)
	}
	n, err := c.Conn.Write(p[:1]) // um byte do cabeçalho do registo
	if err != nil {
		return n, err
	}
	time.Sleep(300 * time.Millisecond)
	m, err := c.Conn.Write(p[1:])
	return n + m, err
}

// pair liga duas Conn por um pipe; a escrita de a passa por slow.
func pair(t *testing.T, slowAt int32) (*Conn, *Conn, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	dl := time.Now().Add(5 * time.Second)
	a.SetDeadline(dl)
	b.SetDeadline(dl)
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
	var other *secure.Conn
	select {
	case other = <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("o handshake não acabou")
	}
	if other == nil {
		t.Fatal("handshake")
	}
	a.SetDeadline(time.Time{})
	b.SetDeadline(time.Time{})
	sa.n.Store(0)
	ca, cb := NewConn(sc, sa, nil), NewConn(other, b, nil)
	t.Cleanup(func() { ca.Close(); cb.Close() })
	return ca, cb, b
}

func TestCloseWaitPublished(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for _, fail := range []bool{false, true} {
			a, _, peer := pair(t, 0)
			if fail {
				peer.Close()
			}
			wait, stop := context.WithTimeout(t.Context(), time.Second)
			want := a.CloseWait(wait)
			stop()
			if (want != nil) != fail || errors.Is(want, context.DeadlineExceeded) {
				t.Fatalf("primeiro fecho: %v", want)
			}
			for range 32 {
				for _, c := range []context.Context{t.Context(), ctx} {
					if got := a.CloseWait(c); got != want {
						t.Fatalf("novo fecho: %v, queria %v", got, want)
					}
				}
			}
		}
	})
}

func TestCloseWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b, _ := pair(t, 0)
		// O leitor da outra ponta fica a entregar o primeiro bloco. Só
		// depois de o recebermos é que ele pode ler o RoomEnd.
		if _, err := a.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		a.Close()
		done := make(chan error, 1)
		go func() { done <- a.CloseWait(t.Context()) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("saiu antes de escrever o fim")
		default:
		}
		b.SetReadDeadline(time.Now().Add(time.Second))
		if p, err := io.ReadAll(b); err != nil || string(p) != "x" {
			t.Fatalf("fim: %q, %v", p, err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("o fecho não terminou")
		}

		c, _, _ := pair(t, 0)
		if _, err := c.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := c.CloseWait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("prazo do fecho: %v", err)
		}
	})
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
	if _, err := a.Read(make([]byte, 1)); !errors.Is(err, ErrDropped) {
		t.Fatalf("leitura depois do fecho: %v", err)
	}
}

// TestConnEOF: o fim da outra ponta chega depois dos dados.
func TestConnEOF(t *testing.T) {
	a, b, _ := pair(t, 0)
	go func() {
		b.Write([]byte("últimos"))
		b.Close()
	}()
	a.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, err := io.ReadAll(a)
	if string(got) != "últimos" || (err != nil) {
		t.Fatalf("%q %v", got, err)
	}
}

// TestConnWriteAfterClose: depois de Close, uma escrita falha logo (não
// chega a sair), e um erro de escrita guardado ganha ao fecho.
func TestConnWriteAfterClose(t *testing.T) {
	a, b, _ := pair(t, 0)
	a.raw.(*slowConn).closeWait = 300 * time.Millisecond // a escrita não pode contar com o fecho por baixo
	a.Close()
	if n, err := a.Write([]byte("tarde")); n != 0 || !errors.Is(err, net.ErrClosed) {
		t.Fatalf("escrita depois do fecho: %d %v", n, err)
	}
	b.SetReadDeadline(time.Now().Add(2 * time.Second))
	if got, _ := io.ReadAll(b); len(got) != 0 {
		t.Fatalf("chegou %q depois do fecho", got)
	}

	c, _, _ := pair(t, 0)
	c.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
	_, first := c.Write(make([]byte, 3*Chunk)) // ninguém lê: o prazo passa
	if !errors.Is(first, os.ErrDeadlineExceeded) {
		t.Fatalf("primeira escrita: %v", first)
	}
	c.Close()
	if _, err := c.Write([]byte("x")); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("o erro guardado perdeu-se: %v", err)
	}
}

// TestConnErrorsClean: um erro da ligação por baixo chega só pela
// categoria, sem o texto de quem está no caminho.
func TestConnErrorsClean(t *testing.T) {
	a, _, braw := pair(t, 0)
	go braw.Write(bytes.Repeat([]byte{1}, 600)) // um registo de lixo (257 bytes) e mais
	a.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := a.Read(make([]byte, 10))
	if !errors.Is(err, ErrDropped) || err.Error() != ErrDropped.Error() {
		t.Fatalf("lixo no canal: %v", err)
	}
	for _, c := range []struct {
		in   error
		want error
	}{
		{io.EOF, ErrDropped},
		{fmt.Errorf("failed to read frame header: %w", io.EOF), ErrDropped}, // caiu sem o fecho
		{io.ErrUnexpectedEOF, ErrDropped},
		{fmt.Errorf("x: %w", net.ErrClosed), net.ErrClosed},
		{fmt.Errorf("x: %w", os.ErrDeadlineExceeded), os.ErrDeadlineExceeded},
		{fmt.Errorf("x: %w", context.DeadlineExceeded), os.ErrDeadlineExceeded},
		{errors.New("status = StatusGoingAway and reason = \"proxy: texto de fora\""), ErrDropped},
	} {
		if got := clean(c.in); got != c.want {
			t.Fatalf("clean(%v) = %v; quero %v", c.in, got, c.want)
		}
	}
}

// TestConnReadDeadlinePassed: um prazo de leitura que já passou ganha aos
// dados que já chegaram (como no TCP); tirá-lo dá-os.
func TestConnReadDeadlinePassed(t *testing.T) {
	a, b, _ := pair(t, 0)
	go a.Write([]byte("abc"))
	one := make([]byte, 1)
	if _, err := io.ReadFull(b, one); err != nil {
		t.Fatal(err)
	}
	b.SetReadDeadline(time.Now().Add(-time.Second))
	if _, err := b.Read(one); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("prazo passado com dados à espera: %v", err)
	}
	b.SetReadDeadline(time.Time{})
	rest := make([]byte, 2)
	if _, err := io.ReadFull(b, rest); err != nil || string(rest) != "bc" {
		t.Fatalf("%q %v", rest, err)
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

func TestRoomControlSize(t *testing.T) {
	for _, code := range []int{RoomEnd, RoomDropped, 200, 400, 404, 429} {
		m := RoomControl(code)
		if len(m) != 3 || RoomCode(m) != code {
			t.Fatalf("controlo %d: %x", code, m)
		}
	}
}

// O transporte separa a decisão de abortar da conclusão do corte.
type abortProbe struct {
	net.Conn
	aborted, release chan struct{}
	clean            atomic.Bool
}

func (c *abortProbe) Abort() {
	close(c.aborted)
	go func() { <-c.release; c.Conn.Close() }()
}
func (c *abortProbe) Close() error {
	c.clean.Store(true)
	return c.Conn.Close()
}

func TestConnCloseAfterExpiredWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b, _ := pair(t, 0)
		raw := a.raw.(*slowConn)
		probe := &abortProbe{Conn: raw, aborted: make(chan struct{}), release: make(chan struct{})}
		a.raw = probe
		if err := a.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
		if n, err := a.Write([]byte("x")); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("escrita fora de prazo: %d bytes, %v", n, err)
		}
		if raw.n.Load() != 0 {
			t.Fatal("a escrita chegou ao transporte")
		}
		a.Close()
		// Antes de deixar o corte avançar, dar tempo a qualquer RoomEnd
		// lançado por Close para chegar à outra ponta.
		synctest.Wait()
		close(probe.release)
		b.SetReadDeadline(time.Now().Add(2 * time.Second))
		if n, err := b.Read(make([]byte, 1)); n != 0 || !errors.Is(err, ErrDropped) {
			t.Fatalf("leitura depois do corte: %d bytes, %v", n, err)
		}
	})
}

func TestWriteDeadlineAndAbort(t *testing.T) {
	for _, immediate := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			a, _, _ := pair(t, 0)
			raw := a.raw.(*slowConn)
			probe := &abortProbe{Conn: raw, aborted: make(chan struct{}), release: make(chan struct{})}
			a.raw = probe
			defer close(probe.release)
			var writes atomic.Int32
			unblock := make(chan struct{})
			raw.onWrite = func() error {
				writes.Add(1)
				if !immediate {
					<-unblock
				}
				return context.Canceled
			}
			if immediate {
				a.SetWriteDeadline(time.Now().Add(-time.Second))
			} else {
				a.SetWriteDeadline(time.Now().Add(time.Second))
			}
			result := make(chan error, 1)
			go func() { _, err := a.Write([]byte("x")); result <- err }()
			synctest.Wait()
			if immediate {
				if writes.Load() != 0 {
					t.Fatal("escreveu com o prazo passado")
				}
			} else {
				if writes.Load() != 1 {
					t.Fatal("a escrita não começou")
				}
				// Renovação durante a escrita, seguida da expiração do
				// novo prazo e da retirada antes de o erro chegar.
				a.SetWriteDeadline(time.Now().Add(2 * time.Second))
				time.Sleep(3 * time.Second)
				a.SetWriteDeadline(time.Time{})
				close(unblock)
			}
			select {
			case err := <-result:
				if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("prazo: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("escrita presa")
			}
			select {
			case <-probe.aborted:
			default:
				t.Fatal("o erro saiu antes do corte")
			}
			a.Close()
			synctest.Wait()
			if probe.clean.Load() {
				t.Fatal("fecho limpo depois do corte")
			}
		})
	}
}

type deadlineProbe struct {
	net.Conn
	entered, release chan struct{}
	first, last      time.Time
}

func (c *deadlineProbe) SetWriteDeadline(d time.Time) error {
	if d == c.first {
		close(c.entered)
		<-c.release
	}
	c.last = d
	return nil
}

func TestConcurrentWriteDeadlines(t *testing.T) {
	p := &deadlineProbe{entered: make(chan struct{}), release: make(chan struct{}), first: time.Now()}
	c := &Conn{raw: p, quit: make(chan struct{})}
	done := make(chan error, 2)
	go func() { done <- c.SetWriteDeadline(p.first) }()
	select {
	case <-p.entered:
	case <-time.After(time.Second):
		t.Fatal("o primeiro prazo não chegou ao transporte")
	}
	if c.dmu.TryLock() {
		c.dmu.Unlock()
		close(p.release)
		t.Fatal("instalação do prazo sem exclusão mútua")
	}
	next := p.first.Add(time.Hour)
	go func() { done <- c.SetWriteDeadline(next) }()
	close(p.release)
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("prazo preso")
		}
	}
	if p.last != next || c.wdl != next {
		t.Fatalf("prazos diferentes: %v, %v", p.last, c.wdl)
	}
}
