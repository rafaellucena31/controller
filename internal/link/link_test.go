package link

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/secure"
)

var testPSK = secure.DeriveKey("password-de-teste-do-link-123")

// pair devolve dois Conn ligados por um canal cifrado sobre net.Pipe.
func pair(t *testing.T) (*Conn, *Conn) {
	t.Helper()
	a, b := net.Pipe()
	var sa, sb *secure.Conn
	var wg sync.WaitGroup
	wg.Add(2)
	var ea, eb error
	go func() { defer wg.Done(); sa, ea = secure.Client(a, testPSK) }()
	go func() { defer wg.Done(); sb, eb = secure.Server(b, testPSK) }()
	wg.Wait()
	if ea != nil || eb != nil {
		t.Fatalf("handshake: %v / %v", ea, eb)
	}
	ca, cb := New(sa), New(sb)
	go ca.Serve()
	go cb.Serve()
	t.Cleanup(func() { ca.Close(); cb.Close() })
	return ca, cb
}

func TestCallReply(t *testing.T) {
	ca, cb := pair(t)
	cb.Handle("echo", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		return append([]byte("ecoei: "), data...), nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := ca.Call(ctx, "echo", []byte("ola"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "ecoei: ola" {
		t.Fatalf("resposta %q", out)
	}
}

func TestStreaming(t *testing.T) {
	ca, cb := pair(t)
	cb.Handle("conta", func(_ context.Context, _ []byte, stream func([]byte) error) ([]byte, error) {
		for i := 0; i < 5; i++ {
			if err := stream([]byte{byte('0' + i)}); err != nil {
				return nil, err
			}
		}
		return []byte("fim"), nil
	})
	var got []byte
	var mu sync.Mutex
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := ca.Call(ctx, "conta", nil, func(c []byte) { mu.Lock(); got = append(got, c...); mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "01234" || string(out) != "fim" {
		t.Fatalf("chunks=%q result=%q", got, out)
	}
}

func TestErrorPropagates(t *testing.T) {
	ca, cb := pair(t)
	cb.Handle("falha", func(_ context.Context, _ []byte, _ func([]byte) error) ([]byte, error) {
		return nil, errors.New("rebentou")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := ca.Call(ctx, "falha", nil, nil); err == nil || err.Error() != "rebentou" {
		t.Fatalf("erro=%v", err)
	}
}

func TestUnknownMethod(t *testing.T) {
	ca, _ := pair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := ca.Call(ctx, "naoexiste", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "desconhecido") {
		t.Fatalf("erro=%v", err)
	}
}

// Symmetry: ambos os lados chamam métodos um do outro ao mesmo tempo.
func TestSymmetricConcurrent(t *testing.T) {
	ca, cb := pair(t)
	ca.Handle("na", func(_ context.Context, d []byte, _ func([]byte) error) ([]byte, error) {
		return append([]byte("A:"), d...), nil
	})
	cb.Handle("nb", func(_ context.Context, d []byte, _ func([]byte) error) ([]byte, error) {
		return append([]byte("B:"), d...), nil
	})
	var wg sync.WaitGroup
	errc := make(chan error, 40)
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, err := ca.Call(ctx, "nb", []byte("x"), nil)
			if err != nil || string(out) != "B:x" {
				errc <- err
			}
		}()
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, err := cb.Call(ctx, "na", []byte("y"), nil)
			if err != nil || string(out) != "A:y" {
				errc <- err
			}
		}()
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Fatalf("chamada concorrente falhou: %v", err)
	}
}

func TestEvent(t *testing.T) {
	ca, cb := pair(t)
	got := make(chan string, 1)
	cb.OnEvent("ping", func(d []byte) { got <- string(d) })
	if err := ca.Emit("ping", []byte("oi")); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		if s != "oi" {
			t.Fatalf("evento %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("evento não chegou")
	}
}

func TestCloseFailsPending(t *testing.T) {
	ca, cb := pair(t)
	cb.Handle("trava", func(ctx context.Context, _ []byte, _ func([]byte) error) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	go func() { time.Sleep(200 * time.Millisecond); ca.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := ca.Call(ctx, "trava", nil, nil); err == nil {
		t.Fatal("esperava erro ao fechar com chamada pendente")
	}
}
