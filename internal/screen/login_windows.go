package screen

import (
	"errors"
	"runtime"
)

var (
	procOpenInputDesktop = user32.NewProc("OpenInputDesktop")
	procGetThreadDesktop = user32.NewProc("GetThreadDesktop")
	procSetThreadDesktop = user32.NewProc("SetThreadDesktop")
	procCloseDesktop     = user32.NewProc("CloseDesktop")
	procGetThreadID      = kernel32.NewProc("GetCurrentThreadId")
)

var errNoDesktop = errors.New("não cheguei ao ecrã de início de sessão dessa máquina")

// onInputDesktop corre fn no ambiente que está agora à frente. O Windows põe o
// ecrã bloqueado e o de início de sessão num ambiente à parte (Winlogon), onde
// só o SYSTEM entra.
func onInputDesktop(fn func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const genericAll = 0x10000000
	in, _, _ := procOpenInputDesktop.Call(0, 0, genericAll)
	if in == 0 {
		return errNoDesktop
	}
	defer procCloseDesktop.Call(in)
	id, _, _ := procGetThreadID.Call()
	old, _, _ := procGetThreadDesktop.Call(id)
	if ok, _, _ := procSetThreadDesktop.Call(in); ok == 0 {
		return errNoDesktop
	}
	defer procSetThreadDesktop.Call(old)
	return fn()
}

// LoginEnv é o Env do ecrã bloqueado e do início de sessão: como o de omissão,
// mas segue o ambiente que estiver à frente. Precisa de correr como SYSTEM.
// Captura sempre pelo GDI: a duplicação do ecrã fica presa ao ambiente em que
// foi aberta, e este muda a cada pedido.
func LoginEnv() Env {
	e := DefaultEnv()
	e.Capture = func(o Options) (s *Shot, err error) {
		err = onInputDesktop(func() error { s, err = captureGDI(o); return err })
		return s, err
	}
	e.Send = func(ev []Event) error { return onInputDesktop(func() error { return Send(ev) }) }
	return e
}
