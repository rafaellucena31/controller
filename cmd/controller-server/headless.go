package main

import (
	"os"
	"os/signal"
	"syscall"
)

// runHeadless bloqueia até SIGINT/SIGTERM ou até o servidor parar, sem tray.
// É o modo usado quando o servidor corre como SYSTEM ou serviço, onde não há
// sessão interativa para mostrar um ícone.
func runHeadless(serveErr <-chan error) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sig:
	case <-serveErr:
	}
}
