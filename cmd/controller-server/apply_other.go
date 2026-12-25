//go:build !windows

package main

import (
	"fmt"
	"os"
)

// runApplyUpdate só existe no Windows. No Linux/WSL a atualização faz-se pelo
// gestor de serviços.
func runApplyUpdate(string, string, int) {
	fmt.Fprintln(os.Stderr, "--apply-update só é suportado no Windows")
	os.Exit(2)
}
