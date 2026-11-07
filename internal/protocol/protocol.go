// Package protocol define as mensagens trocadas sobre o canal cifrado.
package protocol

import (
	"encoding/json"

	"github.com/rafaellucena31/controller/internal/secure"
)

// Version é a versão do controller.
const Version = "0.2.0"

const (
	TypeExec = "exec" // executar um comando (padrão)
	TypeInfo = "info" // devolver informação sobre o servidor
)

// Request é enviado pelo cliente. O cliente espera pela Response antes de
// enviar o pedido seguinte na mesma ligação.
type Request struct {
	ID      uint64 `json:"id"`
	Type    string `json:"type,omitempty"`
	Command string `json:"command,omitempty"`
	// Args é o programa e os argumentos em separado. Só é usado com a shell
	// "direct", que executa sem shell e por isso não interpreta Command.
	Args      []string `json:"args,omitempty"`
	TimeoutMs int64    `json:"timeout_ms,omitempty"`
	Cwd       string   `json:"cwd,omitempty"`
	// Shell escolhe a shell deste pedido. Vazio usa a shell padrão do servidor.
	Shell string `json:"shell,omitempty"`
}

// Response é a resposta do servidor a um Request.
type Response struct {
	ID         uint64 `json:"id"`
	Stdout     []byte `json:"stdout,omitempty"`
	Stderr     []byte `json:"stderr,omitempty"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	Error      string `json:"error,omitempty"`
	Info       *Info  `json:"info,omitempty"`
}

// Info descreve o servidor, para o cliente saber que shell usar.
type Info struct {
	Hostname string   `json:"hostname"`
	OS       string   `json:"os"`
	Arch     string   `json:"arch"`
	Shell    string   `json:"shell"`  // shell padrão
	Shells   []string `json:"shells"` // shells disponíveis por pedido
	Version  string   `json:"version"`
}

// Send serializa v em JSON e envia-o como uma mensagem cifrada.
func Send(c *secure.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteMessage(b)
}

// Recv lê uma mensagem cifrada e desserializa-a para v.
func Recv(c *secure.Conn, v any) error {
	b, err := c.ReadMessage()
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
