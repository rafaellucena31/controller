package memory

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Fase 2: o que o hub guarda para ler as conversas e tirar delas a memória
// que o modelo se esqueceu de guardar. Tudo por instância:
//
//	instances/<k>/sessions/<conversa>.json   estado de cada conversa
//	instances/<k>/extract.json               definições
//	instances/<k>/usage.json                 execuções de hoje

// Cursor diz até onde uma conversa já foi lida: as primeiras Messages
// mensagens de texto, e o hash delas (se a conversa for reescrita, o hash
// deixa de bater e a conversa é lida de novo).
type Cursor struct {
	Messages int    `json:"messages"`
	Hash     string `json:"hash,omitempty"`
}

// SessionState é o estado da leitura de uma conversa.
type SessionState struct {
	Session string `json:"session"`
	Project string `json:"project"`
	// Cursor é o que a extração automática já leu.
	Cursor Cursor `json:"cursor"`
	// Baseline é o fim da conversa quando a extração foi ligada: o que está
	// antes é passado, que só o botão «Processar conversas anteriores» lê
	// (Past é até onde já leu). nil = a conversa nasceu depois.
	Baseline *Cursor `json:"baseline,omitempty"`
	Past     Cursor  `json:"past"`
	// PastSummary é o resumo do passado até Past (o botão lê-o à parte).
	PastSummary string `json:"past_summary,omitempty"`
	// Summary é o resumo da conversa até ao cursor.
	Summary   string    `json:"summary,omitempty"`
	Engine    string    `json:"engine,omitempty"` // quem leu da última vez: claude ou codex
	LastRun   time.Time `json:"last_run,omitzero"`
	Failures  int       `json:"failures,omitempty"`
	NextTry   time.Time `json:"next_try,omitzero"`
	LastError string    `json:"last_error,omitempty"`
}

// HashMessages é o hash de uma lista de mensagens (papel e texto de cada uma).
func HashMessages(msgs [][2]string) string {
	h := sha256.New()
	var n [8]byte
	for _, m := range msgs {
		for _, part := range m {
			binary.BigEndian.PutUint64(n[:], uint64(len(part)))
			h.Write(n[:])
			h.Write([]byte(part))
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// sessionRE são os ids de conversa aceites: os do Claude Code e do hub (uuid)
// e os provisórios dos forks.
var sessionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,79}$`)

func (s *Store) stateFile(key, session string) (string, error) {
	if !sessionRE.MatchString(session) {
		return "", fmt.Errorf("%w: conversa inválida", ErrInvalid)
	}
	return filepath.Join(s.root, "instances", key, "sessions", session+".json"), nil
}

// SessionState lê o estado de uma conversa (ok = false se ainda não tem).
func (s *Store) SessionState(inst, session string) (SessionState, bool, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return SessionState{}, false, err
	}
	defer unlock()
	return s.sessionStateLocked(key, session)
}

func (s *Store) sessionStateLocked(key, session string) (SessionState, bool, error) {
	p, err := s.stateFile(key, session)
	if err != nil {
		return SessionState{}, false, err
	}
	b, err := readFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return SessionState{}, false, nil
	}
	if err != nil {
		return SessionState{}, false, err
	}
	var st SessionState
	if err := json.Unmarshal(b, &st); err != nil {
		return SessionState{}, false, fmt.Errorf("estado da conversa %s ilegível: %w", session, err)
	}
	return st, true, nil
}

// PutSessionState grava o estado de uma conversa.
func (s *Store) PutSessionState(inst string, st SessionState) error {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := s.stateFile(key, st.Session)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	return writeAtomic(filepath.Join(s.root, "tmp"), p, b)
}

// DeleteSessionState esquece o estado de uma conversa (a conversa foi apagada).
func (s *Store) DeleteSessionState(inst, session string) error {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := s.stateFile(key, session)
	if err != nil {
		return err
	}
	if err := removeFile(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// SessionStates lê o estado de todas as conversas da instância.
func (s *Store) SessionStates(inst string) ([]SessionState, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return nil, err
	}
	defer unlock()
	ents, err := os.ReadDir(filepath.Join(s.root, "instances", key, "sessions"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []SessionState
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		if st, ok, err := s.sessionStateLocked(key, id); err == nil && ok {
			out = append(out, st)
		}
	}
	return out, nil
}

// ------------------------------------------------------------ definições

// Quem lê as conversas.
const (
	ExtractClaude = "claude" // só o Claude
	ExtractSplit  = "split"  // cada motor as suas conversas
	ExtractCodex  = "codex"  // só o Codex
	ExtractAuto   = "auto"   // o Claude, e o Codex quando o Claude passar de Threshold %
)

// ExtractConfig são as definições da extração de uma instância.
type ExtractConfig struct {
	Enabled      bool   `json:"enabled"`
	Engine       string `json:"engine"`
	Threshold    int    `json:"threshold"`
	ClaudeModel  string `json:"claude_model,omitempty"`
	ClaudeEffort string `json:"claude_effort,omitempty"`
	CodexModel   string `json:"codex_model,omitempty"`
	CodexEffort  string `json:"codex_effort,omitempty"`
	// Past* são o modelo e o esforço de «Processar conversas anteriores»
	// (o motor é escolhido da mesma maneira). Vazio = os de cima.
	PastClaudeModel  string `json:"past_claude_model,omitempty"`
	PastClaudeEffort string `json:"past_claude_effort,omitempty"`
	PastCodexModel   string `json:"past_codex_model,omitempty"`
	PastCodexEffort  string `json:"past_codex_effort,omitempty"`
	Daily            int    `json:"daily"`

	AutoAcceptConnector bool `json:"auto_accept_connector"`
	AutoAcceptExtract   bool `json:"auto_accept_extract"`
	// EnabledAt é quando foi ligada pela última vez (o hub marca aí a linha
	// de base das conversas que já existiam).
	EnabledAt time.Time `json:"enabled_at,omitzero"`
}

// DefaultExtractConfig são as definições sugeridas. Ler uma conversa é
// juízo (o que é durável) e cópia exata (a citação), não raciocínio longo:
// um modelo do meio com esforço médio chega, e 40 leituras por dia não pesam
// na conta. Testado numa conversa real: Sonnet/medium em 13 s, gpt-6.2-sol/
// medium em 27 s, as duas com todas as citações certas.
//
// Nas conversas anteriores o texto é muito e por omissão tudo vai para «Por rever»:
// esforço baixo. Testado em conversas reais, deu as mesmas notas e citações
// que o médio.
func DefaultExtractConfig() ExtractConfig {
	return ExtractConfig{Engine: ExtractClaude, Threshold: 90, Daily: 150,
		ClaudeModel: "sonnet", ClaudeEffort: "medium",
		CodexModel: "gpt-6.2-sol", CodexEffort: "medium",
		PastClaudeModel: "sonnet", PastClaudeEffort: "low",
		PastCodexModel: "gpt-6.2-sol", PastCodexEffort: "low"}
}

// Validate confere o que não depende do hub (os modelos e os esforços são
// conferidos lá, com as listas de cada motor).
func (c ExtractConfig) Validate() error {
	switch c.Engine {
	case ExtractClaude, ExtractSplit, ExtractCodex, ExtractAuto:
	default:
		return fmt.Errorf("%w: quem lê as conversas tem de ser claude, split, codex ou auto", ErrInvalid)
	}
	if c.Threshold < 1 || c.Threshold > 100 {
		return fmt.Errorf("%w: a percentagem tem de estar entre 1 e 100", ErrInvalid)
	}
	if c.Daily < 0 || c.Daily > 500 {
		return fmt.Errorf("%w: o limite diário tem de estar entre 0 e 500", ErrInvalid)
	}
	return nil
}

// ExtractConfig lê as definições da instância (as de omissão, se não as tem).
func (s *Store) ExtractConfig(inst string) (ExtractConfig, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return ExtractConfig{}, err
	}
	defer unlock()
	return s.extractConfigLocked(key)
}

func (s *Store) extractConfigLocked(key string) (ExtractConfig, error) {
	c := DefaultExtractConfig()
	b, err := readFile(filepath.Join(s.root, "instances", key, "extract.json"))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return DefaultExtractConfig(), fmt.Errorf("definições da extração ilegíveis: %w", err)
	}
	return c, nil
}

// SetExtractConfig grava as definições; devolve-as como ficaram (EnabledAt
// muda quando passam de desligadas a ligadas) e se acabaram de ser ligadas.
func (s *Store) SetExtractConfig(inst string, c ExtractConfig) (ExtractConfig, bool, error) {
	if err := c.Validate(); err != nil {
		return ExtractConfig{}, false, err
	}
	key, unlock, err := s.lock(inst)
	if err != nil {
		return ExtractConfig{}, false, err
	}
	defer unlock()
	prev, err := s.extractConfigLocked(key)
	if err != nil {
		return ExtractConfig{}, false, err
	}
	turnedOn := c.Enabled && !prev.Enabled
	c.EnabledAt = prev.EnabledAt
	if turnedOn {
		c.EnabledAt = s.now()
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	if err := writeAtomic(filepath.Join(s.root, "tmp"), filepath.Join(s.root, "instances", key, "extract.json"), b); err != nil {
		return ExtractConfig{}, false, err
	}
	return c, turnedOn, nil
}

// ------------------------------------------------------------ uso diário

// DayUsage é o que a extração gastou num dia (hora local do hub).
type DayUsage struct {
	Day  string `json:"day"`
	Runs int    `json:"runs"`
	KB   int    `json:"kb"`
}

func (s *Store) today() string { return s.now().Local().Format("2006-01-02") }

// UsageToday é o uso de hoje (zero num dia novo).
func (s *Store) UsageToday(inst string) (DayUsage, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return DayUsage{}, err
	}
	defer unlock()
	return s.usageLocked(key)
}

func (s *Store) usageLocked(key string) (DayUsage, error) {
	u := DayUsage{Day: s.today()}
	b, err := readFile(filepath.Join(s.root, "instances", key, "usage.json"))
	if errors.Is(err, os.ErrNotExist) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	var got DayUsage
	if json.Unmarshal(b, &got) == nil && got.Day == u.Day {
		return got, nil
	}
	return u, nil
}

// AddUsage soma uma execução (e os KB lidos) ao uso de hoje.
func (s *Store) AddUsage(inst string, runs, kb int) (DayUsage, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return DayUsage{}, err
	}
	defer unlock()
	u, err := s.usageLocked(key)
	if err != nil {
		return u, err
	}
	u.Runs += runs
	u.KB += kb
	b, _ := json.Marshal(u)
	return u, writeAtomic(filepath.Join(s.root, "tmp"), filepath.Join(s.root, "instances", key, "usage.json"), b)
}

// ForPast são as definições com o modelo e o esforço de «Processar conversas
// anteriores» no lugar dos de todos os dias (os que estiverem escolhidos).
func (c ExtractConfig) ForPast() ExtractConfig {
	if c.PastClaudeModel != "" {
		c.ClaudeModel = c.PastClaudeModel
	}
	if c.PastClaudeEffort != "" {
		c.ClaudeEffort = c.PastClaudeEffort
	}
	if c.PastCodexModel != "" {
		c.CodexModel = c.PastCodexModel
	}
	if c.PastCodexEffort != "" {
		c.CodexEffort = c.PastCodexEffort
	}
	return c
}
