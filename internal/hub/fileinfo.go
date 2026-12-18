package hub

import (
	"bytes"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Quando a aplicação está noutra máquina, só o hub pode consultar estes
// metadados. O conteúdo do ficheiro nunca segue na resposta.
type fileInfo struct {
	Kind string    `json:"kind"`
	Size *int64    `json:"size,omitempty"`
	Repo *fileRepo `json:"repo,omitempty"`
}

// Branch vazio = HEAD destacado; Commit vazio = ramo ainda sem commits.
type fileRepo struct {
	Name   string `json:"name"`
	Branch string `json:"branch"`
	Commit string `json:"commit"`
}

func isGitHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// branchCommit lê o commit de um ramo: solto em refs/heads/<ramo> ou, depois
// de um gc, em packed-refs. Numa worktree os ramos ficam na pasta comum.
func branchCommit(git, branch string) string {
	dir := git
	if b, err := readPrefix(filepath.Join(git, "commondir"), 8192); err == nil {
		if common := strings.TrimSpace(string(b)); common != "" {
			if !filepath.IsAbs(common) {
				common = filepath.Join(git, common)
			}
			dir = common
		}
	}
	if b, err := readPrefix(filepath.Join(dir, "refs", "heads", filepath.FromSlash(branch)), 8192); err == nil {
		if h := strings.TrimSpace(string(b)); isGitHash(h) {
			return strings.ToLower(h[:7])
		}
	}
	b, err := readPrefix(filepath.Join(dir, "packed-refs"), 8<<20)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		h, ref, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && ref == "refs/heads/"+branch && isGitHash(h) {
			return strings.ToLower(h[:7])
		}
	}
	return ""
}

func hubFileInfo(path string) *fileInfo {
	info := &fileInfo{Kind: "unavailable", Repo: findFileRepo(filepath.Dir(path))}
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		info.Kind = "missing"
	}
	if err != nil || !st.Mode().IsRegular() {
		return info
	}
	size := st.Size()
	info.Size = &size
	limit := int64(2 << 20)
	large := size > limit
	if large {
		limit = 8192
	}
	data, err := readPrefix(path, limit)
	if err != nil {
		return info
	}
	switch {
	case bytes.IndexByte(data, 0) >= 0 || (!large && !utf8.Valid(data)):
		info.Kind = "binary"
	case large:
		info.Kind = "large"
	default:
		info.Kind = "text"
	}
	return info
}

func readPrefix(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

func findFileRepo(dir string) *fileRepo {
	for ; ; dir = filepath.Dir(dir) {
		git := filepath.Join(dir, ".git")
		st, err := os.Lstat(git)
		if os.IsNotExist(err) && filepath.Dir(dir) != dir {
			continue
		}
		if err != nil {
			return nil
		}
		if st.Mode().IsRegular() {
			data, err := readPrefix(git, 8192)
			dest, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
			if err != nil || !ok || strings.TrimSpace(dest) == "" {
				return nil
			}
			git = strings.TrimSpace(dest)
			if !filepath.IsAbs(git) {
				git = filepath.Join(dir, git)
			}
		} else if !st.IsDir() {
			return nil
		}
		path := filepath.Join(git, "HEAD")
		if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
			return nil
		}
		b, err := readPrefix(path, 8192)
		if err != nil {
			return nil
		}
		head := strings.TrimSpace(string(b))
		branch, ok := strings.CutPrefix(head, "ref: refs/heads/")
		if !ok {
			if !isGitHash(head) {
				return nil
			}
			return &fileRepo{Name: filepath.Base(dir), Commit: strings.ToLower(head[:7])}
		}
		if branch == "" || strings.ContainsAny(branch, "\r\n") || strings.Contains(branch, "..") {
			return nil
		}
		return &fileRepo{Name: filepath.Base(dir), Branch: branch, Commit: branchCommit(git, branch)}
	}
}
