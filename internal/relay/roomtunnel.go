package relay

// Salas pelo túnel cifrado (ver memtunnel.go). Quem tem o token do relay
// (hub, servidor, agent, cliente) abre o túnel em TunnelPath e manda um só
// pacote: {m: "ROOM", p: "/v1/room/<sala>?role=listen|dial"}. O relay
// responde quando a outra ponta chega (200), ou recusa (404: ninguém à
// escuta; 429: sala cheia; 400: pedido inválido; 501: um relay que não
// conhece o pedido). O aviso e os fins vão em mensagens de controlo
// (tunnelwire.RoomControl). O relay decifra os dados e volta a cifrá-los
// para a outra ponta. Por fora vê-se só o upgrade
// para TunnelPath: nem a sala, nem o papel, nem o token.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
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

var errTunnelProxy = errors.New("o túnel do relay não passa por proxies: tira o proxy deste endereço (NO_PROXY)")

// errTunnelTimeout: um prazo da ligação ao relay passou.
var errTunnelTimeout = errors.New("a ligação ao relay não respondeu a tempo")

// errTunnelBadHandshake: chegou uma resposta, mas não confere.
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
	case errors.Is(err, errGateFull), errors.Is(err, ErrTunnelAuth), errors.Is(err, errTunnelDropped),
		errors.Is(err, errTunnelIdle), errors.Is(err, errTunnelNet), errors.Is(err, errTunnelTimeout),
		errors.Is(err, errTunnelBadHandshake), errors.Is(err, errClientRetired):
		return err
	case errors.Is(err, errTunnelProxy):
		return errTunnelProxy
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
	end     wsEnd
	cancel  context.CancelFunc
	closing atomic.Bool
	cut     sync.Once
}

func (r *tunRaw) Close() error {
	if r.closing.CompareAndSwap(false, true) {
		r.end.close(websocket.StatusNormalClosure)
		r.cancel()
	}
	return nil
}

func (r *tunRaw) abort() {
	r.closing.Store(true)
	r.cut.Do(func() {
		r.end.closeNow()
		r.cancel()
	})
}

// Abort regista logo o corte. Também interrompe um fecho limpo já iniciado.
func (r *tunRaw) Abort() {
	r.closing.Store(true)
	go r.abort()
}

// abortConn corta uma ligação já (tunRaw), ou fecha-a (as outras).
func abortConn(c net.Conn) {
	if r, ok := c.(*tunRaw); ok {
		r.abort()
		return
	}
	c.Close()
}

// Antes da resposta Noise não há chave comum. Por convenção, uma trama
// de fecho antes dessa resposta conta como recusa (não é prova da causa).
// NetConn devolve EOF exato para 1000 e 1001. Um corte sem trama dá um
// erro de rede, que não deve ativar a espera da porta. Distinguir aqui,
// antes de secure.Client juntar os dois casos em ErrRejected.
type handshakeConn struct {
	net.Conn
	waiting bool
}

func (c *handshakeConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.waiting = false
	}
	if c.waiting && (err == io.EOF || websocket.CloseStatus(err) != -1) {
		return n, ErrTunnelAuth
	}
	return n, err
}

// openTunnel abre um túnel: o upgrade para u (com hc: o pin; nunca segue
// redirecionamentos) e o canal secure com psk. O ctx limita só a abertura,
// e o handshake dura no máximo tunnelHandshake. raw é a ligação por baixo
// (fechá-la fecha tudo); a vida dela não depende do ctx.
func openTunnel(ctx context.Context, u string, hc *http.Client, psk []byte, grace, every time.Duration) (*secure.Conn, net.Conn, error) {
	client, under := recordDial(ctx, hc)
	// Dial ainda pode ler o corpo de um 101 inválido depois de o HTTP
	// largar a ligação. O corte cobre também essa leitura.
	stopDial := context.AfterFunc(ctx, func() {
		if c := under(); c != nil {
			c.Close()
		}
	})
	ws, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		stopDial()
		if c := under(); c != nil {
			c.Close()
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, nil, &tunnelStatusError{resp.StatusCode}
		}
		return nil, nil, err
	}
	life, cancel := context.WithCancel(context.Background())
	end := wsEnd{ws: ws, conn: under(), grace: grace}
	nc := end.hard(websocket.NetConn(life, ws, websocket.MessageBinary))
	raw := &tunRaw{Conn: nc, end: end, cancel: cancel}
	ws.SetReadLimit(maxFrame) // depois do NetConn, que o tira
	go pinger(life, ws, raw.abort, every)
	dl := time.Now().Add(tunnelHandshake)
	if d, ok := ctx.Deadline(); ok && d.Before(dl) {
		dl = d
	}
	raw.SetWriteDeadline(dl)
	nc.limitRead(dl)
	stop := context.AfterFunc(ctx, raw.abort)
	if !stopDial() {
		stop()
		raw.abort()
		return nil, nil, ctx.Err()
	}
	sc, err := secure.Client(&handshakeConn{Conn: raw, waiting: true}, psk)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		raw.abort()
		switch {
		case ctx.Err() != nil:
			return nil, nil, ctx.Err()
		case errors.Is(err, ErrTunnelAuth):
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
	if err := o.validateRoom(role); err != nil {
		return nil, err
	}
	return connectRoom(ctx, o, role, nil)
}

// ErrGuestAuth indica que o relay fechou antes de responder à chave do link.
var ErrGuestAuth = errors.New("relay: link inválido ou revogado")

// DialGuest entra na sala que o relay identifica pela chave do link. Não
// precisa de sala nem de token. Uma recusa conta no limite do IP no relay:
// não repetir automaticamente nem afetar a espera das ligações com token.
func DialGuest(ctx context.Context, o Options, secret string) (net.Conn, error) {
	if o.GuestKey != nil {
		return nil, errGuestKey
	}
	return connectRoom(ctx, o, roleDial, tunnelwire.GuestKey(secret))
}

// Só as ligações com token passam pelo authGate.
func openTokenRoom(ctx context.Context, u string, o Options) (*secure.Conn, net.Conn, error) {
	psk := tunnelKey(o.Token)
	done, err := beginGate(ctx, u, o.Pin, psk)
	if err != nil {
		return nil, nil, err
	}
	sc, raw, err := openTunnel(ctx, u, o.httpClient(), psk, 0, 0)
	switch {
	case err == nil:
		done(gateOK)
	case errors.Is(err, ErrTunnelAuth):
		done(gateRefused)
	default:
		done(gateOther)
	}
	return sc, raw, err
}

func connectRoom(ctx context.Context, o Options, role string, guestPSK []byte) (net.Conn, error) {
	u, err := o.tunnelURL()
	if err != nil {
		return nil, err
	}
	open := roomOpenTimeout
	if o.openTimeout > 0 {
		open = o.openTimeout
	}
	octx, ocancel := context.WithTimeout(ctx, open)
	defer ocancel()
	var sc *secure.Conn
	var raw net.Conn
	if guestPSK != nil {
		sc, raw, err = openTunnel(octx, u, o.httpClient(), guestPSK, 0, 0)
	} else {
		sc, raw, err = openTokenRoom(octx, u, o)
	}
	ocancel()
	if err != nil {
		var se *tunnelStatusError
		var gw *gateWaitError
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.As(err, &gw):
			return nil, roomAuthErr(fmt.Sprintf("relay: o relay recusou o token; nova tentativa daqui a %s", gw.d.Round(time.Second)))
		case errors.Is(err, ErrTunnelAuth):
			if guestPSK != nil {
				return nil, ErrGuestAuth
			}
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
	if guestPSK == nil {
		var req []byte
		req, err = encodePacket(tunnelHead{ID: 1, Method: tunnelRoomMethod,
			Path: "/v1/room/" + url.PathEscape(o.Room) + "?role=" + role}, o.GuestKey)
		if err == nil {
			raw.SetWriteDeadline(time.Now().Add(tunnelHandshake))
			err = sc.WriteMessage(req)
			raw.SetWriteDeadline(time.Time{})
		}
	}
	var status int
	if err == nil {
		var msg []byte
		if msg, err = sc.ReadMessage(); err == nil {
			status = tunnelwire.RoomCode(msg)
			// Um relay que não conhece ROOM responde como a qualquer
			// método desconhecido, com um pacote 501.
			if status < 0 {
				if h, _, e := decodePacket(msg); e == nil && h.ID == 1 && h.Method == "" && h.Status == http.StatusNotImplemented {
					status = h.Status
				}
			}
		} else {
			err = tunnelwire.ErrDropped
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
		if err == tunnelwire.ErrDropped {
			return nil, err
		}
		return nil, fmt.Errorf("relay: à espera do emparelhamento: %w", tunnelErr(err))
	}
	switch {
	case status < 0:
		err = errors.New("relay: resposta inesperada do relay")
	case status == http.StatusOK:
		sc.MaxMessage = roomChunk + 1
		return tunnelwire.NewConn(sc, raw, addr(o.Room)), nil
	case status == http.StatusNotFound:
		err = ErrNoListener
	case status == http.StatusTooManyRequests:
		err = errors.New("relay: sala cheia; tente mais tarde")
	case status == http.StatusNotImplemented:
		err = errors.New("relay: este relay não tem as salas pelo túnel (é uma versão antiga: atualiza-o)")
	default:
		err = fmt.Errorf("relay: o relay recusou a sala (%d)", status)
	}
	stop = context.AfterFunc(ctx, func() { abortConn(raw) }) // o fecho limpo não passa do prazo de quem chamou
	raw.Close()
	stop()
	return nil, err
}

// tunnelRoom trata o pedido de uma sala que chegou pelo túnel: valida-o e
// põe a ponta na sala. ctx e cancel são a vida do túnel. O pedido tem de
// ser exatamente {m: ROOM, p: /v1/room/<sala>?role=listen|dial}. Só uma
// escuta de coworking pode trazer corpo: a chave do túnel dos convidados.
func (h *Hub) tunnelRoom(ctx context.Context, cancel context.CancelFunc, end wsEnd, raw net.Conn, sc *secure.Conn, head tunnelHead, body []byte, ip string) {
	l := &tunLink{end: end, raw: raw, sc: sc, wto: h.cfg.tunnelWrite}
	u, err := url.Parse(head.Path)
	var name, role string
	ok := err == nil && head.Status == 0 && len(head.Header) == 0 && head.Max == 0 && !head.Big &&
		u.Scheme == "" && u.Opaque == "" && u.User == nil && u.Host == "" && u.RawPath == "" && u.Fragment == "" && !u.ForceQuery
	if ok {
		name, ok = strings.CutPrefix(u.Path, "/v1/room/")
		q, qerr := url.ParseQuery(u.RawQuery)
		role = q.Get("role")
		ok = ok && qerr == nil && len(q) == 1 && len(q["role"]) == 1
	}
	if !ok || !validRoom(name) || (role != roleListen && role != roleDial) {
		l.finish(http.StatusBadRequest)
		return
	}
	if len(body) != 0 {
		if role != roleListen || !strings.HasPrefix(name, shareRoomPrefix) || len(body) != sha256.Size {
			l.finish(http.StatusBadRequest)
			return
		}
		key := guestKey(body)
		l.key = &key
	}
	sc.MaxMessage = roomChunk + 1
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
	key *guestKey // escuta com chave ou convidado autenticado com ela
	end wsEnd
	raw net.Conn
	sc  *secure.Conn
	wto time.Duration
}

func (l *tunLink) read(context.Context) ([]byte, error) { return tunnelwire.ReadRoom(l.sc) }

// write manda b em mensagens de até roomChunk (uma ponta antiga pode mandar
// mensagens maiores; as novas só aceitam essas).
func (l *tunLink) write(_ context.Context, b []byte) error {
	l.raw.SetWriteDeadline(time.Now().Add(l.wto))
	defer l.raw.SetWriteDeadline(time.Time{})
	for len(b) > 0 {
		k := min(len(b), roomChunk)
		if err := l.sc.WriteMessageV([]byte{tunnelwire.RoomData}, b[:k]); err != nil {
			return err
		}
		b = b[k:]
	}
	return nil
}

func (l *tunLink) answer(status int) error {
	l.raw.SetWriteDeadline(time.Now().Add(l.wto))
	defer l.raw.SetWriteDeadline(time.Time{})
	return l.sc.WriteMessage(tunnelwire.RoomControl(status))
}

func (l *tunLink) ready(context.Context) error { return l.answer(http.StatusOK) }

func (l *tunLink) finish(code int) {
	if l.answer(code) != nil {
		l.closeNow()
		return
	}
	l.end.close(websocket.StatusNormalClosure)
}

func (l *tunLink) refuse(_ context.Context, status int) { l.finish(status) }

func (l *tunLink) ping(ctx context.Context) error { return l.end.ws.Ping(ctx) }
func (l *tunLink) close()                         { l.finish(tunnelwire.RoomEnd) }
func (l *tunLink) drop()                          { l.finish(tunnelwire.RoomDropped) }
func (l *tunLink) closeNow()                      { l.end.closeNow() }
