package hub

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ImportSession copia uma conversa do Claude Code que já existe nesta máquina
// para um projeto do hub, onde passa a aparecer como mais uma conversa e pode
// ser continuada. src é o caminho de um .jsonl ou o id (UUID) de uma sessão
// local. A conversa original fica como estava: a cópia recebe um id novo.
//
// Serve também para conversas da nuvem: depois de um `claude --teleport` feito
// à mão num terminal, a conversa é uma sessão local como as outras.
func ImportSession(st *Store, src, projectRef, instance, sessionTitle string) (Session, error) {
	p, ok := st.FindProject(projectRef, instance)
	if !ok {
		return Session{}, fmt.Errorf("o projeto %q não existe nessa instância", projectRef)
	}
	path, err := findTranscript(src)
	if err != nil {
		return Session{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Session{}, err
	}
	id := NewSessionID()
	destDir := filepath.Join(home, ".claude", "projects", encodeDir(p.Dir))
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return Session{}, err
	}
	dest := filepath.Join(destDir, id+".jsonl")
	n, err := copyTranscript(path, dest, id, p.Dir)
	if err != nil {
		os.Remove(dest)
		return Session{}, err
	}
	if n == 0 {
		os.Remove(dest)
		return Session{}, fmt.Errorf("%s não tem mensagens de conversa", path)
	}
	if strings.TrimSpace(sessionTitle) == "" {
		sessionTitle = "Conversa importada"
		if msgs, _ := History(p.Dir, id); len(msgs) > 0 {
			for _, m := range msgs {
				if m.Role == "user" {
					sessionTitle = m.Text
					break
				}
			}
		}
	}
	s, err := st.AddSession(id, p.ID, sessionTitle)
	if err != nil {
		os.Remove(dest)
		return Session{}, err
	}
	return s, nil
}

// findTranscript aceita um caminho ou um id de sessão e devolve o ficheiro.
func findTranscript(src string) (string, error) {
	src = strings.TrimSpace(src)
	if src == "" {
		return "", errors.New("indique o ficheiro .jsonl ou o id da sessão a importar")
	}
	if st, err := os.Stat(src); err == nil && !st.IsDir() {
		return src, nil
	}
	if !uuidRe.MatchString(src) {
		if strings.HasPrefix(src, "session_") || strings.HasPrefix(src, "cse_") {
			return "", fmt.Errorf("%s é o id de uma conversa na nuvem: traga-a primeiro para esta máquina com `claude --teleport %s`, num terminal, e importe depois a sessão local", src, src)
		}
		return "", fmt.Errorf("%q não é um ficheiro nem o id (UUID) de uma sessão", src)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	found, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", src+".jsonl"))
	switch len(found) {
	case 0:
		return "", fmt.Errorf("não encontrei a sessão %s em %s", src, filepath.Join(home, ".claude", "projects"))
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("a sessão %s existe em %d pastas; indique o caminho do ficheiro: %s", src, len(found), strings.Join(found, ", "))
	}
}

// moveTranscript leva o registo de uma conversa da pasta de um projeto para a
// de outro, no armazenamento do Claude Code (que agrupa as sessões pela pasta
// de trabalho). Fica com o mesmo id; a pasta de trabalho de cada entrada passa
// a ser a nova. A pasta auxiliar da sessão (subagentes, resultados grandes),
// se existir, vai junto. Uma conversa sem registo não tem nada a mudar.
func moveTranscript(fromDir, toDir, id string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	root := filepath.Join(home, ".claude", "projects")
	src := filepath.Join(root, encodeDir(fromDir), id+".jsonl")
	destDir := filepath.Join(root, encodeDir(toDir))
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return err
	}
	dest := filepath.Join(destDir, id+".jsonl")
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("já existe um registo desta conversa em %s", destDir)
	}
	if _, err := copyTranscript(src, dest, id, toDir); err != nil {
		return err
	}
	if aux := filepath.Join(root, encodeDir(fromDir), id); dirExists(aux) {
		if err := os.Rename(aux, filepath.Join(destDir, id)); err != nil {
			os.Remove(dest)
			return err
		}
	}
	return os.Remove(src)
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// copyTranscript copia o registo linha a linha, trocando o id da sessão e a
// pasta de trabalho de cada entrada pelos da cópia. Linhas que não sejam um
// objeto JSON seguem como estão. Devolve o número de mensagens de conversa.
func copyTranscript(src, dest, id, dir string) (messages int, err error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	tmp := dest + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer func() {
		out.Close()
		if err != nil {
			os.Remove(tmp)
			return
		}
		err = os.Rename(tmp, dest)
	}()

	idJSON, _ := json.Marshal(id)
	dirJSON, _ := json.Marshal(dir)
	w := bufio.NewWriterSize(out, 256<<10)
	r := bufio.NewReaderSize(in, 256<<10)
	for {
		line, rerr := r.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			var rec map[string]json.RawMessage
			if json.Unmarshal(line, &rec) == nil && rec != nil {
				if _, ok := rec["sessionId"]; ok {
					rec["sessionId"] = idJSON
				}
				if _, ok := rec["cwd"]; ok {
					rec["cwd"] = dirJSON
				}
				var typ string
				json.Unmarshal(rec["type"], &typ)
				if typ == "user" || typ == "assistant" {
					messages++
				}
				if b, merr := json.Marshal(rec); merr == nil {
					line = b
				}
			}
			if _, werr := w.Write(append(line, '\n')); werr != nil {
				return messages, werr
			}
		}
		if rerr != nil {
			break
		}
	}
	return messages, w.Flush()
}
