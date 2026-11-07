package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/client"
	"github.com/rafaellucena31/controller/internal/protocol"
	"github.com/rafaellucena31/controller/internal/runner"
	"github.com/rafaellucena31/controller/internal/secure"
)

const testPW = "password-de-teste-123"

var testPSK = secure.DeriveKey(testPW)

func pick(windows, unix string) string {
	if runtime.GOOS == "windows" {
		return windows
	}
	return unix
}

func start(t *testing.T, mod func(*Config)) string {
	t.Helper()
	cfg := Config{
		Addr:        "127.0.0.1:0",
		PSK:         testPSK,
		AllowUpdate: true,
		FailDelay:   -1,
		Log:         log.New(os.Stderr, "[server] ", log.Ltime),
	}
	if mod != nil {
		mod(&cfg)
	}
	s := New(cfg)
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	t.Cleanup(s.Close)
	return s.Addr().String()
}

func dial(t *testing.T, addr string) *client.Session {
	t.Helper()
	sess, err := client.Dial(addr, testPSK, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	return sess
}

func TestExecAndReuseSession(t *testing.T) {
	sess := dial(t, start(t, nil))
	for i := 0; i < 3; i++ {
		r, err := sess.Exec(fmt.Sprintf("echo hello%d", i), "", 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(r.Stdout)); got != fmt.Sprintf("hello%d", i) || r.ExitCode != 0 {
			t.Fatalf("pedido %d: stdout=%q exit=%d err=%s", i, got, r.ExitCode, r.Error)
		}
	}
}

func TestFailingCommand(t *testing.T) {
	sess := dial(t, start(t, nil))
	r, err := sess.Exec(pick("[Console]::Error.WriteLine('falhou'); exit 7", "echo falhou 1>&2; exit 7"), "", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if r.ExitCode != 7 || !strings.Contains(string(r.Stderr), "falhou") {
		t.Fatalf("exit=%d stderr=%q", r.ExitCode, r.Stderr)
	}
}

func TestTimeoutAndMaxTimeout(t *testing.T) {
	sess := dial(t, start(t, func(c *Config) { c.MaxTimeout = 2 * time.Second }))
	r, err := sess.Exec(pick("Start-Sleep -Seconds 60", "sleep 60"), "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !r.TimedOut || r.DurationMs > 20_000 {
		t.Fatalf("timed_out=%v dur=%dms", r.TimedOut, r.DurationMs)
	}
}

func TestInfo(t *testing.T) {
	info, err := dial(t, start(t, nil)).Info()
	if err != nil {
		t.Fatal(err)
	}
	if info.OS != runtime.GOOS || info.Shell == "" {
		t.Fatalf("info inesperada: %+v", info)
	}
}

func TestShellPerRequest(t *testing.T) {
	sess := dial(t, start(t, nil))
	info, err := sess.Info()
	if err != nil {
		t.Fatal(err)
	}
	for _, sh := range info.Shells {
		if sh == runner.Direct {
			continue
		}
		r, err := sess.Run(protocol.Request{Shell: sh, Command: "echo via-" + sh}, 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(r.Stdout)); got != "via-"+sh || r.ExitCode != 0 {
			t.Errorf("shell %s: stdout=%q stderr=%q err=%s", sh, got, r.Stderr, r.Error)
		}
	}
	// A shell escolhida num pedido não altera o padrão dos seguintes.
	r, err := sess.Exec("echo $PSVersionTable.PSEdition", "", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" && strings.TrimSpace(string(r.Stdout)) != "Desktop" {
		t.Errorf("padrão devia continuar a ser o Windows PowerShell, veio %q", r.Stdout)
	}
}

func TestDefaultShellConfig(t *testing.T) {
	sh := "sh"
	if runtime.GOOS == "windows" {
		sh = "cmd"
	}
	sess := dial(t, start(t, func(c *Config) { c.DefaultShell = sh }))
	info, err := sess.Info()
	if err != nil || info.Shell != sh {
		t.Fatalf("info.Shell=%q err=%v", info.Shell, err)
	}
	r, err := sess.Exec(pick("echo %COMSPEC%", "echo $0"), "", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if want := pick("cmd.exe", "sh"); !strings.Contains(strings.ToLower(string(r.Stdout)), want) {
		t.Fatalf("esperava %s, veio %q", want, r.Stdout)
	}
}

func TestDirectAndInvalidShell(t *testing.T) {
	sess := dial(t, start(t, nil))
	want, _ := os.Hostname()
	r, err := sess.Run(protocol.Request{Shell: runner.Direct, Args: []string{"hostname"}}, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(strings.TrimSpace(string(r.Stdout)), want) {
		t.Fatalf("direct: stdout=%q err=%s", r.Stdout, r.Error)
	}
	r, err = sess.Run(protocol.Request{Shell: "zsh-inexistente", Command: "echo x"}, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if r.ExitCode != -1 || !strings.Contains(r.Error, "não suportada") {
		t.Fatalf("shell inválida devia dar erro, veio exit=%d err=%q", r.ExitCode, r.Error)
	}
}

func TestFilePutGet(t *testing.T) {
	sess := dial(t, start(t, nil))
	dir := t.TempDir()
	remote := filepath.Join(dir, "sub", "dados.bin") // a subpasta deve ser criada
	payload := make([]byte, 200_000)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	sum := sha256.Sum256(payload)

	// put
	r, err := sess.PutFile(remote, payload, hex.EncodeToString(sum[:]), 30*time.Second)
	if err != nil || r.Error != "" {
		t.Fatalf("put: %v %s", err, r.Error)
	}
	onDisk, err := os.ReadFile(remote)
	if err != nil || !bytes.Equal(onDisk, payload) {
		t.Fatalf("ficheiro gravado difere: err=%v", err)
	}

	// get
	r, err = sess.GetFile(remote, 30*time.Second)
	if err != nil || r.Error != "" {
		t.Fatalf("get: %v %s", err, r.Error)
	}
	if !bytes.Equal(r.Blob, payload) {
		t.Fatal("conteúdo lido difere do gravado")
	}
	if r.Sha256 != hex.EncodeToString(sum[:]) {
		t.Fatal("sha256 do get não confere")
	}
}

func TestFileGetErrors(t *testing.T) {
	sess := dial(t, start(t, func(c *Config) { c.MaxFile = 1000 }))
	if r, _ := sess.GetFile(filepath.Join(t.TempDir(), "nao-existe"), 30*time.Second); r.Error == "" {
		t.Fatal("ficheiro inexistente devia dar erro")
	}
	big := filepath.Join(t.TempDir(), "big")
	os.WriteFile(big, make([]byte, 5000), 0o644)
	if r, _ := sess.GetFile(big, 30*time.Second); r.Error == "" {
		t.Fatal("ficheiro acima do limite devia dar erro")
	}
}

func TestPutFileBadSha(t *testing.T) {
	sess := dial(t, start(t, nil))
	r, err := sess.PutFile(filepath.Join(t.TempDir(), "x"), []byte("abc"), strings.Repeat("0", 64), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if r.Error == "" || !strings.Contains(r.Error, "SHA-256") {
		t.Fatalf("sha errado devia ser recusado, veio %q", r.Error)
	}
}

func TestUpdateChecks(t *testing.T) {
	// SHA errado é recusado antes de qualquer escrita.
	sess := dial(t, start(t, nil))
	r, err := sess.PushUpdate([]byte("binario falso"), strings.Repeat("a", 64), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if r.Error == "" || !strings.Contains(r.Error, "SHA-256") {
		t.Fatalf("esperava erro de SHA, veio %q", r.Error)
	}
	// Desligado por configuração.
	sess2 := dial(t, start(t, func(c *Config) { c.AllowUpdate = false }))
	r, err = sess2.PushUpdate([]byte("x"), "", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if r.Error == "" || !strings.Contains(r.Error, "desativada") {
		t.Fatalf("esperava 'desativada', veio %q", r.Error)
	}
}

func TestWrongPasswordAndLockout(t *testing.T) {
	addr := start(t, func(c *Config) { c.MaxFails = 2 })
	bad := secure.DeriveKey("password-errada-999")
	for i := 0; i < 2; i++ {
		if _, err := client.Dial(addr, bad, 5*time.Second); err == nil {
			t.Fatal("password errada foi aceite")
		}
	}
	// Agora o IP está bloqueado: nem a password certa entra.
	if _, err := client.Dial(addr, testPSK, 5*time.Second); !errors.Is(err, secure.ErrRejected) {
		t.Fatalf("esperava bloqueio, veio %v", err)
	}
}

func TestAllowList(t *testing.T) {
	allow, err := ParseAllow("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	addr := start(t, func(c *Config) { c.Allow = allow })
	if _, err := client.Dial(addr, testPSK, 5*time.Second); !errors.Is(err, secure.ErrRejected) {
		t.Fatalf("127.0.0.1 devia ser recusado, veio %v", err)
	}
}

func TestConcurrentClients(t *testing.T) {
	addr := start(t, nil)
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sess, err := client.Dial(addr, testPSK, 10*time.Second)
			if err != nil {
				errs <- err
				return
			}
			defer sess.Close()
			want := fmt.Sprintf("cliente%d", i)
			r, err := sess.Exec("echo "+want, "", 60*time.Second)
			if err != nil {
				errs <- err
			} else if strings.TrimSpace(string(r.Stdout)) != want {
				errs <- fmt.Errorf("cliente %d recebeu %q", i, r.Stdout)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestPlaintextNotOnWire(t *testing.T) {
	addr := start(t, nil)
	// Proxy que grava tudo o que passa nos dois sentidos.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var mu sync.Mutex
	var wire []byte
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		u, err := net.Dial("tcp", addr)
		if err != nil {
			c.Close()
			return
		}
		pipe := func(dst, src net.Conn) {
			buf := make([]byte, 4096)
			for {
				n, err := src.Read(buf)
				if n > 0 {
					mu.Lock()
					wire = append(wire, buf[:n]...)
					mu.Unlock()
					dst.Write(buf[:n])
				}
				if err != nil {
					dst.Close()
					return
				}
			}
		}
		go pipe(u, c)
		pipe(c, u)
	}()

	sess := dial(t, ln.Addr().String())
	r, err := sess.Exec("echo SEGREDO_VISIVEL", "", 30*time.Second)
	if err != nil || !strings.Contains(string(r.Stdout), "SEGREDO_VISIVEL") {
		t.Fatalf("exec falhou: %v %q", err, r.Stdout)
	}
	sess.Close()
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(wire) == 0 {
		t.Fatal("nada capturado")
	}
	if strings.Contains(string(wire), "SEGREDO") || strings.Contains(string(wire), "echo") {
		t.Fatal("texto em claro encontrado no tráfego")
	}
}

func TestGuardWindow(t *testing.T) {
	now := time.Unix(0, 0)
	g := newGuard(3, time.Minute, 10*time.Minute)
	g.now = func() time.Time { return now }
	g.fail("1.2.3.4")
	g.fail("1.2.3.4")
	now = now.Add(2 * time.Minute) // janela expirou, contagem recomeça
	if g.fail("1.2.3.4") {
		t.Fatal("não devia bloquear após a janela expirar")
	}
	g.fail("1.2.3.4")
	if !g.fail("1.2.3.4") {
		t.Fatal("devia bloquear à terceira falha")
	}
	if _, locked := g.locked("1.2.3.4"); !locked {
		t.Fatal("devia estar bloqueado")
	}
	now = now.Add(11 * time.Minute)
	if _, locked := g.locked("1.2.3.4"); locked {
		t.Fatal("bloqueio devia ter expirado")
	}
}

func TestParseAllow(t *testing.T) {
	nets, err := ParseAllow("192.168.1.0/24, 10.0.0.5")
	if err != nil || len(nets) != 2 {
		t.Fatalf("%v %v", nets, err)
	}
	if !nets[0].Contains(net.ParseIP("192.168.1.77")) || !nets[1].Contains(net.ParseIP("10.0.0.5")) || nets[1].Contains(net.ParseIP("10.0.0.6")) {
		t.Fatal("redes erradas")
	}
	if _, err := ParseAllow("nada"); err == nil {
		t.Fatal("devia falhar")
	}
}
