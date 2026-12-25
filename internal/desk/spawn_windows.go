package desk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"app/internal/screen"
)

var errNobody = errors.New("ninguém tem a sessão do Windows aberta nessa máquina: não há ecrã para mostrar")

// Local responde aos pedidos screen.*: diretamente, se este processo já estiver
// numa sessão com ecrã, ou por um ajudante, se for um serviço. Com login (só num
// serviço), também o ecrã bloqueado e o de início de sessão. Com private, o
// executável tem segredos (é selado) e os utilizadores não o podem ler.
func Local(logf func(string, ...any), login, private bool) (call func(context.Context, string, []byte) ([]byte, error), stop func(), err error) {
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
	r := &Remote{Logf: logf, idle: 45 * time.Second,
		where:  func() (place, error) { return where(login) },
		launch: func(at place) (*proc, error) { return launch(exe, at, private) }}
	return r.Call, r.Close, nil
}

// where é onde está o ecrã de quem está a usar a máquina: a sessão do monitor
// ou, se não houver lá ninguém, uma de ambiente de trabalho remoto. Com login,
// também o ecrã bloqueado e o de início de sessão, antes de alguém entrar.
func where(login bool) (place, error) {
	var list *windows.WTS_SESSION_INFO
	var n uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &list, &n); err != nil {
		return place{}, fmt.Errorf("ler as sessões do Windows: %w", err)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(list)))
	console := windows.WTSGetActiveConsoleSessionId()
	var found *place
	for _, s := range unsafe.Slice(list, n) {
		if s.State != windows.WTSActive || s.SessionID == 0 {
			continue
		}
		var t windows.Token
		if windows.WTSQueryUserToken(s.SessionID, &t) != nil {
			continue // o ecrã de início de sessão: ainda não há utilizador
		}
		at := place{session: s.SessionID, login: login && (locked(s.SessionID) || signIn(t))}
		t.Close()
		if s.SessionID == console {
			return at, nil
		}
		found = &at
	}
	switch {
	case found != nil:
		return *found, nil
	case login && console != 0 && console != 0xFFFFFFFF:
		return place{session: console, login: true}, nil
	}
	return place{}, errNobody
}

// signIn diz se a conta é uma das que o Windows usa, numa sessão à parte, para
// mostrar páginas do próprio início de sessão (entrada web, repor a password).
// Faz parte do ecrã de início de sessão: ainda ninguém entrou.
func signIn(t windows.Token) bool {
	u, err := t.GetTokenUser()
	if err != nil {
		return false
	}
	name, domain, _, err := u.User.Sid.LookupAccount("")
	return err == nil && signInAccount(name, domain)
}

func signInAccount(name, domain string) bool {
	host, err := os.Hostname()
	return err == nil && strings.EqualFold(domain, host) && (strings.EqualFold(name, "WsiAccount") || strings.EqualFold(name, "defaultuser1"))
}

var procQuerySession = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSQuerySessionInformationW")

// locked diz se a sessão está bloqueada. O pedido de privilégios (UAC) usa o
// mesmo ambiente protegido mas não conta: aí continua o ajudante sem privilégios.
func locked(session uint32) bool {
	const sessionInfoEx = 25 // WTSSessionInfoEx
	var buf uintptr
	var size uint32
	r, _, _ := procQuerySession.Call(0, uintptr(session), sessionInfoEx, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&size)))
	if r == 0 || buf == 0 {
		return false
	}
	defer windows.WTSFreeMemory(buf)
	// WTSINFOEXW: o nível e, alinhados a 8, o id, o estado e SessionFlags (0 = bloqueada).
	info := *(**struct {
		level, _  uint32
		id, state uint32
		flags     int32
	})(unsafe.Pointer(&buf))
	return size >= 20 && info.level == 1 && info.flags == 0
}

// userToken é a conta de quem está na sessão; systemToken, a deste serviço
// (SYSTEM) posta nessa sessão.
func userToken(session uint32) (tok windows.Token, err error) {
	if err := windows.WTSQueryUserToken(session, &tok); err != nil {
		return 0, fmt.Errorf("conta da sessão: %w", err)
	}
	return tok, nil
}

func systemToken(session uint32) (windows.Token, error) {
	var own, tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &own); err != nil {
		return 0, err
	}
	defer own.Close()
	if err := windows.DuplicateTokenEx(own, windows.MAXIMUM_ALLOWED, nil, windows.SecurityIdentification, windows.TokenPrimary, &tok); err != nil {
		return 0, err
	}
	if err := windows.SetTokenInformation(tok, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), uint32(unsafe.Sizeof(session))); err != nil {
		tok.Close()
		return 0, fmt.Errorf("pôr o ajudante na sessão: %w", err)
	}
	return tok, nil
}

// launch lança o ajudante na sessão dada: com a conta de quem lá está ou, no
// ecrã bloqueado e no de início de sessão, com a deste serviço.
func launch(exe string, at place, private bool) (*proc, error) {
	get, flag, desktop := userToken, HelperFlag, `winsta0\default`
	if at.login {
		get, flag, desktop = systemToken, LoginFlag, `winsta0\winlogon`
	}
	tok, err := get(at.session)
	if err != nil {
		return nil, err
	}
	defer tok.Close()
	// Quem abre o executável para criar o processo é este serviço, não a
	// conta do ajudante: um executável selado fica fechado aos utilizadores.
	if !at.login && !private {
		if err := allowUsers(exe); err != nil {
			return nil, fmt.Errorf("permissões do executável: %w", err)
		}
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
	si.Desktop, _ = windows.UTF16PtrFromString(desktop)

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
	cmd, _ := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{exe, flag}))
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
	return &proc{in: in, out: out, kill: func() {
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
// pasta dele é só de administradores, e continua a ser). Só para um executável
// sem segredos; a password e o registo ficam como estavam.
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

// DenyUsers tira aos utilizadores da máquina a leitura deste executável que
// allowUsers lhe tenha dado (numa instalação anterior, sem segredos lá
// dentro). Fica com as permissões da pasta.
func DenyUsers() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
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
	if old == nil { // sem lista não há nada a tirar (e não se cria uma aberta)
		return nil
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessMode: windows.REVOKE_ACCESS,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(users)},
	}}, old)
	if err != nil {
		return err
	}
	if acl == nil {
		return errors.New("lista de permissões vazia")
	}
	return windows.SetNamedSecurityInfo(exe, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}
