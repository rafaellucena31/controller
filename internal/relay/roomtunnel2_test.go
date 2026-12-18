package relay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"app/internal/memshare"
	"app/internal/secure"
	"app/internal/tunnelwire"
	"github.com/coder/websocket"
)

// legacyWS é o WebSocket de uma ponta pelo caminho antigo (um cliente por
// atualizar): /v1/room com o token no cabeçalho, "ready" em texto, dados
// em binário. Não chama t.Fatal: corre também noutras goroutines.
func legacyWS(o Options, role string) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, o.URL+"/v1/room/"+o.Room+"?role="+role, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + o.Token}}})
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(maxFrame)
	if typ, b, err := ws.Read(ctx); err != nil || typ != websocket.MessageText || string(b) != readyMsg {
		ws.CloseNow()
		return nil, fmt.Errorf("ready: %q %v", b, err)
	}
	return ws, nil
}

// legacyEnd é uma ponta antiga com o adaptador que os clientes instalados
// usam (a cópia do newConn do 0e804a3): um pipe, uma goroutine em cada
// sentido, mensagens de até 32 KiB, e o corte 2 s depois do fecho.
func legacyEnd(o Options, role string) (net.Conn, error) {
	ws, err := legacyWS(o, role)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	local, inner := net.Pipe()
	c := &legacyConn{Conn: local, ws: ws, cancel: cancel}
	go func() { // WebSocket -> pipe
		defer inner.Close()
		defer cancel()
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary {
				continue
			}
			if _, err := inner.Write(data); err != nil {
				return
			}
		}
	}()
	go func() { // pipe -> WebSocket
		defer cancel()
		buf := make([]byte, 32<<10)
		for {
			n, err := inner.Read(buf)
			if n > 0 {
				if werr := ws.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					inner.Close()
					return
				}
			}
			if err != nil {
				ws.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}()
	return c, nil
}

type legacyConn struct {
	net.Conn
	ws     *websocket.Conn
	cancel context.CancelFunc
	once   sync.Once
}

func (c *legacyConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		go func() {
			time.Sleep(2 * time.Second)
			c.cancel()
			c.ws.CloseNow()
		}()
	})
	return err
}

// TestRoomCloseFlush: quem escreve e fecha logo a seguir não perde o fim:
// a outra ponta recebe tudo e depois o fim. Nos dois sentidos, com as
// pontas novas, antigas e misturadas.
func TestRoomCloseFlush(t *testing.T) {
	o := startHub(t, func(c *HubConfig) { c.LegacyRooms = true; c.DialWait = 5 * time.Second })
	data := make([]byte, 600<<10)
	for i := range data {
		data[i] = byte(i * 7)
	}
	for _, dialOld := range []bool{false, true} {
		for _, listenOld := range []bool{false, true} {
			for _, dialSends := range []bool{false, true} {
				name := fmt.Sprintf("dial antigo=%v, escuta antiga=%v, o dial escreve=%v", dialOld, listenOld, dialSends)
				o := o
				o.Room = fmt.Sprintf("flush-%v-%v-%v", dialOld, listenOld, dialSends)
				lc := make(chan net.Conn, 1)
				if listenOld {
					go func() { c, _ := legacyEnd(o, roleListen); lc <- c }()
				} else {
					l := listen(t, o)
					go func() { c, _ := l.Accept(); lc <- c }()
				}

				var dc net.Conn
				if dialOld {
					var err error
					if dc, err = legacyEnd(o, roleDial); err != nil {
						t.Fatalf("%s: dial antigo: %v", name, err)
					}
				} else {
					dc = dialT(t, o)
				}
				lconn := receive(t, lc)
				if lconn == nil {
					t.Fatalf("%s: a escuta falhou", name)
				}
				from, to := lconn, dc
				if dialSends {
					from, to = dc, lconn
				}
				wrote := make(chan error, 1)
				go func() {
					_, err := from.Write(data)
					from.Close()
					wrote <- err
				}()
				to.SetReadDeadline(time.Now().Add(15 * time.Second))
				got, err := io.ReadAll(to)
				if !bytes.Equal(got, data) || err != nil {
					// err nil: o fim chegou como fecho limpo, não como corte.
					t.Fatalf("%s: recebidos %d de %d bytes (%v)", name, len(got), len(data), err)
				}
				select {
				case err := <-wrote:
					if err != nil {
						t.Fatalf("%s: escrita: %v", name, err)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("%s: a escrita não acabou", name)
				}
				to.Close()
			}
		}
	}
}

// TestRoomURLClean: o endereço do relay só pode ter o esquema e o
// anfitrião; o upgrade vai sempre para TunnelPath, sem utilizador,
// consulta nem cabeçalhos de autorização.
func TestRoomURLClean(t *testing.T) {
	var mu sync.Mutex
	var seen []*http.Request
	url := httpServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r)
		mu.Unlock()
		http.NotFound(w, r)
	}))
	host := strings.TrimPrefix(url, "http://")
	for _, bad := range []string{"wss://u:p@" + host, "wss://" + host + "/empresa", "wss://" + host + "/?x=1",
		"wss://" + host + "/#f", "wss://" + host + "?", "ftp://" + host, "wss:opaco"} {
		o := Options{URL: bad, Room: "sala", Token: testToken}
		if err := o.Validate(); err == nil {
			t.Errorf("%q aceite", bad)
		}
		if _, err := Dial(context.Background(), o); err == nil || strings.Contains(err.Error(), "u:p") {
			t.Errorf("%q: dial %v", bad, err)
		}
	}
	mu.Lock()
	if len(seen) != 0 {
		t.Fatalf("%d pedidos com endereços recusados", len(seen))
	}
	mu.Unlock()
	for _, good := range []string{"ws://" + host, "ws://" + host + "/", "http://" + host} {
		Dial(context.Background(), Options{URL: good, Room: "sala", Token: testToken})
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Fatalf("%d pedidos", len(seen))
	}
	for _, r := range seen {
		if r.URL.Path != TunnelPath || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" {
			t.Fatalf("upgrade com mais do que o caminho fixo: %s %q %v", r.URL.Path, r.URL.RawQuery, r.Header)
		}
	}
}

// TestTunnelUnknownMethod: um primeiro pacote que o relay não conhece (de
// um cliente mais novo) recebe 501, e o cliente de uma sala diz que o
// relay é antigo.
func TestTunnelUnknownMethod(t *testing.T) {
	o := startHub(t, nil)
	sc, raw, err := rawTunnel(context.Background(), strings.Replace(o.URL, "ws", "http", 1), tunnelKey(testToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	sc.WriteMessage(mustPacket(t, tunnelHead{ID: 7, Method: "OUTRA"}, nil))
	raw.SetReadDeadline(time.Now().Add(3 * time.Second))
	m, err := sc.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if h, _, _ := decodePacket(m); h.ID != 7 || h.Status != http.StatusNotImplemented {
		t.Fatalf("resposta: %+v", h)
	}
	if _, err := sc.ReadMessage(); err == nil {
		t.Fatal("o túnel não fechou")
	}

	ts, _ := fakeTunnelServer(t, func(ws *websocket.Conn, raw net.Conn) {
		sc, err := secure.Server(raw, tunnelKey(testToken))
		if err != nil {
			return
		}
		m, _ := sc.ReadMessage()
		h, _, _ := decodePacket(m)
		out, _ := encodePacket(tunnelHead{ID: h.ID, Status: http.StatusNotImplemented}, nil)
		sc.WriteMessage(out)
		ws.Close(websocket.StatusNormalClosure, "")
	})
	_, err = Dial(context.Background(), Options{URL: "ws" + strings.TrimPrefix(ts.URL, "http"), Room: "sala", Token: testToken})
	if err == nil || !strings.Contains(err.Error(), "versão antiga") {
		t.Fatalf("relay sem salas no túnel: %v", err)
	}
}

// TestMemSharedDial: quem começa uma abertura partilhada e desiste não a
// cancela para os outros: só ele recebe o prazo.
func TestMemSharedDial(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	slow := httpServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		tr.ts.Config.Handler.ServeHTTP(w, r)
	}))
	c, err := MemClientFor(slow, "", testToken)
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	first := make(chan error, 1)
	go func() { _, err := c.Caps(short); first <- err }()
	time.Sleep(20 * time.Millisecond)
	if _, err := c.Caps(context.Background()); err != nil {
		t.Fatalf("quem esperava com tempo: %v", err)
	}
	if err := <-first; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("quem desistiu: %v", err)
	}
	if n := tr.upgrades.Load(); n != 1 {
		t.Fatalf("%d upgrades", n)
	}
}

// TestRoomOpenTimeout: um intermediário que aceita a ligação e nunca
// responde não prende a abertura (nem o Listener).
func TestRoomOpenTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close() // aceita e cala-se
		}
	}()
	o := Options{URL: "ws://" + ln.Addr().String(), Room: "sala", Token: testToken, openTimeout: 300 * time.Millisecond}
	start := time.Now()
	if _, err := connect(context.Background(), o, roleListen); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("abertura sem resposta: %v em %s", err, time.Since(start))
	}
}

// TestRoomAuthGate: depois de o relay recusar o token, nem as salas nem a
// memória do mesmo relay voltam a tentar antes da espera (cada tentativa
// contava no limitador do relay); um token certo não fica preso.
func TestRoomAuthGate(t *testing.T) {
	tr := startTunnel(t, HubConfig{DialWait: 300 * time.Millisecond})
	bad := Options{URL: "ws" + strings.TrimPrefix(tr.ts.URL, "http"), Room: "sala", Token: "outro-token-qualquer-com-tamanho"}
	if _, err := connect(context.Background(), bad, roleListen); err == nil || !strings.Contains(err.Error(), "token recusado") {
		t.Fatalf("token errado: %v", err)
	}
	if _, err := connect(context.Background(), bad, roleListen); err == nil || !strings.Contains(err.Error(), "nova tentativa") {
		t.Fatalf("na espera: %v", err)
	}
	mc := tr.client(t, bad.Token)
	if _, err := mc.Caps(context.Background()); !errors.Is(err, ErrTunnelAuth) {
		t.Fatalf("memória do mesmo relay, na espera: %v", err)
	}
	if n := tr.upgrades.Load(); n != 1 {
		t.Fatalf("%d upgrades; quero 1", n)
	}
	good := bad
	good.Token = testToken
	if _, err := connect(context.Background(), good, roleDial); !errors.Is(err, ErrNoListener) {
		t.Fatalf("token certo: %v", err)
	}
}

// TestHubProxyIP: os proxies de confiança valem sem a memória externa: o
// bloqueio é do cliente, não do proxy.
func TestHubProxyIP(t *testing.T) {
	ts := testRelay(false, NewHub(HubConfig{Token: testToken, MaxFails: 2, TrustedProxies: []string{"127.0.0.1"}}))
	defer ts.Close()
	ctx := context.Background()
	from := func(ip string) http.Header { return http.Header{"X-Forwarded-For": {ip}} }
	for range 3 {
		if _, _, err := rawTunnel(ctx, ts.URL, tunnelKey("outro-token-com-tamanho-bom"), from("203.0.113.7")); err == nil {
			t.Fatal("chave errada aceite")
		}
	}
	if _, _, err := rawTunnel(ctx, ts.URL, tunnelKey(testToken), from("203.0.113.7")); err == nil {
		t.Fatal("o cliente bloqueado passou")
	}
	sc, _, err := rawTunnel(ctx, ts.URL, tunnelKey(testToken), from("198.51.100.9"))
	if err != nil {
		t.Fatalf("outro cliente atrás do mesmo proxy: %v", err)
	}
	sc.Close()
	if err := CheckProxies([]string{"não-é-ip"}); err == nil {
		t.Fatal("proxy inválido aceite")
	}
}

// TestRoomLogAndErrors: o log do relay não tem o nome da sala (tem um
// pseudónimo, o mesmo para a mesma sala), e um intermediário que responde
// ao upgrade com lixo não põe o texto dele no erro da sala.
func TestRoomLogAndErrors(t *testing.T) {
	var logs logBuf
	o := startHub(t, func(c *HubConfig) { c.Log = log.New(&logs, "", 0); c.DialWait = 2 * time.Second })
	o.Room = "maquina-do-joao"
	echoRoom(t, o)
	time.Sleep(100 * time.Millisecond)
	c := dialT(t, o)
	c.Close()
	time.Sleep(100 * time.Millisecond)
	if s := logs.String(); strings.Contains(s, "maquina") || !strings.Contains(s, "sala ") {
		t.Fatalf("log: %s", s)
	}
	hub := NewHub(HubConfig{Token: testToken})
	if a, b := hub.roomLabel("x"), hub.roomLabel("x"); a != b || a == hub.roomLabel("y") {
		t.Fatal("pseudónimo instável")
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, rw, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: SEGREDO-DO-INTERMEDIARIO\r\n\r\n")
		rw.Flush()
		bufio.NewReader(conn).ReadByte()
	}))
	defer ts.Close()
	_, err := Dial(context.Background(), Options{URL: "ws" + strings.TrimPrefix(ts.URL, "http"), Room: "sala", Token: testToken})
	if err == nil || strings.Contains(err.Error(), "SEGREDO") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("erro com o texto de fora: %v", err)
	}
}

// TestMemClientsToken: um token novo para o mesmo relay tira o cliente do
// antigo (e fecha-lhe o túnel); a lista nunca guarda a chave.
func TestMemClientsToken(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	a := tr.client(t, testToken)
	if _, err := a.Caps(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	tun := a.tun
	a.mu.Unlock()
	tr.client(t, "outro-token-qualquer-com-tamanho")
	select {
	case <-tun.done:
	case <-time.After(2 * time.Second):
		t.Fatal("o túnel do token antigo ficou aberto")
	}
	memClientsMu.Lock()
	n := 0
	for _, c := range memClients {
		if c.relay == a.relay {
			n++
		}
	}
	memClientsMu.Unlock()
	if n != 1 {
		t.Fatalf("%d clientes para o mesmo relay", n)
	}
	if tr.client(t, testToken) == a {
		t.Fatal("o cliente antigo voltou")
	}
}

// TestRoomFramesListener: as tramas da escuta também não têm nada em claro
// (TestRoomFramesPerConn vê as do dial).
func TestRoomFramesListener(t *testing.T) {
	tr := startTunnel(t, HubConfig{DialWait: 2 * time.Second})
	o := Options{URL: "ws" + strings.TrimPrefix(tr.ts.URL, "http"), Room: "sala-secreta-xyz", Token: testToken}
	echoRoom(t, o) // a escuta entra pela porta com o tap
	time.Sleep(100 * time.Millisecond)
	do := o
	do.URL = "ws" + strings.TrimPrefix(httpServer(t, tr.hub), "http")
	c := dialT(t, do)
	c.Write([]byte("DADOS-DA-SALA-EM-CLARO"))
	got := make([]byte, 22)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatal(err)
	}
	c.Close()
	time.Sleep(100 * time.Millisecond)
	ins, outs := tr.tap.each() // cada ligação da escuta (volta a estacionar depois da sessão)
	seen := 0
	for _, b := range append(ins, outs...) {
		if len(b) == 0 {
			continue
		}
		for _, m := range wsPayloads(t, afterUpgrade(t, b)) {
			seen++
			for _, s := range []string{"/v1/room", "sala-secreta-xyz", "role", "ROOM", testToken, "DADOS-DA-SALA"} {
				if bytes.Contains(m, []byte(s)) {
					t.Errorf("em claro numa trama: %q", s)
				}
			}
		}
	}
	if seen < 4 {
		t.Fatalf("só %d tramas vistas", seen)
	}
}

// TestListenerReparks: uma escuta já estacionada cuja ligação cai volta a
// estacionar sozinha, e o dial seguinte encontra-a.
func TestListenerReparks(t *testing.T) {
	tr := startTunnel(t, HubConfig{DialWait: 5 * time.Second})
	o := Options{URL: "ws" + strings.TrimPrefix(tr.ts.URL, "http"), Room: "sala", Token: testToken}
	echoRoom(t, o)
	until := time.Now().Add(5 * time.Second)
	for tr.hub.waiting(o.Room) != 1 {
		if time.Now().After(until) {
			t.Fatal("a escuta não estacionou")
		}
		time.Sleep(time.Millisecond)
	}
	before := tr.upgrades.Load()
	tr.tap.cut() // corta a escuta estacionada
	deadline := time.Now().Add(5 * time.Second)
	for tr.upgrades.Load() == before {
		if time.Now().After(deadline) {
			t.Fatal("a escuta não voltou")
		}
		time.Sleep(20 * time.Millisecond)
	}
	c := dialT(t, o)
	c.Write([]byte("eco"))
	got := make([]byte, 3)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "eco" {
		t.Fatalf("eco depois de voltar: %q %v", got, err)
	}
}

var _ = memshare.NewID
var _ atomic.Int32

// Esperar pelos bytes no fio, com limite local, sem presumir a velocidade
// da rede ou do leitor. Só o teste em curso usa este relay.
func (l *tapListener) single(t *testing.T) *tapConn {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.taps) != 1 {
		t.Fatalf("%d ligações, queria uma", len(l.taps))
	}
	return l.taps[0]
}

func (c *tapConn) counts() (int, int) {
	c.l.mu.Lock()
	defer c.l.mu.Unlock()
	return c.in.Len(), c.out.Len()
}

func (c *tapConn) waitBytes(t *testing.T, in, out int) {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		i, o := c.counts()
		if i >= in && o >= out {
			return
		}
		select {
		case <-c.l.changed:
		case <-timeout:
			t.Fatalf("no fio: %d/%d recebidos, %d/%d enviados", i, in, o, out)
		}
	}
}

// TestRoomRefuseWithUnread: uma recusa chega ao cliente mesmo que o relay
// ainda tenha dados dele por ler (um corte, com dados por ler, vira um
// reset no TCP e pode deitar fora a resposta).
func TestRoomRefuseWithUnread(t *testing.T) {
	for range 5 {
		tr := startTunnel(t, HubConfig{DialWait: time.Millisecond})
		sc, raw, err := rawTunnel(t.Context(), tr.ts.URL, tunnelKey(testToken), nil)
		if err != nil {
			t.Fatal(err)
		}
		// O leitor começa antes de join. Impedir a entrada na sala (e o
		// início da espera) até encher a fila de quatro mensagens.
		tap := tr.tap.single(t)
		in, out := tap.counts()
		tr.hub.mu.Lock()
		unlock := sync.OnceFunc(tr.hub.mu.Unlock)
		defer unlock()
		if err := sc.WriteMessage(mustPacket(t, tunnelHead{ID: 1, Method: tunnelRoomMethod, Path: "/v1/room/vazia?role=dial"}, nil)); err != nil {
			t.Fatal(err)
		}
		go func() {
			junk := make([]byte, 32<<10)
			junk[0] = tunnelwire.RoomData
			for range 200 {
				if sc.WriteMessage(junk) != nil {
					return
				}
			}
		}()
		tap.waitBytes(t, in+5*roomChunk, 0)
		unlock()
		tap.waitBytes(t, 0, out+1)
		raw.SetReadDeadline(time.Now().Add(3 * time.Second))
		m, err := sc.ReadMessage()
		if err != nil {
			t.Fatalf("a recusa perdeu-se: %v", err)
		}
		if h := tunnelwire.RoomCode(m); h != http.StatusNotFound {
			t.Fatalf("resposta: %+v", h)
		}
		raw.Close()
	}
}

// TestRoomCloseWithUnread: quem escreve o fim e fecha, com dados da outra
// ponta ainda por ler, não perde o fim (um corte viraria um reset no TCP).
func TestRoomCloseWithUnread(t *testing.T) {
	data := bytes.Repeat([]byte("fim-da-sessao-"), 40000) // ~560 KB
	for i := range 3 {
		tr := startTunnel(t, HubConfig{DialWait: 5 * time.Second})
		o := Options{URL: tr.ts.URL, Token: testToken, Room: fmt.Sprintf("unread-%d", i)}
		// Só a ligação do dial passa pelo tap.
		lo := o
		lo.URL = httpServer(t, tr.hub)
		l := listen(t, lo)
		lc := make(chan net.Conn, 1)
		go func() { c, _ := l.Accept(); lc <- c }()

		dc := dialT(t, o)
		lconn := receive(t, lc)
		if lconn == nil {
			t.Fatal("a escuta falhou")
		}
		tap := tr.tap.single(t)
		_, out := tap.counts()
		// A escuta manda lixo ao dial.
		go func() {
			junk := make([]byte, 32<<10)
			for range 300 {
				if _, err := lconn.Write(junk); err != nil {
					return
				}
			}
		}()
		// Esperar pela entrega do primeiro bloco e deixar o resto por ler.
		// Sem outro Read, o leitor já não pode entregar o bloco seguinte.
		dc.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := io.ReadFull(dc, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		dc.SetReadDeadline(time.Time{})
		tap.waitBytes(t, 0, out+3*roomChunk)
		wrote := make(chan error, 1)
		go func() {
			_, err := dc.Write(data)
			dc.Close()
			wrote <- err
		}()
		lconn.SetReadDeadline(time.Now().Add(15 * time.Second))
		got, err := io.ReadAll(lconn)
		if !bytes.Equal(got, data) || err != nil { // err nil: um fecho limpo, não um corte
			t.Fatalf("recebidos %d de %d bytes (%v)", len(got), len(data), err)
		}
		select {
		case err := <-wrote:
			if err != nil {
				t.Fatalf("escrita: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a escrita não acabou")
		}
		lconn.Close()
	}
}

// TestTunnelUnknownWithUnread: o 501 chega mesmo com dados do cliente por
// ler no relay.
func TestTunnelUnknownWithUnread(t *testing.T) {
	for range 5 {
		tr := startTunnel(t, HubConfig{})
		sc, raw, err := rawTunnel(t.Context(), tr.ts.URL, tunnelKey(testToken), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer abortConn(raw)
		tap := tr.tap.single(t)
		// Parar o relay quando já leu o pedido e vai escrever o 501.
		ready, resume := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(resume) })
		defer release()
		tap.l.mu.Lock()
		tap.beforeWrite = func() { close(ready); <-resume }
		tap.l.mu.Unlock()
		raw.SetWriteDeadline(time.Now().Add(3 * time.Second))
		pkt := mustPacket(t, tunnelHead{ID: 9, Method: "OUTRA"}, nil)
		if err := sc.WriteMessage(pkt); err != nil {
			t.Fatal(err)
		}
		receive(t, ready)
		in, out := tap.counts()
		if err := sc.WriteMessage(make([]byte, roomChunk)); err != nil {
			t.Fatal(err)
		}
		if got, _ := tap.counts(); got != in {
			t.Fatal("o relay já leu os dados adicionais")
		}
		release()
		tap.waitBytes(t, 0, out+1)
		raw.SetReadDeadline(time.Now().Add(3 * time.Second))
		m, err := sc.ReadMessage()
		if err != nil {
			t.Fatalf("o 501 perdeu-se: %v", err)
		}
		if h, _, _ := decodePacket(m); h.Status != http.StatusNotImplemented {
			t.Fatalf("resposta: %+v", h)
		}
		raw.Close()
	}
}

func TestListenRegistrationBarrier(t *testing.T) {
	for _, mode := range []string{"cancelar", "prazo", "antes de Accept", "cancelar antes do 200", "já entregue", "emparelhamento"} {
		t.Run(mode, func(t *testing.T) {
			arrived, closed := make(chan struct{}), make(chan struct{})
			pair := make(chan struct{})
			ts, _ := fakeTunnelServer(t, func(_ *websocket.Conn, raw net.Conn) {
				defer close(closed)
				sc, err := secure.Server(raw, tunnelKey(testToken))
				if err != nil {
					return
				}
				msg, err := sc.ReadMessage()
				head, _, e := decodePacket(msg)
				if err != nil || e != nil || head.Method != tunnelRoomMethod {
					return
				}
				close(arrived)
				if mode != "cancelar" && mode != "prazo" {
					sc.WriteMessage(tunnelwire.RoomControl(201))
					if mode != "antes de Accept" {
						<-pair
						sc.WriteMessage(tunnelwire.RoomControl(200))
						if mode == "já entregue" {
							b, err := tunnelwire.ReadRoom(sc)
							if err != nil {
								return
							}
							sc.WriteMessageV([]byte{tunnelwire.RoomData}, b)
						}
					}
				}
				sc.ReadMessage()
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			o := Options{URL: ts.URL, Token: testToken, Room: "sala"}
			if mode == "prazo" {
				o.openTimeout = 500 * time.Millisecond
			}
			done := make(chan error, 1)
			var l *Listener
			go func() { var err error; l, err = ListenContext(ctx, o, nil); done <- err }()
			select {
			case <-arrived:
			case <-time.After(3 * time.Second):
				t.Fatal("não recebeu ROOM")
			}
			if mode == "cancelar" {
				cancel()
			}
			select {
			case err := <-done:
				switch mode {
				case "cancelar":
					if !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
				case "prazo":
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal(err)
					}
				default:
					if err != nil {
						t.Fatal(err)
					}
					if mode != "antes de Accept" {
						var c net.Conn
						go func() {
							var e error
							c, e = l.Accept()
							done <- e
						}()
						if mode == "cancelar antes do 200" {
							cancel()
						}
						close(pair)
						if mode == "emparelhamento" {
							cancel()
						}
						err := receive(t, done)
						switch mode {
						case "cancelar antes do 200":
							if c != nil || !errors.Is(err, net.ErrClosed) {
								t.Fatalf("Accept após cancelamento: %v", err)
							}
						case "já entregue":
							if err != nil || c == nil {
								t.Fatalf("Accept: %v", err)
							}
							cancel()
							c.SetDeadline(time.Now().Add(3 * time.Second))
							if _, err := io.WriteString(c, "ping"); err != nil {
								t.Fatal(err)
							}
							var buf [4]byte
							if _, err := io.ReadFull(c, buf[:]); err != nil || string(buf[:]) != "ping" {
								t.Fatalf("eco após cancelar: %q, %v", buf, err)
							}
						}
						if c != nil {
							c.Close()
						}
					}
					l.Close()
				}
			case <-time.After(3 * time.Second):
				t.Fatal("espera pelo 201 ficou presa")
			}
			select {
			case <-closed:
			case <-time.After(3 * time.Second):
				t.Fatal("o túnel não fechou")
			}
		})
	}
}
