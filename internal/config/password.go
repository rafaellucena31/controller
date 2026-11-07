// Package config contém utilitários partilhados pelos binários.
package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// EnvPassword é a variável de ambiente lida quando não há --password-file.
const EnvPassword = "CONTROLLER_PASSWORD"

// EnvPasswordFD indica um descritor de ficheiro herdado de onde ler a password.
// É usado internamente pelo modo --daemon para não pôr a password no ambiente.
const EnvPasswordFD = "CONTROLLER_PASSWORD_FD"

// MinPasswordLen é o tamanho mínimo exigido pelo servidor.
const MinPasswordLen = 12

// LoadPassword lê a password do ficheiro indicado ou da variável de ambiente.
// A variável é removida do ambiente para não passar aos comandos executados.
// warn recebe avisos não fatais e pode ser nil.
func LoadPassword(file string, warn func(string)) (string, error) {
	var pw string
	if fd := os.Getenv(EnvPasswordFD); fd != "" {
		os.Unsetenv(EnvPasswordFD)
		n, err := strconv.Atoi(fd)
		if err != nil {
			return "", fmt.Errorf("%s inválido", EnvPasswordFD)
		}
		f := os.NewFile(uintptr(n), "password")
		b, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			return "", fmt.Errorf("ler password do descritor %d: %w", n, err)
		}
		pw = string(b)
	} else if file != "" {
		if warn != nil && runtime.GOOS != "windows" {
			if st, err := os.Stat(file); err == nil && st.Mode().Perm()&0o077 != 0 {
				warn(fmt.Sprintf("o ficheiro de password %s é legível por outros utilizadores (use chmod 600)", file))
			}
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("ler ficheiro de password: %w", err)
		}
		pw = strings.TrimRight(string(b), "\r\n")
	} else {
		pw = os.Getenv(EnvPassword)
	}
	os.Unsetenv(EnvPassword)
	if pw == "" {
		return "", errors.New("password não definida: use a variável " + EnvPassword + " ou --password-file")
	}
	return pw, nil
}
