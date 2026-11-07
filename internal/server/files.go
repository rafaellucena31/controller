package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/rafaellucena31/controller/internal/protocol"
)

// handleGetFile lê um ficheiro do servidor e devolve-o com o seu SHA-256.
func (s *Server) handleGetFile(req protocol.Request, host string) protocol.Response {
	resp := protocol.Response{ID: req.ID}
	if req.Path == "" {
		resp.ExitCode = -1
		resp.Error = "indique o caminho do ficheiro"
		return resp
	}
	st, err := os.Stat(req.Path)
	if err != nil {
		resp.ExitCode = -1
		resp.Error = "não foi possível aceder ao ficheiro: " + err.Error()
		return resp
	}
	if st.IsDir() {
		resp.ExitCode = -1
		resp.Error = req.Path + " é uma pasta, não um ficheiro"
		return resp
	}
	if st.Size() > int64(s.cfg.MaxFile) {
		resp.ExitCode = -1
		resp.Error = fmt.Sprintf("ficheiro com %d bytes excede o limite de %d; copie por partes", st.Size(), s.cfg.MaxFile)
		return resp
	}
	data, err := os.ReadFile(req.Path)
	if err != nil {
		resp.ExitCode = -1
		resp.Error = "ler o ficheiro: " + err.Error()
		return resp
	}
	sum := sha256.Sum256(data)
	resp.Blob = data
	resp.Sha256 = hex.EncodeToString(sum[:])
	resp.Message = fmt.Sprintf("%d bytes", len(data))
	s.cfg.Log.Printf("getfile %s path=%q bytes=%d", host, req.Path, len(data))
	return resp
}

// handlePutFile grava um ficheiro no servidor, confirmando o SHA-256.
func (s *Server) handlePutFile(req protocol.Request, host string) protocol.Response {
	resp := protocol.Response{ID: req.ID}
	if req.Path == "" {
		resp.ExitCode = -1
		resp.Error = "indique o caminho de destino"
		return resp
	}
	sum := sha256.Sum256(req.Blob)
	got := hex.EncodeToString(sum[:])
	if req.Sha256 != "" && !equalFold(req.Sha256, got) {
		resp.ExitCode = -1
		resp.Error = "o SHA-256 recebido não confere com o conteúdo; ficheiro recusado"
		return resp
	}
	if dir := filepath.Dir(req.Path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			resp.ExitCode = -1
			resp.Error = "criar a pasta de destino: " + err.Error()
			return resp
		}
	}
	if err := os.WriteFile(req.Path, req.Blob, 0o644); err != nil {
		resp.ExitCode = -1
		resp.Error = "gravar o ficheiro: " + err.Error()
		return resp
	}
	resp.Sha256 = got
	resp.Message = fmt.Sprintf("%d bytes gravados em %s", len(req.Blob), req.Path)
	s.cfg.Log.Printf("putfile %s path=%q bytes=%d", host, req.Path, len(req.Blob))
	return resp
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
