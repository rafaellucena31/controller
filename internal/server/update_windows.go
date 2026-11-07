package server

import (
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

const createNoWindow = 0x08000000

// triggerUpdate dispara a tarefa de atualização, que corre fora deste processo
// e, por isso, sobrevive à paragem do servidor. O arranque é adiado um pouco
// para a resposta ao cliente sair primeiro.
func triggerUpdate(task string) error {
	q := exec.Command("schtasks.exe", "/query", "/tn", task)
	q.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	if err := q.Run(); err != nil {
		return fmt.Errorf("a tarefa de atualização %q não existe; corra o deploy\\relocate-and-harden.ps1 nessa máquina", task)
	}
	go func() {
		time.Sleep(1500 * time.Millisecond)
		r := exec.Command("schtasks.exe", "/run", "/tn", task)
		r.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
		_ = r.Run()
	}()
	return nil
}
