// Package runner executa comandos numa das shells suportadas pelo sistema.
package runner

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// Direct executa o programa com os argumentos dados, sem shell.
const Direct = "direct"

// Spec descreve o que executar.
type Spec struct {
	Shell   string   // vazio = DefaultShell()
	Command string   // texto passado à shell
	Args    []string // programa e argumentos; obrigatório com Direct
}

// Result é o resultado de um comando.
type Result struct {
	Stdout, Stderr []byte
	ExitCode       int
	Duration       time.Duration
	TimedOut       bool
	Truncated      bool
	Err            error // erro ao arrancar ou cancelamento; nesse caso ExitCode = -1
}

// shell é uma shell suportada. find devolve o executável ou erro se não existir.
// build cria o processo; o cleanup devolvido apaga ficheiros temporários.
type shell struct {
	find  func() (string, error)
	build func(ctx context.Context, exe string, spec Spec) (*exec.Cmd, func(), error)
}

// DefaultShell devolve a shell padrão do sistema.
func DefaultShell() string { return defaultShell }

// Shells devolve as shells instaladas e utilizáveis neste sistema.
func Shells() []string {
	var out []string
	for name, s := range shells {
		if _, err := s.find(); err == nil {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// Known devolve todas as shells que este sistema suporta, instaladas ou não.
func Known() []string {
	var out []string
	for name := range shells {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Check confirma que a shell existe neste sistema e está instalada.
func Check(name string) error {
	s, ok := shells[name]
	if !ok {
		return fmt.Errorf("shell %q não suportada neste sistema (opções: %s)", name, strings.Join(Known(), ", "))
	}
	if _, err := s.find(); err != nil {
		return fmt.Errorf("shell %q não está disponível: %w", name, err)
	}
	return nil
}

func prepare(ctx context.Context, spec Spec) (*exec.Cmd, func(), error) {
	if spec.Shell == "" {
		spec.Shell = defaultShell
	}
	if err := Check(spec.Shell); err != nil {
		return nil, nil, err
	}
	s := shells[spec.Shell]
	exe, _ := s.find()
	if spec.Shell == Direct {
		if len(spec.Args) == 0 || spec.Args[0] == "" {
			return nil, nil, errors.New("o modo direct precisa do programa e dos argumentos em separado")
		}
	} else if strings.TrimSpace(spec.Command) == "" {
		return nil, nil, errors.New("comando vazio")
	}
	cmd, cleanup, err := s.build(ctx, exe, spec)
	if err != nil {
		return nil, nil, err
	}
	killTreeOnCancel(cmd)
	return cmd, cleanup, nil
}

// Run executa spec, com timeout e limite de saída por stream.
// O cancelamento de parent, por exemplo no encerramento do servidor, também mata o processo.
func Run(parent context.Context, spec Spec, cwd string, timeout time.Duration, maxOutput int) Result {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	cmd, cleanup, err := prepare(ctx, spec)
	if err != nil {
		return Result{ExitCode: -1, Err: err}
	}
	defer cleanup()
	cmd.Dir = cwd
	cmd.WaitDelay = 5 * time.Second // não esperar para sempre por netos que herdaram os pipes
	stdout := &limitedBuffer{max: maxOutput}
	stderr := &limitedBuffer{max: maxOutput}
	cmd.Stdout, cmd.Stderr = stdout, stderr

	start := time.Now()
	err = cmd.Run()
	res := Result{
		Stdout:    stdout.buf,
		Stderr:    stderr.buf,
		Duration:  time.Since(start),
		Truncated: stdout.truncated || stderr.truncated,
	}

	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.TimedOut = true
		res.ExitCode = -1
	case parent.Err() != nil:
		res.ExitCode = -1
		res.Err = errors.New("cancelado: o servidor está a encerrar")
	case err == nil:
		res.ExitCode = 0
	default:
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
			res.ExitCode = ee.ExitCode()
		case errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil:
			res.ExitCode = cmd.ProcessState.ExitCode()
		default:
			res.ExitCode = -1
			res.Err = err
		}
	}
	return res
}

// direct cria o processo sem shell. É igual em todos os sistemas.
func buildDirect(ctx context.Context, _ string, spec Spec) (*exec.Cmd, func(), error) {
	return exec.CommandContext(ctx, spec.Args[0], spec.Args[1:]...), func() {}, nil
}

func findDirect() (string, error) { return "", nil }

// limitedBuffer guarda até max bytes e descarta o resto sem bloquear o processo.
type limitedBuffer struct {
	buf       []byte
	max       int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - len(b.buf); room > 0 {
		if len(p) > room {
			b.buf = append(b.buf, p[:room]...)
			b.truncated = true
		} else {
			b.buf = append(b.buf, p...)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}
