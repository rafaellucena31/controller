package relay

// Salas pelo túnel cifrado (ver memtunnel.go). Quem tem o token do relay
// (hub, servidor, agent, cliente) abre o túnel em TunnelPath e manda um só
// pacote: {m: "ROOM", p: "/v1/room/<sala>?role=listen|dial"}. O relay
// responde quando a outra ponta chega (s: 200), ou recusa (404: ninguém à
// escuta; 429: sala cheia; 400: pedido inválido; 501: um relay que não
// conhece o pedido). Depois disso cada mensagem do canal são dados da sala:
// o relay decifra-os e volta a cifrá-los para a outra ponta (que, por cima,
// tem o seu próprio canal de ponta a ponta). Por fora vê-se só o upgrade
// para TunnelPath: nem a sala, nem o papel, nem o token.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/rafaellucena31/controller/internal/secure"
	"github.com/rafaellucena31/controller/internal/tunnelwire"
)

// tunnelRoomMethod é o "método" do pacote que pede uma sala.
const tunnelRoomMethod = tunnelwire.MethodRoom

// roomChunk é o maior bocado de dados por mensagem do túnel numa sala.
const roomChunk = tunnelwire.Chunk

// roomOpenTimeout limita a abertura do túnel de uma sala (o upgrade e o
// handshake); a espera pela outra ponta não tem prazo.
const roomOpenTimeout = 45 * time.Second

// errTunnelDropped: a ligação caiu durante o handshake do túnel, sem o
// relay dizer que foi a chave.
var errTunnelDropped = errors.New("o relay fechou a ligação durante o handshake (rede, proxy, ou o relay a reiniciar)")

// errTunnelNet é um erro de rede do túnel, sem o texto que veio da rede
// (pode trazer cabeçalhos ou páginas de quem está no caminho).
var errTunnelNet = errors.New("a ligação ao relay falhou")

// errTunnelTimeout: um prazo da ligação ao relay passou.
var errTunnelTimeout = errors.New("a ligação ao relay não respondeu a tempo")

// errTunnelBadHandshake: a resposta ao handshake não confere (sem a recusa
// do relay, o código 4401): não é o token, é a ligação (alguém no caminho,
// ou dados estragados).
var errTunnelBadHandshake = errors.New("a resposta do relay ao handshake não confere (ligação estragada ou alguém no caminho)")

// tunnelStatusError: o upgrade do túnel teve outra resposta que não o 101.
type tunnelStatusError struct{ status int }

func (e *tunnelStatusError) Error() string {
	return fmt.Sprintf("HTTP %d no upgrade do túnel", e.status)
}

// tunnelErr reduz um erro da ligação ao relay a categorias fixas: nada do
// texto que veio da rede passa para os erros e os logs.
func tunnelErr(err error) error {
	var se *tunnelStatusError
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, ErrTunnelAuth), errors.Is(err, errTunnelDropped),
		errors.Is(err, errTunnelIdle), errors.Is(err, errTunnelNet), errors.Is(err, errTunnelTimeout),
		errors.Is(err, errTunnelBadHandshake), errors.Is(err, errClientRetired):
		return err
	case errors.Is(err, errPinMismatch):
		return errPinMismatch
	case errors.As(err, &se):
		return &tunnelStatusError{se.status}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return errTunnelTimeout
	}
	return errTunnelNet
}

// tunRaw é a ligação por baixo do canal: o WebSocket como net.Conn, com
// escritas síncronas (só acabam quando o WebSocket as escreveu). Close faz
// o fecho limpo (o que já foi escrito chega lá; no máximo closeGrace) e só
// depois corta; abort corta já.
type tunRaw struct {
	net.Conn
	end    wsEnd
	cancel context.CancelFunc
	once   sync.Once
}

func (r *tunRaw) Close() error {
	r.once.Do(func() {
		r.end.close(websocket.StatusNormalClosure)
		r.cancel()
	})
	return nil
}

func (r *tunRaw) abort() {
	r.end.closeNow()
	r.cancel()
}

// Abort corta já (tunnelwire.Conn usa-o depois de uma escrita falhada: o
// canal ficou a meio de uma mensagem, e o fecho limpo já não serve).
func (r *tunRaw) Abort() { r.abort() }

// abortConn corta uma ligação já (tunRaw), ou fecha-a (as outras).
func abortConn(c net.Conn) {
	if r, ok := c.(*tunRaw); ok {
		r.abort()
		return
	}
	c.Close()
}

// recordDial devolve um cliente HTTP como hc que guarda a ligação que abre
// (a TCP, ou a do proxy), para a poder cortar; got dá-a depois.
func recordDial(hc *http.Client) (client *http.Client, got func() net.Conn) {
	client = new(http.Client)
	*client = *hc
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	tr, ok := hc.Transport.(*http.Transport)
	if !ok {
		return client, func() net.Conn { return nil }
	}
	tr = tr.Clone()
	var mu sync.Mutex
	var last net.Conn
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := d.DialContext(ctx, network, addr)
		if err == nil {
			mu.Lock()
			last = c
			mu.Unlock()
		}
		return c, err
	}
	client.Transport = tr
	return client, func() net.Conn {
		tr.CloseIdleConnections()
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

// openTunnel abre um túnel: o upgrade para u (com hc: o pin; nunca segue
// redirecionamentos) e o canal secure com psk. O ctx limita só a abertura,
// e o handshake dura no máximo tunnelHandshake. raw é a ligação por baixo
// (fechá-la fecha tudo); a vida dela não depende do ctx.
func openTunnel(ctx context.Context, u string, hc *http.Client, psk []byte) (*secure.Conn, net.Conn, error) {
	client, under := recordDial(hc)
	ws, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		if c := under(); c != nil {
			c.Close()
		}
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, nil, &tunnelStatusError{resp.StatusCode}
		}
		return nil, nil, err
	}
	life, cancel := context.WithCancel(context.Background())
	end := wsEnd{ws: ws, conn: under()}
	raw := &tunRaw{Conn: end.hard(websocket.NetConn(life, ws, websocket.MessageBinary)), end: end, cancel: cancel}
	ws.SetReadLimit(maxFrame) // depois do NetConn, que o tira
	go pinger(life, ws, raw.abort)
	dl := time.Now().Add(tunnelHandshake)
	if d, ok := ctx.Deadline(); ok && d.Before(dl) {
		dl = d
	}
	raw.SetDeadline(dl)
	stop := context.AfterFunc(ctx, raw.abort)
	sc, err := secure.Client(raw, psk)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		raw.abort()
		switch {
		case ctx.Err() != nil:
			return nil, nil, ctx.Err()
		case websocket.CloseStatus(err) == statusTunnelAuth:
			// Só o código de fecho do relay diz que foi a chave; sem ele, a
			// ligação caiu a meio (rede, proxy, relay a reiniciar).
			return nil, nil, ErrTunnelAuth
		case errors.Is(err, secure.ErrAuth):
			return nil, nil, errTunnelBadHandshake
		case errors.Is(err, secure.ErrRejected):
			return nil, nil, errTunnelDropped
		}
		return nil, nil, err
	}
	raw.SetDeadline(time.Time{})
	return sc, raw, nil
}

// roomAuthErr: o relay recusou o token, com o texto das salas (é um
// ErrTunnelAuth).
type roomAuthErr string

func (e roomAuthErr) Error() string { return string(e) }
func (e roomAuthErr) Unwrap() error { return ErrTunnelAuth }

// connect liga-se à sala pelo túnel e espera pelo emparelhamento. A
// abertura tem prazo (roomOpenTimeout, ou o das Options); a espera não. O ctx de quem chamou
// interrompe a abertura e a espera, mas só essas: quem chama costuma
// cancelá-lo mal recebe a ligação, e isso não a pode fechar. Depois de o
// relay recusar o token, não volta a tentar antes de passar a espera
// (partilhada com a memória: ver authGate).
func connect(ctx context.Context, o Options, role string) (net.Conn, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	u, _ := o.tunnelURL()
	psk := tunnelKey(o.Token)
	gate := gateFor(u, o.Pin, psk)
	open := roomOpenTimeout
	if o.openTimeout > 0 {
		open = o.openTimeout
	}
	octx, ocancel := context.WithTimeout(ctx, open)
	defer ocancel()
	done, err := gate.begin(octx)
	if err != nil {
		var gw *gateWaitError
		if errors.As(err, &gw) {
			return nil, roomAuthErr(fmt.Sprintf("relay: o relay recusou o token; nova tentativa daqui a %s", gw.d.Round(time.Second)))
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("relay: %w", tunnelErr(err))
	}
	sc, raw, err := openTunnel(octx, u, o.httpClient(), psk)
	ocancel()
	switch {
	case err == nil:
		done(gateOK)
	case errors.Is(err, ErrTunnelAuth):
		done(gateRefused)
	default:
		done(gateOther)
	}
	if err != nil {
		var se *tunnelStatusError
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, ErrTunnelAuth):
			return nil, roomAuthErr("relay: token recusado")
		case errors.As(err, &se) && se.status == http.StatusTooManyRequests:
			return nil, errors.New("relay: demasiadas tentativas ou ligações; tente mais tarde")
		case errors.As(err, &se) && se.status == http.StatusNotFound:
			return nil, errors.New("relay: este relay não tem o túnel cifrado (é uma versão antiga: atualiza-o)")
		}
		return nil, fmt.Errorf("relay: %w", tunnelErr(err))
	}
	// Daqui em diante (o pedido e a espera), o ctx de quem chamou; desistir
	// corta a ligação já (ainda não é de ninguém).
	stop := context.AfterFunc(ctx, func() { abortConn(raw) })
	req, err := encodePacket(tunnelHead{ID: 1, Method: tunnelRoomMethod,
		Path: "/v1/room/" + url.PathEscape(o.Room) + "?role=" + role}, nil)
	if err == nil {
		raw.SetWriteDeadline(time.Now().Add(tunnelHandshake))
		err = sc.WriteMessage(req)
		raw.SetWriteDeadline(time.Time{})
	}
	var head tunnelHead
	if err == nil {
		var msg []byte
		if msg, err = sc.ReadMessage(); err == nil {
			head, _, err = decodePacket(msg)
		}
	}
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		abortConn(raw)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("relay: à espera do emparelhamento: %w", tunnelErr(err))
	}
	switch {
	case head.ID != 1 || head.Method != "":
		err = errors.New("relay: resposta inesperada do relay")
	case head.Status == http.StatusOK:
		sc.MaxMessage = roomChunk
		return tunnelwire.NewConn(sc, raw, addr(o.Room)), nil
	case head.Status == http.StatusNotFound:
		err = ErrNoListener
	case head.Status == http.StatusTooManyRequests:
		err = errors.New("relay: sala cheia; tente mais tarde")
	case head.Status == http.StatusNotImplemented:
		err = errors.New("relay: este relay não tem as salas pelo túnel (é uma versão antiga: atualiza-o)")
	default:
		err = fmt.Errorf("relay: o relay recusou a sala (%d)", head.Status)
	}
	stop = context.AfterFunc(ctx, func() { abortConn(raw) }) // o fecho limpo não passa do prazo de quem chamou
	raw.Close()
	stop()
	return nil, err
}

// tunnelRoom trata o pedido de uma sala que chegou pelo túnel: valida-o e
// põe a ponta na sala. ctx e cancel são a vida do túnel. O pedido tem de
// ser exatamente {m: ROOM, p: /v1/room/<sala>?role=listen|dial}, sem corpo.
func (h *Hub) tunnelRoom(ctx context.Context, cancel context.CancelFunc, end wsEnd, raw net.Conn, sc *secure.Conn, head tunnelHead, bodyLen int, ip string) {
	l := &tunLink{end: end, raw: raw, sc: sc, id: head.ID, wto: h.cfg.tunnelWrite}
	u, err := url.Parse(head.Path)
	var name, role string
	ok := err == nil && bodyLen == 0 && head.Status == 0 && len(head.Header) == 0 && head.Max == 0 && !head.Big &&
		u.Scheme == "" && u.Opaque == "" && u.User == nil && u.Host == "" && u.RawPath == "" && u.Fragment == "" && !u.ForceQuery
	if ok {
		name, ok = strings.CutPrefix(u.Path, "/v1/room/")
		q, qerr := url.ParseQuery(u.RawQuery)
		role = q.Get("role")
		ok = ok && qerr == nil && len(q) == 1 && len(q["role"]) == 1
	}
	if !ok || !validRoom(name) || (role != roleListen && role != roleDial) {
		l.answer(http.StatusBadRequest)
		l.close()
		return
	}
	sc.MaxMessage = roomChunk
	h.meet(ctx, cancel, l, name, h.roomLabel(name), role, ip, h.cfg.DialWait)
}

// roomLabel é o nome da sala no log do relay: um pseudónimo (HMAC com o
// token), que não diz que máquina ou que link é, mas é sempre o mesmo para
// a mesma sala.
func (h *Hub) roomLabel(name string) string {
	m := hmac.New(sha256.New, []byte(h.cfg.Token))
	m.Write([]byte("controller/room-label/v1\x00" + name))
	return "sala " + hex.EncodeToString(m.Sum(nil))[:8]
}

// tunLink é uma ponta que chegou pelo túnel. O ctx da ponta é o do túnel:
// cancelá-lo corta o WebSocket, e com ele as leituras e as escritas. As
// escritas são síncronas e com prazo (wto).
type tunLink struct {
	end wsEnd
	raw net.Conn
	sc  *secure.Conn
	id  uint64 // o id do pedido da sala, para a resposta
	wto time.Duration
}

func (l *tunLink) read(context.Context) ([]byte, error) { return l.sc.ReadMessage() }

// write manda b em mensagens de até roomChunk (uma ponta antiga pode mandar
// mensagens maiores; as novas só aceitam essas).
func (l *tunLink) write(_ context.Context, b []byte) error {
	l.raw.SetWriteDeadline(time.Now().Add(l.wto))
	defer l.raw.SetWriteDeadline(time.Time{})
	for {
		k := min(len(b), roomChunk)
		if err := l.sc.WriteMessage(b[:k]); err != nil {
			return err
		}
		if b = b[k:]; len(b) == 0 {
			return nil
		}
	}
}

func (l *tunLink) answer(status int) error {
	out, err := encodePacket(tunnelHead{ID: l.id, Status: status}, nil)
	if err != nil {
		return err
	}
	return l.write(nil, out)
}

func (l *tunLink) ready(context.Context) error { return l.answer(http.StatusOK) }

func (l *tunLink) refuse(_ context.Context, full bool) {
	if full {
		l.answer(http.StatusTooManyRequests)
	} else {
		l.answer(http.StatusNotFound)
	}
	l.close()
}

func (l *tunLink) ping(ctx context.Context) error { return l.end.ws.Ping(ctx) }
func (l *tunLink) close()                         { l.end.close(websocket.StatusNormalClosure) }
func (l *tunLink) drop()                          { l.end.close(statusPeerDropped) }
func (l *tunLink) closeNow()                      { l.end.closeNow() }
