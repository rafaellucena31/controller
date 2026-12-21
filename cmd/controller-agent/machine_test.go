package main

import (
	"os"
	"strings"
	"testing"

	"app/internal/hub"
)

// A máquina que as opções --machine-* descrevem.
func TestFlagMachine(t *testing.T) {
	host, _ := os.Hostname()
	m, err := flagMachine("maq-als-0001", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if *m != (hub.Machine{ID: "maq-als-0001", Name: host, Host: host, Kind: hub.KindDesktop, Visible: true}) {
		t.Fatalf("sem mais nada: %+v", *m)
	}
	// O ecrã só com --machine-screen.
	m, err = flagMachine("maq-als-0001", "Secretária", hub.ShareWrite, true)
	if err != nil {
		t.Fatal(err)
	}
	if *m != (hub.Machine{ID: "maq-als-0001", Name: "Secretária", Host: host, Kind: hub.KindDesktop, Share: hub.ShareWrite, Visible: true, Screen: true}) {
		t.Fatalf("com tudo: %+v", *m)
	}
	if m, err := flagMachine("maq-als-0001", "", hub.ShareRead, false); err != nil || m.Share != hub.ShareRead || m.Screen {
		t.Fatalf("só leitura: %+v (%v)", m, err)
	}
	if _, err := flagMachine("curto", "", "", false); err == nil || !strings.Contains(err.Error(), "--machine-id") {
		t.Fatalf("identificador mau: %v", err)
	}
	if _, err := flagMachine("maq-als-0001", "", "tudo", false); err == nil || !strings.Contains(err.Error(), "--machine-share") {
		t.Fatalf("partilha inventada: %v", err)
	}
}
