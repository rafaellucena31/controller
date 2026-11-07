package runner

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

var win = runtime.GOOS == "windows"

func pick(windows, unix string) string {
	if win {
		return windows
	}
	return unix
}

// cases tem, para cada shell, os comandos de teste nessa sintaxe.
type cases struct {
	echo, quotes, fail, multi, sleep string
	long                             func() string
}

var psCases = cases{
	echo:   "echo hello",
	quotes: `Write-Output "a ""b"" 'c' ção"`,
	fail:   "[Console]::Error.WriteLine('oops'); exit 3",
	multi:  "$a = 'um'\n$b = 'dois'\nWrite-Output \"$a $b\"",
	sleep:  "Start-Sleep -Seconds 60",
	long:   func() string { return strings.Repeat("$null = 1\n", 3500) + "echo fim" },
}

var posixCases = cases{
	echo:   "echo hello",
	quotes: `echo "a \"b\" 'c' ção"`,
	fail:   "echo oops 1>&2; exit 3",
	multi:  "A=um\nB=dois\necho \"$A $B\"",
	sleep:  "sleep 60",
	long:   func() string { return strings.Repeat(": noop\n", 16000) + "echo fim" },
}

var cmdCases = cases{
	echo:   "echo hello",
	quotes: `echo a "b" 'c' ção`,
	fail:   "echo oops 1>&2 & exit /b 3",
	multi:  "set A=um\nset B=dois\necho %A% %B%",
	sleep:  "ping -n 60 127.0.0.1 >nul",
	long:   func() string { return strings.Repeat("rem x\n", 2000) + "echo fim" },
}

var shellCases = map[string]cases{
	"powershell": psCases,
	"pwsh":       psCases,
	"bash":       posixCases,
	"sh":         posixCases,
	"cmd":        cmdCases,
}

func TestShells(t *testing.T) {
	for _, name := range Known() {
		if name == Direct {
			continue
		}
		c, ok := shellCases[name]
		if !ok {
			t.Fatalf("faltam casos de teste para a shell %s", name)
		}
		t.Run(name, func(t *testing.T) {
			if err := Check(name); err != nil {
				t.Skip(err)
			}
			t.Parallel()
			run := func(cmd string, timeout time.Duration) Result {
				return Run(context.Background(), Spec{Shell: name, Command: cmd}, "", timeout, 1<<20)
			}
			out := func(r Result) string { return strings.TrimSpace(string(r.Stdout)) }

			if r := run(c.echo, 30*time.Second); r.ExitCode != 0 || out(r) != "hello" {
				t.Errorf("echo: exit=%d stdout=%q stderr=%q err=%v", r.ExitCode, r.Stdout, r.Stderr, r.Err)
			}
			if r := run(c.quotes, 30*time.Second); out(r) != `a "b" 'c' ção` {
				t.Errorf("aspas: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}
			if r := run(c.fail, 30*time.Second); r.ExitCode != 3 || !strings.Contains(string(r.Stderr), "oops") {
				t.Errorf("falha: exit=%d stderr=%q err=%v", r.ExitCode, r.Stderr, r.Err)
			}
			if r := run(c.multi, 30*time.Second); out(r) != "um dois" {
				t.Errorf("várias linhas: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}
			if r := run(c.long(), 60*time.Second); out(r) != "fim" {
				t.Errorf("script longo: stdout=%q stderr=%q err=%v", r.Stdout, r.Stderr, r.Err)
			}
			start := time.Now()
			if r := run(c.sleep, 2*time.Second); !r.TimedOut || time.Since(start) > 20*time.Second {
				t.Errorf("timeout: timed_out=%v demorou %v", r.TimedOut, time.Since(start))
			}
		})
	}
}

func TestDefaultShellAvailable(t *testing.T) {
	if err := Check(DefaultShell()); err != nil {
		t.Fatal(err)
	}
	if len(Shells()) < 2 {
		t.Fatalf("esperava pelo menos a shell padrão e direct, veio %v", Shells())
	}
}

func TestUnknownShell(t *testing.T) {
	r := Run(context.Background(), Spec{Shell: "nao-existe", Command: "echo x"}, "", time.Minute, 1<<20)
	if r.Err == nil || r.ExitCode != -1 {
		t.Fatalf("devia falhar: %+v", r)
	}
}

func TestDirect(t *testing.T) {
	want, _ := os.Hostname()
	r := Run(context.Background(), Spec{Shell: Direct, Args: []string{"hostname"}}, "", 30*time.Second, 1<<20)
	if r.ExitCode != 0 || !strings.EqualFold(strings.TrimSpace(string(r.Stdout)), want) {
		t.Fatalf("exit=%d stdout=%q err=%v", r.ExitCode, r.Stdout, r.Err)
	}
	if r := Run(context.Background(), Spec{Shell: Direct, Command: "hostname"}, "", 30*time.Second, 1<<20); r.Err == nil {
		t.Fatal("direct sem Args devia falhar")
	}
	if r := Run(context.Background(), Spec{Shell: Direct, Args: []string{"programa-que-nao-existe-xyz"}}, "", 30*time.Second, 1<<20); r.Err == nil {
		t.Fatal("programa inexistente devia falhar")
	}
}

func TestTruncation(t *testing.T) {
	r := Run(context.Background(), Spec{Command: pick("'x' * 5000", `head -c 5000 /dev/zero | tr '\0' x`)}, "", 30*time.Second, 1000)
	if !r.Truncated || len(r.Stdout) != 1000 {
		t.Fatalf("truncated=%v len=%d", r.Truncated, len(r.Stdout))
	}
}

func TestCwd(t *testing.T) {
	dir := t.TempDir()
	r := Run(context.Background(), Spec{Command: pick("(Get-Location).Path", "pwd")}, dir, 30*time.Second, 1<<20)
	got, _ := os.Stat(strings.TrimSpace(string(r.Stdout)))
	want, _ := os.Stat(dir)
	if got == nil || !os.SameFile(got, want) {
		t.Fatalf("cwd=%q, esperado %q", r.Stdout, dir)
	}
}

func TestBadCwd(t *testing.T) {
	r := Run(context.Background(), Spec{Command: "echo x"}, "/nao/existe/xyz", 30*time.Second, 1<<20)
	if r.Err == nil || r.ExitCode != -1 {
		t.Fatalf("devia falhar: %+v", r)
	}
}
