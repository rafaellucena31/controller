package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"app/internal/link"
	"app/internal/tools"
)

// share_file põe na lista de ficheiros da conversa um ficheiro da máquina
// remota que as outras ferramentas não registaram: o que um comando ou um
// script criou ou mudou (um download, uma exportação, um build), ou um que o
// utilizador quer abrir noutro dispositivo. Da lista, a app móvel abre-o.
//
//	modelo ── share_file {path, action} ──► hub ── transfer.stat ──► COMPILOT
//	                                         │   (existe? caminho real; o bilhete
//	                                         │    do pedido decide se pode ler)
//	                                         └──► lista da conversa (session.files)
//
// Quem a anuncia e executa é o hub, com a operação que as cópias já usam: serve
// qualquer COMPILOT que tenha download_file, sem ser atualizado.

const shareTool = "share_file"

// shareActions são os valores de action: o que aconteceu ao ficheiro nesta
// conversa. "shared" é só mostrar, e não tira um ficheiro de «Criados» ou de
// «Alterados» (ver fileLog.add).
var shareActions = []string{"created", "modified", "shared"}

func shareSpec() json.RawMessage {
	b, _ := json.Marshal(tools.Spec{
		Name: shareTool,
		Description: "Put a file from the remote machine in this conversation's file list, where the user can open it from the COMPILOT app on a phone or tablet. " +
			"Files you write with write_file or edit_file, or copy with the copy tools, are listed on their own. Use this for a file that a command or script created or changed " +
			"(a download, an export, a report, a build output, a converted document), and whenever the user asks to open, see or get a file on the phone or tablet. " +
			fmt.Sprintf("Only an existing single file, up to %d MB. ", tools.MaxTransfer>>20) +
			"Path: absolute, or relative to the project folder on the remote machine.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"path":{"type":"string","description":"The file on the remote machine."},` +
			`"action":{"type":"string","enum":["created","modified","shared"],"description":"What happened to the file in this conversation: created (a command made it, e.g. a download), modified (a command changed a file that already existed), shared (nothing: the user only wants to open it)."}` +
			`},"required":["path","action"]}`),
	})
	return b
}

// withShare junta share_file à lista do agent, se ele tiver as operações das
// cópias (é o que diz download_file, que um agent recente anuncia sempre).
func withShare(list json.RawMessage) json.RawMessage {
	var specs []json.RawMessage
	if json.Unmarshal(list, &specs) != nil || !hasName(toolNames(list), tools.DownloadTool) || hasName(toolNames(list), shareTool) {
		return list
	}
	b, _ := json.Marshal(append(specs, shareSpec()))
	return b
}

// shareGuidance diz ao modelo quando usar share_file. Sem ela é vazio.
func shareGuidance(names []string, prefix string) string {
	if !hasName(names, shareTool) {
		return ""
	}
	return " File list: the user sees the files this conversation created or changed, and opens them from there on a phone or tablet. " +
		"Files made or changed by run_command (downloads, exports, scripts' output) only appear in it when you add them with " + prefix + shareTool +
		": do it for each file the user will want to open, and when they ask to open or get a file on the phone or tablet."
}

// shareFile executa share_file.
func (s *mcpSession) shareFile(ctx context.Context, raw json.RawMessage) (string, bool) {
	if s.changes == nil || !hasName(toolNames(s.tools), shareTool) {
		return "error: " + shareTool + " is not available in this request", true
	}
	var a struct {
		Path   string `json:"path"`
		Action string `json:"action"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "error: invalid arguments: " + err.Error(), true
	}
	if strings.TrimSpace(a.Path) == "" {
		return "error: path is required", true
	}
	if a.Action == "" {
		a.Action = "created"
	}
	if !hasName(shareActions, a.Action) {
		return "error: action must be one of " + strings.Join(shareActions, ", "), true
	}
	res, err := s.remoteOp(ctx, "stat", tools.TransferArgs{Path: a.Path})
	if err != nil {
		return "error: " + strings.NewReplacer("to copy", "to list", "can be copied", "can be listed").Replace(err.Error()), true
	}
	lc, _ := s.target()
	s.changes.record(res.Path, a.Action, "agent", s.changes.hub.linkHost(s.changes.project.Instance, lc), true, time.Time{})
	return fmt.Sprintf("listed: %s (%d bytes). The user can now open it from the conversation's file list.", res.Path, res.Size), false
}

// linkHost dá o nome na rede da máquina ligada por lc, como ela o disse ao
// ligar-se ("" se não se souber: a lista mostra o ficheiro na mesma).
func (h *Hub) linkHost(inst string, lc *link.Conn) string {
	if h == nil || lc == nil {
		return ""
	}
	k, ok := h.machines.keyOf(lc)
	if !ok || k.inst != inst {
		return ""
	}
	m, _ := h.cfg.Store.Machine(k.id, k.inst)
	return m.Host
}
