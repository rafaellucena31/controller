package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"app/internal/tools"
)

// upload_file e download_file copiam um ficheiro entre esta máquina e a do
// COMPILOT. É o agent que as anuncia (um agent antigo não as tem), mas quem as
// executa é o hub: lê blocos de um lado e escreve-os no outro com as operações
// transfer.* (ver tools/transfer.go), que existem dos dois lados. O que o
// pedido pode fazer na máquina remota decide-o o agent, pelo bilhete; o que
// pode fazer no hub decide-se aqui, em hubFiles.

// abortWait é quanto tempo se espera, no fim de uma cópia que falhou, por
// apagar o temporário do outro lado.
const abortWait = 10 * time.Second

func isCopyTool(name string) bool { return name == tools.UploadTool || name == tools.DownloadTool }

// hubFiles devolve os ficheiros do hub que as cópias de um pedido podem tocar:
// todos, se o Claude desse pedido já age nesta máquina sem perguntas; só a
// pasta de artefactos do projeto, se os artefactos estão ligados; senão nenhum
// (nil), e o pedido não tem as ferramentas de cópia.
func (h *Hub) hubFiles(projectDir, mode string) (*tools.Set, error) {
	dir, open := projectDir, h.cfg.LocalTools && mode == "bypassPermissions"
	if !open {
		if !h.cfg.Artifacts {
			return nil, nil
		}
		dir = filepath.Join(projectDir, "artifacts")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	set, err := tools.New([]string{dir}, nil)
	if err != nil {
		return nil, err
	}
	set.Write, set.Unrestricted = true, open
	return set, nil
}

// canCopy diz se hubFiles dá algum acesso.
func (h *Hub) canCopy(mode string) bool {
	return h.cfg.Artifacts || (h.cfg.LocalTools && mode == "bypassPermissions")
}

// dropCopyTools tira as ferramentas de cópia da lista que o agent devolveu.
func dropCopyTools(list json.RawMessage) json.RawMessage {
	var specs []json.RawMessage
	if json.Unmarshal(list, &specs) != nil {
		return list
	}
	out := []json.RawMessage{}
	for _, sp := range specs {
		var s struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(sp, &s) == nil && isCopyTool(s.Name) {
			continue
		}
		out = append(out, sp)
	}
	b, _ := json.Marshal(out)
	return b
}

// copyGuidance explica ao modelo como levar um ficheiro de uma máquina para a
// outra. prefix é o que vem antes do nome das ferramentas. Sem elas é vazio.
func copyGuidance(names []string, files *tools.Set, prefix string) string {
	if files == nil {
		return ""
	}
	var how []string
	if hasName(names, tools.UploadTool) {
		how = append(how, prefix+tools.UploadTool+" copies a file from the hub machine (where you are running) to the remote machine")
	}
	if hasName(names, tools.DownloadTool) {
		how = append(how, prefix+tools.DownloadTool+" copies a file from the remote machine to the hub machine")
	}
	if len(how) == 0 {
		return ""
	}
	where := "hub_path can be any file path on the hub machine; a relative one starts at " + files.Roots[0] + "."
	if !files.Unrestricted {
		where = "On the hub, hub_path must be inside " + files.Roots[0] + "."
	}
	return " The two machines do not share files: a path from one means nothing on the other. To move a file of any type, " + strings.Join(how, ", and ") + ". " +
		"Never retype, re-encode or recreate a file's content to move it. " + where
}

// startCopy regista uma cópia em curso, para endCopies a poder parar.
func (s *mcpSession) startCopy(ctx context.Context) (context.Context, func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	if s.copies == nil {
		s.copies = map[chan struct{}]context.CancelFunc{}
	}
	s.copies[done] = cancel
	return ctx, func() {
		cancel()
		s.mu.Lock()
		delete(s.copies, done)
		s.mu.Unlock()
		close(done)
	}, true
}

// endCopies pára as cópias em curso e espera que apaguem os temporários. É
// chamado antes de o pedido acabar: a seguir o bilhete deixa de valer e o agent
// já não deixava limpar nada.
func (s *mcpSession) endCopies() {
	s.mu.Lock()
	s.ended = true
	var wait []chan struct{}
	for done, cancel := range s.copies {
		cancel()
		wait = append(wait, done)
	}
	s.mu.Unlock()
	limit := time.After(abortWait + time.Second)
	for _, done := range wait {
		select {
		case <-done:
		case <-limit:
			return
		}
	}
}

// copyTool executa upload_file ou download_file.
func (s *mcpSession) copyTool(ctx context.Context, name string, raw json.RawMessage) (string, bool) {
	if s.files == nil || !hasName(toolNames(s.tools), name) {
		return fmt.Sprintf("error: %s is not available in this request", name), true
	}
	var a struct {
		Hub       string `json:"hub_path"`
		Remote    string `json:"remote_path"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "error: invalid arguments: " + err.Error(), true
	}
	if strings.TrimSpace(a.Hub) == "" || strings.TrimSpace(a.Remote) == "" {
		return "error: hub_path and remote_path are required", true
	}
	ctx, done, ok := s.startCopy(ctx)
	if !ok {
		return "error: this request has ended", true
	}
	defer done()

	hub := copySide{"hub machine", s.hubOp}
	remote := copySide{"remote machine", s.remoteOp}
	src, dst, from, to := hub, remote, a.Hub, a.Remote
	if name == tools.DownloadTool {
		src, dst, from, to = remote, hub, a.Remote, a.Hub
	}
	in, out, err := copyFile(ctx, src, dst, from, to, a.Overwrite)
	if err != nil {
		return "error: " + err.Error(), true
	}
	s.changes.copied(out, name == tools.UploadTool)
	return fmt.Sprintf("copied and verified\nfrom: %s (%s)\nto: %s (%s)\nsize: %d bytes\nsha256: %s", in.Path, src.name, out.Path, dst.name, out.Size, out.SHA256), false
}

// copySide é um dos lados da cópia: como se chama e como se lhe pede uma
// operação transfer.*.
type copySide struct {
	name string
	op   func(ctx context.Context, op string, a tools.TransferArgs) (tools.TransferResult, error)
}

func (c copySide) do(ctx context.Context, op string, a tools.TransferArgs) (tools.TransferResult, error) {
	res, err := c.op(ctx, op, a)
	if err != nil && ctx.Err() == nil {
		err = fmt.Errorf("%s: %w", c.name, err)
	}
	return res, err
}

// copyFile copia um ficheiro de src para dst, em blocos, para um temporário
// que só toma o nome do destino depois de confirmado o SHA-256.
func copyFile(ctx context.Context, src, dst copySide, from, to string, overwrite bool) (in, out tools.TransferResult, err error) {
	if in, err = src.do(ctx, "stat", tools.TransferArgs{Path: from}); err != nil {
		return in, out, err
	}
	// O id nasce aqui e não no destino: mesmo que a resposta ao begin se perca,
	// sabe-se que temporário apagar.
	var id [16]byte
	rand.Read(id[:])
	a := tools.TransferArgs{Path: to, ID: hex.EncodeToString(id[:]), Size: in.Size, SHA256: in.SHA256, Overwrite: overwrite}
	defer func() {
		if err != nil {
			actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortWait)
			defer cancel()
			dst.op(actx, "abort", tools.TransferArgs{Path: a.Path, ID: a.ID})
		}
	}()
	begun, err := dst.do(ctx, "begin", a)
	if err != nil {
		return in, out, err
	}
	// A partir daqui, caminhos absolutos: não dependem do ponto de partida.
	a.Path = begun.Path
	for off := int64(0); off < in.Size; {
		block, err := src.do(ctx, "read", tools.TransferArgs{Path: in.Path, Offset: off})
		if err != nil {
			return in, out, err
		}
		if len(block.Data) == 0 {
			return in, out, fmt.Errorf("%s: %s became shorter while it was being copied; the destination was not changed", src.name, in.Path)
		}
		if _, err := dst.do(ctx, "write", tools.TransferArgs{Path: a.Path, ID: a.ID, Offset: off, Data: block.Data}); err != nil {
			return in, out, err
		}
		off += int64(len(block.Data))
	}
	out, err = dst.do(ctx, "commit", a)
	return in, out, err
}

// hubOp faz uma operação da cópia nesta máquina.
func (s *mcpSession) hubOp(ctx context.Context, op string, a tools.TransferArgs) (tools.TransferResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.TransferResult{}, err
	}
	args, _ := json.Marshal(a)
	text, isErr := s.files.Invoke(ctx, tools.TransferPrefix+op, args)
	return transferReply(text, isErr)
}

// remoteOp faz uma operação da cópia na máquina do COMPILOT. Num pedido que
// sobrevive à queda da ligação, espera que ele volte e repete-a: ao contrário
// das outras ferramentas, estas operações podem repetir-se sem risco.
func (s *mcpSession) remoteOp(ctx context.Context, op string, a tools.TransferArgs) (tools.TransferResult, error) {
	args, _ := json.Marshal(a)
	for repeated := false; ; repeated = true {
		lc, scope := s.target()
		if s.patient && lc != nil && linkDown(lc) {
			var ok bool
			if lc, scope, ok = s.await(ctx); !ok {
				if ctx.Err() != nil {
					return tools.TransferResult{}, ctx.Err()
				}
				return tools.TransferResult{}, errors.New(strings.TrimPrefix(toolOffline, "error: "))
			}
		}
		// O commit apanhado por uma queda pode ter chegado ao fim: se o destino
		// já tem o conteúdo certo, está feito.
		if repeated && op == "commit" {
			if done, ok := s.committed(ctx, a); ok {
				return done, nil
			}
		}
		text, isErr := callAgentTool(ctx, lc, scope, tools.TransferPrefix+op, args)
		if s.renewed(ctx, text, isErr) {
			lc, scope = s.target()
			text, isErr = callAgentTool(ctx, lc, scope, tools.TransferPrefix+op, args)
		}
		res, err := transferReply(text, isErr)
		switch {
		case err == nil:
			return res, nil
		case ctx.Err() != nil:
			return res, ctx.Err()
		case s.patient && lc != nil && linkDown(lc):
			continue
		case repeated && op == "commit":
			// O primeiro commit pode ter acabado entre a pergunta e este.
			if done, ok := s.committed(ctx, a); ok {
				return done, nil
			}
		}
		return res, err
	}
}

// committed confirma se o destino já ficou com o ficheiro copiado, e nesse
// caso apaga o temporário, se ainda lá estiver.
func (s *mcpSession) committed(ctx context.Context, a tools.TransferArgs) (tools.TransferResult, bool) {
	st, err := s.remoteOp(ctx, "stat", tools.TransferArgs{Path: a.Path})
	if err != nil || st.Size != a.Size || st.SHA256 != a.SHA256 {
		return tools.TransferResult{}, false
	}
	s.remoteOp(ctx, "abort", tools.TransferArgs{Path: a.Path, ID: a.ID})
	return st, true
}

func transferReply(text string, isErr bool) (res tools.TransferResult, err error) {
	if isErr {
		return res, errors.New(strings.TrimPrefix(text, "error: "))
	}
	if json.Unmarshal([]byte(text), &res) != nil {
		return res, errors.New("unreadable answer to a file copy")
	}
	return res, nil
}
