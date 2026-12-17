package memory

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// No Windows, um rename ou remove falha com "Access is denied" enquanto outro
// processo (antivírus, indexador, um editor) tem o ficheiro aberto. Estas
// operações tentam de novo durante um curto período antes de desistir.
const (
	retries    = 12
	retryFirst = 5 * time.Millisecond
)

func retry(op func() error) error {
	wait := retryFirst
	var err error
	for i := 0; i < retries; i++ {
		if err = op(); err == nil || errors.Is(err, fs.ErrNotExist) {
			return err
		}
		time.Sleep(wait)
		if wait < 200*time.Millisecond {
			wait *= 2
		}
	}
	return err
}

// writeAtomic grava data em path sem que alguém possa ler o ficheiro a meio: o
// conteúdo vai para um temporário de nome único em tmpDir (no mesmo disco), é
// sincronizado e só depois toma o lugar do ficheiro.
func writeAtomic(tmpDir, path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(tmpDir, "nota-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = retry(func() error { return os.Rename(tmp, path) })
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func removeFile(path string) error {
	return retry(func() error { return os.Remove(path) })
}

func readFile(path string) ([]byte, error) {
	var b []byte
	err := retry(func() error {
		var err error
		b, err = os.ReadFile(path)
		return err
	})
	return b, err
}
