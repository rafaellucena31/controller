// Package tunnelwire é o formato do túnel cifrado do relay, partilhado pelo
// relay e pelos clientes (e, mais tarde, pela página dos links): os pacotes,
// a chave e a ligação de uma sala por cima do canal.
//
// Pacote: 4 bytes (big endian) com o tamanho do cabeçalho, o cabeçalho em
// JSON (Head) e o corpo em bruto.
package tunnelwire

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
)

const (
	// Path é o único caminho do túnel.
	Path = "/"
	// MaxHead é o maior cabeçalho de um pacote.
	MaxHead = 16 << 10
	// Chunk é o maior bocado de dados por mensagem numa sala.
	Chunk = 32 << 10
	// MethodRoom pede uma sala.
	MethodRoom = "ROOM"
)

// Head é o cabeçalho de um pacote. Um pedido tem Method (e Path); uma
// resposta tem Status.
type Head struct {
	ID     uint64            `json:"id"`
	Method string            `json:"m,omitempty"`
	Path   string            `json:"p,omitempty"`
	Status int               `json:"s,omitempty"`
	Header map[string]string `json:"h,omitempty"`
	Max    int64             `json:"x,omitempty"` // pedido: o maior corpo de resposta que o cliente aceita
	Big    bool              `json:"b,omitempty"` // resposta: o corpo passava de Max e foi deitado fora
}

// EncodeHead faz o início de um pacote: o tamanho e o cabeçalho. O corpo
// vem logo a seguir.
func EncodeHead(h Head) ([]byte, error) {
	head, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	if len(head) > MaxHead {
		return nil, errors.New("tunnelwire: cabeçalho do pacote grande demais")
	}
	out := make([]byte, 4, 4+len(head))
	binary.BigEndian.PutUint32(out, uint32(len(head)))
	return append(out, head...), nil
}

// Encode faz um pacote inteiro.
func Encode(h Head, body []byte) ([]byte, error) {
	head, err := EncodeHead(h)
	if err != nil {
		return nil, err
	}
	return append(head, body...), nil
}

// Decode lê um pacote: campos desconhecidos e lixo depois do cabeçalho são
// recusados.
func Decode(p []byte) (Head, []byte, error) {
	var h Head
	if len(p) < 4 {
		return h, nil, errors.New("tunnelwire: pacote curto")
	}
	n := binary.BigEndian.Uint32(p)
	if n > MaxHead || int(n) > len(p)-4 {
		return h, nil, errors.New("tunnelwire: cabeçalho do pacote inválido")
	}
	dec := json.NewDecoder(bytes.NewReader(p[4 : 4+n]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return h, nil, errors.New("tunnelwire: cabeçalho do pacote inválido")
	}
	return h, p[4+n:], nil
}

// Key é a chave do túnel de quem tem o token do relay: HKDF-SHA256 do
// token, só para este uso.
func Key(token string) []byte {
	return deriveKey(token, "controller/mem-tunnel/v1")
}

// GuestKey deriva a chave do túnel do texto base64url do segredo do link.
// O canal interno com o hub usa secure.DeriveShareKey e exige a password.
func GuestKey(secret string) []byte {
	return deriveKey(secret, "controller/guest-tunnel/v1")
}

func deriveKey(secret, info string) []byte {
	k, err := hkdf.Key(sha256.New, []byte(secret), nil, info, 32)
	if err != nil {
		panic(err) // só com um tamanho impossível
	}
	return k
}

// Na sala, os dados levam um byte de tipo. O aviso de emparelhamento
// e todos os fins (incluindo as recusas) têm três bytes, seja qual for
// a causa: tipo 0 e um código em big endian. Antes do emparelhamento o
// código é o estado do pedido ROOM (200 ou a recusa). Depois só há estes
// dois fins. Cada mensagem é autenticada pelo canal, nos dois sentidos.
const (
	RoomData    byte = 1
	RoomEnd          = 0
	RoomDropped      = 1
)

func RoomControl(code int) []byte {
	return []byte{0, byte(code >> 8), byte(code)}
}

func RoomCode(m []byte) int {
	if len(m) != 3 || m[0] != 0 {
		return -1
	}
	return int(binary.BigEndian.Uint16(m[1:]))
}
