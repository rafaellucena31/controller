package runner

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"unicode/utf16"
)

// psPrefix força UTF-8 na saída e desliga barras de progresso.
const psPrefix = "[Console]::OutputEncoding=[System.Text.Encoding]::UTF8;$OutputEncoding=[System.Text.Encoding]::UTF8;$ProgressPreference='SilentlyContinue';\n"

// maxCmdLine mantém a linha de comando abaixo do limite do Windows (32767).
const maxCmdLine = 30000

// utf8BOM faz o Windows PowerShell 5.1 ler um .ps1 como UTF-8.
var utf8BOM = string([]byte{0xEF, 0xBB, 0xBF})

// buildPowerShell serve para powershell.exe e para pwsh, em qualquer sistema.
// -EncodedCommand evita todos os problemas de aspas. Scripts grandes vão
// para um ficheiro temporário .ps1.
func buildPowerShell(ctx context.Context, exe string, spec Spec) (*exec.Cmd, func(), error) {
	script := psPrefix + spec.Command
	args := []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-OutputFormat", "Text"}
	if enc := encodeUTF16(script); len(enc) <= maxCmdLine {
		return exec.CommandContext(ctx, exe, append(args, "-EncodedCommand", enc)...), func() {}, nil
	}
	path, cleanup, err := tempScript("controller-*.ps1", utf8BOM+script)
	if err != nil {
		return nil, nil, err
	}
	return exec.CommandContext(ctx, exe, append(args, "-File", path)...), cleanup, nil
}

func encodeUTF16(s string) string {
	u := utf16.Encode([]rune(s))
	b := make([]byte, len(u)*2)
	for i, r := range u {
		b[2*i] = byte(r)
		b[2*i+1] = byte(r >> 8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// tempScript grava content num ficheiro temporário e devolve o caminho
// e uma função que o apaga.
func tempScript(pattern, content string) (string, func(), error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", nil, err
	}
	_, err = f.WriteString(content)
	f.Close()
	if err != nil {
		os.Remove(f.Name())
		return "", nil, err
	}
	return f.Name(), func() { os.Remove(f.Name()) }, nil
}
