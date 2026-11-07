//go:build !windows

package main

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/rafaellucena31/controller/internal/server"
)

// runUI bloqueia até SIGINT/SIGTERM ou até o servidor parar.
func runUI(_ *server.Server, _ string, serveErr <-chan error) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sig:
	case <-serveErr:
	}
}
