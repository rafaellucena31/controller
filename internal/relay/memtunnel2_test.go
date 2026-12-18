package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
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
	"github.com/coder/websocket"
)

// wsPayloads tira as mensagens de um fluxo de tramas WebSocket (já sem o
// pedido ou a resposta do upgrade), desfazendo a máscara do cliente.
func wsPayloads(t *testing.T, b []byte) [][]byte {
	t.Helper()
	var out [][]byte
	var cur []byte
	// A última trama pode não ter chegado toda antes de fechar: fica de fora.
	visitWSFrames(b, func(fin bool, op byte, p []byte) {
		if op >= 8 {
			return // controlo (ping, pong, fecho)
		}
		cur = append(cur, p...)
		if fin {
			out = append(out, cur)
			cur = nil
		}
	})
	return out
}

// visitWSFrames desfaz a máscara de cada trama, incluindo as de controlo.
// Devolve false se a captura acabar a meio de uma trama.
func visitWSFrames(b []byte, visit func(fin bool, op byte, p []byte)) bool {
	for len(b) >= 2 {
		fin, op := b[0]&0x80 != 0, b[0]&0x0f
		masked := b[1]&0x80 != 0
		n := uint64(b[1] & 0x7f)
		b = b[2:]
		switch {
		case n == 126 && len(b) >= 2:
			n, b = uint64(binary.BigEndian.Uint16(b)), b[2:]
		case n == 127 && len(b) >= 8:
			n, b = binary.BigEndian.Uint64(b), b[8:]
		case n >= 126:
			return false
		}
		var mask []byte
		if masked {
			if len(b) < 4 {
				return false
			}
			mask, b = b[:4], b[4:]
		}
		if uint64(len(b)) < n {
			return false
		}
		p := bytes.Clone(b[:n])
		b = b[n:]
		for i := range p {
			if masked {
				p[i] ^= mask[i%4]
			}
		}
		visit(fin, op, p)
	}
	return len(b) == 0
}

// afterUpgrade é o que vem depois do pedido (ou da resposta) do upgrade.
func afterUpgrade(t *testing.T, b []byte) []byte {
	t.Helper()
	_, rest, ok := bytes.Cut(b, []byte("\r\n\r\n"))
	if !ok {
		t.Fatal("sem upgrade")
	}
	return rest
}

// TestTunnelFrames: dentro das tramas WebSocket (sem a máscara) não há
// nada em claro. O controlo negativo prova que o teste vê uma mensagem em
// claro quando ela lá está.
func TestTunnelFrames(t *testing.T) {
	tr := startTunnel(t, HubConfig{})
	c := tr.client(t, testToken)
	ctx := context.Background()
	id, read, write := memshare.NewID(), memshare.NewToken(), memshare.NewToken()
	marker := []byte("CONTEUDO-EM-CLARO-DO-BLOB")
	blob := bytes.Repeat(marker, 4000)
	if err := c.Register(ctx, testToken, id, read, write); err != nil {
		t.Fatal(err)
	}
	if err := c.Upload(ctx, id, write, blob); err != nil {
		t.Fatal(err)
	}
	if _, err := c.State(ctx, id, write); err != nil {
		t.Fatal(err)
	}
	secrets := [][]byte{[]byte(id), []byte(hex.EncodeToString(read)), []byte(hex.EncodeToString(write)), read, write,
		[]byte(testToken), []byte("/v1/mem"), []byte("Authorization"), []byte("Bearer"), []byte(`"m":`), []byte("POST"),
		[]byte(memshare.HeaderMem), marker}
	check := func(what string, b []byte) (found int) {
		for _, m := range wsPayloads(t, afterUpgrade(t, b)) {
			for _, s := range secrets {
				if bytes.Contains(m, s) {
					found++
					t.Logf("%s: %q numa mensagem", what, s)
				}
			}
		}
		return found
	}
	in, out := tr.tap.bytes()
	if check("cliente→relay", in)+check("relay→cliente", out) != 0 {
		t.Fatal("passou em claro dentro das tramas")
	}

	// Controlo negativo: uma mensagem em claro (mascarada, como manda o
	// cliente) é encontrada.
	tr2 := startTunnel(t, HubConfig{})
	ws, _, err := websocket.Dial(ctx, strings.Replace(tr2.ts.URL, "http", "ws", 1)+TunnelPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.Write(ctx, websocket.MessageBinary, []byte(`{"m":"POST","p":"/v1/mem/`+id+`"}`))
	ws.CloseNow()
	time.Sleep(100 * time.Millisecond)
	in2, _ := tr2.tap.bytes()
	if check("controlo", in2) == 0 {
		t.Fatal("o teste não vê uma mensagem em claro")
	}
}

// rawTunnel abre um túnel à mão, com cabeçalhos no upgrade.
func rawTunnel(ctx context.Context, url string, psk []byte, hdr http.Header) (*secure.Conn, net.Conn, error) {
	ws, _, err := websocket.Dial(ctx, strings.Replace(url, "http", "ws", 1)+TunnelPath, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		return nil, nil, err
	}
	life, cancel := context.WithCancel(context.Background())
	raw := &tunRaw{Conn: websocket.NetConn(life, ws, websocket.MessageBinary), end: wsEnd{ws: ws}, cancel: cancel}
	ws.SetReadLimit(maxFrame)
	raw.SetDeadline(time.Now().Add(5 * time.Second))
	sc, err := secure.Client(raw, psk)
	if err != nil {
		raw.Close()
		return nil, nil, err
	}
	raw.SetDeadline(time.Time{})
	return sc, raw, nil
}

// TestTunnelProxyIP: atrás de um proxy de confiança, o limitador do
// handshake conta pelo IP do cliente: um cliente com a chave errada não
// bloqueia os outros atrás do mesmo proxy.
func TestTunnelProxyIP(t *testing.T) {
	s, err := OpenMem(MemConfig{Dir: t.TempDir(), TrustedProxies: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tr := startTunnel(t, HubConfig{Mem: s, MaxFails: 2})
	ctx := context.Background()
	from := func(ip string) http.Header { return http.Header{"X-Forwarded-For": {ip}} }
	for range 3 {
		if _, _, err := rawTunnel(ctx, tr.ts.URL, tunnelKey("outro-token-com-tamanho-bom"), from("203.0.113.7")); err == nil {
			t.Fatal("chave errada aceite")
		}
	}
	if _, _, err := rawTunnel(ctx, tr.ts.URL, tunnelKey(testToken), from("203.0.113.7")); err == nil {
		t.Fatal("o cliente bloqueado passou")
	}
	sc, _, err := rawTunnel(ctx, tr.ts.URL, tunnelKey(testToken), from("198.51.100.9"))
	if err != nil {
		t.Fatalf("outro cliente atrás do mesmo proxy: %v", err)
	}
	sc.Close()
}

// TestTunnelStuckReader: um cliente que deixa de ler as respostas não
// prende o relay: a escrita tem prazo, o túnel fecha e a vaga volta.
func TestTunnelStuckReader(t *testing.T) {
	tr := startTunnel(t, HubConfig{tunnelWrite: 300 * time.Millisecond})
	ctx := context.Background()
	c := tr.client(t, testToken)
	id, read, write := memshare.NewID(), memshare.NewToken(), memshare.NewToken()
	big := blobOf(5, 4<<20)
	if err := c.Register(ctx, testToken, id, read, write); err != nil {
		t.Fatal(err)
	}
	if err := c.Upload(ctx, id, write, big); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Commit(ctx, id, write, 1, blobOf(6, 64), []string{memshare.BlobName(big)}); err != nil {
		t.Fatal(err)
	}
	c.tun.fail(errors.New("fim da preparação")) // só fica o túnel que não lê
	// Um túnel à mão que pede o blob muitas vezes e nunca lê.
	sc, raw, err := rawTunnel(ctx, tr.ts.URL, tunnelKey(testToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var sent atomic.Int32
	go func() {
		for i := range 400 { // ~1,6 GB pedidos; o relay corta muito antes
			p := mustPacket(t, tunnelHead{ID: uint64(i + 1), Method: "GET", Path: "/v1/mem/" + id + "/o/" + memshare.BlobName(big),
				Header: map[string]string{"Authorization": "Bearer " + hex.EncodeToString(read)}}, nil)
			if sc.WriteMessage(p) != nil {
				return
			}
			sent.Add(1)
		}
	}()
	time.Sleep(200 * time.Millisecond)
	deadline := time.Now().Add(20 * time.Second)
	for len(tr.hub.sem) != 0 || tr.hub.tunBudget.inUse() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("o túnel parado não largou: %d ligações, %d bytes, %d pedidos", len(tr.hub.sem), tr.hub.tunBudget.inUse(), sent.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestTunnelBudget: os pacotes contam num orçamento de todos os túneis; um
// pedido que não cabe fecha o túnel dele, uma resposta que não cabe vira
// «ocupado» (sem fechar o túnel), e o orçamento volta a zero sem nunca
// passar do máximo.
func TestTunnelBudget(t *testing.T) {
	// A espera é longa: o resto de um pacote nunca espera (falha logo).
	tr := startTunnel(t, HubConfig{TunnelMemory: 1 << 20, budgetWait: 5 * time.Second})
	ctx := context.Background()
	c := tr.client(t, testToken)
	id, read, write := memshare.NewID(), memshare.NewToken(), memshare.NewToken()
	if err := c.Register(ctx, testToken, id, read, write); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := c.Upload(ctx, id, write, blobOf(1, 2<<20)); err == nil {
		t.Fatal("pacote maior do que o orçamento aceite")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("o resto do pacote esperou por memória (%s)", d)
	}
	if n := tr.hub.tunBudget.inUse(); n != 0 {
		t.Fatalf("o orçamento ficou com %d bytes", n)
	}
	if err := c.Upload(ctx, id, write, blobOf(2, 100<<10)); err != nil {
		t.Fatalf("pacote pequeno depois: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for tr.hub.tunBudget.inUse() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("o orçamento ficou com %d bytes", tr.hub.tunBudget.inUse())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p := tr.hub.tunBudget.peakUse(); p > 1<<20 {
		t.Fatalf("o orçamento chegou a %d bytes", p)
	}

	// As respostas também contam, enquanto são escritas: uma maior do que o
	// orçamento vira «ocupado» sem chegar a ser guardada, e o túnel fica.
	var wrote atomic.Int64
	tr2 := startTunnel(t, HubConfig{TunnelMemory: 1 << 20, MemWrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.URL.Path, "/o/") || r.Method != http.MethodGet {
				next.ServeHTTP(w, r)
				return
			}
			w.Header().Set(memshare.HeaderMem, "1")
			chunk := make([]byte, 64<<10)
			for range 32 { // 2 MiB, aos bocados
				if _, err := w.Write(chunk); err != nil {
					return
				}
				wrote.Add(int64(len(chunk)))
			}
		})
	}})
	c2 := tr2.client(t, testToken)
	_, err := c2.Blob(ctx, memshare.NewID(), read, memshare.BlobName([]byte("x")))
	var pe *memshare.Error
	if !errors.As(err, &pe) || pe.Code != memshare.CodeBusy {
		t.Fatalf("resposta maior do que o orçamento: %v", err)
	}
	if p := tr2.hub.tunBudget.peakUse(); p > 1<<20 || wrote.Load() > 1<<20 {
		t.Fatalf("o orçamento chegou a %d bytes, %d escritos", p, wrote.Load())
	}
	if _, err := c2.Caps(ctx); err != nil || tr2.upgrades.Load() != 1 {
		t.Fatalf("o túnel fechou: %v, %d upgrades", err, tr2.upgrades.Load())
	}
	deadline = time.Now().Add(5 * time.Second) // a resposta devolve o orçamento depois de escrita
	for tr2.hub.tunBudget.inUse() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("o orçamento ficou com %d bytes", tr2.hub.tunBudget.inUse())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// pipeTun é um memTun ligado por um pipe a um canal do lado de lá, que o
// teste controla (o relay a fingir).
func pipeTun(t *testing.T) (*memTun, *secure.Conn) {
	return pipeTunQ(t, make(chan memTunWrite, 4), true)
}

// pipeTunQ é pipeTun com a fila dada; sem writer, o teste faz de escritor.
func pipeTunQ(t *testing.T, queue chan memTunWrite, writer bool) (*memTun, *secure.Conn) {
	t.Helper()
	a, b := net.Pipe()
	psk := tunnelKey(testToken)
	srv := make(chan *secure.Conn, 1)
	go func() {
		sc, err := secure.Server(b, psk)
		if err != nil {
			b.Close()
		}
		srv <- sc
	}()
	sc, err := secure.Client(a, psk)
	if err != nil {
		t.Fatal(err)
	}
	other := <-srv
	if other == nil {
		t.Fatal("handshake")
	}
	tun := &memTun{sc: sc, raw: a, idleAfter: time.Hour, wto: time.Minute, pending: map[uint64]chan memTunResp{},
		queue: queue, slots: make(chan struct{}, memTunQueue), done: make(chan struct{})}
	go tun.read()
	if writer {
		go tun.write()
	}
	t.Cleanup(func() { tun.fail(errors.New("fim")); b.Close() })
	return tun, other
}

// TestTunnelCancelQueued: um pedido que desiste enquanto espera pela vez
// de escrever não fecha o túnel (nada dele saiu).
func TestTunnelCancelQueued(t *testing.T) {
	tun, other := pipeTun(t)
	tun.acquire()
	go tun.roundTrip(context.Background(), tunnelHead{Method: "POST", Path: "/v1/mem/x"}, blobOf(1, 1<<20)) // fica a meio: ninguém lê
	time.Sleep(50 * time.Millisecond)
	tun.acquire()
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, _, err := tun.roundTrip(short, tunnelHead{Method: "GET", Path: "/v1/mem"}, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("pedido na fila: %v", err)
	}
	if err := tun.closedErr(); err != nil {
		t.Fatalf("o túnel fechou: %v", err)
	}
	// O lado de lá lê o primeiro pedido; o desistido nunca sai.
	m, err := other.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if h, _, _ := decodePacket(m); h.Method != "POST" {
		t.Fatalf("primeiro: %+v", h)
	}
	other.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, err := other.ReadMessage(); err == nil {
		t.Fatal("o pedido desistido saiu")
	}
}

// TestTunnelAnswerThenClose: a resposta que chegou antes de o relay fechar
// é entregue (não vira um erro de rede).
// TestTunnelAnswerRace: a resposta entregue e o túnel fechado logo a seguir,
// antes de o pedido chegar à espera: fica a resposta. O «escritor» falso
// faz as duas coisas mal recebe o pedido.
func TestTunnelAnswerRace(t *testing.T) {
	for range 300 {
		tun, _ := pipeTunQ(t, make(chan memTunWrite), false) // sem fila: a entrega coincide com a saída do pedido
		go func() {
			w := <-tun.queue
			h, _, _ := decodePacket(w.pkt)
			tun.deliver(tunnelHead{ID: h.ID, Status: 200}, []byte("ok"))
			tun.fail(errors.New("fechou"))
		}()
		tun.acquire()
		if rh, body, err := tun.roundTrip(context.Background(), tunnelHead{Method: "POST", Path: "/v1/mem/x/commit"}, nil); err != nil || rh.Status != 200 || string(body) != "ok" {
			t.Fatalf("resposta e fecho: %+v %q %v", rh, body, err)
		}
	}
}

func TestTunnelAnswerThenClose(t *testing.T) {
	for range 100 {
		tun, other := pipeTun(t)
		tun.acquire()
		go func() {
			m, err := other.ReadMessage()
			if err != nil {
				return
			}
			h, _, _ := decodePacket(m)
			out, _ := encodePacket(tunnelHead{ID: h.ID, Status: 200}, []byte("ok"))
			other.WriteMessage(out)
			other.Close()
		}()
		rh, body, err := tun.roundTrip(context.Background(), tunnelHead{Method: "POST", Path: "/v1/mem/x/commit"}, nil)
		if err != nil || rh.Status != 200 || string(body) != "ok" {
			t.Fatalf("resposta antes do fecho: %+v %q %v", rh, body, err)
		}
	}
}

// fakeTunnelServer é um servidor que aceita o WebSocket e faz fn com a
// ligação (o handshake fica a cargo dele).
func fakeTunnelServer(t *testing.T, fn func(ws *websocket.Conn, raw net.Conn)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		raw := websocket.NetConn(ctx, ws, websocket.MessageBinary)
		fn(ws, raw)
	}))
	t.Cleanup(ts.Close)
	return ts, &n
}

// TestTunnelDropped: a ligação que cai no handshake não é «token errado»
// (nem leva à espera); depois de um handshake bom, cair logo não estraga a
// contagem dos pedidos.
func TestTunnelDropped(t *testing.T) {
	ctx := context.Background()
	ts, n := fakeTunnelServer(t, func(ws *websocket.Conn, raw net.Conn) {
		// Lê o início do handshake e cai, sem código de fecho.
		var b [2]byte
		io.ReadFull(raw, b[:])
		time.Sleep(200 * time.Millisecond)
		ws.CloseNow()
	})
	c, _ := MemClientFor(ts.URL, "", testToken)
	// Cinco pedidos ao mesmo tempo ficam com o resultado de uma abertura.
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := c.Caps(ctx); err == nil || errors.Is(err, ErrTunnelAuth) || !errors.Is(err, errTunnelDropped) {
				t.Errorf("ligação caída: %v", err)
			}
		})
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("%d aberturas para pedidos ao mesmo tempo; quero 1", n.Load())
	}
	if _, err := c.Caps(ctx); err == nil || errors.Is(err, ErrTunnelAuth) {
		t.Fatalf("ligação caída, outra vez: %v", err)
	}
	if n.Load() != 2 {
		t.Fatalf("%d tentativas; uma ligação caída não leva à espera", n.Load())
	}

	ts2, _ := fakeTunnelServer(t, func(ws *websocket.Conn, raw net.Conn) {
		if _, err := secure.Server(raw, tunnelKey(testToken)); err == nil {
			ws.CloseNow() // fecha mal acaba o handshake
		}
	})
	c2, _ := MemClientFor(ts2.URL, "", testToken)
	if _, err := c2.Caps(ctx); err == nil {
		t.Fatal("túnel fechado respondeu")
	}
	c2.mu.Lock()
	tun := c2.tun
	c2.mu.Unlock()
	if tun != nil {
		tun.mu.Lock()
		inflight := tun.inflight
		tun.mu.Unlock()
		if inflight != 0 {
			t.Fatalf("inflight %d", inflight)
		}
	}
}

// TestTunnelBigAnswer: uma resposta maior do que o pedido aceita dá
// ErrTooLarge sem fechar o túnel; um pedido grande demais nem sai.
func TestTunnelBigAnswer(t *testing.T) {
	tr := startTunnel(t, HubConfig{MemWrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/manifest") {
				w.Header().Set(memshare.HeaderMem, "1")
				// Maior do que o túnel do cliente aceita: só o limite do
				// relay (o Max do pedido) evita que a ligação caia.
				w.Write(bytes.Repeat([]byte{1}, memTunMax+100))
				return
			}
			next.ServeHTTP(w, r)
		})
	}})
	c := tr.client(t, testToken)
	ctx := context.Background()
	if _, _, _, err := c.Manifest(ctx, memshare.NewID(), memshare.NewToken(), ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("manifesto grande: %v", err)
	}
	if _, err := c.Caps(ctx); err != nil || tr.upgrades.Load() != 1 {
		t.Fatalf("o túnel fechou: %v, %d upgrades", err, tr.upgrades.Load())
	}
	_, _, err := c.do(ctx, memReq{method: "POST", path: "/v1/mem/x/o/y", body: make([]byte, memTunMax), ok: 204})
	if !errors.Is(err, memshare.ErrTooLarge) || tr.upgrades.Load() != 1 {
		t.Fatalf("pedido grande: %v", err)
	}
}

// TestTunnelErrorText: um intermediário que responde ao upgrade com lixo
// não põe o texto dele nos erros (vão para os logs).
func TestTunnelErrorText(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, rw, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: SEGREDO-DO-INTERMEDIARIO\r\n\r\n")
		rw.Flush()
		bufio.NewReader(conn).ReadByte()
	}))
	defer ts.Close()
	c, _ := MemClientFor(ts.URL, "", testToken)
	_, err := c.Caps(context.Background())
	if err == nil || strings.Contains(err.Error(), "SEGREDO") {
		t.Fatalf("erro com o texto de fora: %v", err)
	}
}

// TestTunnelMultiplex: respostas fora de ordem chegam cada uma ao seu
// pedido; uma resposta atrasada de um pedido que desistiu vai fora; um
// corte com vários pedidos no ar falha-os todos.
func TestTunnelMultiplex(t *testing.T) {
	var delay sync.Map // nome do blob -> atraso
	var cut atomic.Bool
	tr := startTunnel(t, HubConfig{MemWrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			if d, ok := delay.Load(name); ok && r.Method == http.MethodGet {
				time.Sleep(d.(time.Duration))
			}
			if cut.Load() && strings.HasSuffix(r.URL.Path, "/state") {
				time.Sleep(100 * time.Millisecond)
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			}
			next.ServeHTTP(w, r)
		})
	}})
	c := tr.client(t, testToken)
	ctx := context.Background()
	id, read, write := memshare.NewID(), memshare.NewToken(), memshare.NewToken()
	if err := c.Register(ctx, testToken, id, read, write); err != nil {
		t.Fatal(err)
	}
	const n = 4 // as vagas do relay por túnel
	var names []string
	for i := range n {
		b := blobOf(byte(10+i), 3000+i)
		if err := c.Upload(ctx, id, write, b); err != nil {
			t.Fatal(err)
		}
		names = append(names, memshare.BlobName(b))
		delay.Store(names[i], time.Duration(n-i)*80*time.Millisecond) // o primeiro responde por último
	}
	if _, err := c.Commit(ctx, id, write, 1, blobOf(9, 64), names); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			b, err := c.Blob(ctx, id, read, name)
			if err != nil || !bytes.Equal(b, blobOf(byte(10+i), 3000+i)) {
				t.Errorf("blob %d: %v", i, err)
			}
		})
	}
	wg.Wait()

	// Desiste antes da resposta; a seguinte é a sua.
	short, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if _, err := c.Blob(short, id, read, names[0]); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("desistência: %v", err)
	}
	if b, err := c.Blob(ctx, id, read, names[n-1]); err != nil || !bytes.Equal(b, blobOf(byte(10+n-1), 3000+n-1)) {
		t.Fatalf("depois da desistência: %v", err)
	}

	// Corte com vários pedidos no ar.
	cut.Store(true)
	errs := make(chan error, 3)
	for range 3 {
		go func() { _, err := c.State(ctx, id, write); errs <- err }()
	}
	for range 3 {
		if err := <-errs; err == nil {
			t.Fatal("um pedido no ar sobreviveu ao corte")
		}
	}
	if tr.upgrades.Load() != 1 {
		t.Fatalf("%d upgrades antes do corte", tr.upgrades.Load())
	}
}

// TestTunnelKeyVector: a chave do túnel é o HKDF-SHA256 (RFC 5869) do
// token, sem sal, com o info do túnel; feito aqui à mão, sem crypto/hkdf.
func TestTunnelKeyVector(t *testing.T) {
	hm := func(k, m []byte) []byte { h := hmac.New(sha256.New, k); h.Write(m); return h.Sum(nil) }
	prk := hm(make([]byte, 32), []byte(testToken))
	okm := hm(prk, append([]byte("controller/mem-tunnel/v1"), 1))
	if !bytes.Equal(okm, tunnelKey(testToken)) {
		t.Fatal("a chave do túnel não é o HKDF esperado")
	}
	if bytes.Equal(tunnelKey(testToken), secure.DeriveKey(testToken)) {
		t.Fatal("a chave do túnel é a do canal da password")
	}
}

func TestWeakToken(t *testing.T) {
	for _, tok := range []string{"curto", strings.Repeat("ab", 20), strings.Repeat("012345678", 5)} {
		if !WeakToken(tok) {
			t.Errorf("%q passou por forte", tok)
		}
	}
	if WeakToken(hex.EncodeToString(memshare.NewToken())) {
		t.Error("um token aleatório de 32 bytes passou por fraco")
	}
}

func TestSameRelay(t *testing.T) {
	pin := strings.Repeat("ab", 32)
	switch {
	case !SameRelay("wss://R.exemplo:443", pin, "https://r.exemplo", pin), SameRelay("wss://r.exemplo:8443", pin, "https://r.exemplo", pin):
		t.Fatal("nome ou porta")
	case !SameRelay("wss://r.exemplo", pin, "https://r.exemplo/", strings.ToUpper(pin)):
		t.Fatal("o mesmo relay")
	case SameRelay("https://r.exemplo", pin, "https://outro.exemplo", pin):
		t.Fatal("outro host")
	case SameRelay("https://r.exemplo", pin, "https://r.exemplo", ""):
		t.Fatal("outro pin")
	case SameRelay("lixo", "", "lixo", ""):
		t.Fatal("endereço inválido")
	}
}

// TestTunnelFailThenDeliver: depois do fecho, uma resposta que o leitor
// ainda tinha já não é entregue: o pedido acaba sempre com o erro (um só
// resultado, decidido no fecho).
func TestTunnelFailThenDeliver(t *testing.T) {
	for range 200 {
		tun, _ := pipeTunQ(t, make(chan memTunWrite), false)
		res := make(chan error, 1)
		tun.acquire()
		go func() {
			_, _, err := tun.roundTrip(context.Background(), tunnelHead{Method: "POST", Path: "/v1/mem/x/commit"}, nil)
			res <- err
		}()
		w := <-tun.queue
		h, _, _ := decodePacket(w.pkt)
		tun.fail(errors.New("fechou"))
		tun.deliver(tunnelHead{ID: h.ID, Status: 200}, []byte("ok"))
		if err := <-res; err == nil {
			t.Fatal("resposta entregue depois do fecho")
		}
	}
}

// TestTunnelSlowFirstPacket: o prazo do handshake acaba no handshake: um
// primeiro pacote que chega depois dele (um pedido grande numa rede lenta)
// é tratado.
func TestTunnelSlowFirstPacket(t *testing.T) {
	tr := startTunnel(t, HubConfig{handshake: 200 * time.Millisecond})
	sc, raw, err := rawTunnel(context.Background(), tr.ts.URL, tunnelKey(testToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	time.Sleep(500 * time.Millisecond)
	if err := sc.WriteMessage(mustPacket(t, tunnelHead{ID: 1, Method: "GET", Path: "/v1/mem"}, nil)); err != nil {
		t.Fatal(err)
	}
	raw.SetReadDeadline(time.Now().Add(3 * time.Second))
	m, err := sc.ReadMessage()
	if err != nil {
		t.Fatalf("primeiro pacote depois do prazo do handshake: %v", err)
	}
	if h, _, _ := decodePacket(m); h.Status != http.StatusOK {
		t.Fatalf("resposta: %+v", h)
	}
}
