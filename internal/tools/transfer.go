package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Copiar um ficheiro entre a máquina do hub e a do agent. O modelo só vê
// upload_file e download_file; quem as executa é o hub (ver hub/transfer.go),
// que pede blocos a um lado e os escreve no outro com as operações
// transfer.* deste ficheiro. Elas não aparecem em List() e não guardam estado
// entre chamadas: quando o COMPILOT volta a ligar-se há um Set novo, e a cópia
// tem de poder continuar nele. O ficheiro temporário fica identificado pelo
// destino e pelo id que o hub escolheu.

const (
	UploadTool   = "upload_file"
	DownloadTool = "download_file"

	// TransferPrefix é o início do nome das operações internas da cópia.
	TransferPrefix = "transfer."
	// TransferBlock é o tamanho de cada bloco. Os dados passam duas vezes por
	// base64 e o ping da ligação espera que o bloco acabe de passar: com blocos
	// grandes, uma rede lenta dava a ligação por perdida a meio da cópia.
	TransferBlock = 256 << 10
	// MaxTransfer é o tamanho máximo de um ficheiro copiado.
	MaxTransfer = 100 << 20
	// TransferTempGlob apanha os ficheiros temporários das cópias.
	TransferTempGlob = ".compilot-*.part"

	// staleTransfer: um temporário parado há mais tempo do que isto ficou de uma
	// cópia que morreu. Os mais novos podem ser de outra cópia em curso.
	staleTransfer = time.Hour
)

var transferIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// TransferArgs são os argumentos das operações transfer.*; cada uma usa os seus.
type TransferArgs struct {
	Path      string `json:"path"`
	ID        string `json:"id,omitempty"`
	Offset    int64  `json:"offset,omitempty"`
	Size      int64  `json:"size,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
	Data      []byte `json:"data,omitempty"`
}

// TransferResult é o que elas devolvem, em JSON no texto do resultado.
type TransferResult struct {
	Host     string `json:"host,omitempty"`
	Replaced bool   `json:"replaced,omitempty"`

	Path   string `json:"path,omitempty"` // caminho real
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Data   []byte `json:"data,omitempty"`
}

func transferSpec(name, where string) Spec {
	desc := "Copy one file of any type (Excel, PDF, image, archive, ...) FROM the remote machine TO the hub machine, where you are running. remote_path is the existing source file; hub_path is the file to create on the hub. "
	if name == UploadTool {
		desc = "Copy one file of any type (Excel, PDF, image, archive, ...) FROM the hub machine, where you are running, TO the remote machine. hub_path is the existing source file; remote_path is the file to create on the remote machine. "
	}
	desc += fmt.Sprintf("The bytes are copied exactly and verified with SHA-256, so never read and rewrite a file's content to move it. Both paths are file paths, not folders; missing parent folders of the destination are created. Maximum %d MB. %s", MaxTransfer>>20, where)
	return Spec{name, desc,
		schema(`"hub_path":{"type":"string","description":"File path on the hub machine."},"remote_path":{"type":"string","description":"File path on the remote machine."},"overwrite":{"type":"boolean","description":"Replace the destination if it already exists. Default false: an existing destination is an error and stays as it is."}`, "hub_path", "remote_path")}
}

// TransferLog diz o que registar no log de uma operação da cópia, sem o
// conteúdo dos blocos. ok=false: o nome não é de uma destas operações.
func TransferLog(name string, args json.RawMessage) (text string, ok bool) {
	if !strings.HasPrefix(name, TransferPrefix) {
		return "", false
	}
	var a TransferArgs
	if json.Unmarshal(args, &a) != nil {
		return "(argumentos ilegíveis)", true
	}
	n := len(a.Data)
	a.Data = nil
	b, _ := json.Marshal(a)
	if n > 0 {
		return fmt.Sprintf("%s + %d bytes", b, n), true
	}
	return string(b), true
}

// TransferBlockOp diz se a operação é a de um bloco: há centenas por cópia, e
// no log só interessam as que falham.
func TransferBlockOp(name string) bool {
	return name == TransferPrefix+"read" || name == TransferPrefix+"write"
}

func (s *Set) transfer(op string, args json.RawMessage) (string, error) {
	var a TransferArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Path) == "" {
		return "", errors.New("path is required")
	}
	var res TransferResult
	var err error
	switch op {
	case "stat":
		res, err = s.transferStat(a)
	case "read":
		res, err = s.transferRead(a)
	case "begin", "write", "commit", "abort":
		if !s.Write {
			return "", errors.New("files cannot be written here: this request is read-only")
		}
		if !transferIDRe.MatchString(a.ID) {
			return "", errors.New("invalid transfer id")
		}
		var dst string
		if dst, err = s.resolveNew(a.Path); err != nil {
			return "", err
		}
		tmp := filepath.Join(filepath.Dir(dst), tempPrefix(dst)+a.ID+".part")
		switch op {
		case "begin":
			res, err = transferBegin(a, dst, tmp)
		case "write":
			err = transferWrite(a, tmp)
		case "commit":
			res, err = transferCommit(a, dst, tmp)
		default:
			err = retryBusy(func() error { return os.Remove(tmp) })
			if errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		}
	default:
		err = fmt.Errorf("unknown tool %q", TransferPrefix+op)
	}
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(res)
	return string(b), err
}

// tempPrefix identifica o destino no nome do temporário. É um resumo do nome,
// para um nome comprido não passar do limite do sistema de ficheiros.
func tempPrefix(dst string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Base(dst))))
	return ".compilot-" + hex.EncodeToString(sum[:8]) + "-"
}

// openRegular abre um ficheiro normal, dentro do limite de tamanho.
func openRegular(p string) (*os.File, fs.FileInfo, error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, nil, err
	}
	if st.IsDir() {
		return nil, nil, fmt.Errorf("%s is a directory; only single files can be copied", p)
	}
	if !st.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", p)
	}
	if st.Size() > MaxTransfer {
		return nil, nil, fmt.Errorf("%s is too large to copy (%d bytes; maximum %d MB)", p, st.Size(), MaxTransfer>>20)
	}
	f, err := os.Open(p)
	return f, st, err
}

func hashFile(p string) (size int64, sum string, err error) {
	f, _, err := openRegular(p)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	// O ficheiro pode crescer enquanto é lido: o limite vale também aqui.
	size, err = io.Copy(h, io.LimitReader(f, MaxTransfer+1))
	if err != nil {
		return 0, "", err
	}
	if size > MaxTransfer {
		return 0, "", fmt.Errorf("%s is too large to copy (maximum %d MB)", p, MaxTransfer>>20)
	}
	return size, hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Set) transferStat(a TransferArgs) (TransferResult, error) {
	p, err := s.resolve(a.Path)
	if err != nil {
		return TransferResult{}, err
	}
	size, sum, err := hashFile(p)
	return TransferResult{Path: p, Size: size, SHA256: sum}, err
}

func (s *Set) transferRead(a TransferArgs) (TransferResult, error) {
	p, err := s.resolve(a.Path)
	if err != nil {
		return TransferResult{}, err
	}
	if a.Offset < 0 {
		return TransferResult{}, errors.New("invalid offset")
	}
	f, _, err := openRegular(p)
	if err != nil {
		return TransferResult{}, err
	}
	defer f.Close()
	buf := make([]byte, TransferBlock)
	n, err := f.ReadAt(buf, a.Offset)
	if err != nil && err != io.EOF {
		return TransferResult{}, err
	}
	return TransferResult{Data: buf[:n]}, nil
}

// checkDest recusa um destino que não pode ser escrito, ou que já existe sem
// que o pedido mande substituí-lo.
func checkDest(dst string, overwrite bool) error {
	st, err := os.Lstat(dst)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case st.IsDir():
		return fmt.Errorf("%s is a directory; give the full path of the destination file", dst)
	case !st.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", dst)
	case !overwrite:
		return errExists(dst)
	}
	return nil
}

func errExists(dst string) error {
	return fmt.Errorf("%s already exists and was not changed; set overwrite to true to replace it", dst)
}

// transferBegin valida o destino e cria o temporário na mesma pasta. Pode
// repetir-se com o mesmo id: recomeça o temporário vazio.
func transferBegin(a TransferArgs, dst, tmp string) (TransferResult, error) {
	var none TransferResult
	if a.Size < 0 || a.Size > MaxTransfer {
		return none, fmt.Errorf("the file is too large to copy (maximum %d MB)", MaxTransfer>>20)
	}
	if err := checkDest(dst, a.Overwrite); err != nil {
		return none, err
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return none, err
	}
	cleanStale(dir, tempPrefix(dst))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return none, err
	}
	return TransferResult{Path: dst}, f.Close()
}

// retryBusy insiste um pouco: no Windows, o antivírus ou a escrita do último
// bloco podem ter o ficheiro aberto por instantes.
func retryBusy(do func() error) error {
	for try := 0; ; try++ {
		err := do()
		if err == nil || errors.Is(err, fs.ErrNotExist) || try == 5 {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// cleanStale apaga os temporários que ficaram de cópias antigas para o mesmo
// destino.
func cleanStale(dir, prefix string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		id, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok {
			continue
		}
		if id, ok = strings.CutSuffix(id, ".part"); !ok || !transferIDRe.MatchString(id) {
			continue
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > staleTransfer {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func transferWrite(a TransferArgs, tmp string) error {
	if len(a.Data) > TransferBlock || a.Offset < 0 || a.Offset > MaxTransfer-int64(len(a.Data)) {
		return errors.New("invalid block")
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteAt(a.Data, a.Offset)
	return errors.Join(err, f.Close())
}

// transferCommit confirma o que chegou e só então põe o temporário no lugar do
// destino. Um temporário que não bate certo é apagado.
func transferCommit(a TransferArgs, dst, tmp string) (TransferResult, error) {
	var none TransferResult
	size, sum, err := hashFile(tmp)
	if err != nil {
		return none, err
	}
	if size != a.Size || sum != a.SHA256 {
		os.Remove(tmp)
		return none, fmt.Errorf("the copy does not match the source (%d bytes, sha256 %s; expected %d bytes, sha256 %s); the destination was not changed. The source may have changed while it was being copied", size, sum, a.Size, a.SHA256)
	}
	if err := checkDest(dst, a.Overwrite); err != nil {
		return none, err
	}
	done := TransferResult{Path: dst, Size: size, SHA256: sum}
	done.Host, _ = os.Hostname()
	if !a.Overwrite {
		// Link falha se o destino tiver aparecido entretanto (outra cópia em
		// paralelo); Rename substituía-o. Nem todos os discos têm ligações.
		if err := os.Link(tmp, dst); err == nil {
			os.Remove(tmp)
			return done, nil
		} else if errors.Is(err, fs.ErrExist) {
			return none, errExists(dst)
		}
	} else if st, err := os.Stat(dst); err == nil {
		done.Replaced = true
		os.Chmod(tmp, st.Mode().Perm())
	}
	if err := retryBusy(func() error { return os.Rename(tmp, dst) }); err != nil {
		return none, fmt.Errorf("could not replace %s (is it open in another program?): %w", dst, err)
	}
	return done, nil
}
