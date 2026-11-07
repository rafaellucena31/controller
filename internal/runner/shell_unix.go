//go:build !windows

package runner

import (
	"context"
	"os/exec"
	"sync"
	"syscall"
)

var shells = map[string]shell{
	"bash": {find: cached(func() (string, error) { return exec.LookPath("bash") }), build: buildPosix},
	"sh":   {find: cached(func() (string, error) { return exec.LookPath("sh") }), build: buildPosix},
	"pwsh": {find: cached(func() (string, error) { return exec.LookPath("pwsh") }), build: buildPowerShell},
	Direct: {find: findDirect, build: buildDirect},
}

var defaultShell = func() string {
	if _, err := exec.LookPath("bash"); err == nil {
		return "bash"
	}
	return "sh"
}()

func cached(f func() (string, error)) func() (string, error) { return sync.OnceValues(f) }

// maxArg fica abaixo do limite do Linux para um único argumento (128 KiB).
const maxArg = 100_000

func buildPosix(ctx context.Context, exe string, spec Spec) (*exec.Cmd, func(), error) {
	if len(spec.Command) <= maxArg {
		return exec.CommandContext(ctx, exe, "-c", spec.Command), func() {}, nil
	}
	path, cleanup, err := tempScript("controller-*.sh", spec.Command)
	if err != nil {
		return nil, nil, err
	}
	return exec.CommandContext(ctx, exe, path), cleanup, nil
}

// killTreeOnCancel põe o processo num grupo próprio e, no cancelamento,
// mata o grupo inteiro e não só o processo principal.
func killTreeOnCancel(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return nil
	}
}
