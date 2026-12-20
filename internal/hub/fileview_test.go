package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"app/internal/tools"
)

func viewFile(t *testing.T, h *Hub, inst, session string, f conversationFile, off int64) (fileView, error) {
	t.Helper()
	req, _ := json.Marshal(map[string]any{"session": session, "path": f.Path, "machine": f.Machine, "host": f.Host, "offset": off})
	out, err := h.sessionFile(context.Background(), inst, req)
	var v fileView
	if err == nil {
		if err := json.Unmarshal(out, &v); err != nil {
			t.Fatalf("resposta ilegível: %v", err)
		}
	}
	return v, err
}

func hubEntry(path string) conversationFile {
	host, _ := os.Hostname()
	return conversationFile{Path: path, Machine: "hub", Host: host}
}

// Um ficheiro que a conversa criou na máquina do hub lê-se no hub, em blocos.
func TestFileViewHub(t *testing.T) {
	h, p, id := filesFixture(t)
	dir := t.TempDir()
	small := filepath.Join(dir, "nota.txt")
	big := filepath.Join(dir, "grande.txt")
	content := bytes.Repeat([]byte("linha de texto\n"), tools.TransferBlock/15+10)
	os.WriteFile(small, []byte("olá, mundo\n"), 0600)
	os.WriteFile(big, content, 0600)
	l := h.trackFiles(p, id, EngineClaude, false)
	l.record(small, "created", "claude", "", false, time.Time{})
	l.record(big, "created", "claude", "", false, time.Time{})

	v, err := viewFile(t, h, p.Instance, id, hubEntry(small), 0)
	if err != nil || v.Kind != "text" || string(v.Data) != "olá, mundo\n" || !v.EOF || v.Max != fileViewMax || v.From == "" {
		t.Fatalf("ficheiro pequeno: %+v, %v", v, err)
	}

	first, err := viewFile(t, h, p.Instance, id, hubEntry(big), 0)
	if err != nil || len(first.Data) != tools.TransferBlock || first.EOF {
		t.Fatalf("primeiro bloco: %d bytes, eof=%v, %v", len(first.Data), first.EOF, err)
	}
	rest, err := viewFile(t, h, p.Instance, id, hubEntry(big), int64(len(first.Data)))
	if err != nil || !rest.EOF || rest.Offset != int64(tools.TransferBlock) || !bytes.Equal(append(first.Data, rest.Data...), content) {
		t.Fatalf("segundo bloco: %d bytes, eof=%v, offset=%d, %v", len(rest.Data), rest.EOF, rest.Offset, err)
	}

	for _, off := range []int64{-1, fileViewMax} {
		if _, err := viewFile(t, h, p.Instance, id, hubEntry(big), off); err == nil || !strings.Contains(err.Error(), "primeiros") {
			t.Errorf("offset %d: %v", off, err)
		}
	}
}

// Com raw o ficheiro vem tal como está, seja ou não de texto, para abrir
// noutra app: em blocos, e até ao que uma máquina deixa copiar.
func TestFileViewRaw(t *testing.T) {
	h, p, id := filesFixture(t)
	dir := t.TempDir()
	pdf := filepath.Join(dir, "relatorio.pdf")
	content := append([]byte("%PDF-1.7\x00\x01\x02"), bytes.Repeat([]byte{0, 0xFF, 7, 'a'}, tools.TransferBlock/4+100)...)
	os.WriteFile(pdf, content, 0600)
	h.trackFiles(p, id, EngineClaude, false).record(pdf, "created", "claude", "", false, time.Time{})
	raw := func(path string, off int64) (fileView, error) {
		e := hubEntry(path)
		req, _ := json.Marshal(map[string]any{"session": id, "path": e.Path, "machine": e.Machine, "host": e.Host, "offset": off, "raw": true})
		out, err := h.sessionFile(context.Background(), p.Instance, req)
		var v fileView
		if err == nil {
			json.Unmarshal(out, &v)
		}
		return v, err
	}

	// Para ver, um binário não traz dados; com raw traz.
	if v, err := viewFile(t, h, p.Instance, id, hubEntry(pdf), 0); err != nil || v.Kind != "binary" || len(v.Data) != 0 {
		t.Fatalf("ver um binário: %+v, %v", v, err)
	}
	first, err := raw(pdf, 0)
	if err != nil || first.Kind != "raw" || len(first.Data) != tools.TransferBlock || first.EOF || first.Max != fileRawMax || first.Encoding != "" {
		t.Fatalf("primeiro bloco: kind=%q %d bytes eof=%v max=%d, %v", first.Kind, len(first.Data), first.EOF, first.Max, err)
	}
	rest, err := raw(pdf, int64(len(first.Data)))
	if err != nil || rest.Kind != "raw" || !rest.EOF || !bytes.Equal(append(first.Data, rest.Data...), content) {
		t.Fatalf("segundo bloco: kind=%q %d bytes eof=%v, %v", rest.Kind, len(rest.Data), rest.EOF, err)
	}
	// Passa do limite de ver (4 MB), mas não do de copiar.
	if v, err := raw(pdf, fileViewMax); err != nil || len(v.Data) != 0 || !v.EOF {
		t.Fatalf("depois dos 4 MB: %+v, %v", v, err)
	}
	if _, err := raw(pdf, fileRawMax); err == nil || !strings.Contains(err.Error(), "grande demais") {
		t.Fatalf("no limite de copiar: %v", err)
	}
	if _, err := raw(pdf, -1); err == nil {
		t.Fatal("offset negativo aceite")
	}
	// Continua a valer a lista da conversa, e um ficheiro apagado diz-se como tal.
	if _, err := raw(filepath.Join(dir, "outro.pdf"), 0); err == nil || !strings.Contains(err.Error(), "não está na lista") {
		t.Fatalf("fora da lista: %v", err)
	}
	os.Remove(pdf)
	if v, err := raw(pdf, 0); err != nil || v.Kind != "missing" {
		t.Fatalf("apagado: %+v, %v", v, err)
	}
}

// Só se lê o que está na lista da conversa, e só na instância dela.
func TestFileViewOnlyListed(t *testing.T) {
	h, p, id := filesFixture(t)
	dir := t.TempDir()
	listed := filepath.Join(dir, "a.txt")
	other := filepath.Join(dir, "segredo.txt")
	os.WriteFile(listed, []byte("a"), 0600)
	os.WriteFile(other, []byte("não"), 0600)
	h.trackFiles(p, id, EngineClaude, false).record(listed, "created", "claude", "", false, time.Time{})

	if _, err := viewFile(t, h, p.Instance, id, hubEntry(other), 0); err == nil || !strings.Contains(err.Error(), "não está na lista") {
		t.Errorf("ficheiro fora da lista: %v", err)
	}
	// O mesmo caminho dito como sendo de uma máquina não é o registo do hub.
	asRemote := hubEntry(listed)
	asRemote.Machine = "compilot"
	if _, err := viewFile(t, h, p.Instance, id, asRemote, 0); err == nil || !strings.Contains(err.Error(), "não está na lista") {
		t.Errorf("máquina trocada: %v", err)
	}
	// Nem como sendo de outro computador com o mesmo caminho.
	otherHost := hubEntry(listed)
	otherHost.Host = "OUTRO-PC"
	if _, err := viewFile(t, h, p.Instance, id, otherHost, 0); err == nil || !strings.Contains(err.Error(), "não está na lista") {
		t.Errorf("nome na rede trocado: %v", err)
	}
	if _, err := viewFile(t, h, "outra-instancia", id, hubEntry(listed), 0); err == nil || !strings.Contains(err.Error(), "sessão desconhecida") {
		t.Errorf("outra instância: %v", err)
	}
	if _, err := viewFile(t, h, p.Instance, "sessao-que-nao-existe", hubEntry(listed), 0); err == nil {
		t.Error("sessão desconhecida aceite")
	}
}

// O que não é texto não segue; um ficheiro apagado diz-se como tal.
func TestFileViewKinds(t *testing.T) {
	h, p, id := filesFixture(t)
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if data != nil {
			os.WriteFile(path, data, 0600)
		}
		h.trackFiles(p, id, EngineClaude, false).record(path, "created", "claude", "", false, time.Time{})
		return path
	}
	bin := write("a.bin", []byte{'P', 'K', 3, 4, 0, 0})
	u16 := write("b.sql", []byte{0xFF, 0xFE, 'S', 0, 'E', 0})
	u16be := write("c.sql", []byte{0xFE, 0xFF, 0, 'S'})
	gone := write("apagado.txt", nil)
	empty := write("vazio.txt", []byte{})
	sub := filepath.Join(dir, "pasta")
	os.Mkdir(sub, 0700)
	h.trackFiles(p, id, EngineClaude, false).record(sub, "created", "claude", "", false, time.Time{})

	if v, err := viewFile(t, h, p.Instance, id, hubEntry(bin), 0); err != nil || v.Kind != "binary" || len(v.Data) != 0 || !v.EOF {
		t.Errorf("binário: %+v, %v", v, err)
	}
	if v, err := viewFile(t, h, p.Instance, id, hubEntry(u16), 0); err != nil || v.Kind != "text" || v.Encoding != "utf-16le" || len(v.Data) != 6 {
		t.Errorf("UTF-16: %+v, %v", v, err)
	}
	if v, err := viewFile(t, h, p.Instance, id, hubEntry(u16be), 0); err != nil || v.Kind != "text" || v.Encoding != "utf-16be" {
		t.Errorf("UTF-16 BE: %+v, %v", v, err)
	}
	if v, err := viewFile(t, h, p.Instance, id, hubEntry(gone), 0); err != nil || v.Kind != "missing" {
		t.Errorf("apagado: %+v, %v", v, err)
	}
	if v, err := viewFile(t, h, p.Instance, id, hubEntry(empty), 0); err != nil || v.Kind != "text" || len(v.Data) != 0 || !v.EOF {
		t.Errorf("vazio: %+v, %v", v, err)
	}
	if _, err := viewFile(t, h, p.Instance, id, hubEntry(sub), 0); err == nil || !strings.Contains(err.Error(), "ficheiro normal") {
		t.Errorf("pasta: %v", err)
	}
	// Um registo feito noutro hub (a pasta de dados mudou de máquina) não se lê aqui.
	far := filepath.Join(dir, "longe.txt")
	os.WriteFile(far, []byte("x"), 0600)
	l := h.trackFiles(p, id, EngineClaude, false)
	l.mu.Lock()
	l.entries["hub\x00\x00OUTRO\x00"+far] = conversationFile{Path: far, Machine: "hub", Host: "OUTRO", Action: "created", Count: 1}
	l.save()
	l.mu.Unlock()
	if _, err := viewFile(t, h, p.Instance, id, conversationFile{Path: far, Machine: "hub", Host: "OUTRO"}, 0); err == nil || !strings.Contains(err.Error(), "noutro hub") {
		t.Errorf("outro hub: %v", err)
	}
}

// fileDesk liga uma máquina que serve ficheiros a sério de root, com bilhetes
// que podem deixar de valer.
func fileDesk(t *testing.T, h *Hub, inst string, m Machine, root string) *desk {
	t.Helper()
	set, err := tools.New([]string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := dialMachine(t, h, inst, m, true)
	d.mu.Lock()
	d.invoke = func(c ToolCall) ToolResult {
		if !strings.HasSuffix(c.Scope, m.Name) {
			return ToolResult{Text: scopeEnded, IsError: true}
		}
		text, isErr := set.Invoke(context.Background(), c.Name, c.Arguments)
		return ToolResult{Text: text, IsError: isErr}
	}
	d.mu.Unlock()
	return d
}

func machineFixture(t *testing.T) (h *Hub, p Project, id, root string) {
	t.Helper()
	st, _ := OpenStore(t.TempDir())
	h = New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	p, err := st.CreateProject("GEL", "", "instancia-a-0001")
	if err != nil {
		t.Fatal(err)
	}
	id = NewSessionID()
	if err := st.TouchSession(id, p.ID, "teste"); err != nil {
		t.Fatal(err)
	}
	return h, p, id, t.TempDir()
}

// Um ficheiro que está numa máquina lê-se com as ferramentas dela, com um
// bilhete só de leitura, pedido uma vez.
func TestFileViewMachine(t *testing.T) {
	h, p, id, root := machineFixture(t)
	path := filepath.Join(root, "src", "preco.ts")
	os.MkdirAll(filepath.Dir(path), 0700)
	os.WriteFile(path, []byte("export const preco = 42;\n"), 0600)
	outside := filepath.Join(t.TempDir(), "fora.txt")
	os.WriteFile(outside, []byte("fora"), 0600)
	gone := filepath.Join(root, "apagado.ts")
	big := filepath.Join(root, "grande.log")
	content := bytes.Repeat([]byte("linha do registo\n"), tools.TransferBlock/17+10)
	os.WriteFile(big, content, 0600)

	d := fileDesk(t, h, p.Instance, Machine{ID: "maq-als-0001", Name: "ALS", Host: "EUPTFWW069", Share: ShareRead}, root)
	l := h.trackFiles(p, id, EngineClaude, false)
	for _, f := range []string{path, outside, gone, big} {
		l.record(f, "created", "agent", "euptfww069", true, time.Time{})
	}
	entry := func(path string) conversationFile {
		return conversationFile{Path: path, Machine: "compilot", Host: "euptfww069"}
	}

	for i := 0; i < 2; i++ {
		v, err := viewFile(t, h, p.Instance, id, entry(path), 0)
		if err != nil || v.Kind != "text" || string(v.Data) != "export const preco = 42;\n" || !v.EOF || v.From != "ALS" {
			t.Fatalf("leitura %d: %+v, %v", i, v, err)
		}
	}
	grants := d.granted()
	if len(grants) != 1 || grants[0]["write"] != false || grants[0]["project"] != p.ID {
		t.Fatalf("bilhetes pedidos: %+v (queria um, só de leitura)", grants)
	}
	d.mu.Lock()
	last := d.calls[len(d.calls)-1]
	d.mu.Unlock()
	if last.Name != tools.TransferPrefix+"read" || last.Scope != "leitura-ALS" {
		t.Errorf("chamada à máquina: %s com o bilhete %q", last.Name, last.Scope)
	}

	// Um ficheiro grande vem da máquina aos blocos, cada um do sítio certo.
	first, err := viewFile(t, h, p.Instance, id, entry(big), 0)
	if err != nil || len(first.Data) != tools.TransferBlock || first.EOF {
		t.Fatalf("primeiro bloco da máquina: %d bytes, eof=%v, %v", len(first.Data), first.EOF, err)
	}
	rest, err := viewFile(t, h, p.Instance, id, entry(big), int64(len(first.Data)))
	if err != nil || !rest.EOF || !bytes.Equal(append(first.Data, rest.Data...), content) {
		t.Fatalf("segundo bloco da máquina: %d bytes, eof=%v, %v", len(rest.Data), rest.EOF, err)
	}
	if n := len(d.granted()); n != 1 {
		t.Errorf("bilhetes pedidos = %d, queria continuar com o mesmo", n)
	}

	if v, err := viewFile(t, h, p.Instance, id, entry(gone), 0); err != nil || v.Kind != "missing" {
		t.Errorf("apagado na máquina: %+v, %v", v, err)
	}
	if _, err := viewFile(t, h, p.Instance, id, entry(outside), 0); err == nil || !strings.Contains(err.Error(), "fora das pastas autorizadas em «ALS»") {
		t.Errorf("fora das pastas: %v", err)
	}
}

// O bilhete guardado pode deixar de valer na máquina: pede-se outro, uma vez.
func TestFileViewScopeEnded(t *testing.T) {
	h, p, id, root := machineFixture(t)
	path := filepath.Join(root, "a.txt")
	os.WriteFile(path, []byte("a"), 0600)
	d := fileDesk(t, h, p.Instance, Machine{ID: "maq-als-0001", Name: "ALS", Host: "PC", Share: ShareRead}, root)
	h.trackFiles(p, id, EngineClaude, false).record(path, "created", "agent", "PC", true, time.Time{})
	f := conversationFile{Path: path, Machine: "compilot", Host: "PC"}

	if _, err := viewFile(t, h, p.Instance, id, f, 0); err != nil {
		t.Fatal(err)
	}
	// A máquina esqueceu o bilhete que o hub guardou.
	h.mu.Lock()
	for k := range h.fileScopes {
		h.fileScopes[k] = "bilhete-velho"
	}
	h.mu.Unlock()
	if v, err := viewFile(t, h, p.Instance, id, f, 0); err != nil || string(v.Data) != "a" {
		t.Fatalf("depois de o bilhete acabar: %+v, %v", v, err)
	}
	if n := len(d.granted()); n != 2 {
		t.Errorf("bilhetes pedidos = %d, queria 2", n)
	}

	// Se o bilhete novo também não serve, não se fica a pedir para sempre.
	d.mu.Lock()
	d.invoke = func(ToolCall) ToolResult { return ToolResult{Text: scopeEnded, IsError: true} }
	d.mu.Unlock()
	if _, err := viewFile(t, h, p.Instance, id, f, 0); err == nil || !strings.Contains(err.Error(), "deixou de aceitar") {
		t.Errorf("bilhete sempre recusado: %v", err)
	}
	if n := len(d.granted()); n != 3 {
		t.Errorf("bilhetes pedidos = %d, queria 3", n)
	}
}

// A máquina decide: se não aceita outros dispositivos, não se lê; desligada,
// diz-se que está offline.
func TestFileViewMachineRefusesOrOffline(t *testing.T) {
	h, p, id, root := machineFixture(t)
	path := filepath.Join(root, "a.txt")
	os.WriteFile(path, []byte("a"), 0600)
	d := fileDesk(t, h, p.Instance, Machine{ID: "maq-als-0001", Name: "ALS", Host: "PC"}, root)
	h.trackFiles(p, id, EngineClaude, false).record(path, "created", "agent", "PC", true, time.Time{})
	f := conversationFile{Path: path, Machine: "compilot", Host: "PC"}

	d.mu.Lock()
	d.deny = "esta máquina não aceita pedidos de outros dispositivos"
	d.mu.Unlock()
	if _, err := viewFile(t, h, p.Instance, id, f, 0); err == nil || !strings.Contains(err.Error(), "«ALS» não deixou ler") || !strings.Contains(err.Error(), "não aceita pedidos") {
		t.Errorf("máquina que recusa: %v", err)
	}
	d.mu.Lock()
	calls := len(d.calls)
	d.mu.Unlock()
	if calls != 0 {
		t.Errorf("sem bilhete não se chama a máquina: %d chamadas", calls)
	}

	d.lc.Close()
	deadline := time.Now().Add(5 * time.Second)
	for h.machines.link(machineKey{p.Instance, "maq-als-0001"}) != nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := viewFile(t, h, p.Instance, id, f, 0); err == nil || !strings.Contains(err.Error(), "«ALS» está offline") {
		t.Errorf("máquina desligada: %v", err)
	}
}

// Um bilhete guardado para uma ligação que caiu sai quando se guarda outro.
func TestFileViewDropsDeadScopes(t *testing.T) {
	h, p, id, root := machineFixture(t)
	path := filepath.Join(root, "a.txt")
	os.WriteFile(path, []byte("a"), 0600)
	d := fileDesk(t, h, p.Instance, Machine{ID: "maq-als-0001", Name: "ALS", Host: "PC", Share: ShareRead}, root)
	h.trackFiles(p, id, EngineClaude, false).record(path, "created", "agent", "PC", true, time.Time{})
	f := conversationFile{Path: path, Machine: "compilot", Host: "PC"}
	if _, err := viewFile(t, h, p.Instance, id, f, 0); err != nil {
		t.Fatal(err)
	}
	d.lc.Close()
	for deadline := time.Now().Add(5 * time.Second); h.machines.link(machineKey{p.Instance, "maq-als-0001"}) != nil && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	back := fileDesk(t, h, p.Instance, Machine{ID: "maq-als-0001", Name: "ALS", Host: "PC", Share: ShareRead}, root)
	if v, err := viewFile(t, h, p.Instance, id, f, 0); err != nil || string(v.Data) != "a" {
		t.Fatalf("depois de voltar: %+v, %v", v, err)
	}
	h.mu.Lock()
	n := len(h.fileScopes)
	h.mu.Unlock()
	if n != 1 || len(back.granted()) != 1 {
		t.Errorf("bilhetes guardados = %d (queria só o da ligação viva), pedidos à ligação nova = %d", n, len(back.granted()))
	}
}

// O que as ferramentas da máquina respondem chega à app em português.
func TestMachineFileError(t *testing.T) {
	for in, want := range map[string]string{
		`C:\x\a.txt does not exist`:                            errFileGone.Error(),
		`C:\x\a.txt is outside the allowed folders`:            "fora das pastas autorizadas em «ALS»",
		"no tools are available on this machine":               "«ALS» não tem pastas autorizadas",
		`C:\x is a directory; only single files can be copied`: "é uma pasta",
		`C:\x\a.iso is too large to copy (maximum 100 MB)`:     "grande de mais",
		scopeEnded:         "«ALS» deixou de aceitar",
		"access is denied": "«ALS»: access is denied",
	} {
		if got := machineFileError("ALS", errors.New(in)).Error(); !strings.Contains(got, want) {
			t.Errorf("%q -> %q, queria %q", in, got, want)
		}
	}
	if !errors.Is(machineFileError("ALS", errors.New("x does not exist")), errFileGone) {
		t.Error("um ficheiro que não existe tem de dar errFileGone")
	}
}

// Com duas máquinas na instância, o ficheiro lê-se na que tem o nome na rede
// com que foi registado; sem esse nome, na da conversa.
func TestFileViewPicksMachine(t *testing.T) {
	h, p, id, rootA := machineFixture(t)
	rootB := t.TempDir()
	os.WriteFile(filepath.Join(rootA, "a.txt"), []byte("da A"), 0600)
	os.WriteFile(filepath.Join(rootB, "b.txt"), []byte("da B"), 0600)
	os.WriteFile(filepath.Join(rootB, "sem.txt"), []byte("da conversa"), 0600)
	fileDesk(t, h, p.Instance, Machine{ID: "maq-aaaa-0001", Name: "A", Host: "PC-A", Share: ShareRead}, rootA)
	fileDesk(t, h, p.Instance, Machine{ID: "maq-bbbb-0002", Name: "B", Host: "PC-B", Share: ShareRead}, rootB)
	// Um computador que não disse o nome na rede não fica com os ficheiros sem nome.
	fileDesk(t, h, p.Instance, Machine{ID: "maq-cccc-0005", Name: "C", Share: ShareRead}, t.TempDir())
	dialMachine(t, h, p.Instance, Machine{ID: "maq-tele-0003", Name: "Telemóvel", Kind: KindMobile}, false)
	l := h.trackFiles(p, id, EngineClaude, false)
	l.record(filepath.Join(rootA, "a.txt"), "created", "agent", "PC-A", true, time.Time{})
	l.record(filepath.Join(rootB, "b.txt"), "created", "agent", "pc-b", true, time.Time{})
	l.record(filepath.Join(rootB, "sem.txt"), "created", "agent", "", true, time.Time{})

	read := func(path, host string) (fileView, error) {
		return viewFile(t, h, p.Instance, id, conversationFile{Path: path, Machine: "compilot", Host: host}, 0)
	}
	if v, err := read(filepath.Join(rootA, "a.txt"), "PC-A"); err != nil || string(v.Data) != "da A" || v.From != "A" {
		t.Errorf("ficheiro da A: %+v, %v", v, err)
	}
	if v, err := read(filepath.Join(rootB, "b.txt"), "pc-b"); err != nil || string(v.Data) != "da B" || v.From != "B" {
		t.Errorf("ficheiro da B: %+v, %v", v, err)
	}
	// Sem nome na rede e sem máquina na conversa, não se adivinha.
	if _, err := read(filepath.Join(rootB, "sem.txt"), ""); err == nil || !strings.Contains(err.Error(), "não sei em que máquina") {
		t.Errorf("sem máquina: %v", err)
	}
	if err := h.cfg.Store.SetSessionMachine(id, "maq-bbbb-0002"); err != nil {
		t.Fatal(err)
	}
	if v, err := read(filepath.Join(rootB, "sem.txt"), ""); err != nil || string(v.Data) != "da conversa" || v.From != "B" {
		t.Errorf("máquina da conversa: %+v, %v", v, err)
	}
}

// Pela ligação, como a app faz: o pedido existe e o hub anuncia-o.
func TestFileViewRPC(t *testing.T) {
	h, p, id, root := machineFixture(t)
	path := filepath.Join(root, "a.txt")
	os.WriteFile(path, []byte("pela ligação"), 0600)
	fileDesk(t, h, p.Instance, Machine{ID: "maq-als-0001", Name: "ALS", Host: "PC", Share: ShareRead}, root)
	l := h.trackFiles(p, id, EngineClaude, false)
	l.record(path, "created", "agent", "PC", true, time.Time{})
	old := filepath.Join(root, "antigo.txt")
	os.WriteFile(old, []byte("de antes das máquinas"), 0600)
	l.record(old, "created", "agent", "", true, time.Time{})
	app := dialMachine(t, h, p.Instance, Machine{ID: "maq-tele-0003", Name: "Telemóvel", Kind: KindMobile}, false)

	var inf Info
	if err := call(t, app.lc, "hub.info", nil, &inf, nil); err != nil || !strings.Contains(strings.Join(inf.Features, " "), "files.read") {
		t.Fatalf("hub.info: %v, %v", inf.Features, err)
	}
	var v fileView
	req := map[string]any{"session": id, "path": path, "machine": "compilot", "host": "PC"}
	if err := call(t, app.lc, "session.file", req, &v, nil); err != nil || string(v.Data) != "pela ligação" || v.From != "ALS" {
		t.Fatalf("session.file: %+v, %v", v, err)
	}
	// Uma conversa anterior às máquinas, com o telemóvel ligado: o ficheiro
	// está no único computador da instância (o telemóvel não conta).
	reqOld := map[string]any{"session": id, "path": old, "machine": "compilot", "host": ""}
	if err := call(t, app.lc, "session.file", reqOld, &v, nil); err != nil || string(v.Data) != "de antes das máquinas" || v.From != "ALS" {
		t.Fatalf("ficheiro sem nome na rede: %+v, %v", v, err)
	}
	// Outra instância não chega à conversa.
	other := dialMachine(t, h, "instancia-b-0002", Machine{ID: "maq-outr-0004", Name: "Outra", Kind: KindMobile}, false)
	if err := call(t, other.lc, "session.file", req, &v, nil); err == nil {
		t.Error("outra instância leu o ficheiro")
	}
}
