package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"app/internal/link"
	"app/internal/secure"
	"app/internal/tools"
)

const cwInst, cwPass = "instancia-cowork-1", "senha-do-link"

// coworkRig é um hub com links de coworking em portas locais, em vez do relay.
type coworkRig struct {
	t  *testing.T
	h  *Hub
	st *Store

	mu      sync.Mutex
	doors   map[string]string // id do link -> endereço
	secrets map[string]string
}

func newCoworkRig(t *testing.T, be Backend) *coworkRig {
	t.Helper()
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &coworkRig{t: t, st: st, doors: map[string]string{}, secrets: map[string]string{}}
	r.h = r.newHub(be)
	return r
}

func (r *coworkRig) newHub(be Backend) *Hub {
	h := New(Config{PSK: testPSK, Store: r.st, Backend: be, ShareURL: "https://relay.exemplo/", ShareListen: func(ctx context.Context, id, secret string) (net.Listener, error) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		r.t.Cleanup(func() { ln.Close() })
		r.mu.Lock()
		r.doors[id] = ln.Addr().String()
		r.secrets[id] = secret
		r.mu.Unlock()
		return ln, nil
	}})
	return h
}

// owner liga um COMPILOT com ferramentas a sério na pasta dir.
func (r *coworkRig) owner(dir string) *link.Conn {
	r.t.Helper()
	a, b := net.Pipe()
	go r.h.ServeConn(b)
	sc, err := secure.Client(a, testPSK)
	if err != nil {
		r.t.Fatal(err)
	}
	lc := link.New(sc)
	set, err := tools.New([]string{dir}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	lc.Handle("tool.list", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		var ask ToolCall
		json.Unmarshal(data, &ask)
		s := *set
		s.Write = ask.Scope == "escrita"
		return json.Marshal(s.List())
	})
	lc.Handle("tool.invoke", func(ctx context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
		var c ToolCall
		json.Unmarshal(data, &c)
		s := *set
		s.Write = c.Scope == "escrita"
		var res ToolResult
		res.Text, res.IsError = s.Invoke(ctx, c.Name, c.Arguments)
		return json.Marshal(res)
	})
	go lc.Serve()
	r.t.Cleanup(func() { lc.Close() })
	if err := call(r.t, lc, "hub.hello", map[string]string{"instance": cwInst}, nil, nil); err != nil {
		r.t.Fatal(err)
	}
	return lc
}

func (r *coworkRig) session(lc *link.Conn) Session {
	r.t.Helper()
	var p Project
	if err := call(r.t, lc, "project.create", map[string]string{"name": "Partilhado"}, &p, nil); err != nil {
		r.t.Fatal(err)
	}
	s, err := r.st.AddSession(NewSessionID(), p.ID, "conversa")
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *coworkRig) create(lc *link.Conn, sid, level string) ShareInfo {
	r.t.Helper()
	var inf ShareInfo
	if err := call(r.t, lc, "cowork.create", map[string]string{"session": sid, "password": cwPass, "level": level, "scope": "escrita", "read_scope": "leitura"}, &inf, nil); err != nil {
		r.t.Fatal(err)
	}
	return inf
}

// dial entra por um link com a password dada, como o browser.
func (r *coworkRig) dial(inf ShareInfo, password string) (*link.Conn, error) {
	u, err := url.Parse(inf.URL)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	addr := r.doors[inf.ID]
	r.mu.Unlock()
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	sc, err := secure.Client(c, secure.DeriveShareKey(password, u.Fragment))
	if err != nil {
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	lc := link.New(sc)
	go lc.Serve()
	r.t.Cleanup(func() { lc.Close() })
	return lc, nil
}

// enter entra e começa a ver a conversa.
func (r *coworkRig) enter(inf ShareInfo, device string) (*link.Conn, *events) {
	r.t.Helper()
	g, err := r.dial(inf, cwPass)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := call(r.t, g, "guest.hello", map[string]string{"device": device}, nil, nil); err != nil {
		r.t.Fatal(err)
	}
	ev := &events{}
	go g.Call(context.Background(), "guest.watch", []byte("{}"), ev.add)
	ev.wait(r.t, `"cowork_state"`)
	return g, ev
}

func (e *events) count(substr string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, s := range e.list {
		if strings.Contains(s, substr) {
			n++
		}
	}
	return n
}

func checkGuestTypes(t *testing.T, e *events) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, line := range e.list {
		var ev struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil || strings.HasPrefix(ev.Type, "compilot_") {
			t.Errorf("evento indevido no canal do convidado: %s", line)
		}
	}
}

func TestCoworkEventTypes(t *testing.T) {
	r := newCoworkRig(t, &stepBackend{})
	own := r.owner(t.TempDir())
	s := r.session(own)
	inf := r.create(own, s.ID, ShareFull)

	// O início já saiu do buffer. A sessão e o agente chegam por retoma.
	run := newTurnRun(s.ID, cwInst, s.Project, "", "teste", true)
	run.first = 1
	run.emit([]byte(`{"type":"compilot_session"}`))
	const nested = `{"data":{"type":"compilot_agent"},"text":"compilot_agent","type":`
	run.emit([]byte(nested + `"compilot_agent"}`))
	if err := r.h.startRun(run, runningTurn{}); err != nil {
		t.Fatal(err)
	}
	_, seen := r.enter(inf, "browser")
	seen.wait(t, `"type":"hub_gap"`)
	seen.wait(t, `"type":"hub_session"`)
	seen.wait(t, nested+`"hub_agent"}`)
	run.emit([]byte(`{"type":"compilot_inject","prompt":"compilot_inject"}`))
	seen.wait(t, `"type":"hub_inject","prompt":"compilot_inject"`)
	r.h.endRun(run, []byte(`{}`), nil)
	seen.wait(t, `"cowork_end"`)
	checkGuestTypes(t, seen)

	// O dono retoma os mesmos eventos depois de os convidados os lerem.
	var owner events
	if err := call(t, own, "chat.attach", AttachRequest{Session: s.ID, Turn: run.id}, nil, owner.add); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"type":"compilot_gap"`, `"type":"compilot_session"`, nested + `"compilot_agent"}`, `"type":"compilot_inject"`} {
		if !owner.has(want) {
			t.Errorf("faltou %s no canal do dono: %v", want, owner.list)
		}
	}
}

func TestCoworkSharedTurns(t *testing.T) {
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	r := newCoworkRig(t, be)
	own := r.owner(t.TempDir())
	s := r.session(own)
	inf := r.create(own, s.ID, ShareFull)
	if !strings.HasPrefix(inf.URL, "https://relay.exemplo/#") || !inf.Online || inf.Project != s.Project {
		t.Fatalf("link = %+v", inf)
	}

	phone, seen := r.enter(inf, "iPhone")
	seen.wait(t, `"online":true`)
	tablet, seen2 := r.enter(inf, "iPad")

	// Um pedido do COMPILOT aparece nos dois convidados e o COMPILOT não é expulso.
	mine := newTexts()
	res := make(chan error, 1)
	var out TurnResult
	go func() {
		res <- call(t, own, "chat.send", ChatRequest{Project: s.Project, Session: s.ID, Prompt: "do dono", Detach: true}, &out, mine.see)
	}()
	be.step <- "um"
	for _, e := range []*events{seen, seen2} {
		e.wait(t, `"prompt":"do dono"`)
		e.wait(t, `"text":"um"`)
	}
	be.step <- "dois"
	mine.waitFor(t, "um dois")

	// Um convidado que perdeu a ligação retoma no evento em que ficou.
	_, _, turn, _ := mine.snapshot()
	tablet.Close()
	back, err := r.dial(inf, cwPass)
	if err != nil {
		t.Fatal(err)
	}
	call(t, back, "guest.hello", nil, nil, nil)
	var again events
	go back.Call(context.Background(), "guest.watch", []byte(`{"turn":"`+turn+`","from":2}`), again.add)
	again.wait(t, `"text":"dois"`)
	if again.has(`"text":"um"`) || again.has("cowork_history") || again.has(`"prompt":"do dono"`) {
		t.Fatalf("a retoma repetiu o que já tinha: %v", again.list)
	}

	close(be.step)
	if err := <-res; err != nil || out.Text != "feito: do dono" {
		t.Fatalf("o COMPILOT devia ter o resultado: %+v %v", out, err)
	}
	seen.wait(t, `"cowork_end"`)
	again.wait(t, `"feito: do dono"`)

	// Um pedido do telemóvel corre, aparece no COMPILOT e no outro convidado.
	be.step = make(chan string)
	if err := call(t, phone, "guest.send", map[string]string{"prompt": "do telemóvel"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var ss []Session
	call(t, own, "session.list", map[string]string{"project": s.Project}, &ss, nil)
	if len(ss) != 1 || ss[0].Running == nil || ss[0].Running.By != "iPhone" || !ss[0].Running.Write {
		t.Fatalf("session.list durante o pedido do telemóvel = %+v", ss)
	}
	var list coworkList
	call(t, own, "cowork.list", nil, &list, nil)
	if len(list.Shares) != 1 || list.Shares[0].Turn != ss[0].Running.Turn || len(list.Shares[0].Guests) == 0 {
		t.Fatalf("cowork.list = %+v", list)
	}
	att := newTexts()
	done := make(chan AttachResult, 1)
	go func() {
		var a AttachResult
		call(t, own, "chat.attach", AttachRequest{Session: s.ID, Turn: ss[0].Running.Turn, Scope: "escrita"}, &a, att.see)
		done <- a
	}()
	be.step <- "três"
	att.waitFor(t, "três")
	// Quem fez o pedido, o COMPILOT e os dois convidados: ninguém tirou o lugar a outro.
	run := r.h.runOf(s.ID, cwInst, false)
	run.mu.Lock()
	n := len(run.subs)
	run.mu.Unlock()
	if n != 4 {
		t.Fatalf("a acompanhar o pedido: %d, deviam ser 4", n)
	}
	seen.wait(t, `"text":"três"`)
	again.wait(t, `"by":"iPhone"`)
	// A conversa está ocupada: um segundo pedido é recusado.
	if err := call(t, phone, "guest.send", map[string]string{"prompt": "outro"}, nil, nil); err == nil {
		t.Fatal("um segundo pedido ao mesmo tempo devia ser recusado")
	}
	close(be.step)
	if a := <-done; a.State != "done" || !strings.Contains(string(a.Result), "feito: do telemóvel") {
		t.Fatalf("chat.attach = %+v", a)
	}
	seen.wait(t, "feito: do telemóvel")

	// Parar a partir do telemóvel.
	be.step = make(chan string)
	if err := call(t, phone, "guest.send", map[string]string{"prompt": "para parar"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := call(t, phone, "guest.cancel", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, "turno cancelado")
}

func TestCoworkLimits(t *testing.T) {
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	r := newCoworkRig(t, be)
	own := r.owner(t.TempDir())
	s := r.session(own)

	for _, bad := range []map[string]string{
		{"session": s.ID, "password": "curta", "level": ShareFull},
		{"session": s.ID, "password": cwPass, "level": "admin"},
		{"session": "nao-existe", "password": cwPass, "level": ShareFull},
	} {
		if err := call(t, own, "cowork.create", bad, nil, nil); err == nil {
			t.Fatalf("devia recusar %v", bad)
		}
	}
	full, view := r.create(own, s.ID, ShareFull), r.create(own, s.ID, ShareView)
	other := dialHub(t, r.h, "outra-instancia-1")
	if err := call(t, other, "cowork.create", map[string]string{"session": s.ID, "password": cwPass, "level": ShareFull}, nil, nil); err == nil {
		t.Fatal("outra instância não pode partilhar esta conversa")
	}
	var list coworkList
	call(t, other, "cowork.list", nil, &list, nil)
	if len(list.Shares) != 0 {
		t.Fatalf("outra instância não devia ver os links: %+v", list)
	}

	// Um convidado não chega a nada fora da conversa, nem antes de se apresentar.
	g, err := r.dial(full, cwPass)
	if err != nil {
		t.Fatal(err)
	}
	if err := call(t, g, "guest.watch", nil, nil, nil); err == nil {
		t.Fatal("guest.watch antes de guest.hello devia falhar")
	}
	for _, m := range []string{"project.list", "session.list", "chat.send", "hub.info", "cowork.list", "tool.invoke"} {
		if err := call(t, g, m, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "método desconhecido") {
			t.Fatalf("%s a um convidado = %v", m, err)
		}
	}
	if err := call(t, g, "guest.file", map[string]any{"op": "run_command", "args": map[string]string{"command": "whoami"}}, nil, nil); err == nil {
		t.Fatal("guest.file não devia correr comandos")
	}

	// Só ver: lê, mas não pede, não para, não mexe em ficheiros.
	v, seen := r.enter(view, "PC")
	seen.wait(t, `"cowork_history"`)
	for m, args := range map[string]any{
		"guest.send": map[string]string{"prompt": "x"}, "guest.inject": map[string]string{"prompt": "x"}, "guest.cancel": nil,
		"guest.file": map[string]any{"op": "list", "args": map[string]string{}},
	} {
		if err := call(t, v, m, args, nil, nil); err == nil || !strings.Contains(err.Error(), "só deixa ver") {
			t.Fatalf("%s num link de ver = %v", m, err)
		}
	}

	// COMPILOT fechado: o convidado sabe e não pode pedir nada. Volta com cowork.attach.
	ph, ps := r.enter(full, "iPhone")
	own.Close()
	ps.wait(t, `"online":false`)
	if err := call(t, ph, "guest.send", map[string]string{"prompt": "x"}, nil, nil); err == nil || !strings.Contains(err.Error(), "desligada") {
		t.Fatalf("sem a máquina do dono = %v", err)
	}
	own2 := r.owner(t.TempDir())
	if err := call(t, ph, "guest.send", map[string]string{"prompt": "x"}, nil, nil); err == nil {
		t.Fatal("ligar o COMPILOT não chega: tem de dar as ferramentas ao link")
	}
	if err := call(t, other, "cowork.attach", map[string]string{"id": full.ID}, nil, nil); err == nil {
		t.Fatal("outra instância não pode dar ferramentas ao link")
	}
	if err := call(t, own2, "cowork.attach", map[string]string{"id": full.ID, "scope": "escrita"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := call(t, ph, "guest.send", map[string]string{"prompt": "agora sim"}, nil, nil); err != nil {
		t.Fatal(err)
	}

	// Revogar corta quem está ligado e fecha a porta; o outro link continua.
	if err := call(t, other, "cowork.revoke", map[string]string{"id": full.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := call(t, ph, "guest.hello", nil, nil, nil); err != nil {
		t.Fatalf("outra instância revogou o link: %v", err)
	}
	if err := call(t, own2, "cowork.revoke", map[string]string{"id": full.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitDown(t, ph)
	if _, err := r.dial(full, cwPass); err == nil {
		t.Fatal("um link revogado não devia abrir")
	}
	if err := call(t, v, "guest.hello", nil, nil, nil); err != nil {
		t.Fatalf("o outro link caiu: %v", err)
	}
	close(be.step)
	seen.wait(t, "feito: agora sim")
}

func TestCoworkWrongPassword(t *testing.T) {
	old := shareLock
	defer func() { shareLock = old }()
	shareLock = 1500 * time.Millisecond
	r := newCoworkRig(t, &fakeBackend{})
	own := r.owner(t.TempDir())
	s := r.session(own)
	a, b := r.create(own, s.ID, ShareFull), r.create(own, s.ID, ShareFull)
	for i := 0; i < maxShareFails; i++ {
		if _, err := r.dial(a, "senha-errada"); err == nil {
			t.Fatal("a password errada entrou")
		}
	}
	if _, err := r.dial(a, cwPass); err == nil {
		t.Fatal("depois de várias erradas o link devia obrigar a esperar")
	}
	// O outro link e o COMPILOT não são afetados.
	if _, err := r.dial(b, cwPass); err != nil {
		t.Fatalf("o outro link ficou bloqueado: %v", err)
	}
	dialHub(t, r.h, cwInst)
	time.Sleep(shareLock)
	if _, err := r.dial(a, cwPass); err != nil {
		t.Fatalf("passada a espera devia entrar: %v", err)
	}
	// A password certa com o segredo de outro link não serve.
	mixed := a
	mixed.URL = strings.SplitN(a.URL, "#", 2)[0] + "#" + strings.SplitN(b.URL, "#", 2)[1]
	if _, err := r.dial(mixed, cwPass); err == nil {
		t.Fatal("o segredo do link devia contar para a chave")
	}
}

func TestCoworkSurvivesRestart(t *testing.T) {
	r := newCoworkRig(t, &fakeBackend{})
	own := r.owner(t.TempDir())
	s := r.session(own)
	inf := r.create(own, s.ID, ShareFull)
	raw, err := os.ReadFile(r.h.sharesPath())
	if err != nil || bytes.Contains(raw, []byte(cwPass)) {
		t.Fatalf("a password não pode ficar guardada (%v)", err)
	}

	var saved []Share
	if err := json.Unmarshal(raw, &saved); err != nil || len(saved) != 1 || len(saved[0].Secret) != 43 {
		t.Fatalf("link guardado: %v", err)
	}
	want := "https://relay.exemplo/#" + saved[0].Secret
	if inf.URL != want || r.secrets[inf.ID] != saved[0].Secret {
		t.Fatal("o URL ou a escuta não usa o segredo guardado")
	}
	clear(r.secrets)
	r.h = r.newHub(&fakeBackend{})
	listen := r.h.cfg.ShareListen
	r.h.cfg.ShareListen = func(ctx context.Context, id, secret string) (net.Listener, error) {
		if list := r.h.coworkListing(cwInst).Shares; len(list) != 1 || !list[0].Pending || list[0].URL != "" {
			t.Error("link publicado antes da confirmação")
		}
		return listen(ctx, id, secret)
	}
	changed := r.h.cowork.wait()
	r.h.LoadCowork()()
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("faltou avisar do registo")
	}
	_, seen := r.enter(inf, "iPhone")
	seen.wait(t, `"online":false`)
	own2 := r.owner(t.TempDir())
	var list coworkList
	if err := call(t, own2, "cowork.list", nil, &list, nil); err != nil || len(list.Shares) != 1 || list.Shares[0].URL != want || r.secrets[inf.ID] != saved[0].Secret {
		t.Fatalf("URL ou segredo da escuta depois de reabrir o link: %v", err)
	}
	if err := call(t, own2, "cowork.attach", map[string]string{"id": inf.ID, "scope": "escrita"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, `"online":true`)

	// Apagar a conversa acaba com o link, também no disco.
	if err := call(t, own2, "session.delete", map[string]string{"session": s.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.dial(inf, cwPass); err == nil {
		t.Fatal("o link de uma conversa apagada não devia abrir")
	}
	if raw, _ := os.ReadFile(r.h.sharesPath()); bytes.Contains(raw, []byte(inf.ID)) {
		t.Fatal("o link ficou guardado")
	}
}

func TestCoworkFiles(t *testing.T) {
	r := newCoworkRig(t, &fakeBackend{})
	dir := t.TempDir()
	own := r.owner(dir)
	s := r.session(own)
	g, _ := r.enter(r.create(own, s.ID, ShareFull), "iPhone")
	file := func(op string, args tools.TransferArgs) (tools.TransferResult, error) {
		var res tools.TransferResult
		err := call(t, g, "guest.file", map[string]any{"op": op, "args": args}, &res, nil)
		return res, err
	}
	data := noise(600 << 10)
	sum := sha256.Sum256(data)
	dst := filepath.Join(dir, "fotos", "foto.jpg")
	a := tools.TransferArgs{Path: dst, ID: strings.Repeat("ab", 16), Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	if _, err := file("begin", a); err != nil {
		t.Fatal(err)
	}
	for off := 0; off < len(data); off += tools.TransferBlock {
		b := a
		b.Offset, b.Data = int64(off), data[off:min(off+tools.TransferBlock, len(data))]
		if _, err := file("write", b); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := file("commit", a); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, data) {
		t.Fatal("o ficheiro enviado não é igual")
	}
	st, err := file("stat", tools.TransferArgs{Path: dst})
	if err != nil || st.Size != int64(len(data)) || st.SHA256 != a.SHA256 {
		t.Fatalf("stat = %+v %v", st, err)
	}
	var back []byte
	for int64(len(back)) < st.Size {
		b, err := file("read", tools.TransferArgs{Path: dst, Offset: int64(len(back))})
		if err != nil || len(b.Data) == 0 {
			t.Fatalf("read: %v", err)
		}
		back = append(back, b.Data...)
	}
	if !bytes.Equal(back, data) {
		t.Fatal("o ficheiro descarregado não é igual")
	}
	if _, err := file("begin", a); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("não devia substituir sem o pedir: %v", err)
	}
	var ls map[string]string
	if err := call(t, g, "guest.file", map[string]any{"op": "list", "args": map[string]string{"path": filepath.Dir(dst)}}, &ls, nil); err != nil || !strings.Contains(ls["text"], "foto.jpg") {
		t.Fatalf("list = %v %v", ls, err)
	}
}

// Um convidado que deixa de ler não pode atrasar o pedido nem os outros.
func TestCoworkSlowGuest(t *testing.T) {
	old := maxGuestQueue
	defer func() { maxGuestQueue = old }()
	maxGuestQueue = 64 << 10
	out := newOutbox()
	big := make([]byte, 40<<10)
	if err := out.push(big); err != nil {
		t.Fatal(err)
	}
	if err := out.push(big); !errors.Is(err, errGuestSlow) {
		t.Fatalf("passado o limite devia desistir: %v", err)
	}
	if _, err := out.take(context.Background()); !errors.Is(err, errGuestSlow) {
		t.Fatalf("quem entrega devia saber: %v", err)
	}

	run := newTurnRun("s", "", "p", "", "x", true)
	go run.followAs(context.Background(), "lento", 0, out.push)
	var fast events
	go run.follow(context.Background(), 0, func(b []byte) error { fast.add(b); return nil })
	time.Sleep(50 * time.Millisecond)
	run.emit([]byte(`{"n":1}`))
	run.emit([]byte(`{"n":2}`))
	fast.wait(t, `"n":2`)
	run.mu.Lock()
	n := len(run.subs)
	run.mu.Unlock()
	if n != 1 {
		t.Fatalf("o convidado lento devia ter saído: %d a acompanhar", n)
	}
}

// Em controlo remoto os pedidos de todos vão para o mesmo processo vivo.
func TestCoworkWithRemoteControl(t *testing.T) {
	r := newCoworkRig(t, fakeCLI(t))
	t.Cleanup(func() { r.h.StopRemote() })
	own := r.owner(t.TempDir())
	s := r.session(own)
	g, seen := r.enter(r.create(own, s.ID, ShareFull), "iPhone")
	seen.wait(t, `"cowork_history"`)
	if err := call(t, own, "remote.set", RemoteRequest{Session: s.ID, Enabled: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, `"live":true`)
	seen.wait(t, `"hub_remote"`)
	var compilot events
	go own.Call(context.Background(), "remote.watch", []byte(`{"session":"`+s.ID+`"}`), compilot.add)
	compilot.wait(t, `"state":"on"`)
	compilot.wait(t, `"compilot_remote"`)

	for _, mode := range []string{"readonly", "plan"} {
		for _, method := range []string{"guest.send", "guest.inject"} {
			if err := call(t, g, method, map[string]string{"prompt": "restrito " + mode, "mode": mode}, nil, nil); err == nil || !strings.Contains(err.Error(), errLiveGuestMode.Error()) {
				t.Fatalf("%s: %v", mode, err)
			}
		}
	}
	if err := call(t, g, "guest.send", map[string]string{"prompt": "olá do link"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, "eco: olá do link")
	compilot.wait(t, "eco: olá do link")
	if compilot.has("restrito") || seen.has("restrito") {
		t.Fatal("pedido restrito executado pelo processo vivo")
	}
	compilot.wait(t, `"by":"iPhone"`)
	if seen.has(`"hub_inject"`) {
		t.Fatal("o convidado já vê a mensagem repetida pelo Claude: não devia vê-la duas vezes")
	}

	// E um do COMPILOT chega ao convidado uma só vez.
	if err := call(t, own, "chat.send", ChatRequest{Project: s.Project, Session: s.ID, Prompt: "do dono"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, "eco: do dono")
	// O resultado chega ao convidado num evento separado, depois do eco.
	deadline := time.Now().Add(5 * time.Second)
	for seen.count(`"type":"result"`) < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := seen.count(`"type":"result"`); n != 2 {
		t.Fatalf("resultados no convidado = %d, queria 2", n)
	}

	// Sem o controlo remoto, a conversa volta ao normal no mesmo link.
	if err := call(t, own, "remote.set", RemoteRequest{Session: s.ID, Enabled: false}, nil, nil); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, `"state":"off"`)
	checkGuestTypes(t, seen)
	if err := call(t, g, "guest.hello", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCoworkPendingRegistration(t *testing.T) {
	r := newCoworkRig(t, &fakeBackend{})
	own := r.owner(t.TempDir())
	s := r.session(own)
	saved := r.create(own, s.ID, ShareFull)
	r.h = r.newHub(&fakeBackend{})
	r.h.cfg.ShareListen = func(context.Context, string, string) (net.Listener, error) { return nil, net.ErrClosed }
	r.h.LoadCowork()()
	if list := r.h.coworkListing(cwInst).Shares; len(list) != 1 || !list[0].Pending || list[0].URL != "" {
		t.Fatal("link sem registo anunciado")
	}
	r.h.cowork.mu.Lock()
	err := r.h.saveShares()
	r.h.cowork.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(r.h.sharesPath())
	if err != nil || !bytes.Contains(b, []byte(saved.ID)) {
		t.Fatalf("link pendente perdido: %v", err)
	}
	own = r.owner(t.TempDir())
	if err := call(t, own, "cowork.attach", map[string]string{"id": saved.ID}, nil, nil); err == nil || !strings.Contains(err.Error(), "link desconhecido") {
		t.Fatalf("attach de link pendente: %v", err)
	}
	var out struct{ Revoked bool }
	if err := call(t, own, "cowork.revoke", map[string]string{"id": saved.ID}, &out, nil); err != nil || !out.Revoked {
		t.Fatalf("revogação durante o registo: %v", err)
	}
}

type lateShareListener struct {
	net.Listener
	closed chan struct{}
}

func (l *lateShareListener) Close() error {
	close(l.closed)
	return l.Listener.Close()
}

func TestCoworkRestoreBarrier(t *testing.T) {
	r := newCoworkRig(t, &fakeBackend{})
	own := r.owner(t.TempDir())
	s := r.session(own)
	fast := r.create(own, s.ID, ShareFull)
	slow := r.create(own, s.ID, ShareView)
	r.h = r.newHub(&fakeBackend{})
	h := r.h
	listen := h.cfg.ShareListen
	arrived := make(chan context.Context, 1)
	release := make(chan struct{})
	closed := make(chan struct{})
	h.cfg.ShareListen = func(ctx context.Context, id, secret string) (net.Listener, error) {
		ln, err := listen(ctx, id, secret)
		if id == slow.ID && err == nil {
			arrived <- ctx
			<-release // simular confirmação tardia mesmo após cancelamento
			return &lateShareListener{ln, closed}, nil
		}
		return ln, err
	}
	start := h.LoadCowork()
	list := h.coworkListing(cwInst).Shares
	if len(list) != 2 || !list[0].Pending || !list[1].Pending || list[0].URL != "" || list[1].URL != "" {
		t.Fatal("reservas em falta antes de Serve")
	}
	changed := h.cowork.wait()
	started := make(chan struct{})
	go func() { start(); close(started) }()
	var ctx context.Context
	select {
	case ctx = <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("não iniciou a escuta")
	}
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("a escuta lenta bloqueou a outra")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("o arranque esperou pela rede")
	}
	list = h.coworkListing(cwInst).Shares
	if len(list) != 2 || list[0].URL != fast.URL || list[0].Pending || !list[1].Pending || list[1].URL != "" {
		t.Fatal("estado dos registos")
	}
	own = r.owner(t.TempDir())
	if err := call(t, own, "cowork.revoke", map[string]string{"id": slow.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("não cancelou a espera")
	}
	close(release)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("escuta tardia ficou aberta")
	}
	if len(h.coworkListing(cwInst).Shares) != 1 {
		t.Fatal("link revogado voltou")
	}
}

func TestCoworkCreateReservation(t *testing.T) {
	r := newCoworkRig(t, &fakeBackend{})
	own := r.owner(t.TempDir())
	s := r.session(own)
	h := r.h
	for i := range maxShares - 1 {
		id := string(rune('a' + i))
		h.cowork.shares[id] = &share{Share: Share{ID: id}, creating: true}
	}
	arrived, release := make(chan struct{}, 2), make(chan struct{})
	listen := h.cfg.ShareListen
	h.cfg.ShareListen = func(ctx context.Context, id, secret string) (net.Listener, error) {
		arrived <- struct{}{}
		<-release
		return listen(ctx, id, secret)
	}
	data, _ := json.Marshal(map[string]string{"session": s.ID, "level": ShareFull, "password": cwPass})
	create := func() <-chan error {
		done := make(chan error, 1)
		go func() { _, err := h.coworkCreate(own, cwInst, data); done <- err }()
		return done
	}
	first := create()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("não tentou o registo")
	}
	select {
	case err := <-create():
		if err == nil || !strings.Contains(err.Error(), "32") {
			t.Fatal("não respeitou o limite", err)
		}
	case <-arrived:
		t.Fatal("deixou abrir o 33.º link")
	case <-time.After(5 * time.Second):
		t.Fatal("a vaga não foi reservada")
	}
	if len(h.coworkListing(cwInst).Shares) != 0 {
		close(release)
		t.Fatal("reserva provisória visível")
	}
	if err := call(t, own, "session.delete", map[string]string{"session": s.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-first; err == nil {
		t.Fatal("instalou um link para conversa apagada")
	}
	b, err := os.ReadFile(h.sharesPath())
	if err != nil || string(b) != "[]" {
		t.Fatal("gravou uma reserva provisória", err)
	}
	h.cowork.mu.Lock()
	defer h.cowork.mu.Unlock()
	if len(h.cowork.shares) != maxShares-1 {
		t.Fatal("não libertou a vaga")
	}
}

func TestCoworkRestoreRetry(t *testing.T) {
	r := newCoworkRig(t, &fakeBackend{})
	own := r.owner(t.TempDir())
	saved := r.create(own, r.session(own).ID, ShareFull)
	h := r.newHub(&fakeBackend{})
	listen := h.cfg.ShareListen
	first := true
	h.cfg.ShareListen = func(ctx context.Context, id, secret string) (net.Listener, error) {
		if first {
			first = false
			return nil, net.ErrClosed
		}
		return listen(ctx, id, secret)
	}
	start := h.LoadCowork()
	changed := h.cowork.wait()
	old := shareRetry
	if old != 30*time.Second {
		t.Fatalf("intervalo de repetição: %v", old)
	}
	defer func() { shareRetry = old }()
	shareRetry = time.Millisecond
	start()
	select {
	case <-changed:
	case <-time.After(3 * time.Second):
		t.Fatal("não voltou a tentar o registo")
	}
	if list := h.coworkListing(cwInst).Shares; len(list) != 1 || list[0].Pending || list[0].URL != saved.URL {
		t.Fatal("link sem confirmação após repetir")
	}
}

func TestCoworkCreateListenerFailure(t *testing.T) {
	r := newCoworkRig(t, &fakeBackend{})
	own := r.owner(t.TempDir())
	s := r.session(own)
	r.h.cfg.ShareListen = func(context.Context, string, string) (net.Listener, error) { return nil, net.ErrClosed }
	req := map[string]string{"session": s.ID, "level": ShareFull, "password": cwPass}
	if err := call(t, own, "cowork.create", req, nil, nil); err == nil {
		t.Fatal("criou o link sem escuta")
	}
	r.h.cowork.mu.Lock()
	defer r.h.cowork.mu.Unlock()
	if len(r.h.cowork.shares) != 0 {
		t.Fatal("reserva mantida após falha do registo")
	}
}

// Quem entra por um link vê as imagens que o modelo mostrou nessa conversa, e
// só essas: as de outra conversa do dono não lhe são dadas.
func TestCoworkImages(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	be := &stepBackend{step: make(chan string), dead: make(chan struct{})}
	r := newCoworkRig(t, be)
	own := r.owner(t.TempDir())
	s := r.session(own)
	p, _ := r.st.Project(s.Project, cwInst)
	elsewhere, err := r.st.AddSession(NewSessionID(), p.ID, "outra conversa")
	if err != nil {
		t.Fatal(err)
	}
	png := testPNG(t, 40, 30)
	ref, ok := r.h.trackFiles(p, s.ID, EngineClaude, false).shown(ToolImage{Name: "print.png", Data: png}, "PC", "")
	if !ok {
		t.Fatal("shown")
	}
	private, ok := r.h.trackFiles(p, elsewhere.ID, EngineClaude, false).shown(ToolImage{Name: "privada.png", Data: testPNG(t, 8, 8)}, "PC", "")
	if !ok {
		t.Fatal("shown")
	}
	dir := filepath.Join(home, ".claude", "projects", encodeDir(p.Dir))
	os.MkdirAll(dir, 0700)
	os.WriteFile(filepath.Join(dir, s.ID+".jsonl"), []byte(strings.Join([]string{
		`{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"tira um print"}}`,
		`{"type":"assistant","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"aqui está"}]}}`,
	}, "\n")), 0600)

	// Um link só de ver chega: as imagens fazem parte da conversa. Com ela
	// parada, a imagem sem resposta a seguir fica na última resposta.
	view := r.create(own, s.ID, ShareView)
	g, seen := r.enter(view, "tablet")
	seen.wait(t, `"cowork_history"`)
	if !seen.has(`"id":"`+ref.ID+`"`) || !seen.has(`"name":"print.png"`) || seen.has(private.ID) {
		t.Fatalf("histórico do convidado: %v", seen.list)
	}
	var block struct {
		Offset int64  `json:"offset"`
		Size   int64  `json:"size"`
		Data   []byte `json:"data"`
		EOF    bool   `json:"eof"`
	}
	if err := call(t, g, "guest.image", map[string]any{"id": ref.ID, "offset": 0}, &block, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(block.Data, png) || block.Size != int64(len(png)) || !block.EOF {
		t.Errorf("bloco: %d de %d bytes, eof=%v", len(block.Data), block.Size, block.EOF)
	}
	if err := call(t, g, "guest.image", map[string]any{"id": ref.ID, "offset": 10}, &block, nil); err != nil || block.Offset != 10 || !bytes.Equal(block.Data, png[10:]) {
		t.Errorf("a meio: %v, offset %d, %d bytes", err, block.Offset, len(block.Data))
	}
	for _, id := range []string{private.ID, "", "../" + ref.ID, strings.Repeat("0", len(ref.ID))} {
		if err := call(t, g, "guest.image", map[string]any{"id": id, "offset": 0}, nil, nil); err == nil || err.Error() != "imagem desconhecida" {
			t.Errorf("imagem %q a um convidado = %v", id, err)
		}
	}
	// Quem entra com um pedido a correr: a imagem sem resposta a seguir é desse
	// pedido e chega com os eventos dele, não no histórico (senão via-se duas vezes).
	res := make(chan error, 1)
	go func() {
		res <- call(t, own, "chat.send", ChatRequest{Project: s.Project, Session: s.ID, Prompt: "outro", Detach: true}, nil, nil)
	}()
	be.step <- "um"
	_, late := r.enter(view, "telemóvel")
	late.wait(t, `"cowork_history"`)
	late.wait(t, `"text":"um"`)
	if late.has(ref.ID) {
		t.Errorf("com um pedido a correr, a imagem veio no histórico: %v", late.list)
	}
	close(be.step)
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	seen.wait(t, `"cowork_end"`)
	// Acabado o pedido, a conversa está parada outra vez: a imagem volta ao histórico.
	_, after := r.enter(view, "portátil")
	after.wait(t, `"cowork_history"`)
	if !after.has(`"id":"` + ref.ID + `"`) {
		t.Errorf("depois de o pedido acabar, a imagem não veio no histórico: %v", after.list)
	}

	// A conversa apagada leva as imagens: o link deixa de as dar.
	if err := call(t, own, "session.delete", map[string]string{"session": s.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := call(t, g, "guest.image", map[string]any{"id": ref.ID, "offset": 0}, nil, nil); err == nil {
		t.Error("a imagem de uma conversa apagada ainda é dada")
	}
}
