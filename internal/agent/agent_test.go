package agent

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"app/internal/hub"
	"app/internal/secure"
)

var testPSK = secure.DeriveKey("password-de-teste-do-agent-1")

type echoBackend struct{}

func (echoBackend) Run(_ context.Context, t hub.Turn, emit func([]byte)) (hub.TurnResult, error) {
	emit([]byte(`{"type":"delta","text":"a"}`))
	emit([]byte(`{"type":"delta","text":"b"}`))
	return hub.TurnResult{SessionID: t.SessionID, Text: "eco: " + t.Prompt}, nil
}

// ui é um cliente mínimo do WebSocket local, como a interface faria.
type ui struct {
	t  *testing.T
	ws *websocket.Conn
	id uint64
	// url é o endereço do WebSocket local, para abrir outra janela da interface.
	url string
}

func (u *ui) read() uiOut {
	u.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, b, err := u.ws.Read(ctx)
	if err != nil {
		u.t.Fatalf("ler do agent: %v", err)
	}
	var o uiOut
	if err := json.Unmarshal(b, &o); err != nil {
		u.t.Fatalf("mensagem ilegível: %s", b)
	}
	return o
}

// do envia um pedido e devolve os pedaços e a mensagem final, ignorando eventos.
func (u *ui) do(method string, params any) (chunks []string, final uiOut) {
	u.t.Helper()
	u.id++
	m := uiMsg{ID: u.id, Method: method}
	if params != nil {
		m.Params, _ = json.Marshal(params)
	}
	b, _ := json.Marshal(m)
	if err := u.ws.Write(context.Background(), websocket.MessageText, b); err != nil {
		u.t.Fatal(err)
	}
	for {
		o := u.read()
		if o.ID != u.id {
			continue
		}
		if o.Done {
			return chunks, o
		}
		chunks = append(chunks, string(o.Chunk))
	}
}

func TestUIFlow(t *testing.T) {
	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Config{PSK: testPSK, Store: st, Backend: echoBackend{}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go h.Serve(ln)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &Server{Target: Target{HubAddr: ln.Addr().String(), PSK: testPSK}}
	addr, token, err := s.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Sem token, ou com token errado, não entra.
	if _, _, err := websocket.Dial(ctx, "ws://"+addr+"/ui?token=errado", nil); err == nil {
		t.Fatal("token errado devia ser recusado")
	}

	ws, _, err := websocket.Dial(ctx, "ws://"+addr+"/ui?token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	u := &ui{t: t, ws: ws}

	// Ao entrar recebe o estado: desligado. Nada se liga sozinho.
	first := u.read()
	if first.Event != "link.status" || strings.Contains(string(first.Data), `"connected":true`) {
		t.Fatalf("estado inicial %+v", first)
	}
	if _, f := u.do("project.list", nil); f.Error == "" {
		t.Fatal("pedido ao hub sem ligação devia falhar")
	}

	if _, f := u.do("link.connect", nil); f.Error != "" || !strings.Contains(string(f.Result), `"connected":true`) {
		t.Fatalf("link.connect: %+v", f)
	}
	_, f := u.do("project.create", map[string]string{"name": "Teste"})
	if f.Error != "" {
		t.Fatal(f.Error)
	}
	var p hub.Project
	json.Unmarshal(f.Result, &p)

	chunks, f := u.do("chat.send", hub.ChatRequest{Project: p.ID, Prompt: "ola"})
	if f.Error != "" {
		t.Fatal(f.Error)
	}
	var res hub.TurnResult
	json.Unmarshal(f.Result, &res)
	if res.Text != "eco: ola" || len(chunks) != 3 || !strings.Contains(chunks[0], "compilot_session") {
		t.Fatalf("chat: res=%+v chunks=%v", res, chunks)
	}

	if _, f := u.do("link.disconnect", nil); !strings.Contains(string(f.Result), `"connected":false`) {
		t.Fatalf("link.disconnect: %+v", f)
	}
	if _, f := u.do("project.list", nil); f.Error == "" {
		t.Fatal("depois de desligar, os pedidos ao hub deviam falhar")
	}
}

func TestDialWrongPassword(t *testing.T) {
	st, _ := hub.OpenStore(t.TempDir())
	h := hub.New(hub.Config{PSK: testPSK, Store: st, Backend: echoBackend{}})
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go h.Serve(ln)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := Dial(ctx, Target{HubAddr: ln.Addr().String(), PSK: secure.DeriveKey("outra-password-qualquer")})
	if err == nil || !strings.Contains(err.Error(), "autenticação") {
		t.Fatalf("erro=%v", err)
	}
}

// Sem pasta escolhida nem pastas nas definições, um agent sem limites parte da
// pasta do utilizador, para o Claude ter sempre ferramentas nesta máquina.
func TestScopeChatDefaultsToHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	s := &Server{Unrestricted: true, Target: Target{Scopes: &Scopes{}}}
	out, release, err := s.scopeChat(json.RawMessage(`{"project":"p","prompt":"x","write":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var req struct {
		Scope string `json:"scope"`
	}
	json.Unmarshal(out, &req)
	set := s.Target.Scopes.lookup(req.Scope)
	if set == nil || !set.Write || !set.Unrestricted || len(set.Roots) != 1 {
		t.Fatalf("bilhete: %+v", set)
	}
	want, _ := filepath.EvalSymlinks(home)
	if !strings.EqualFold(set.Roots[0], want) {
		t.Fatalf("pasta %q, esperava %q", set.Roots[0], want)
	}

	// Um agent com limites continua sem ferramentas quando não há pastas.
	s = &Server{Target: Target{Scopes: &Scopes{}}}
	out, release, _ = s.scopeChat(json.RawMessage(`{"project":"p","prompt":"x","write":true}`))
	defer release()
	if strings.Contains(string(out), "scope") {
		t.Fatalf("um agent com limites emitiu um bilhete: %s", out)
	}
}
