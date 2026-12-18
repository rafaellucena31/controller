package relay

import (
	"context"
	"errors"
	"os"
	"syscall/js"
	"testing"
	"testing/synctest"
	"time"
)

func TestBrowserWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := js.Global().Get("Array").New()
		ws.Set("readyState", 1)
		ws.Set("bufferedAmount", 0)
		ws.Set("send", ws.Get("push"))
		ws.Set("close", ws.Get("pop"))
		c := &browserSocket{ws: ws, done: make(chan struct{}), release: func() {}}
		c.SetWriteDeadline(time.Now())
		if _, err := c.Write([]byte{1}); !errors.Is(err, os.ErrDeadlineExceeded) || ws.Length() != 0 {
			t.Fatalf("prazo de escrita ignorado: %v", err)
		}
		c.SetWriteDeadline(time.Time{})
		ws.Set("bufferedAmount", browserQueue+1)
		// Mais de 15 s no total, mas nunca 15 s sem escoamento.
		time.AfterFunc(10*time.Second, func() { ws.Set("bufferedAmount", browserQueue) })
		time.AfterFunc(20*time.Second, func() { ws.Set("bufferedAmount", 0) })
		if n, err := c.Write([]byte{1}); n != 1 || err != nil || ws.Length() != 1 {
			t.Fatalf("prazo não renovado: %v", err)
		}
	})
}

func TestBrowserConfirmed(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var d BrowserDial
	defer d.Close()
	_, err := d.Dial(ctx, os.Getenv("TEST_RELAY_URL"), "teste")
	if !errors.Is(err, ErrNoListener) || !d.sent.Load() || d.Unanswered() {
		t.Fatalf("resposta autenticada não reconhecida: %v", err)
	}
}
