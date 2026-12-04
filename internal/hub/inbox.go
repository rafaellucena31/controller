package hub

import (
	"encoding/json"
	"errors"
	"io"
	"sync"
)

// ErrInboxClosed diz que o turno já não aceita mensagens: ainda não arrancou,
// já deu o resultado ou acabou. A interface põe então a mensagem na fila.
var ErrInboxClosed = errors.New("o pedido em curso já não aceita mensagens")

// Inbox leva ao turno em curso as mensagens que o utilizador envia enquanto ele
// corre. Vão pelo stdin do Claude (stream-json): o Claude lê-as na pausa
// seguinte (entre ferramentas) ou, se já estiver só a escrever, trata-as a
// seguir, no mesmo processo. Depois do primeiro resultado o stdin fecha; o que
// já lá foi escrito ainda é tratado.
type Inbox struct {
	mu   sync.Mutex
	w    io.WriteCloser
	done bool // fechado de vez: um open atrasado fecha logo o stdin
}

// open passa a aceitar mensagens, escritas em w.
func (b *Inbox) open(w io.WriteCloser) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		w.Close() // o turno já deu o resultado: o Claude não pode ficar à espera
		return
	}
	b.w = w
}

// Close deixa de aceitar mensagens e fecha o stdin. Pode ser chamado várias vezes.
func (b *Inbox) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.done = true
	if b.w != nil {
		b.w.Close()
		b.w = nil
	}
}

// Send escreve uma mensagem do utilizador, ou devolve ErrInboxClosed.
func (b *Inbox) Send(prompt string, atts []Attachment) error {
	msg, err := userMessage(prompt, atts)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.w == nil {
		return ErrInboxClosed
	}
	if _, err := b.w.Write(msg); err != nil {
		b.w.Close()
		b.w = nil
		return ErrInboxClosed
	}
	return nil
}

// userMessage é uma linha stream-json com o pedido e os anexos.
func userMessage(prompt string, atts []Attachment) ([]byte, error) {
	return userMessageID(prompt, atts, "")
}

// userMessageID é userMessage com um uuid: com --replay-user-messages o Claude
// repete a mensagem no stdout com o mesmo uuid, e é assim que o hub a reconhece.
func userMessageID(prompt string, atts []Attachment, uuid string) ([]byte, error) {
	blocks, err := attachmentBlocks(atts)
	if err != nil {
		return nil, err
	}
	blocks = append(blocks, map[string]any{"type": "text", "text": prompt})
	m := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": blocks}}
	if uuid != "" {
		m["uuid"] = uuid
	}
	msg, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return append(msg, '\n'), nil
}
