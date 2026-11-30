package tools

import (
	"os/exec"
	"syscall"
)

// hideWindow evita que cada comando abra uma janela de consola.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
