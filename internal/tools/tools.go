// Package tools implementa as ferramentas que o agent oferece ao Claude para
// ver o código da máquina local. Só funcionam dentro das pastas autorizadas
// (Roots) e correm com o utilizador do agent. Por omissão são só de leitura;
// as de escrita (ver write.go) só existem num Set com Write ligado.
package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	maxReadLines  = 2000
	maxReadBytes  = 256 << 10
	maxLineRunes  = 2000
	maxListItems  = 500
	maxMatches    = 200
	maxGrepFile   = 2 << 20
	maxCmdOutput  = 200 << 10
	gitTimeout    = 60 * time.Second
	checkTimeout  = 10 * time.Minute
	maxFoundFiles = 500
)

// skipDirs não são percorridas por grep nem find_files.
var skipDirs = map[string]bool{
	".git": true, "node_modules": true, ".vs": true, "bin": true, "obj": true,
	"packages": true, "dist": true, "out": true, ".next": true, "target": true, "venv": true, "__pycache__": true,
}

// Spec descreve uma ferramenta no formato que o MCP espera.
type Spec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// Set é o conjunto de ferramentas de um agent.
type Set struct {
	Roots  []string          // pastas autorizadas; a primeira é a base dos caminhos relativos
	Checks map[string]string // nome -> comando pré-definido que run_check pode correr
	// Write acrescenta write_file, edit_file, run_command e upload_file. Quem cria o Set
	// decide: o agent só o liga em pedidos que o utilizador autorizou a escrever.
	Write bool
	// Unrestricted tira o limite das pastas: Roots[0] passa a ser só o ponto de
	// partida (base dos caminhos relativos e pasta dos comandos).
	Unrestricted bool
	// ReadAnywhere tira o limite só à leitura; a escrita continua dentro de
	// Roots. É o que os planos usam, para o trabalho ficar todo na worktree.
	ReadAnywhere bool
}

// New valida as pastas e devolve o conjunto.
func New(roots []string, checks map[string]string) (*Set, error) {
	s := &Set{Checks: checks}
	for _, r := range roots {
		abs, err := filepath.Abs(r)
		if err != nil {
			return nil, err
		}
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return nil, fmt.Errorf("pasta %q: %w", r, err)
		}
		if st, err := os.Stat(real); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("%q não é uma pasta", r)
		}
		s.Roots = append(s.Roots, real)
	}
	return s, nil
}

func schema(props string, required ...string) json.RawMessage {
	req, _ := json.Marshal(required)
	if required == nil {
		req = []byte("[]")
	}
	return json.RawMessage(`{"type":"object","properties":{` + props + `},"required":` + string(req) + `}`)
}

// List devolve as ferramentas disponíveis. Sem pastas autorizadas não há nenhuma.
func (s *Set) List() []Spec {
	if len(s.Roots) == 0 {
		return nil
	}
	where := "Allowed folders on the remote machine: " + strings.Join(s.Roots, "; ") +
		". Paths may be absolute inside an allowed folder, or relative to the first one."
	switch {
	case s.Unrestricted:
		where = "Project folder on the remote machine: " + s.Roots[0] +
			". Relative paths are relative to it; absolute paths anywhere on that machine are also accepted."
	case s.ReadAnywhere:
		where = "Working folder on the remote machine: " + s.Roots[0] +
			". Relative paths are relative to it. Absolute paths elsewhere on that machine can be read, but changes must stay inside the working folder."
	}
	specs := []Spec{
		{"list_dir", "List the files and folders in a directory of the remote machine. " + where,
			schema(`"path":{"type":"string","description":"Directory to list. Defaults to the first allowed folder."}`)},
		{"read_file", fmt.Sprintf("Read a text file from the remote machine, with line numbers. Returns at most %d lines per call; use offset and limit for larger files. %s", maxReadLines, where),
			schema(`"path":{"type":"string"},"offset":{"type":"integer","description":"First line to read (1-based)."},"limit":{"type":"integer","description":"Number of lines to read."}`, "path")},
		{"grep", fmt.Sprintf("Search file contents on the remote machine with a regular expression (Go/RE2 syntax). Returns up to %d matching lines as path:line:text. Skips .git, node_modules, bin, obj and similar folders. %s", maxMatches, where),
			schema(`"pattern":{"type":"string"},"path":{"type":"string","description":"File or directory to search. Defaults to the first allowed folder."},"glob":{"type":"string","description":"Only search files whose name matches this pattern, e.g. *.cs"},"ignore_case":{"type":"boolean"}`, "pattern")},
		{"find_files", fmt.Sprintf("Find files on the remote machine by name pattern (e.g. *.csproj, Bootstrapper.cs). Returns up to %d paths. %s", maxFoundFiles, where),
			schema(`"name":{"type":"string","description":"File name pattern with * and ? wildcards."},"path":{"type":"string","description":"Directory to search. Defaults to the first allowed folder."}`, "name")},
		{"git", "Run a read-only git command in a repository on the remote machine. Allowed subcommands: " + strings.Join(gitAllowedList(), ", ") + ". " + where,
			schema(`"args":{"type":"array","items":{"type":"string"},"description":"Arguments after 'git', e.g. [\"diff\",\"--stat\",\"HEAD~1\"]."},"path":{"type":"string","description":"Repository directory. Defaults to the first allowed folder."}`, "args")},
	}
	if len(s.Checks) > 0 {
		names := make([]string, 0, len(s.Checks))
		for n := range s.Checks {
			names = append(names, n)
		}
		sort.Strings(names)
		specs = append(specs, Spec{"run_check", "Run one of the predefined build/test commands on the remote machine and return its output and exit code. Available checks: " + strings.Join(names, ", ") + ".",
			schema(`"name":{"type":"string","description":"Name of the predefined check."}`, "name")})
	}
	specs = append(specs, transferSpec(DownloadTool, where))
	if s.Write {
		specs = append(specs, writeSpecs(where)...)
		specs = append(specs, transferSpec(UploadTool, where))
	}
	return specs
}

// Invoke executa uma ferramenta. O texto devolvido é o que o Claude vê; isErr
// marca um resultado de erro (que o Claude também vê, para poder corrigir).
func (s *Set) Invoke(ctx context.Context, name string, args json.RawMessage) (text string, isErr bool) {
	if len(s.Roots) == 0 {
		return "no folders are authorized on this machine", true
	}
	var out string
	var err error
	switch name {
	case "list_dir":
		out, err = s.listDir(args)
	case "read_file":
		out, err = s.readFile(args)
	case "grep":
		out, err = s.grep(ctx, args)
	case "find_files":
		out, err = s.findFiles(ctx, args)
	case "git":
		out, err = s.git(ctx, args)
	case "run_check":
		out, err = s.runCheck(ctx, args)
	case "write_file", "edit_file", "run_command":
		if !s.Write {
			err = fmt.Errorf("%s is not available: this request is read-only", name)
			break
		}
		switch name {
		case "write_file":
			out, err = s.writeFile(args)
		case "edit_file":
			out, err = s.editFile(args)
		default:
			out, err = s.runCommand(ctx, args)
		}
	case UploadTool, DownloadTool:
		// O hub trata destas duas; se a chamada chega aqui, ele ainda não as conhece.
		err = fmt.Errorf("%s needs a newer controller-hub: the hub has to be updated before files can be copied", name)
	default:
		if op, ok := strings.CutPrefix(name, TransferPrefix); ok {
			out, err = s.transfer(op, args)
			break
		}
		err = fmt.Errorf("unknown tool %q", name)
	}
	if err != nil {
		return "error: " + err.Error(), true
	}
	return out, false
}

// resolve converte um caminho pedido num caminho real dentro de uma pasta
// autorizada. Segue ligações simbólicas antes de verificar, para que uma
// ligação dentro da pasta não sirva para sair dela.
func (s *Set) resolve(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return s.Roots[0], nil
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(s.Roots[0], p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%s does not exist", abs)
		}
		return "", err
	}
	if s.Unrestricted || s.ReadAnywhere {
		return real, nil
	}
	for _, root := range s.Roots {
		if within(root, real) {
			return real, nil
		}
	}
	return "", fmt.Errorf("%s is outside the allowed folders", abs)
}

func within(root, p string) bool {
	if runtime.GOOS == "windows" {
		root, p = strings.ToLower(root), strings.ToLower(p)
	}
	if p == root {
		return true
	}
	return strings.HasPrefix(p, strings.TrimRight(root, `\/`)+string(filepath.Separator))
}

func decode(args json.RawMessage, v any) error {
	if len(args) == 0 {
		return nil
	}
	if err := json.Unmarshal(args, v); err != nil {
		return fmt.Errorf("invalid arguments: %v", err)
	}
	return nil
}

func (s *Set) listDir(args json.RawMessage) (string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	dir, err := s.resolve(a.Path)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", dir)
	for i, e := range entries {
		if i == maxListItems {
			fmt.Fprintf(&b, "... %d more entries not shown\n", len(entries)-maxListItems)
			break
		}
		if e.IsDir() {
			fmt.Fprintf(&b, "  [dir]  %s\n", e.Name())
		} else if info, err := e.Info(); err == nil {
			fmt.Fprintf(&b, "  %8d  %s\n", info.Size(), e.Name())
		}
	}
	return b.String(), nil
}

func (s *Set) readFile(args json.RawMessage) (string, error) {
	var a struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if a.Path == "" {
		return "", errors.New("path is required")
	}
	p, err := s.resolve(a.Path)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(p); err != nil {
		return "", err
	} else if st.IsDir() {
		return "", fmt.Errorf("%s is a directory; use list_dir", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if a.Offset < 1 {
		a.Offset = 1
	}
	if a.Limit < 1 || a.Limit > maxReadLines {
		a.Limit = maxReadLines
	}

	var b strings.Builder
	r := bufio.NewReaderSize(f, 64<<10)
	line, shown := 0, 0
	more := false
	for {
		raw, rerr := r.ReadBytes('\n')
		if len(raw) > 0 {
			line++
			if line == 1 && isBinary(raw) {
				return "", fmt.Errorf("%s looks like a binary file", p)
			}
			if line >= a.Offset {
				if shown == a.Limit || b.Len() > maxReadBytes {
					more = true
					break
				}
				text := strings.ToValidUTF8(strings.TrimRight(string(raw), "\r\n"), "?")
				if rs := []rune(text); len(rs) > maxLineRunes {
					text = string(rs[:maxLineRunes]) + " …[line truncated]"
				}
				fmt.Fprintf(&b, "%6d\t%s\n", line, text)
				shown++
			}
		}
		if rerr != nil {
			break
		}
	}
	if shown == 0 {
		return fmt.Sprintf("(no lines: the file has %d lines)", line), nil
	}
	if more {
		fmt.Fprintf(&b, "... more lines follow; call again with offset=%d\n", a.Offset+shown)
	}
	return b.String(), nil
}

func isBinary(b []byte) bool {
	if len(b) > 8000 {
		b = b[:8000]
	}
	// Um byte nulo é o sinal habitual de binário. Ficheiros de texto noutras
	// codificações (ANSI, por exemplo) passam e são mostrados como estão.
	return bytes.IndexByte(b, 0) >= 0
}

// walk percorre os ficheiros de start, saltando as pastas de skipDirs.
func (s *Set) walk(ctx context.Context, start string, fn func(path string, d fs.DirEntry) (stop bool)) error {
	return filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if path != start && skipDirs[strings.ToLower(d.Name())] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if fn(path, d) {
			return filepath.SkipAll
		}
		return nil
	})
}

func (s *Set) grep(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		Pattern    string `json:"pattern"`
		Path       string `json:"path"`
		Glob       string `json:"glob"`
		IgnoreCase bool   `json:"ignore_case"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if a.Pattern == "" {
		return "", errors.New("pattern is required")
	}
	expr := a.Pattern
	if a.IgnoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return "", fmt.Errorf("invalid pattern: %v", err)
	}
	if a.Glob != "" {
		if _, err := filepath.Match(a.Glob, "x"); err != nil {
			return "", fmt.Errorf("invalid glob: %v", err)
		}
	}
	start, err := s.resolve(a.Path)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	var b strings.Builder
	n, files := 0, 0
	werr := s.walk(ctx, start, func(path string, d fs.DirEntry) bool {
		if a.Glob != "" {
			if ok, _ := filepath.Match(strings.ToLower(a.Glob), strings.ToLower(d.Name())); !ok {
				return false
			}
		}
		if info, err := d.Info(); err != nil || info.Size() > maxGrepFile {
			return false
		}
		data, err := os.ReadFile(path)
		if err != nil || isBinary(data) {
			return false
		}
		files++
		for i, line := range bytes.Split(data, []byte("\n")) {
			if re.Match(line) {
				text := strings.ToValidUTF8(strings.TrimRight(string(line), "\r"), "?")
				if rs := []rune(text); len(rs) > 300 {
					text = string(rs[:300]) + "…"
				}
				fmt.Fprintf(&b, "%s:%d:%s\n", path, i+1, text)
				if n++; n == maxMatches {
					return true
				}
			}
		}
		return false
	})
	switch {
	case errors.Is(werr, context.DeadlineExceeded):
		fmt.Fprintf(&b, "... search timed out after 60s; narrow the path or use glob\n")
	case n == maxMatches:
		fmt.Fprintf(&b, "... stopped at %d matches; narrow the search\n", maxMatches)
	case n == 0:
		return fmt.Sprintf("no matches in %d files under %s", files, start), nil
	}
	return b.String(), nil
}

func (s *Set) findFiles(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if a.Name == "" {
		return "", errors.New("name is required")
	}
	if _, err := filepath.Match(a.Name, "x"); err != nil {
		return "", fmt.Errorf("invalid name pattern: %v", err)
	}
	start, err := s.resolve(a.Path)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var b strings.Builder
	n := 0
	s.walk(ctx, start, func(path string, d fs.DirEntry) bool {
		if ok, _ := filepath.Match(strings.ToLower(a.Name), strings.ToLower(d.Name())); ok {
			fmt.Fprintln(&b, path)
			n++
		}
		return n == maxFoundFiles
	})
	if n == 0 {
		return "no files match " + a.Name + " under " + start, nil
	}
	if n == maxFoundFiles {
		fmt.Fprintf(&b, "... stopped at %d files; narrow the search\n", maxFoundFiles)
	}
	return b.String(), nil
}

// gitAllowed são os subcomandos que não alteram o repositório.
var gitAllowed = map[string]bool{
	"status": true, "diff": true, "log": true, "show": true, "blame": true,
	"ls-files": true, "rev-parse": true, "describe": true, "shortlog": true, "grep": true,
}

func gitAllowedList() []string {
	out := make([]string, 0, len(gitAllowed)+1)
	for k := range gitAllowed {
		out = append(out, k)
	}
	out = append(out, "branch (list only)")
	sort.Strings(out)
	return out
}

func (s *Set) git(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		Args []string `json:"args"`
		Path string   `json:"path"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if len(a.Args) == 0 {
		return "", errors.New("args is required")
	}
	sub := a.Args[0]
	switch {
	case gitAllowed[sub]:
	case sub == "branch":
		// "git branch <nome>" criaria um ramo: só as formas de listagem passam.
		for _, x := range a.Args[1:] {
			switch x {
			case "-a", "-r", "-v", "-vv", "--all", "--remotes", "--list", "--show-current", "--no-color":
			default:
				return "", fmt.Errorf("git branch only accepts listing options here, not %q", x)
			}
		}
	default:
		return "", fmt.Errorf("git %s is not allowed; allowed: %s", sub, strings.Join(gitAllowedList(), ", "))
	}
	for _, x := range a.Args[1:] {
		l := strings.ToLower(x)
		// Opções que escrevem ficheiros ou correm programas externos.
		if strings.HasPrefix(l, "--output") || strings.HasPrefix(l, "--ext-diff") || strings.HasPrefix(l, "--textconv") ||
			strings.HasPrefix(l, "--open-files-in-pager") || l == "-o" {
			return "", fmt.Errorf("option %q is not allowed", x)
		}
	}
	dir, err := s.resolve(a.Path)
	if err != nil {
		return "", err
	}
	full := []string{"-C", dir, "--no-pager", "-c", "core.fsmonitor=false", "-c", "diff.external=", sub}
	if sub == "diff" || sub == "show" || sub == "log" {
		full = append(full, "--no-ext-diff", "--no-textconv")
	}
	full = append(full, a.Args[1:]...)

	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat")
	out, code, err := run(cmd)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git exited with code %d:\n%s", code, out)
	}
	if out == "" {
		out = "(no output)"
	}
	return out, nil
}

func (s *Set) runCheck(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		Name string `json:"name"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	command, ok := s.Checks[a.Name]
	if !ok {
		return "", fmt.Errorf("unknown check %q", a.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", command)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", command)
	}
	cmd.Dir = s.Roots[0]
	out, code, err := run(cmd)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("exit code: %d\n%s", code, out), nil
}

// RunCheck corre um comando de verificação em dir e devolve a saída e o código.
// É o mesmo que run_check faz, para quem orquestra sem passar pelo Claude.
func RunCheck(ctx context.Context, dir, command string) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	cmd := shellCommand(ctx, command)
	cmd.Dir = dir
	return run(cmd)
}

func shellCommand(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", command)
	}
	return exec.CommandContext(ctx, "sh", "-c", command)
}

// Exec corre um programa em dir e devolve a saída combinada (limitada) e o
// código de saída, sem abrir janelas. Para quem orquestra (git, verificações).
func Exec(ctx context.Context, dir, name string, args ...string) (string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	return run(cmd)
}

// HideWindow evita que cmd abra uma janela de consola.
func HideWindow(cmd *exec.Cmd) { hideWindow(cmd) }

// run corre cmd e devolve a saída combinada (limitada) e o código de saída.
func run(cmd *exec.Cmd) (string, int, error) {
	var buf capped
	cmd.Stdout, cmd.Stderr = &buf, &buf
	hideWindow(cmd)
	cmd.WaitDelay = 5 * time.Second // não fica preso a processos filhos que herdaram a saída
	err := cmd.Run()
	out := buf.String()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return out, 0, nil
	case errors.As(err, &ee):
		return out, ee.ExitCode(), nil
	default:
		return out, -1, err
	}
}

// capped guarda só os primeiros maxCmdOutput bytes.
type capped struct {
	b    bytes.Buffer
	lost bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := maxCmdOutput - c.b.Len(); room > 0 {
		if len(p) > room {
			c.b.Write(p[:room])
			c.lost = true
		} else {
			c.b.Write(p)
		}
	} else if len(p) > 0 {
		c.lost = true
	}
	return len(p), nil
}

func (c *capped) String() string {
	s := strings.ToValidUTF8(c.b.String(), "?")
	if c.lost {
		s += "\n... output truncated"
	}
	return s
}
