package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/config"
	"github.com/rafaellucena31/controller/internal/protocol"
	"github.com/rafaellucena31/controller/internal/relay"
	"github.com/rafaellucena31/controller/internal/secure"
	"github.com/rafaellucena31/controller/internal/tunnelwire"
)

// O servidor cria o ficheiro depois de receber o pedido, antes de
// responder. A leitura ainda funciona, mas já não pode sair o RoomEnd.
type failEndConn struct {
	net.Conn
	marker string
}

func (c failEndConn) Write(p []byte) (int, error) {
	if _, err := os.Stat(c.marker); err == nil {
		return 0, errors.New("texto de fora")
	}
	return c.Conn.Write(p)
}

// O próprio executável dos testes faz de cliente. A outra ponta só recebe
// EOF se o RoomEnd sair antes de main regressar ou chamar os.Exit.
func TestClientRoomEnd(t *testing.T) {
	const token = "token-de-teste-do-cliente-pelo-relay"
	const password = "password-de-teste-do-cliente"
	if arg := os.Getenv("TEST_CLIENT_ARG"); arg != "" {
		if marker := os.Getenv("TEST_FAIL_END"); marker != "" {
			tr := http.DefaultTransport.(*http.Transport).Clone()
			dial := tr.DialContext
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				c, err := dial(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return failEndConn{c, marker}, nil
			}
			http.DefaultTransport = tr
		}
		flag.CommandLine = flag.NewFlagSet("cliente", flag.ExitOnError)
		os.Args = []string{"cliente", "--local", os.DevNull, arg}
		main()
		os.Exit(0)
	}
	h := relay.NewHub(relay.HubConfig{Token: token})
	ts := httptest.NewUnstartedServer(h)
	ts.Config = relay.HTTPServer(h)
	ts.Start()
	defer ts.Close()
	key := secure.DeriveKey(password)
	for _, arg := range []string{"teste", "--info", "--get=inexistente", "falha-no-fim", "falha-na-autenticação"} {
		t.Run(arg, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			l, err := relay.Listen(relay.Options{URL: ts.URL, Token: token, Room: "admin"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			accepted := make(chan net.Conn, 1)
			go func() { c, _ := l.Accept(); accepted <- c }()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestClientRoomEnd$")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			var marker string
			if strings.HasPrefix(arg, "falha-") {
				marker = filepath.Join(t.TempDir(), "corte")
			}
			cmd.Env = append(os.Environ(), "TEST_FAIL_END="+marker, "TEST_CLIENT_ARG="+arg, "GOMAXPROCS=1",
				config.EnvPasswordFD+"=", config.EnvPassword+"="+password,
				relay.EnvToken+"="+token, relay.EnvURL+"="+ts.URL, relay.EnvRoom+"=admin", relay.EnvPin+"=")
			done := make(chan error, 1)
			go func() { done <- cmd.Run() }()
			var c net.Conn
			select {
			case c = <-accepted:
				if c == nil {
					t.Fatal("escuta fechada")
				}
			case err := <-done:
				t.Fatalf("cliente saiu antes da ligação: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(10 * time.Second))
			want := 0
			const warning = "aviso: falhou o envio do fim autenticado da sala\n"
			var wantStderr string
			if marker != "" {
				wantStderr = warning
			}
			if arg == "falha-na-autenticação" {
				// Ler a primeira mensagem sem completar a autenticação.
				if _, err := secure.Server(c, make([]byte, 32)); !errors.Is(err, secure.ErrAuth) {
					t.Fatal(err)
				}
				if err := os.WriteFile(marker, nil, 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := c.Write([]byte{0, 1, 0}); err != nil {
					t.Fatal(err)
				}
				want = exitConn
				wantStderr += "erro: autenticação pelo relay falhou: " + secure.ErrAuth.Error() + "\n"
			} else {
				sc, err := secure.Server(c, key)
				if err != nil {
					t.Fatal(err)
				}
				var req protocol.Request
				if err := protocol.Recv(sc, &req); err != nil {
					t.Fatal(err)
				}
				resp := protocol.Response{ID: req.ID, Info: &protocol.Info{}}
				if req.Type == protocol.TypeGetFile {
					resp.Error = "ficheiro inexistente"
					want = exitServer
					wantStderr = "erro: ficheiro inexistente\n"
				}
				if marker != "" {
					if err := os.WriteFile(marker, nil, 0600); err != nil {
						t.Fatal(err)
					}
					want = 37
					resp.ExitCode = want
				}
				if err := protocol.Send(sc, resp); err != nil {
					t.Fatal(err)
				}
			}
			wantEnd := io.EOF
			if marker != "" {
				wantEnd = tunnelwire.ErrDropped
			}
			if n, err := c.Read(make([]byte, 1)); n != 0 || err != wantEnd {
				t.Fatalf("fim da sala: %d, %v", n, err)
			}
			select {
			case err := <-done:
				if stderr.String() != wantStderr {
					t.Fatalf("aviso: %q", stderr.String())
				}
				if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want {
					t.Fatalf("saída do cliente: %v, queria %d", err, want)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}
