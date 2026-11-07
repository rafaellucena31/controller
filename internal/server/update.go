package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/rafaellucena31/controller/internal/protocol"
)

// StagingName é o nome do executável novo, gravado ao lado do atual enquanto
// espera para ser aplicado pela tarefa de atualização.
const StagingName = "controller-server.new.exe"

// handleUpdate recebe um executável novo, confirma o SHA-256, valida-o e
// dispara a troca. O servidor atual é reiniciado pela tarefa de atualização,
// por isso esta resposta é enviada antes de o processo morrer.
func (s *Server) handleUpdate(req protocol.Request, host string) protocol.Response {
	resp := protocol.Response{ID: req.ID}
	if !s.cfg.AllowUpdate {
		resp.ExitCode = -1
		resp.Error = "atualização remota desativada neste servidor (--allow-update=false)"
		return resp
	}
	if len(req.Blob) == 0 {
		resp.ExitCode = -1
		resp.Error = "update sem conteúdo"
		return resp
	}
	sum := sha256.Sum256(req.Blob)
	got := hex.EncodeToString(sum[:])
	if req.Sha256 != "" && !strings.EqualFold(req.Sha256, got) {
		resp.ExitCode = -1
		resp.Error = "o SHA-256 recebido não confere com o conteúdo; update recusado"
		return resp
	}

	exe, err := os.Executable()
	if err != nil {
		resp.ExitCode = -1
		resp.Error = "não foi possível localizar o executável: " + err.Error()
		return resp
	}
	staging := filepath.Join(filepath.Dir(exe), StagingName)
	if err := os.WriteFile(staging, req.Blob, 0o755); err != nil {
		resp.ExitCode = -1
		resp.Error = "gravar o executável novo: " + err.Error()
		return resp
	}
	if err := validateBinary(staging); err != nil {
		os.Remove(staging)
		resp.ExitCode = -1
		resp.Error = "o executável novo não passou na validação, foi descartado: " + err.Error()
		return resp
	}
	if err := triggerUpdate(s.cfg.UpdateTask); err != nil {
		os.Remove(staging)
		resp.ExitCode = -1
		resp.Error = err.Error()
		return resp
	}

	s.cfg.Log.Printf("update %s: recebido %d bytes, sha256=%s, a disparar a tarefa %q; o servidor vai reiniciar",
		host, len(req.Blob), got[:12], s.cfg.UpdateTask)
	resp.Message = fmt.Sprintf("update aceite: %d bytes, sha256=%s. O servidor vai reiniciar em segundos.", len(req.Blob), got[:12])
	return resp
}

// validateBinary confirma que o executável novo corre, chamando-o com --version.
// Não depende da saída de texto, porque o binário de tray (GUI) não a escreve
// quando é capturada. O código de saída zero garante que o processo arranca.
// O conteúdo já foi garantido pelo SHA-256, e o rollback cobre um binário
// errado que arranque mas não sirva.
func validateBinary(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("--version falhou: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
