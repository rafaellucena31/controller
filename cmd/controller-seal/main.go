// controller-seal prepara um controller-server selado: lê do stdin, em JSON,
// os parâmetros e os caminhos dos ficheiros com a password e o token, cifra
// tudo com uma chave nova e escreve os argumentos do linker, um por linha.
// É chamado pelo scripts/build-sealed.ps1; nada do que lê vai para o ecrã.
//
//	{"flags":{"port":"3000","allow":"…"},"password_file":"…",
//	 "relay_token_file":"…","screen_password_file":"…","host":"nome-da-maquina"}
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"app/internal/sealed"
)

type spec struct {
	Flags              map[string]string `json:"flags"`
	PasswordFile       string            `json:"password_file"`
	RelayTokenFile     string            `json:"relay_token_file"`
	ScreenPasswordFile string            `json:"screen_password_file"`
	Host               string            `json:"host"`
}

func main() {
	var s spec
	in, err := io.ReadAll(os.Stdin)
	if err != nil {
		die("ler o pedido: " + err.Error())
	}
	// O PowerShell 5.1 às vezes põe um BOM no que manda pelo pipe.
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(in, []byte("\xef\xbb\xbf"))))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		die("o pedido não é JSON válido: " + err.Error())
	}
	c := sealed.Config{Flags: s.Flags, Host: s.Host}
	if c.Password, err = read(s.PasswordFile, "da password do servidor", false); err != nil {
		die(err.Error())
	}
	if c.RelayToken, err = read(s.RelayTokenFile, "do token do relay", true); err != nil {
		die(err.Error())
	}
	if c.ScreenPassword, err = read(s.ScreenPasswordFile, "da password do link do hub", false); err != nil {
		die(err.Error())
	}
	key, box, err := sealed.Seal(c)
	if err != nil {
		die(err.Error())
	}
	for _, f := range sealed.LDFlags(key, box) {
		fmt.Println(f)
	}
}

// read lê um segredo de um ficheiro, como o servidor o leria: a password sem
// a mudança de linha final, o token sem espaços à volta. Sem caminho, vazio.
func read(path, what string, token bool) (string, error) {
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("ler o ficheiro %s: %v", what, err)
	}
	v := string(b)
	if token {
		v = strings.TrimSpace(v)
	} else {
		v = strings.TrimRight(v, "\r\n")
	}
	if v == "" {
		return "", fmt.Errorf("o ficheiro %s está vazio", what)
	}
	return v, nil
}

func die(msg string) {
	fmt.Fprintln(os.Stderr, "erro:", msg)
	os.Exit(1)
}
