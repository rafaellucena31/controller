package desk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"app/internal/screen"
)

var errNobody = errors.New("ninguém tem a sessão do Windows aberta nessa máquina: não há ecrã para mostrar")

// Local responde aos pedidos screen.*: diretamente, se este processo já estiver
// numa sessão com ecrã, ou por um ajudante, se for um serviço.
func Local(logf func(string, ...any)) (call func(context.Context, string, []byte) ([]byte, error), stop func(), err error) {
	var own uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &own); err != nil {
		return nil, nil, err
	}
	if own != 0 {
		h := &screen.Host{Logf: logf}
		return h.Call, func() { h.End("", screen.ErrOver) }, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	r := &Remote{Logf: logf, session: activeSession, idle: 45 * time.Second,
		launch: func(s uint32) (*proc, error) { return launch(exe, s) }}
	return r.Call, r.Close, nil
}

// activeSession é a sessão de quem está a usar a máquina: a do monitor ou, se
// não houver lá ninguém, uma de ambiente de trabalho remoto.
func activeSession() (uint32, error) {
	var list *windows.WTS_SESSION_INFO
	var n uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &list, &n); err != nil {
		return 0, fmt.Errorf("ler as sessões do Windows: %w", err)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(list)))
	console := windows.WTSGetActiveConsoleSessionId()
	found := uint32(0)
	for _, s := range unsafe.Slice(list, n) {
		if s.State != windows.WTSActive || s.SessionID == 0 {
			continue
		}
		var t windows.Token
		if windows.WTSQueryUserToken(s.SessionID, &t) != nil {
			continue // o ecrã de início de sessão: ainda não há utilizador
		}
		t.Close()
		if s.SessionID == console {
			return console, nil
		}
		found = s.SessionID
	}
	if found == 0 {
		return 0, errNobody
	}
	return found, nil
}

// launch lança o ajudante na sessão dada, com a conta de quem lá está.
func launch(exe string, session uint32) (*proc, error) {
	var tok windows.Token
	if err := windows.WTSQueryUserToken(session, &tok); err != nil {
		return nil, fmt.Errorf("conta da sessão: %w", err)
	}
	defer tok.Close()
	if err := allowUsers(exe); err != nil {
		return nil, fmt.Errorf("permissões do executável: %w", err)
	}

	// Dois pipes; só as pontas do ajudante são herdadas, e só por ele.
	childIn, in, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer childIn.Close()
	out, childOut, err := os.Pipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	defer childOut.Close()
	fail := func(err error) (*proc, error) { in.Close(); out.Close(); return nil, err }

	handles := []windows.Handle{windows.Handle(childIn.Fd()), windows.Handle(childOut.Fd())}
	for _, h := range handles {
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return fail(err)
		}
	}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fail(err)
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0])); err != nil {
		return fail(err)
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput = handles[0], handles[1]
	si.Desktop, _ = windows.UTF16PtrFromString(`winsta0\default`)

	// O ambiente é o dessa conta: o do servidor não sai daqui.
	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, tok, false); err != nil {
		return fail(err)
	}
	defer windows.DestroyEnvironmentBlock(env)
	app, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return fail(err)
	}
	cmd, _ := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{exe, HelperFlag}))
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return fail(err)
	}
	dir, _ := windows.UTF16PtrFromString(sys)
	var pi windows.ProcessInformation
	const flags = windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_NO_WINDOW
	if err := windows.CreateProcessAsUser(tok, app, cmd, nil, nil, true, flags, env, dir, &si.StartupInfo, &pi); err != nil {
		return fail(fmt.Errorf("lançar o ajudante: %w", err))
	}
	windows.CloseHandle(pi.Thread)
	return &proc{session: session, in: in, out: out, kill: func() {
		// Com o stdin fechado ele sai sozinho; se não sair, acaba-se com ele.
		go func() {
			defer windows.CloseHandle(pi.Process)
			if s, _ := windows.WaitForSingleObject(pi.Process, 3000); s != windows.WAIT_OBJECT_0 {
				windows.TerminateProcess(pi.Process, 1)
			}
			out.Close()
		}()
	}}, nil
}

// allowUsers deixa os utilizadores da máquina ler e correr o executável (a
// pasta dele é só de administradores, e continua a ser). O executável não tem
// segredos; a password e o registo ficam como estavam.
func allowUsers(exe string) error {
	users, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(exe, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	old, _, err := sd.DACL()
	if err != nil {
		return err
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_READ | windows.GENERIC_EXECUTE,
		AccessMode:        windows.GRANT_ACCESS,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(users)},
	}}, old)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(exe, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}
