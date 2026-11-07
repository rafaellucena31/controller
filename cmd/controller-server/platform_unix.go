//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/rafaellucena31/controller/internal/config"
)

func platformInit() {}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "erro:", msg)
	os.Exit(1)
}

// defaultLogPath vazio significa stderr em primeiro plano.
// Com --daemon usa-se daemonLogPath.
func defaultLogPath() string { return "" }

func daemonLogPath() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "controller", "controller.log")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "controller.log"
	}
	return filepath.Join(home, ".local", "state", "controller", "controller.log")
}

// daemonize relança o servidor numa sessão nova, desligado do terminal,
// com stdout e stderr para o ficheiro de log.
func daemonize(password, logPath string) error {
	if logPath == "" || logPath == "-" {
		logPath = daemonLogPath()
	}
	logPath, err := filepath.Abs(logPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Repete os argumentos sem --daemon e sem --log/--password-file:
	// o log é fixado abaixo e a password segue por um pipe.
	var args []string
	src := os.Args[1:]
	for i := 0; i < len(src); i++ {
		name := strings.TrimLeft(src[i], "-")
		if strings.HasPrefix(src[i], "-") && !strings.Contains(name, "=") && (name == "log" || name == "password-file") {
			i++ // ignora também o valor
			continue
		}
		if strings.HasPrefix(src[i], "-") && (name == "daemon" || strings.HasPrefix(name, "daemon=") ||
			strings.HasPrefix(name, "log=") || strings.HasPrefix(name, "password-file=")) {
			continue
		}
		args = append(args, src[i])
	}
	args = append(args, "-log", logPath)

	// A password vai por um pipe herdado (fd 3), não pelo ambiente, para não
	// ficar visível em /proc/<pid>/environ.
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), config.EnvPasswordFD+"=3")
	cmd.ExtraFiles = []*os.File{pr}
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return err
	}
	pr.Close()
	_, werr := pw.Write([]byte(password))
	pw.Close()
	if werr != nil {
		return fmt.Errorf("enviar password ao processo em background: %w", werr)
	}

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		return fmt.Errorf("o servidor terminou logo após arrancar (%v); veja %s", err, logPath)
	case <-time.After(1500 * time.Millisecond):
	}
	fmt.Printf("controller-server em background, PID %d\nlog: %s\nparar: kill %d\n", cmd.Process.Pid, logPath, cmd.Process.Pid)
	return nil
}
