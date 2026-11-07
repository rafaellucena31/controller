package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const defaultShell = "powershell"

var shells = map[string]shell{
	"powershell": {find: cached(func() (string, error) { return exec.LookPath("powershell.exe") }), build: buildPowerShell},
	"pwsh":       {find: cached(findPwsh), build: buildPowerShell},
	"cmd":        {find: cached(findCmd), build: buildCmd},
	"bash":       {find: cached(findGitBash), build: buildGitBash},
	Direct:       {find: findDirect, build: buildDirect},
}

const createNoWindow = 0x08000000

// killTreeOnCancel esconde a janela da consola e, no cancelamento,
// mata a árvore de processos inteira e não só o processo principal.
func killTreeOnCancel(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
	cmd.Cancel = func() error {
		k := exec.Command("taskkill.exe", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
		_ = k.Run()
		_ = cmd.Process.Kill()
		return nil
	}
}

func cached(f func() (string, error)) func() (string, error) { return sync.OnceValues(f) }

func findPwsh() (string, error) {
	if p, err := exec.LookPath("pwsh.exe"); err == nil {
		return p, nil
	}
	p := filepath.Join(os.Getenv("ProgramFiles"), "PowerShell", "7", "pwsh.exe")
	if fileExists(p) {
		return p, nil
	}
	return "", errors.New("pwsh.exe (PowerShell 7) não encontrado")
}

func findCmd() (string, error) {
	if p := os.Getenv("ComSpec"); p != "" && fileExists(p) {
		return p, nil
	}
	return exec.LookPath("cmd.exe")
}

// findGitBash procura o bash do Git for Windows. Não usa o PATH diretamente,
// porque C:\Windows\System32\bash.exe é o lançador do WSL.
func findGitBash() (string, error) {
	if p := os.Getenv("CONTROLLER_GIT_BASH"); p != "" {
		if fileExists(p) {
			return p, nil
		}
		return "", errors.New("CONTROLLER_GIT_BASH aponta para um ficheiro que não existe: " + p)
	}
	var candidates []string
	if git, err := exec.LookPath("git.exe"); err == nil {
		// git.exe fica em <Git>\cmd, <Git>\bin ou <Git>\mingw64\bin.
		dir := filepath.Dir(git)
		candidates = append(candidates,
			filepath.Join(dir, "..", "bin", "bash.exe"),
			filepath.Join(dir, "..", "..", "bin", "bash.exe"))
	}
	for _, base := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs")} {
		if base != "" {
			candidates = append(candidates, filepath.Join(base, "Git", "bin", "bash.exe"))
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, "scoop", "apps", "git", "current", "bin", "bash.exe"))
	}
	for _, c := range candidates {
		if fileExists(c) {
			return filepath.Clean(c), nil
		}
	}
	return "", errors.New("Git Bash não encontrado: instale o Git for Windows ou defina CONTROLLER_GIT_BASH")
}

// cmdMaxLine fica abaixo do limite de 8191 caracteres do cmd.exe.
const cmdMaxLine = 8000

// cmdEnv transporta o comando do cmd exterior para o interior.
const cmdEnv = "CONTROLLER_CMD"

// buildCmd corre o comando no cmd.exe com a página de código UTF-8.
//
// O cmd fixa a página de código antes de executar uma linha, por isso
// "chcp 65001 & comando" ainda escreve os acentos na página antiga. Um cmd
// exterior muda para UTF-8 e lança um cmd interior com o comando. O comando
// chega ao interior por uma variável de ambiente expandida com !...!, que o
// cmd exterior não volta a interpretar. O interior usa /s, por isso o comando
// tem a mesma semântica que numa consola interativa (ex.: for %i).
//
// Comandos com várias linhas ou muito longos vão para um ficheiro .cmd,
// porque o cmd /c só executa a primeira linha.
func buildCmd(ctx context.Context, exe string, spec Spec) (*exec.Cmd, func(), error) {
	inner, cleanup := spec.Command, func() {}
	if strings.ContainsAny(inner, "\r\n") || len(inner) > cmdMaxLine {
		body := "@echo off\r\n" + strings.ReplaceAll(strings.ReplaceAll(inner, "\r\n", "\n"), "\n", "\r\n") + "\r\n"
		path, clean, err := tempScript("controller-*.cmd", body)
		if err != nil {
			return nil, nil, err
		}
		inner, cleanup = `"`+path+`"`, clean
	}
	cmd := exec.CommandContext(ctx, exe)
	// A linha de comando é passada sem o escape do Go, que o cmd não entende.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: `cmd.exe /d /v:on /s /c "chcp 65001>nul & cmd.exe /d /s /c "!` + cmdEnv + `!""`,
	}
	cmd.Env = append(os.Environ(), cmdEnv+"="+inner)
	return cmd, cleanup, nil
}

// buildGitBash corre o comando no bash do Git for Windows.
func buildGitBash(ctx context.Context, exe string, spec Spec) (*exec.Cmd, func(), error) {
	var cmd *exec.Cmd
	cleanup := func() {}
	if len(spec.Command) <= maxCmdLine {
		cmd = exec.CommandContext(ctx, exe, "-c", spec.Command)
	} else {
		path, clean, err := tempScript("controller-*.sh", spec.Command)
		if err != nil {
			return nil, nil, err
		}
		cleanup = clean
		cmd = exec.CommandContext(ctx, exe, filepath.ToSlash(path))
	}
	// CHERE_INVOKING impede o perfil do Git Bash de mudar para a pasta pessoal.
	cmd.Env = append(os.Environ(), "CHERE_INVOKING=1")
	return cmd, cleanup, nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
