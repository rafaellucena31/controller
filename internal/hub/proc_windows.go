package hub

import (
	"os/exec"
	"syscall"
)

// hideWindow evita que cada turno abra uma janela de consola.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
