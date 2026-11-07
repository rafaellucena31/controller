// controller-client envia um comando a um controller-server e mostra o resultado.
//
// Códigos de saída: o do comando remoto; 124 se o comando excedeu o timeout;
// 125 se o servidor não o conseguiu executar; 255 em erro de ligação ou
// autenticação; 2 em erro de utilização.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/rafaellucena31/controller/internal/client"
	"github.com/rafaellucena31/controller/internal/config"
	"github.com/rafaellucena31/controller/internal/protocol"
	"github.com/rafaellucena31/controller/internal/secure"
)

const (
	exitTimeout = 124
	exitServer  = 125
	exitConn    = 255
	exitUsage   = 2
)

func main() {
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "uso: controller-client [opções] <comando...>\n"+
			"     controller-client [opções] --stdin < script\n"+
			"     controller-client [opções] --shell direct <programa> <argumentos...>\n"+
			"     controller-client [opções] --info\n\n"+
			"A password vem de %s ou de --password-file.\n"+
			"Shells: powershell, pwsh, cmd, bash (Git Bash no Windows), sh, direct.\n"+
			"Use --info para ver as que o servidor tem disponíveis.\n\n", config.EnvPassword)
		flag.PrintDefaults()
	}
	host := flag.String("host", envOr("CONTROLLER_HOST", "127.0.0.1"), "servidor (ou CONTROLLER_HOST)")
	port := flag.String("port", os.Getenv("CONTROLLER_PORT"), "porta (ou CONTROLLER_PORT)")
	pwFile := flag.String("password-file", "", "ficheiro com a password")
	timeout := flag.Duration("timeout", 0, "timeout do comando, ex.: 30s, 5m (0 = padrão do servidor)")
	cwd := flag.String("cwd", "", "diretório de trabalho no servidor")
	shell := flag.String("shell", os.Getenv("CONTROLLER_SHELL"), "shell deste comando (ou CONTROLLER_SHELL); vazio = padrão do servidor")
	fromStdin := flag.Bool("stdin", false, "lê o comando/script do stdin (evita problemas de aspas)")
	asJSON := flag.Bool("json", false, "imprime a resposta completa em JSON")
	info := flag.Bool("info", false, "mostra SO, shell e versão do servidor")
	connectTimeout := flag.Duration("connect-timeout", 10*time.Second, "timeout de ligação e autenticação")
	version := flag.Bool("version", false, "mostra a versão e sai")
	flag.Parse()

	if *version {
		fmt.Println("controller-client", protocol.Version)
		return
	}
	if *port == "" {
		usageErr("indique a porta com --port ou CONTROLLER_PORT")
	}

	var command string
	switch {
	case *info:
	case *fromStdin && *shell == "direct":
		usageErr("--stdin não se aplica a --shell direct: indique o programa e os argumentos")
	case *fromStdin:
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			fail(exitUsage, "ler stdin: %v", err)
		}
		command = string(b)
	default:
		command = strings.Join(flag.Args(), " ")
	}
	if !*info && strings.TrimSpace(command) == "" {
		usageErr("nenhum comando indicado")
	}

	password, err := config.LoadPassword(*pwFile, nil)
	if err != nil {
		fail(exitUsage, "%v", err)
	}

	addr := net.JoinHostPort(*host, *port)
	sess, err := client.Dial(addr, secure.DeriveKey(password), *connectTimeout)
	if err != nil {
		fail(exitConn, "ligação a %s falhou: %v", addr, err)
	}
	defer sess.Close()

	if *info {
		inf, err := sess.Info()
		if err != nil {
			fail(exitConn, "%v", err)
		}
		out, _ := json.MarshalIndent(inf, "", "  ")
		fmt.Println(string(out))
		return
	}

	req := protocol.Request{Command: command, Cwd: *cwd, Shell: *shell}
	if !*fromStdin {
		// Os argumentos seguem também em separado. Só a shell direct os usa,
		// e assim funciona mesmo quando direct é o padrão do servidor.
		req.Args = flag.Args()
	}
	resp, err := sess.Run(req, *timeout)
	if err != nil {
		fail(exitConn, "pedido falhou: %v", err)
	}
	code := report(resp, *asJSON)
	sess.Close() // os.Exit não corre os defer; fecha a sessão de forma limpa
	os.Exit(code)
}

// report escreve a resposta e devolve o código de saída.
func report(r *protocol.Response, asJSON bool) int {
	code := r.ExitCode
	switch {
	case r.TimedOut:
		code = exitTimeout
	case r.Error != "" && r.ExitCode == -1:
		code = exitServer
	}

	if asJSON {
		out, _ := json.MarshalIndent(struct {
			Stdout     string `json:"stdout"`
			Stderr     string `json:"stderr"`
			ExitCode   int    `json:"exit_code"`
			DurationMs int64  `json:"duration_ms"`
			TimedOut   bool   `json:"timed_out"`
			Truncated  bool   `json:"truncated"`
			Error      string `json:"error,omitempty"`
		}{string(r.Stdout), string(r.Stderr), r.ExitCode, r.DurationMs, r.TimedOut, r.Truncated, r.Error}, "", "  ")
		fmt.Println(string(out))
		return code
	}

	os.Stdout.Write(r.Stdout)
	os.Stderr.Write(r.Stderr)
	if r.Truncated {
		fmt.Fprintln(os.Stderr, "[controller] saída truncada pelo limite --max-output do servidor")
	}
	if r.Error != "" {
		fmt.Fprintln(os.Stderr, "[controller]", r.Error)
	}
	return code
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func usageErr(msg string) {
	fmt.Fprintln(os.Stderr, "erro:", msg)
	flag.Usage()
	os.Exit(exitUsage)
}

func fail(code int, format string, a ...any) {
	fmt.Fprintf(os.Stderr, "erro: "+format+"\n", a...)
	os.Exit(code)
}
