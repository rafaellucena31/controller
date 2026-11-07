package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	user32         = syscall.NewLazyDLL("user32.dll")
	procAttach     = kernel32.NewProc("AttachConsole")
	procMessageBox = user32.NewProc("MessageBoxW")
)

// platformInit liga a saída à consola de quem lançou o programa, se houver.
// O binário é compilado como GUI (-H=windowsgui) e não tem consola própria,
// por isso sem isto --help e erros de flags ficariam invisíveis.
func platformInit() {
	const attachParentProcess = ^uintptr(0)
	if r, _, _ := procAttach.Call(attachParentProcess); r == 0 {
		return
	}
	if f, err := os.OpenFile("CONOUT$", os.O_RDWR, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
}

// fatal mostra o erro numa caixa de diálogo, porque o processo pode não ter consola.
func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "erro:", msg)
	text, _ := syscall.UTF16PtrFromString(msg)
	title, _ := syscall.UTF16PtrFromString("controller-server")
	const mbIconError = 0x10
	procMessageBox.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), mbIconError)
	os.Exit(1)
}

func defaultLogPath() string {
	dir, err := os.UserCacheDir() // %LOCALAPPDATA%
	if err != nil {
		return "controller.log"
	}
	return filepath.Join(dir, "controller", "controller.log")
}

func daemonize(string, string) error {
	return errors.New("--daemon não se aplica ao Windows: o servidor já corre em segundo plano no system tray")
}
