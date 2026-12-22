// Package mobilecore embrulha o controller-agent para ser usado por uma app
// móvel (Flutter) através de uma casca cgo (ver cmd/controller-mobile).
//
// É o mesmo agent.Server que a app Electron arranca com --serve: abre um
// WebSocket local em 127.0.0.1/ui e, quando a interface manda "link.connect",
// liga-se ao hub pelo relay (ou diretamente). A app Flutter liga-se a esse
// WebSocket tal como o renderer Electron, falando o mesmo protocolo JSON
// (ver app/src/renderer/agent.ts). Assim o telemóvel reaproveita toda a cifra
// (internal/secure) e o multiplexador (internal/link) sem os reescrever.
//
// O núcleo não oferece ficheiros ao Claude (Tools vazio): o telemóvel é só o
// lado da interface. Tudo o que toca em ficheiros, testes ou código corre do
// lado do hub, como já acontece hoje.
package mobilecore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"sync"

	"app/internal/agent"
	"app/internal/hub"
	"app/internal/relay"
	"app/internal/secure"
	"app/internal/tools"
)

// Config são os dados que a app passa para arrancar o núcleo. Pelo menos um de
// HubAddr ou RelayURL tem de estar preenchido, e a Password é obrigatória. Com
// os dois, o núcleo tenta primeiro a ligação direta (a rede local) e, se o hub
// não estiver ao alcance, vai pelo relay.
type Config struct {
	HubAddr  string `json:"hub"`   // host:porta, ligação direta (LAN)
	RelayURL string `json:"relay"` // wss://... , ligação pelo relay

	RelayRoom  string `json:"relay_room"`
	RelayToken string `json:"relay_token"`
	RelayPin   string `json:"relay_pin"`

	Password string `json:"password"` // password do link (deriva a PSK)
	Instance string `json:"instance"` // código da instância (opcional)

	// MachineID e MachineName apresentam este dispositivo ao hub, como
	// máquina sem ferramentas (precisa de Instance). Vazio = não se apresenta.
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`

	// Label distingue este núcleo no registo, que é um só para todos (a app
	// pode estar ligada a vários hubs ao mesmo tempo). Vazio = sem etiqueta.
	Label string `json:"label"`
}

// Core é um núcleo a correr: o WebSocket local e a ligação ao hub.
type Core struct {
	cancel context.CancelFunc
	URL    string // ws://127.0.0.1:porta/ui
	Token  string
}

// Start arranca o núcleo: abre o WebSocket local e prepara o alvo do hub. Não
// liga já ao hub — a interface fá-lo com "link.connect", como no Electron. A
// app deve ligar-se a URL com "?token="+Token.
func Start(cfg Config) (*Core, error) {
	if cfg.Password == "" {
		return nil, errors.New("falta a password do link")
	}
	if cfg.HubAddr == "" && cfg.RelayURL == "" {
		return nil, errors.New("indica o hub (hub) ou o relay (relay)")
	}
	if cfg.Instance != "" && !hub.ValidInstance(cfg.Instance) {
		return nil, errors.New("instância inválida: 8 a 64 letras, dígitos ou hífenes")
	}

	ts, err := tools.New(nil, nil) // o telemóvel não oferece ficheiros ao Claude
	if err != nil {
		return nil, err
	}
	if cfg.MachineID != "" && !hub.ValidInstance(cfg.MachineID) {
		return nil, errors.New("id do dispositivo inválido: 8 a 64 letras, dígitos ou hífenes")
	}
	t := agent.Target{
		HubAddr:  cfg.HubAddr,
		PSK:      secure.DeriveKey(cfg.Password),
		Instance: cfg.Instance,
		Tools:    ts,
		Fallback: true, // só conta com o hub e o relay preenchidos
	}
	if cfg.RelayURL != "" {
		room := cfg.RelayRoom
		if room == "" {
			room = "compilot"
		}
		t.Relay = relay.Options{URL: cfg.RelayURL, Room: room, Token: cfg.RelayToken, Pin: cfg.RelayPin}
	}

	prefix := ""
	if cfg.Label != "" {
		prefix = "[" + cfg.Label + "] "
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &agent.Server{
		Target:          t,
		Log:             log.New(io.MultiWriter(os.Stderr, logRing), prefix, log.LstdFlags|log.Lmsgprefix),
		Ring:            logRing,
		DefaultExecutor: "claude",
	}
	if cfg.MachineID != "" {
		name := cfg.MachineName
		if name == "" {
			name = "Dispositivo móvel"
		}
		s.Machine = &hub.Machine{ID: cfg.MachineID, Name: name, Kind: hub.KindMobile}
	}
	addr, token, err := s.Listen(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	return &Core{cancel: cancel, URL: "ws://" + addr + "/ui", Token: token}, nil
}

// Stop desliga o WebSocket local e a ligação ao hub.
func (c *Core) Stop() {
	if c != nil && c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
}

// logRing guarda o registo também em memória: numa app móvel não há consola
// onde o ler, e é ele que diz porque uma ligação caiu ou demorou a voltar. É
// um só para o processo, para o que se passou antes de trocar de ligação (ou
// de o núcleo recomeçar) continuar à vista.
var logRing = &agent.LogRing{}

// Abaixo: uma fachada de strings para a casca cgo. A app móvel chama apenas
// StartJSON, StopJSON e StopAll. Há um núcleo por hub ligado, e cada um
// conhece-se pelo token que StartJSON devolveu.

var (
	mu    sync.Mutex
	cores = map[string]*Core{}
)

type startResult struct {
	URL   string `json:"url,omitempty"`
	Token string `json:"token,omitempty"`
	Error string `json:"error,omitempty"`
}

// StartJSON arranca o núcleo a partir de uma Config em JSON e devolve um JSON
// com {"url","token"} ou {"error"}. Os que já estiverem a correr continuam.
func StartJSON(configJSON string) string {
	var cfg Config
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		return result(startResult{Error: "configuração ilegível: " + err.Error()})
	}
	c, err := Start(cfg)
	if err != nil {
		return result(startResult{Error: err.Error()})
	}
	mu.Lock()
	cores[c.Token] = c
	mu.Unlock()
	return result(startResult{URL: c.URL, Token: c.Token})
}

// StopJSON para o núcleo com este token, se ainda correr. Os outros continuam.
func StopJSON(token string) {
	mu.Lock()
	defer mu.Unlock()
	if c := cores[token]; c != nil {
		c.Stop()
		delete(cores, token)
	}
}

// StopAll para todos os núcleos. A app chama-o ao arrancar: o sistema pode
// recriar a interface sem matar o processo, e os núcleos da interface anterior
// ficariam ligados ao hub sem ninguém do outro lado.
func StopAll() {
	mu.Lock()
	defer mu.Unlock()
	for token, c := range cores {
		c.Stop()
		delete(cores, token)
	}
}

func result(r startResult) string {
	b, _ := json.Marshal(r)
	return string(b)
}
