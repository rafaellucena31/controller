package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"app/internal/link"
	"app/internal/tools"
)

// session.file: o conteúdo de um ficheiro da lista de uma conversa, para quem
// não está na máquina dele (a app móvel). Só para ver: um bloco de cada vez,
// até fileViewMax, e só caminhos que estão nessa lista.
//
//	app ── session.file {session, path, machine, host, offset} ──► hub
//	ficheiro do hub:          lido aqui
//	ficheiro de uma máquina:  hub ── machine.grant (leitura) + transfer.read ──► COMPILOT dela
//
// Quem decide se a máquina deixa ler é ela (a opção «outros dispositivos» das
// definições do COMPILOT), como nos pedidos feitos «a partir de» uma máquina.

const (
	// fileViewMax é quanto de um ficheiro se serve para ver.
	fileViewMax = 4 << 20
	// fileRawMax é quanto se serve de um ficheiro pedido inteiro ("raw"), para
	// abrir noutra app: o mesmo que uma máquina deixa copiar.
	fileRawMax = tools.MaxTransfer
	// fileViewTimeout é quanto se espera pela máquina, por bloco.
	fileViewTimeout = 30 * time.Second

	scopeEnded = "the permission for this request has ended" // internal/agent
)

// fileView é a resposta de session.file: um bloco do ficheiro.
type fileView struct {
	// Kind: "text", "binary" (sem dados), "missing" (já não existe) ou, num
	// pedido com raw, "raw" (os bytes tal como estão, seja o que for).
	Kind string `json:"kind"`
	// Encoding: vazio = UTF-8 (ou outro de um byte por letra); "utf-16le" ou
	// "utf-16be" se o ficheiro começa com essa marca.
	Encoding string `json:"encoding,omitempty"`
	Data     []byte `json:"data,omitempty"`
	Offset   int64  `json:"offset"`
	// EOF: o ficheiro acaba neste bloco.
	EOF bool `json:"eof"`
	// Max: até onde se pode pedir (fileViewMax, ou fileRawMax com raw).
	Max int64 `json:"max"`
	// From: o nome da máquina de onde veio.
	From string `json:"from,omitempty"`
}

var errFileGone = errors.New("o ficheiro já não existe")

// fileScopeKey: um bilhete de leitura por ligação de máquina e projeto.
type fileScopeKey struct {
	lc      *link.Conn
	project string
}

// sessionPlace dá a conversa e o projeto de uma sessão desta instância, também
// para uma conversa nova que ainda está no primeiro pedido.
func (h *Hub) sessionPlace(session, inst string) (Session, Project, error) {
	s, ok := h.cfg.Store.Session(session)
	if !ok {
		run := h.runOf(session, inst, false)
		if run == nil {
			return Session{}, Project{}, errors.New("sessão desconhecida")
		}
		s = Session{ID: session, Project: run.project, Engine: run.engine}
	}
	p, ok := h.cfg.Store.Project(s.Project, inst)
	if !ok {
		return Session{}, Project{}, errors.New("sessão desconhecida")
	}
	return s, p, nil
}

func (h *Hub) sessionFile(ctx context.Context, inst string, data []byte) ([]byte, error) {
	var req struct {
		Session string `json:"session"`
		Path    string `json:"path"`
		Machine string `json:"machine"`
		Host    string `json:"host"`
		Offset  int64  `json:"offset"`
		// Raw: os bytes tal como estão, sem decidir se é texto, para guardar
		// o ficheiro e abri-lo noutra app (um PDF, uma folha de cálculo).
		Raw bool `json:"raw"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	limit := int64(fileViewMax)
	if req.Raw {
		limit = fileRawMax
	}
	switch {
	case req.Offset < 0 || (req.Offset >= limit && !req.Raw):
		return nil, fmt.Errorf("só se veem os primeiros %d MB de um ficheiro", fileViewMax>>20)
	case req.Offset >= limit:
		return nil, fmt.Errorf("o ficheiro é grande demais para descarregar (máximo %d MB)", fileRawMax>>20)
	}
	s, p, err := h.sessionPlace(req.Session, inst)
	if err != nil {
		return nil, err
	}
	l, err := h.readFiles(p, s)
	if err != nil {
		return nil, err
	}
	// Só se lê o que a conversa registou: o caminho não é escolhido por quem pede.
	var f *conversationFile
	for _, e := range l.entries {
		if e.Path == req.Path && e.Machine == req.Machine && e.Host == req.Host {
			f = &e
			break
		}
	}
	if f == nil {
		return nil, errors.New("esse ficheiro não está na lista desta conversa")
	}
	ctx, cancel := context.WithTimeout(ctx, fileViewTimeout)
	defer cancel()
	v := fileView{Kind: "text", Offset: req.Offset, Max: limit}
	if req.Raw {
		v.Kind = "raw"
	}
	var block []byte
	if f.Machine == "hub" {
		v.From, _ = os.Hostname()
		if f.Host != v.From {
			return nil, fmt.Errorf("o ficheiro está noutro hub (%s)", f.Host)
		}
		block, err = readHubBlock(f.Path, req.Offset)
	} else {
		block, v.From, err = h.readMachineBlock(ctx, inst, s, *f, req.Offset)
	}
	switch {
	case errors.Is(err, errFileGone):
		v.Kind, v.EOF = "missing", true
		return reply(v)
	case err != nil:
		return nil, err
	}
	v.EOF = len(block) < tools.TransferBlock
	if req.Raw {
		if req.Offset == 0 {
			h.cfg.Log.Printf("ficheiro descarregado para outro dispositivo: sessão=%s, em %s: %s", s.ID, v.From, f.Path)
		}
		v.Data = block
		return reply(v)
	}
	if req.Offset == 0 {
		h.cfg.Log.Printf("ficheiro visto de outro dispositivo: sessão=%s, em %s: %s", s.ID, v.From, f.Path)
		var binary bool
		if v.Encoding, binary = sniffText(block); binary {
			v.Kind, v.EOF = "binary", true
			return reply(v)
		}
	}
	v.Data = block
	return reply(v)
}

// sniffText olha para o princípio de um ficheiro: a marca de UTF-16, ou um
// byte nulo, que só aparece em ficheiros que não são de texto.
func sniffText(b []byte) (encoding string, binary bool) {
	switch {
	case len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE:
		return "utf-16le", false
	case len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF:
		return "utf-16be", false
	}
	for _, c := range b {
		if c == 0 {
			return "", true
		}
	}
	return "", false
}

// readHubBlock lê um bloco de um ficheiro desta máquina.
func readHubBlock(path string, off int64) ([]byte, error) {
	st, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		return nil, errFileGone
	case err != nil:
		return nil, err
	case !st.Mode().IsRegular():
		return nil, errors.New("não é um ficheiro normal")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, tools.TransferBlock)
	n, err := f.ReadAt(buf, off)
	if err != nil && err != io.EOF {
		return nil, err
	}
	return buf[:n], nil
}

// fileMachine escolhe a máquina onde está um ficheiro da lista: a que tem o
// nome na rede com que ele foi registado; havendo dúvida, a da conversa.
func (h *Hub) fileMachine(inst string, s Session, f conversationFile) (Machine, bool) {
	var desktops, sameHost []Machine
	for _, m := range h.cfg.Store.Machines(inst, false) {
		if m.Kind != KindDesktop {
			continue
		}
		desktops = append(desktops, m)
		if f.Host != "" && strings.EqualFold(m.Host, f.Host) {
			sameHost = append(sameHost, m)
		}
	}
	pick := func(list []Machine) (Machine, bool) {
		for _, m := range list {
			if m.ID == s.Machine {
				return m, true
			}
		}
		if len(list) == 1 {
			return list[0], true
		}
		return Machine{}, false
	}
	if len(sameHost) > 0 {
		return pick(sameHost)
	}
	return pick(desktops)
}

// fileScope dá o bilhete de leitura dessa máquina para o projeto. Fica
// guardado enquanto a ligação dela durar: a máquina só mantém um número
// limitado de bilhetes, e um por bloco lido acabava com os dos pedidos a correr.
func (h *Hub) fileScope(ctx context.Context, ml *link.Conn, project, session string) (string, error) {
	k := fileScopeKey{ml, project}
	h.mu.Lock()
	scope, ok := h.fileScopes[k]
	h.mu.Unlock()
	if ok {
		return scope, nil
	}
	g, err := machineGrant(ctx, ml, project, session, false)
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	for old := range h.fileScopes {
		if linkDown(old.lc) {
			delete(h.fileScopes, old)
		}
	}
	if h.fileScopes == nil {
		h.fileScopes = map[fileScopeKey]string{}
	}
	h.fileScopes[k] = g.Scope
	h.mu.Unlock()
	return g.Scope, nil
}

func (h *Hub) dropFileScope(ml *link.Conn, project string) {
	h.mu.Lock()
	delete(h.fileScopes, fileScopeKey{ml, project})
	h.mu.Unlock()
}

// readMachineBlock lê um bloco de um ficheiro que está numa máquina, com as
// ferramentas dela e um bilhete só de leitura.
func (h *Hub) readMachineBlock(ctx context.Context, inst string, s Session, f conversationFile, off int64) ([]byte, string, error) {
	m, ok := h.fileMachine(inst, s, f)
	if !ok {
		return nil, "", errors.New("não sei em que máquina está este ficheiro")
	}
	offline := fmt.Errorf("a máquina «%s» está offline: o ficheiro só se lê com o COMPILOT dela ligado ao hub", m.Name)
	ml := h.machines.link(machineKey{inst, m.ID})
	if ml == nil {
		return nil, m.Name, offline
	}
	args, _ := json.Marshal(tools.TransferArgs{Path: f.Path, Offset: off})
	for again := false; ; again = true {
		scope, err := h.fileScope(ctx, ml, s.Project, s.ID)
		if err != nil {
			if linkDown(ml) || errors.Is(err, context.DeadlineExceeded) {
				return nil, m.Name, offline
			}
			return nil, m.Name, fmt.Errorf("a máquina «%s» não deixou ler: %v", m.Name, err)
		}
		text, isErr := callAgentTool(ctx, ml, scope, tools.TransferPrefix+"read", args)
		if isErr && !again && strings.Contains(text, scopeEnded) {
			// O bilhete guardado deixou de valer (a máquina mudou as definições
			// ou deu muitos outros entretanto): pede-se outro, uma vez.
			h.dropFileScope(ml, s.Project)
			continue
		}
		res, err := transferReply(text, isErr)
		switch {
		case err == nil:
			return res.Data, m.Name, nil
		case linkDown(ml) || ctx.Err() != nil:
			return nil, m.Name, offline
		}
		return nil, m.Name, machineFileError(m.Name, err)
	}
}

// machineFileError traduz o que as ferramentas da máquina respondem (em
// inglês, para o modelo) para o que a interface mostra.
func machineFileError(name string, err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "does not exist"):
		return errFileGone
	case strings.Contains(msg, "outside the allowed folders"):
		return fmt.Errorf("o ficheiro está fora das pastas autorizadas em «%s»", name)
	case strings.Contains(msg, "no tools are available"):
		return fmt.Errorf("«%s» não tem pastas autorizadas nas definições do COMPILOT", name)
	case strings.Contains(msg, "is a directory"):
		return errors.New("é uma pasta, não um ficheiro")
	case strings.Contains(msg, "too large"):
		return errors.New("o ficheiro é grande de mais para ver aqui")
	case strings.Contains(msg, scopeEnded):
		return fmt.Errorf("a máquina «%s» deixou de aceitar pedidos de outros dispositivos", name)
	}
	return fmt.Errorf("«%s»: %s", name, msg)
}
