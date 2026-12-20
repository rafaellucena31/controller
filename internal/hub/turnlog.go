package hub

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// O diário dos pedidos: o que ficou de cada chat.send depois de o hub já não o
// ter em memória (acabou há mais de finishedKeep, ou o hub parou a meio).
// Serve a quem perdeu a ligação a meio de um pedido:
//
//	chat.send {key}  ──►  diário: running ──► done | failed
//	                      (o hub parou com ele a correr: interrupted)
//	chat.lookup {key | turn}  ──►  o estado, a conversa e o "turn"
//
// Com a chave, quem pediu sabe se o pedido chegou ao hub (e não o repete), se
// acabou (relê a conversa) ou se foi interrompido (pede para continuar).

const (
	turnLogKeep = 7 * 24 * time.Hour
	turnLogMax  = 2000
	maxTurnKey  = 64
)

// Os estados de um pedido em chat.lookup e no "last" de chat.attach.
const (
	TurnNone        = "none" // o hub não sabe deste pedido
	TurnRunning     = "running"
	TurnDone        = "done"
	TurnFailed      = "failed"
	TurnInterrupted = "interrupted" // o hub parou com o pedido a correr
)

// turnEntry é um pedido no diário.
type turnEntry struct {
	Turn string `json:"turn"`
	// Key é a chave que o cliente deu ao pedido, para o reencontrar sem ter
	// chegado a saber o "turn".
	Key      string    `json:"key,omitempty"`
	Session  string    `json:"session"`
	Instance string    `json:"instance,omitempty"`
	Started  time.Time `json:"started"`
	State    string    `json:"state"`
	Error    string    `json:"error,omitempty"`
}

type turnLog struct {
	path string
	logf func(string, ...any)
	now  func() time.Time
	mu   sync.Mutex
	list []turnEntry
}

// openTurnLog lê o diário. Os pedidos que ficaram «a correr» são de um hub
// que parou a meio deles: passam a interrompidos.
func openTurnLog(path string, logf func(string, ...any)) *turnLog {
	l := &turnLog{path: path, logf: logf, now: time.Now}
	b, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logf("diário dos pedidos: %v", err)
		}
		return l
	}
	if err := json.Unmarshal(b, &l.list); err != nil {
		logf("diário dos pedidos ilegível (recomeça vazio): %v", err)
		l.list = nil
		return l
	}
	cut := false
	for i := range l.list {
		if l.list[i].State == TurnRunning {
			l.list[i].State, cut = TurnInterrupted, true
		}
	}
	if cut {
		l.saveLocked()
	}
	return l
}

// validTurnKey: letras, dígitos e hífenes, como os outros ids.
func validTurnKey(k string) bool {
	if len(k) < 8 || len(k) > maxTurnKey {
		return false
	}
	for _, c := range k {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func (l *turnLog) saveLocked() {
	// Saem os mais antigos: pelo prazo e pelo número.
	old := l.now().Add(-turnLogKeep)
	keep := l.list[:0]
	for _, e := range l.list {
		if e.State == TurnRunning || e.Started.After(old) {
			keep = append(keep, e)
		}
	}
	if n := len(keep) - turnLogMax; n > 0 {
		keep = keep[n:]
	}
	l.list = append([]turnEntry(nil), keep...)
	b, err := json.Marshal(l.list)
	if err == nil {
		tmp := l.path + ".tmp"
		if err = os.MkdirAll(filepath.Dir(l.path), 0o700); err == nil {
			if err = os.WriteFile(tmp, b, 0o600); err == nil {
				err = os.Rename(tmp, l.path)
			}
		}
	}
	if err != nil {
		l.logf("diário dos pedidos: %v", err)
	}
}

// begin regista um pedido que começou.
func (l *turnLog) begin(r *turnRun) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, turnEntry{Turn: r.id, Key: r.key, Session: r.session, Instance: r.instance, Started: r.started, State: TurnRunning})
	l.saveLocked()
}

// end fecha um pedido: session é a conversa em que ficou (num fork é outra).
func (l *turnLog) end(r *turnRun, session string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.list) - 1; i >= 0; i-- {
		e := &l.list[i]
		if e.Turn != r.id {
			continue
		}
		e.State = TurnDone
		if err != nil {
			e.State, e.Error = TurnFailed, err.Error()
		}
		if session != "" {
			e.Session = session
		}
		l.saveLocked()
		return
	}
}

// find procura um pedido da instância pela chave ou pelo turn.
func (l *turnLog) find(inst, key, turn string) (turnEntry, bool) {
	if key == "" && turn == "" {
		return turnEntry{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.list) - 1; i >= 0; i-- {
		e := l.list[i]
		if e.Instance == inst && (key != "" && e.Key == key || turn != "" && e.Turn == turn) {
			return e, true
		}
	}
	return turnEntry{}, false
}

// LookupResult é a resposta de chat.lookup.
type LookupResult struct {
	// State: none, running (retoma-se com chat.attach), done, failed ou
	// interrupted.
	State   string `json:"state"`
	Session string `json:"session,omitempty"`
	Turn    string `json:"turn,omitempty"`
	Error   string `json:"error,omitempty"`
}

// chatLookup diz o que foi feito de um pedido, pela chave que o cliente lhe
// deu em chat.send ou pelo "turn".
func (h *Hub) chatLookup(inst string, data []byte) ([]byte, error) {
	var req struct {
		Key  string `json:"key"`
		Turn string `json:"turn"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if req.Key == "" && req.Turn == "" {
		return nil, errors.New("falta a chave ou o turn do pedido")
	}
	e, ok := h.turns.find(inst, req.Key, req.Turn)
	if !ok {
		return reply(LookupResult{State: TurnNone})
	}
	return reply(LookupResult{State: e.State, Session: e.Session, Turn: e.Turn, Error: e.Error})
}

// checkTurnKey valida a chave de um chat.send e recusa um pedido repetido: o
// mesmo pedido não corre duas vezes só porque quem o fez não soube da primeira.
func (h *Hub) checkTurnKey(inst, key string) error {
	if key == "" {
		return nil
	}
	if !validTurnKey(key) {
		return errors.New("chave do pedido inválida: 8 a 64 letras, dígitos ou hífenes")
	}
	if _, ok := h.turns.find(inst, key, ""); ok {
		return errTurnRepeated
	}
	return nil
}

var errTurnRepeated = errors.New("pedido repetido: o hub já o recebeu")
