//go:build !windows

package hub

import "os/exec"

func hideWindow(*exec.Cmd) {}
