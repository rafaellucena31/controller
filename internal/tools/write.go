package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxWriteBytes     = 2 << 20
	defaultCmdTimeout = 2 * time.Minute
	maxCmdTimeout     = 10 * time.Minute
)

// protectedDirs não podem ser escritas por write_file/edit_file: o estado do
// git (hooks, configuração) e o do próprio orquestrador.
var protectedDirs = map[string]bool{".git": true, ".controller": true}

func writeSpecs(where string) []Spec {
	return []Spec{
		{"write_file", "Create or overwrite a text file on the remote machine with the given content. Missing parent folders are created. Prefer edit_file for small changes to existing files. " + where,
			schema(`"path":{"type":"string"},"content":{"type":"string","description":"Full new content of the file."}`, "path", "content")},
		{"edit_file", "Replace an exact piece of text in a file on the remote machine. old_string must match exactly (without the line-number prefix shown by read_file) and must be unique unless replace_all is true. " + where,
			schema(`"path":{"type":"string"},"old_string":{"type":"string"},"new_string":{"type":"string"},"replace_all":{"type":"boolean"}`, "path", "old_string", "new_string")},
		{"run_command", fmt.Sprintf("Run a shell command on the remote machine (PowerShell on Windows, sh elsewhere) inside an allowed folder, and return its output and exit code. Default timeout %d s, maximum %d s. Use it for builds, tests and file operations such as delete or move. %s",
			int(defaultCmdTimeout.Seconds()), int(maxCmdTimeout.Seconds()), where),
			schema(`"command":{"type":"string"},"path":{"type":"string","description":"Working directory. Defaults to the first allowed folder."},"timeout_seconds":{"type":"integer"}`, "command")},
	}
}

// resolveNew é como resolve, mas o ficheiro pode ainda não existir: verifica a
// pasta existente mais próxima (seguindo ligações simbólicas) e recusa as
// pastas protegidas.
func (s *Set) resolveNew(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", errors.New("path is required")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(s.Roots[0], p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	// Sobe até encontrar algo que existe; o resto do caminho é criado depois.
	existing, rest := abs, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", fmt.Errorf("%s is outside the allowed folders", abs)
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	full := filepath.Join(real, rest)
	if s.Unrestricted {
		for _, part := range strings.Split(full, string(filepath.Separator)) {
			if protectedDirs[strings.ToLower(part)] {
				return "", fmt.Errorf("%s is inside a protected folder (%s)", abs, part)
			}
		}
		return full, nil
	}
	for _, root := range s.Roots {
		if !within(root, full) {
			continue
		}
		rel, _ := filepath.Rel(root, full)
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			if protectedDirs[strings.ToLower(part)] {
				return "", fmt.Errorf("%s is inside a protected folder (%s)", abs, part)
			}
		}
		return full, nil
	}
	return "", fmt.Errorf("%s is outside the allowed folders", abs)
}

func (s *Set) writeFile(args json.RawMessage) (string, error) {
	var a struct {
		Path    string  `json:"path"`
		Content *string `json:"content"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if a.Content == nil {
		return "", errors.New("content is required")
	}
	if len(*a.Content) > maxWriteBytes {
		return "", fmt.Errorf("content is too large (maximum %d KB)", maxWriteBytes>>10)
	}
	p, err := s.resolveNew(a.Path)
	if err != nil {
		return "", err
	}
	verb := "created"
	if st, err := os.Stat(p); err == nil {
		if st.IsDir() {
			return "", fmt.Errorf("%s is a directory", p)
		}
		verb = "overwrote"
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, []byte(*a.Content), 0o644); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s %s (%d bytes)", verb, p, len(*a.Content)), nil
}

func (s *Set) editFile(args json.RawMessage) (string, error) {
	var a struct {
		Path       string `json:"path"`
		Old        string `json:"old_string"`
		New        string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if a.Old == "" {
		return "", errors.New("old_string is required; use write_file to create a file")
	}
	if a.Old == a.New {
		return "", errors.New("old_string and new_string are the same")
	}
	p, err := s.resolveNew(a.Path)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%s does not exist; use write_file to create it", p)
		}
		return "", err
	}
	if st.IsDir() {
		return "", fmt.Errorf("%s is a directory", p)
	}
	if st.Size() > maxWriteBytes {
		return "", fmt.Errorf("%s is too large to edit (maximum %d KB)", p, maxWriteBytes>>10)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	if isBinary(data) {
		return "", fmt.Errorf("%s looks like a binary file", p)
	}
	// read_file mostra as linhas sem o \r: num ficheiro CRLF o texto pedido tem
	// de ser convertido para bater certo e para não misturar fins de linha.
	oldB, newB := []byte(a.Old), []byte(a.New)
	if bytes.Contains(data, []byte("\r\n")) && !bytes.Contains(oldB, []byte("\r\n")) {
		oldB = bytes.ReplaceAll(oldB, []byte("\n"), []byte("\r\n"))
		newB = bytes.ReplaceAll(bytes.ReplaceAll(newB, []byte("\r\n"), []byte("\n")), []byte("\n"), []byte("\r\n"))
	}
	n := bytes.Count(data, oldB)
	switch {
	case n == 0:
		return "", fmt.Errorf("old_string was not found in %s; read the file again and copy the text exactly", p)
	case n > 1 && !a.ReplaceAll:
		return "", fmt.Errorf("old_string appears %d times in %s; add more context to make it unique, or set replace_all", n, p)
	}
	out := bytes.ReplaceAll(data, oldB, newB)
	if len(out) > maxWriteBytes {
		return "", fmt.Errorf("the result is too large (maximum %d KB)", maxWriteBytes>>10)
	}
	if err := os.WriteFile(p, out, st.Mode().Perm()); err != nil {
		return "", err
	}
	return fmt.Sprintf("edited %s (%d replacement(s))", p, n), nil
}

func (s *Set) runCommand(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		Command string `json:"command"`
		Path    string `json:"path"`
		Timeout int    `json:"timeout_seconds"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Command) == "" {
		return "", errors.New("command is required")
	}
	dir, err := s.resolve(a.Path)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	timeout := defaultCmdTimeout
	if a.Timeout > 0 {
		timeout = min(time.Duration(a.Timeout)*time.Second, maxCmdTimeout)
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := shellCommand(cctx, a.Command)
	cmd.Dir = dir
	out, code, err := run(cmd)
	if cctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("the command timed out after %s:\n%s", timeout, out)
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("exit code: %d\n%s", code, out), nil
}
