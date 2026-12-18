package main

import (
	"bytes"
	"syscall/js"
	"testing"
)

func TestForgetKey(t *testing.T) {
	k := &guestKey{secret: "teste", hub: bytes.Repeat([]byte{1}, 32)}
	keys[1] = k
	forget(js.Undefined(), []js.Value{js.ValueOf(1)})
	if keys[1] != nil || k.secret != "" || !bytes.Equal(k.hub, make([]byte, 32)) {
		t.Fatal("forget conservou a chave ou o segredo")
	}
}
