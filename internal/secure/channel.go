package secure

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/flynn/noise"
)

const (
	maxRecord = 65535                   // tamanho máximo de uma mensagem Noise
	tagSize   = 16                      // tag do ChaCha20-Poly1305
	maxChunk  = maxRecord - tagSize - 1 // 1 byte de flag "há mais"
	// DefaultMaxMessage limita a memória usada por uma mensagem recebida.
	DefaultMaxMessage = 64 << 20
)

// prologue entra no hash do handshake: versões diferentes do protocolo
// simplesmente não conseguem completar o handshake.
var prologue = []byte("controller/v1")

var suite = noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashBLAKE2s)

var (
	// ErrAuth indica que a outra parte não conhece a mesma password.
	ErrAuth = errors.New("autenticação falhou: password errada")
	// ErrRejected indica que o servidor fechou a ligação durante o handshake.
	ErrRejected = errors.New("o servidor fechou a ligação no handshake (password errada, IP não autorizado, IP bloqueado ou limite de ligações)")
)

// Conn é uma ligação TCP com cifra autenticada e mensagens delimitadas.
type Conn struct {
	raw        net.Conn
	enc, dec   *noise.CipherState
	rmu, wmu   sync.Mutex
	MaxMessage int
	unread     []byte // devolvida por Unread: é a próxima a sair de ReadMessage
}

// Unread devolve uma mensagem já lida: a próxima chamada a ReadMessage
// devolve-a outra vez. Serve para espreitar a primeira mensagem de uma ligação.
func (c *Conn) Unread(msg []byte) {
	c.rmu.Lock()
	c.unread = msg
	c.rmu.Unlock()
}

// Client faz o handshake como iniciador.
func Client(c net.Conn, psk []byte) (*Conn, error) { return handshake(c, psk, true) }

// Server faz o handshake como respondedor.
func Server(c net.Conn, psk []byte) (*Conn, error) { return handshake(c, psk, false) }

// handshake usa Noise NNpsk0: ambos os lados provam conhecer a PSK, e as
// chaves de sessão vêm de pares efémeros X25519 (forward secrecy).
func handshake(c net.Conn, psk []byte, initiator bool) (*Conn, error) {
	if len(psk) != 32 {
		return nil, fmt.Errorf("psk deve ter 32 bytes")
	}
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:           suite,
		Random:                rand.Reader,
		Pattern:               noise.HandshakeNN,
		Initiator:             initiator,
		Prologue:              prologue,
		PresharedKey:          psk,
		PresharedKeyPlacement: 0,
	})
	if err != nil {
		return nil, err
	}
	sc := &Conn{raw: c, MaxMessage: DefaultMaxMessage}

	if initiator {
		msg, _, _, err := hs.WriteMessage(nil, nil)
		if err != nil {
			return nil, err
		}
		if err := writeRecord(c, msg); err != nil {
			return nil, err
		}
		in, err := readRecord(c)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isReset(err) {
				return nil, ErrRejected
			}
			return nil, err
		}
		_, cs1, cs2, err := hs.ReadMessage(nil, in)
		if err != nil {
			return nil, ErrAuth
		}
		sc.enc, sc.dec = cs1, cs2
		return sc, nil
	}

	in, err := readRecord(c)
	if err != nil {
		return nil, err
	}
	if _, _, _, err := hs.ReadMessage(nil, in); err != nil {
		return nil, ErrAuth
	}
	msg, cs1, cs2, err := hs.WriteMessage(nil, nil)
	if err != nil {
		return nil, err
	}
	if err := writeRecord(c, msg); err != nil {
		return nil, err
	}
	sc.enc, sc.dec = cs2, cs1
	return sc, nil
}

func isReset(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && !op.Timeout()
}

// WriteMessage cifra p e envia-o, partido em registos de até 64 KiB.
func (c *Conn) WriteMessage(p []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	plain := make([]byte, 0, maxChunk+1)
	out := make([]byte, 0, maxRecord)
	for {
		n, more := len(p), byte(0)
		if n > maxChunk {
			n, more = maxChunk, 1
		}
		plain = append(append(plain[:0], more), p[:n]...)
		ct, err := c.enc.Encrypt(out[:0], nil, plain)
		if err != nil {
			return err
		}
		if err := writeRecord(c.raw, ct); err != nil {
			return err
		}
		p = p[n:]
		if more == 0 {
			return nil
		}
	}
}

// ReadMessage lê e decifra uma mensagem completa. Qualquer adulteração
// ou reordenação faz a decifra falhar.
func (c *Conn) ReadMessage() ([]byte, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	if c.unread != nil {
		msg := c.unread
		c.unread = nil
		return msg, nil
	}
	var msg []byte
	for {
		rec, err := readRecord(c.raw)
		if err != nil {
			return nil, err
		}
		pt, err := c.dec.Decrypt(nil, nil, rec)
		if err != nil {
			return nil, fmt.Errorf("registo inválido ou adulterado: %w", err)
		}
		if len(pt) < 1 {
			return nil, errors.New("registo vazio")
		}
		msg = append(msg, pt[1:]...)
		if len(msg) > c.MaxMessage {
			return nil, fmt.Errorf("mensagem excede %d bytes", c.MaxMessage)
		}
		if pt[0] == 0 {
			return msg, nil
		}
	}
}

func (c *Conn) Close() error                       { return c.raw.Close() }
func (c *Conn) RemoteAddr() net.Addr               { return c.raw.RemoteAddr() }
func (c *Conn) SetDeadline(t time.Time) error      { return c.raw.SetDeadline(t) }
func (c *Conn) SetReadDeadline(t time.Time) error  { return c.raw.SetReadDeadline(t) }
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.raw.SetWriteDeadline(t) }

func writeRecord(w io.Writer, p []byte) error {
	if len(p) > maxRecord {
		return fmt.Errorf("registo demasiado grande: %d", len(p))
	}
	buf := make([]byte, 2+len(p))
	binary.BigEndian.PutUint16(buf, uint16(len(p)))
	copy(buf[2:], p)
	_, err := w.Write(buf)
	return err
}

func readRecord(r io.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	buf := make([]byte, binary.BigEndian.Uint16(hdr[:]))
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}
