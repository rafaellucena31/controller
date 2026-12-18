package main

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/relay"
)

func TestShareListenerGuestKey(t *testing.T) {
	const token, id, secret = "token-de-teste", "0123456789abcdef0123456789abcdef", "segredo-do-link"
	ts := httptest.NewServer(relay.NewHub(relay.HubConfig{Token: token, DialWait: 2 * time.Second}))
	defer ts.Close()
	listen := shareListener(relay.Options{URL: ts.URL, Room: "compilot", Token: token}, nil)
	ln, err := listen(id, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			io.Copy(c, c)
			c.Close()
		}
	}()

	// O primeiro Accept regista a chave. O dial com token espera por ele
	// e confirma que a escuta está na sala deste id.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	probe, err := relay.Dial(ctx, relay.Options{URL: ts.URL, Token: token, Room: relay.ShareRoom(id)})
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()
	guest := relay.Options{URL: ts.URL}
	if c, err := relay.DialGuest(ctx, guest, "outro"); !errors.Is(err, relay.ErrGuestAuth) {
		if c != nil {
			c.Close()
		}
		t.Fatalf("outro segredo: %v, queria ErrGuestAuth", err)
	}
	c, err := relay.DialGuest(ctx, guest, secret)
	if err != nil {
		t.Fatalf("segredo do link: %v", err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.WriteString(c, "ping"); err != nil {
		t.Fatal(err)
	}
	var buf [4]byte
	if _, err := io.ReadFull(c, buf[:]); err != nil || string(buf[:]) != "ping" {
		t.Fatalf("eco do convidado: %q, %v", buf, err)
	}
}
