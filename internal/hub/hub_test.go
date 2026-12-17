package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/link"
	"github.com/rafaellucena31/controller/internal/secure"
)

var testPSK = secure.DeriveKey("password-de-teste-do-hub-123")

// fakeBackend responde sem lançar o Claude.
type fakeBackend struct {
	block bool // espera pelo cancelamento
	turns []Turn
}

func (f *fakeBackend) Run(ctx context.Context, t Turn, emit func([]byte)) (TurnResult, error) {
	f.turns = append(f.turns, t)
	if f.block {
		<-ctx.Done()
		return TurnResult{}, errors.New("turno cancelado")
	}
	for _, w := range strings.Fields(t.Prompt) {
		b, _ := json.Marshal(map[string]string{"type": "delta", "text": w})
		emit(b)
	}
	return TurnResult{SessionID: t.SessionID, Text: "eco: " + t.Prompt}, nil
}

func startHub(t *testing.T, be Backend) (*link.Conn, *Store) {
	t.Helper()
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := New(Config{PSK: testPSK, Store: st, Backend: be, MaxFails: 2})
	a, b := net.Pipe()
	go h.ServeConn(b)
	sc, err := secure.Client(a, testPSK)
	if err != nil {
		t.Fatal(err)
	}
	lc := link.New(sc)
	go lc.Serve()
	t.Cleanup(func() { lc.Close() })
	return lc, st
}

func call(t *testing.T, lc *link.Conn, method string, req, resp any, onChunk func([]byte)) error {
	t.Helper()
	var data []byte
	if req != nil {
		data, _ = json.Marshal(req)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := lc.Call(ctx, method, data, onChunk)
	if err != nil {
		return err
	}
	if resp != nil {
		if err := json.Unmarshal(out, resp); err != nil {
			t.Fatalf("%s: resposta ilegível: %v", method, err)
		}
	}
	return nil
}

func TestProjectsSessionsAndChat(t *testing.T) {
	be := &fakeBackend{}
	lc, _ := startHub(t, be)

	var p Project
	if err := call(t, lc, "project.create", map[string]string{"name": "Reporting"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(p.Dir); err != nil || !st.IsDir() {
		t.Fatalf("pasta do projeto não foi criada: %v", err)
	}
	if err := call(t, lc, "project.create", map[string]string{"name": "reporting"}, nil, nil); err == nil {
		t.Fatal("nome repetido devia falhar")
	}
	var ps []Project
	if err := call(t, lc, "project.list", nil, &ps, nil); err != nil || len(ps) != 1 {
		t.Fatalf("project.list: %v %v", ps, err)
	}

	// Conversa nova: o hub gera o id e avisa-o logo no primeiro evento.
	var events []string
	var r1 TurnResult
	err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "ola mundo"}, &r1, func(c []byte) { events = append(events, string(c)) })
	if err != nil {
		t.Fatal(err)
	}
	if r1.Text != "eco: ola mundo" || r1.SessionID == "" {
		t.Fatalf("resultado %+v", r1)
	}
	if len(events) != 3 || !strings.Contains(events[0], "compilot_session") || !strings.Contains(events[0], r1.SessionID) {
		t.Fatalf("eventos %v", events)
	}
	if be.turns[0].Resume || be.turns[0].Dir != p.Dir {
		t.Fatalf("primeiro turno %+v", be.turns[0])
	}

	// Continuação: mesma sessão, com --resume.
	var r2 TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Session: r1.SessionID, Prompt: "e agora"}, &r2, nil); err != nil {
		t.Fatal(err)
	}
	if r2.SessionID != r1.SessionID || !be.turns[1].Resume {
		t.Fatalf("segundo turno %+v / %+v", r2, be.turns[1])
	}

	var ss []Session
	if err := call(t, lc, "session.list", map[string]string{"project": p.ID}, &ss, nil); err != nil {
		t.Fatal(err)
	}
	if len(ss) != 1 || ss[0].Title != "ola mundo" {
		t.Fatalf("sessões %+v", ss)
	}

	// Erros de validação.
	if err := call(t, lc, "chat.send", ChatRequest{Project: "nao-existe", Prompt: "x"}, nil, nil); err == nil {
		t.Fatal("projeto desconhecido devia falhar")
	}
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Session: "outra", Prompt: "x"}, nil, nil); err == nil {
		t.Fatal("sessão desconhecida devia falhar")
	}
	if err := call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "  "}, nil, nil); err == nil {
		t.Fatal("pedido vazio devia falhar")
	}
}

// dialHub abre mais uma ligação ao mesmo hub, apresentando-se com instance
// (vazio = não se apresenta, como um agent antigo).
func dialHub(t *testing.T, h *Hub, instance string) *link.Conn {
	t.Helper()
	a, b := net.Pipe()
	go h.ServeConn(b)
	sc, err := secure.Client(a, testPSK)
	if err != nil {
		t.Fatal(err)
	}
	lc := link.New(sc)
	go lc.Serve()
	t.Cleanup(func() { lc.Close() })
	if instance != "" {
		if err := call(t, lc, "hub.hello", map[string]string{"instance": instance}, nil, nil); err != nil {
			t.Fatalf("hub.hello: %v", err)
		}
	}
	return lc
}

func TestInstancesAreSeparate(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	const idA, idB = "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002"
	a, a2, b, old := dialHub(t, h, idA), dialHub(t, h, idA), dialHub(t, h, idB), dialHub(t, h, "")

	var pa Project
	if err := call(t, a, "project.create", map[string]string{"name": "Reporting"}, &pa, nil); err != nil {
		t.Fatal(err)
	}
	var ra TurnResult
	if err := call(t, a, "chat.send", ChatRequest{Project: pa.ID, Prompt: "ola"}, &ra, nil); err != nil {
		t.Fatal(err)
	}

	// A mesma instância noutra ligação vê tudo.
	var ps []Project
	if err := call(t, a2, "project.list", nil, &ps, nil); err != nil || len(ps) != 1 || ps[0].ID != pa.ID {
		t.Fatalf("mesma instância: %v %v", ps, err)
	}
	var ss []Session
	if err := call(t, a2, "session.list", map[string]string{"project": pa.ID}, &ss, nil); err != nil || len(ss) != 1 {
		t.Fatalf("mesma instância, sessões: %v %v", ss, err)
	}

	// Outra instância, e um agent sem instância, não veem nem alcançam nada.
	for name, lc := range map[string]*link.Conn{"outra instância": b, "sem instância": old} {
		ps = nil
		if err := call(t, lc, "project.list", nil, &ps, nil); err != nil || len(ps) != 0 {
			t.Fatalf("%s: project.list devia vir vazio: %v %v", name, ps, err)
		}
		if err := call(t, lc, "session.list", map[string]string{"project": pa.ID}, nil, nil); err == nil {
			t.Fatalf("%s: session.list de projeto alheio devia falhar", name)
		}
		if err := call(t, lc, "session.history", map[string]string{"session": ra.SessionID}, nil, nil); err == nil {
			t.Fatalf("%s: session.history alheia devia falhar", name)
		}
		if err := call(t, lc, "chat.send", ChatRequest{Project: pa.ID, Prompt: "x"}, nil, nil); err == nil {
			t.Fatalf("%s: chat.send em projeto alheio devia falhar", name)
		}
		if err := call(t, lc, "chat.send", ChatRequest{Project: pa.ID, Session: ra.SessionID, Prompt: "x"}, nil, nil); err == nil {
			t.Fatalf("%s: continuar conversa alheia devia falhar", name)
		}
	}

	// O mesmo nome pode existir em instâncias diferentes, mas não duas vezes na mesma.
	var pb Project
	if err := call(t, b, "project.create", map[string]string{"name": "Reporting"}, &pb, nil); err != nil || pb.ID == pa.ID {
		t.Fatalf("mesmo nome noutra instância: %+v %v", pb, err)
	}
	if err := call(t, a2, "project.create", map[string]string{"name": "reporting"}, nil, nil); err == nil {
		t.Fatal("nome repetido na mesma instância devia falhar")
	}

	// Uma ligação não muda de instância, nem aceita códigos inválidos.
	if err := call(t, a, "hub.hello", map[string]string{"instance": idB}, nil, nil); err == nil {
		t.Fatal("trocar de instância a meio devia falhar")
	}
	if err := call(t, old, "hub.hello", map[string]string{"instance": "curto"}, nil, nil); err == nil {
		t.Fatal("código inválido devia falhar")
	}
}

func TestCancelIsPerInstance(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{block: true}})
	a, b := dialHub(t, h, "instancia-a-0001"), dialHub(t, h, "instancia-b-0002")
	var p Project
	if err := call(t, a, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	sid := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "demora"}, nil, func(c []byte) {
			var ev struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(c, &ev) == nil && ev.SessionID != "" {
				sid <- ev.SessionID
			}
		})
	}()
	id := <-sid
	var res map[string]bool
	if err := call(t, b, "chat.cancel", map[string]string{"session": id}, &res, nil); err != nil || res["cancelled"] {
		t.Fatalf("outra instância não devia conseguir cancelar: %v %v", res, err)
	}
	if err := call(t, a, "chat.cancel", map[string]string{"session": id}, &res, nil); err != nil || !res["cancelled"] {
		t.Fatalf("a própria instância devia cancelar: %v %v", res, err)
	}
	<-done
}

func TestAssignLegacy(t *testing.T) {
	dir := t.TempDir()
	st, _ := OpenStore(dir)
	const als = "11111111-2222-4333-8444-555555555555"
	old1, _ := st.CreateProject("Antigo", "", "")
	st.CreateProject("Repetido", "", "")
	st.CreateProject("Repetido", "", als)
	st.CreateProject("Doutra", "", "outra-instancia-9")
	if _, _, err := st.AssignLegacy("mau"); err == nil {
		t.Fatal("código inválido devia falhar")
	}
	moved, skipped, err := st.AssignLegacy(als)
	if err != nil || moved != 1 || skipped != 1 {
		t.Fatalf("moved=%d skipped=%d err=%v", moved, skipped, err)
	}
	// Fica gravado: um hub que arranque depois vê o mesmo.
	st2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st2.Project(old1.ID, als); !ok {
		t.Fatal("o projeto antigo devia pertencer à instância")
	}
	if n := len(st2.Projects(als)); n != 2 {
		t.Fatalf("a instância devia ter 2 projetos, tem %d", n)
	}
	if n := len(st2.Projects("")); n != 1 {
		t.Fatalf("devia sobrar 1 projeto sem instância, sobram %d", n)
	}
	if n := len(st2.Projects("outra-instancia-9")); n != 1 {
		t.Fatalf("a outra instância não devia mudar, tem %d", n)
	}
}

func TestImportSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	stDir := t.TempDir()
	st, _ := OpenStore(stDir)
	const inst = "instancia-ws-0001"
	p, _ := st.CreateProject("Controller", "", inst)

	// Uma conversa local noutra pasta, com entradas de vários tipos.
	const orig = "11111111-2222-4333-8444-555555555555"
	srcDir := filepath.Join(home, ".claude", "projects", "c--git-exemplo")
	os.MkdirAll(srcDir, 0o700)
	lines := []string{
		`{"type":"queue-operation","sessionId":"` + orig + `"}`,
		`{"type":"user","cwd":"c:\\git\\exemplo","sessionId":"` + orig + `","message":{"role":"user","content":"instala o controller"}}`,
		`{"type":"assistant","cwd":"c:\\git\\exemplo","sessionId":"` + orig + `","message":{"role":"assistant","content":[{"type":"text","text":"feito, sessionId fica como texto"}]}}`,
		`linha estragada`,
	}
	src := filepath.Join(srcDir, orig+".jsonl")
	os.WriteFile(src, []byte(strings.Join(lines, "\n")+"\n"), 0o600)

	// Outro processo (o hub a correr) tem o índice aberto: tem de ver a importação.
	running, _ := OpenStore(stDir)

	s, err := ImportSession(st, orig, "controller", inst, "")
	if err != nil {
		t.Fatal(err)
	}
	if s.ID == orig || s.Project != p.ID || s.Title != "instala o controller" {
		t.Fatalf("sessão importada %+v", s)
	}
	msgs, err := History(p.Dir, s.ID)
	if err != nil || len(msgs) != 2 || msgs[1].Text != "feito, sessionId fica como texto" {
		t.Fatalf("histórico %+v %v", msgs, err)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".claude", "projects", encodeDir(p.Dir), s.ID+".jsonl"))
	if strings.Contains(string(b), orig) || strings.Count(string(b), `"sessionId":"`+s.ID+`"`) != 3 || !strings.Contains(string(b), "linha estragada") {
		t.Fatalf("cópia inesperada:\n%s", b)
	}
	if strings.Contains(string(b), `exemplo`) {
		t.Fatalf("a pasta de trabalho devia passar a ser a do projeto:\n%s", b)
	}
	if got := running.Sessions(p.ID); len(got) != 1 || got[0].ID != s.ID {
		t.Fatalf("o hub a correr devia ver a conversa importada: %+v", got)
	}
	if orig2, _ := os.ReadFile(src); !strings.Contains(string(orig2), orig) {
		t.Fatal("a conversa original não devia mudar")
	}

	// Erros: instância errada, id da nuvem, sessão que não existe.
	if _, err := ImportSession(st, orig, "Controller", "outra-instancia-2", ""); err == nil {
		t.Fatal("projeto de outra instância devia falhar")
	}
	if _, err := ImportSession(st, "session_01AbCdEf", "Controller", inst, ""); err == nil || !strings.Contains(err.Error(), "teleport") {
		t.Fatalf("id da nuvem devia explicar o teleport: %v", err)
	}
	if _, err := ImportSession(st, "99999999-2222-4333-8444-555555555555", "Controller", inst, ""); err == nil {
		t.Fatal("sessão inexistente devia falhar")
	}
}

func TestDeleteSessionAndProject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	a, b := dialHub(t, h, "instancia-a-0001"), dialHub(t, h, "instancia-b-0002")

	var p Project
	if err := call(t, a, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	var r1, r2 TurnResult
	call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "um"}, &r1, nil)
	call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "dois"}, &r2, nil)
	tdir := filepath.Join(home, ".claude", "projects", encodeDir(p.Dir))
	os.MkdirAll(tdir, 0o700)
	f1, f2 := filepath.Join(tdir, r1.SessionID+".jsonl"), filepath.Join(tdir, r2.SessionID+".jsonl")
	os.WriteFile(f1, []byte("{}\n"), 0o600)
	os.WriteFile(f2, []byte("{}\n"), 0o600)

	// Outra instância não remove nada.
	if err := call(t, b, "session.delete", map[string]string{"session": r1.SessionID}, nil, nil); err == nil {
		t.Fatal("remover conversa alheia devia falhar")
	}
	if err := call(t, b, "project.delete", map[string]string{"project": p.ID}, nil, nil); err == nil {
		t.Fatal("remover projeto alheio devia falhar")
	}

	if err := call(t, a, "session.delete", map[string]string{"session": r1.SessionID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var ss []Session
	if err := call(t, a, "session.list", map[string]string{"project": p.ID}, &ss, nil); err != nil || len(ss) != 1 || ss[0].ID != r2.SessionID {
		t.Fatalf("depois de remover uma conversa: %+v %v", ss, err)
	}
	if _, err := os.Stat(f1); err == nil {
		t.Fatal("o registo da conversa removida devia ter sido apagado")
	}
	if _, err := os.Stat(f2); err != nil {
		t.Fatal("a outra conversa não devia ser tocada")
	}

	if err := call(t, a, "project.delete", map[string]string{"project": p.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var ps []Project
	if err := call(t, a, "project.list", nil, &ps, nil); err != nil || len(ps) != 0 {
		t.Fatalf("depois de remover o projeto: %+v %v", ps, err)
	}
	for _, gone := range []string{f2, p.Dir, tdir} {
		if _, err := os.Stat(gone); err == nil {
			t.Fatalf("%s devia ter sido apagado", gone)
		}
	}
	if _, ok := st.Session(r2.SessionID); ok {
		t.Fatal("as conversas do projeto removido deviam sair do índice")
	}

	// Uma pasta registada de fora (--add-project) nunca é apagada.
	ext := t.TempDir()
	os.WriteFile(filepath.Join(ext, "codigo.txt"), []byte("x"), 0o600)
	pe, _ := st.CreateProject("Externo", ext, "instancia-a-0001")
	if err := call(t, a, "project.delete", map[string]string{"project": pe.ID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ext, "codigo.txt")); err != nil {
		t.Fatal("a pasta externa não devia ser apagada")
	}
}

func TestDeleteRefusedWhileRunning(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{block: true}})
	a := dialHub(t, h, "instancia-a-0001")
	var p Project
	call(t, a, "project.create", map[string]string{"name": "P"}, &p, nil)
	sid := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- call(t, a, "chat.send", ChatRequest{Project: p.ID, Prompt: "demora"}, nil, func(c []byte) {
			var ev struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(c, &ev) == nil && ev.SessionID != "" {
				sid <- ev.SessionID
			}
		})
	}()
	id := <-sid
	if err := call(t, a, "project.delete", map[string]string{"project": p.ID}, nil, nil); err == nil {
		t.Fatal("remover um projeto com um pedido em curso devia falhar")
	}
	call(t, a, "chat.cancel", map[string]string{"session": id}, nil, nil)
	<-done
}

func TestCancel(t *testing.T) {
	lc, _ := startHub(t, &fakeBackend{block: true})
	var p Project
	if err := call(t, lc, "project.create", map[string]string{"name": "P"}, &p, nil); err != nil {
		t.Fatal(err)
	}
	sid := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- call(t, lc, "chat.send", ChatRequest{Project: p.ID, Prompt: "demora"}, nil, func(c []byte) {
			var ev struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(c, &ev) == nil && ev.SessionID != "" {
				sid <- ev.SessionID
			}
		})
	}()
	var res map[string]bool
	if err := call(t, lc, "chat.cancel", map[string]string{"session": <-sid}, &res, nil); err != nil || !res["cancelled"] {
		t.Fatalf("cancel: %v %v", res, err)
	}
	if err := <-done; err == nil {
		t.Fatal("o turno cancelado devia devolver erro")
	}
}

func TestWrongPasswordLocks(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}, MaxFails: 2})
	bad := secure.DeriveKey("password-errada-999")
	try := func(psk []byte) error {
		a, b := net.Pipe()
		go h.ServeConn(b)
		a.SetDeadline(time.Now().Add(5 * time.Second))
		_, err := secure.Client(a, psk)
		a.Close()
		return err
	}
	for i := 0; i < 2; i++ {
		if err := try(bad); err == nil {
			t.Fatal("password errada devia falhar")
		}
	}
	if err := try(testPSK); err == nil {
		t.Fatal("depois de MaxFails o hub devia recusar até a password certa")
	}
}

func TestHistoryParsing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	proj := `C:\git\exemplo`
	if got := encodeDir(proj); got != "C--git-exemplo" {
		t.Fatalf("encodeDir=%q", got)
	}
	dir := filepath.Join(home, ".claude", "projects", encodeDir(proj))
	os.MkdirAll(dir, 0o700)
	lines := []string{
		`{"type":"summary","summary":"x"}`,
		`{"type":"user","timestamp":"2026-12-16T09:30:00Z","message":{"role":"user","content":"primeira pergunta"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"..."},{"type":"text","text":"primeira resposta"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Read"}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"..."}]}}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"interno"}}`,
		`linha estragada`,
	}
	os.WriteFile(filepath.Join(dir, "abc.jsonl"), []byte(strings.Join(lines, "\n")), 0o600)
	msgs, err := History(proj, "abc")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0] != (Message{Role: "user", Text: "primeira pergunta", Time: time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC)}) || msgs[1] != (Message{Role: "assistant", Text: "primeira resposta"}) {
		t.Fatalf("mensagens %+v", msgs)
	}
	if msgs, err := History(proj, "nao-existe"); err != nil || msgs != nil {
		t.Fatalf("sessão sem ficheiro: %v %v", msgs, err)
	}
}
