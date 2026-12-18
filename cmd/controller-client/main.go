// controller-client envia um comando a um controller-server e mostra o resultado.
//
// Códigos de saída: o do comando remoto; 124 se o comando excedeu o timeout;
// 125 se o servidor não o conseguiu executar; 255 em erro de ligação ou
// autenticação; 2 em erro de utilização.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/rafaellucena31/controller/internal/relay"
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
			"     controller-client [opções] --get <remoto> --local <local>\n"+
			"     controller-client [opções] --put <local> --remote <remoto>\n"+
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
	getFile := flag.String("get", "", "lê um ficheiro do servidor; grava no caminho de --local")
	putFile := flag.String("put", "", "envia um ficheiro local para o servidor, no caminho de --remote")
	localPath := flag.String("local", "", "caminho local onde gravar (com --get)")
	remotePath := flag.String("remote", "", "caminho no servidor onde gravar (com --put)")
	pushUpdate := flag.String("push-update", "", "envia este executável novo e reinicia o servidor (só Windows)")
	connectTimeout := flag.Duration("connect-timeout", 10*time.Second, "timeout de ligação e autenticação")
	relayURL := flag.String("relay", os.Getenv(relay.EnvURL), "liga pelo relay em vez de --host/--port, ex.: wss://203.0.113.10 (ou "+relay.EnvURL+")")
	relayRoom := flag.String("relay-room", envOr(relay.EnvRoom, "admin"), "sala no relay (ou "+relay.EnvRoom+")")
	relayTokenFile := flag.String("relay-token-file", "", "ficheiro com o token do relay (alternativa a "+relay.EnvToken+")")
	relayPin := flag.String("relay-pin", os.Getenv(relay.EnvPin), "SHA-256 do certificado do relay, para certificados autoassinados (ou "+relay.EnvPin+")")
	version := flag.Bool("version", false, "mostra a versão e sai")
	flag.Parse()

	if *version {
		fmt.Println("controller-client", protocol.Version)
		return
	}
	if *port == "" && *relayURL == "" {
		usageErr("indique a porta com --port ou CONTROLLER_PORT")
	}

	var command string
	switch {
	case *info, *pushUpdate != "", *getFile != "", *putFile != "":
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
	if !*info && *pushUpdate == "" && *getFile == "" && *putFile == "" && strings.TrimSpace(command) == "" {
		usageErr("nenhum comando indicado")
	}
	if *getFile != "" && *localPath == "" {
		usageErr("--get precisa de --local <caminho> onde gravar o ficheiro")
	}
	if *putFile != "" && *remotePath == "" {
		usageErr("--put precisa de --remote <caminho> no servidor")
	}

	password, err := config.LoadPassword(*pwFile, nil)
	if err != nil {
		fail(exitUsage, "%v", err)
	}

	var sess *client.Session
	if *relayURL != "" {
		token, err := relay.LoadToken(*relayTokenFile)
		if err != nil {
			fail(exitUsage, "%v", err)
		}
		ro := relay.Options{URL: *relayURL, Room: *relayRoom, Token: token, Pin: *relayPin}
		if err := ro.Validate(); err != nil {
			fail(exitUsage, "%v", err)
		}
		// O emparelhamento pode demorar: o servidor religa-se ao relay entre sessões.
		ctx, cancel := context.WithTimeout(context.Background(), *connectTimeout+20*time.Second)
		c, err := relay.Dial(ctx, ro)
		cancel()
		if err != nil {
			fail(exitConn, "%v", err)
		}
		if sess, err = client.NewSession(c, secure.DeriveKey(password), *connectTimeout); err != nil {
			// NewSession já esperou pelo fim. Com o contexto cancelado
			// consultamos o resultado sem voltar a esperar.
			if room, ok := c.(interface{ CloseWait(context.Context) error }); ok {
				warnEnd(room.CloseWait(ctx))
			}
			fail(exitConn, "autenticação pelo relay falhou: %v", err)
		}
	} else {
		addr := net.JoinHostPort(*host, *port)
		if sess, err = client.Dial(addr, secure.DeriveKey(password), *connectTimeout); err != nil {
			fail(exitConn, "ligação a %s falhou: %v", addr, err)
		}
	}
	closeSession := func() {
		err := sess.Close()
		if *relayURL != "" {
			warnEnd(err)
		}
	}
	defer closeSession()
	// fail termina com os.Exit, sem correr o defer.
	failSession := func(code int, format string, a ...any) {
		closeSession()
		fail(code, format, a...)
	}

	if *info {
		inf, err := sess.Info()
		if err != nil {
			failSession(exitConn, "%v", err)
		}
		out, _ := json.MarshalIndent(inf, "", "  ")
		fmt.Println(string(out))
		return
	}

	if *getFile != "" {
		resp, err := sess.GetFile(*getFile, 2*time.Minute)
		if err != nil {
			failSession(exitConn, "leitura falhou: %v", err)
		}
		if resp.Error != "" {
			failSession(exitServer, "%s", resp.Error)
		}
		sum := sha256.Sum256(resp.Blob)
		if resp.Sha256 != "" && !strings.EqualFold(resp.Sha256, hex.EncodeToString(sum[:])) {
			failSession(exitConn, "o conteúdo recebido não confere com o SHA-256 do servidor")
		}
		if err := os.WriteFile(*localPath, resp.Blob, 0o644); err != nil {
			failSession(exitUsage, "gravar localmente: %v", err)
		}
		fmt.Fprintf(os.Stderr, "%d bytes gravados em %s\n", len(resp.Blob), *localPath)
		return
	}

	if *putFile != "" {
		blob, err := os.ReadFile(*putFile)
		if err != nil {
			failSession(exitUsage, "ler o ficheiro local: %v", err)
		}
		sum := sha256.Sum256(blob)
		resp, err := sess.PutFile(*remotePath, blob, hex.EncodeToString(sum[:]), 2*time.Minute)
		if err != nil {
			failSession(exitConn, "envio falhou: %v", err)
		}
		if resp.Error != "" {
			failSession(exitServer, "%s", resp.Error)
		}
		fmt.Fprintln(os.Stderr, resp.Message)
		return
	}

	if *pushUpdate != "" {
		blob, err := os.ReadFile(*pushUpdate)
		if err != nil {
			failSession(exitUsage, "ler o executável: %v", err)
		}
		sum := sha256.Sum256(blob)
		fmt.Fprintf(os.Stderr, "a enviar %s (%d bytes, sha256=%s)...\n", *pushUpdate, len(blob), hex.EncodeToString(sum[:])[:12])
		resp, err := sess.PushUpdate(blob, hex.EncodeToString(sum[:]), 2*time.Minute)
		if err != nil {
			failSession(exitConn, "envio do update falhou: %v", err)
		}
		if resp.Error != "" {
			failSession(exitServer, "%s", resp.Error)
		}
		fmt.Println(resp.Message)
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
		failSession(exitConn, "pedido falhou: %v", err)
	}
	code := report(resp, *asJSON)
	closeSession() // os.Exit não corre os defer; fecha a sessão de forma limpa
	os.Exit(code)
}

func warnEnd(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "aviso: falhou o envio do fim autenticado da sala")
	}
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
