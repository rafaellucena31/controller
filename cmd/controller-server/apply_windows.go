package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/rafaellucena31/controller/internal/server"
)

// runApplyUpdate corre a partir do executável novo (controller-server.new.exe),
// lançado pela tarefa de atualização. Para o servidor, troca o executável,
// reinicia o serviço e, se o novo não subir, repõe a versão anterior.
// Corre como SYSTEM, fora do processo do servidor, por isso sobrevive à paragem.
func runApplyUpdate(target, serverTask string) {
	if target == "" {
		self, err := os.Executable()
		if err == nil {
			// o alvo é o irmão sem ".new": controller-server.exe
			target = filepath.Join(filepath.Dir(self), "controller-server.exe")
		}
	}
	logPath := `C:\ProgramData\controller\update.log`
	os.MkdirAll(filepath.Dir(logPath), 0o755)
	logf, _ := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	log := func(format string, a ...any) {
		line := time.Now().Format("2006-01-02 15:04:05") + "  " + fmt.Sprintf(format, a...) + "\r\n"
		if logf != nil {
			logf.WriteString(line)
		}
	}
	defer func() {
		if logf != nil {
			logf.Close()
		}
	}()

	staging := filepath.Join(filepath.Dir(target), server.StagingName)
	backup := target + ".bak"
	log("apply: a aplicar %s sobre %s (tarefa %s)", staging, target, serverTask)

	// 1) parar o servidor em execução. Este processo é o controller-server.new.exe,
	// com outro nome, por isso o taskkill ao controller-server.exe não o atinge.
	schtasks("/end", "/tn", serverTask)
	killServer()
	time.Sleep(2 * time.Second)

	// 2) guardar a versão atual e substituir pelo novo.
	if err := copyFile(target, backup); err != nil {
		log("aviso: não foi possível guardar backup: %v", err)
	}
	if err := copyFile(staging, target); err != nil {
		log("ERRO: não foi possível escrever o executável novo: %v; a repor", err)
		copyFile(backup, target)
		schtasks("/run", "/tn", serverTask)
		return
	}

	// 3) reiniciar e confirmar que subiu; senão, rollback.
	schtasks("/run", "/tn", serverTask)
	time.Sleep(4 * time.Second)
	if listening(3000) {
		log("apply: concluído; servidor no ar na porta 3000")
		os.Remove(staging)
	} else {
		log("apply: o servidor novo não subiu; a repor a versão anterior")
		schtasks("/end", "/tn", serverTask)
		killServer()
		time.Sleep(2 * time.Second)
		if err := copyFile(backup, target); err == nil {
			schtasks("/run", "/tn", serverTask)
			log("apply: rollback feito")
		} else {
			log("ERRO: rollback falhou: %v", err)
		}
	}
}

func schtasks(args ...string) {
	c := exec.Command("schtasks.exe", args...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	_ = c.Run()
}

// killServer termina os processos controller-server.exe. Este processo chama-se
// controller-server.new.exe, por isso não é atingido.
func killServer() {
	c := exec.Command("taskkill.exe", "/IM", "controller-server.exe", "/F")
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	_ = c.Run()
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func listening(port int) bool {
	out, err := exec.Command("netstat.exe", "-an", "-p", "TCP").Output()
	if err != nil {
		return false
	}
	return containsPort(string(out), fmt.Sprintf(":%d ", port))
}

func containsPort(s, token string) bool {
	for i := 0; i+len(token) <= len(s); i++ {
		if s[i:i+len(token)] == token && i+len(token) < len(s) {
			// confirma estado LISTENING na mesma linha
			j := i
			for j < len(s) && s[j] != '\n' {
				j++
			}
			line := s[i:j]
			if containsWord(line, "LISTENING") {
				return true
			}
		}
	}
	return false
}

func containsWord(s, w string) bool {
	for i := 0; i+len(w) <= len(s); i++ {
		if s[i:i+len(w)] == w {
			return true
		}
	}
	return false
}
