package hub

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// O uso das contas do Claude e do Codex que o hub usa, tal como cada motor o
// reporta: o Claude num evento rate_limit_event de cada turno, o Codex no
// registo da conversa (rate_limits). O hub guarda o último valor visto, sem
// chamadas extra; quem o mostra diz quando foi visto.

// AccountWindow é uma janela de uso (por exemplo a de 5 horas ou a semanal).
type AccountWindow struct {
	Name     string    `json:"name"` // five_hour, seven_day, ...
	Used     float64   `json:"used"` // percentagem usada (0 a 100)
	ResetsAt time.Time `json:"resets_at,omitzero"`
}

// AccountUsage é o último uso visto de uma conta.
type AccountUsage struct {
	Engine  string          `json:"engine"` // claude ou codex
	Plan    string          `json:"plan,omitempty"`
	Status  string          `json:"status,omitempty"` // allowed, rejected, ... (o que o motor diz)
	Windows []AccountWindow `json:"windows"`
	Seen    time.Time       `json:"seen"`
}

// Max é a maior percentagem usada entre as janelas.
func (a AccountUsage) Max() float64 {
	m := 0.0
	for _, w := range a.Windows {
		m = max(m, w.Used)
	}
	return m
}

type accounts struct {
	mu   sync.Mutex
	path string
	data map[string]AccountUsage
	now  func() time.Time
}

func newAccounts(path string) *accounts {
	a := &accounts{path: path, data: map[string]AccountUsage{}, now: time.Now}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &a.data)
	}
	return a
}

// list devolve o uso das contas que já foram vistas, por ordem de motor.
func (a *accounts) list() []AccountUsage {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []AccountUsage{}
	for _, u := range a.data {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Engine < out[j].Engine })
	return out
}

func (a *accounts) get(engine string) (AccountUsage, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	u, ok := a.data[engine]
	return u, ok
}

func (a *accounts) put(u AccountUsage) {
	u.Seen = a.now()
	a.mu.Lock()
	a.data[u.Engine] = u
	b, _ := json.MarshalIndent(a.data, "", "  ")
	a.mu.Unlock()
	if a.path == "" {
		return
	}
	tmp := a.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, a.path)
	}
}

// seeClaude lê um evento do Claude Code; só interessa o rate_limit_event.
func (a *accounts) seeClaude(ev []byte) {
	if a == nil || !bytes.Contains(ev, []byte(`"rate_limit_event"`)) {
		return
	}
	var e struct {
		Type string `json:"type"`
		Info struct {
			Status      string  `json:"status"`
			Type        string  `json:"rateLimitType"`
			Utilization float64 `json:"utilization"`
			ResetsAt    int64   `json:"resetsAt"`
			Windows     map[string]struct {
				Utilization float64 `json:"utilization"`
				ResetsAt    int64   `json:"resetsAt"`
			} `json:"unifiedWindows"`
		} `json:"rate_limit_info"`
	}
	if json.Unmarshal(ev, &e) != nil || e.Type != "rate_limit_event" {
		return
	}
	u := AccountUsage{Engine: EngineClaude, Status: e.Info.Status}
	for name, w := range e.Info.Windows {
		u.Windows = append(u.Windows, AccountWindow{Name: name, Used: pct(w.Utilization), ResetsAt: unixTime(w.ResetsAt)})
	}
	if len(u.Windows) == 0 && e.Info.Type != "" {
		u.Windows = append(u.Windows, AccountWindow{Name: e.Info.Type, Used: pct(e.Info.Utilization), ResetsAt: unixTime(e.Info.ResetsAt)})
	}
	sort.Slice(u.Windows, func(i, j int) bool { return u.Windows[i].Name < u.Windows[j].Name })
	// Um evento sem janelas não apaga o que já se sabia delas.
	if len(u.Windows) == 0 {
		if prev, ok := a.get(EngineClaude); ok {
			u.Windows = prev.Windows
		}
	}
	a.put(u)
}

// pct passa a percentagem: o Claude Code dá a utilização entre 0 e 1.
func pct(v float64) float64 {
	if v <= 1 {
		v *= 100
	}
	return float64(int(v*10+0.5)) / 10
}

func unixTime(s int64) time.Time {
	if s <= 0 {
		return time.Time{}
	}
	return time.Unix(s, 0)
}

// codexHome é a pasta do Codex CLI (CODEX_HOME, ou ~/.codex).
func codexHome() string {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex")
}

func codexLog(thread string) string {
	if !codexThreadRe.MatchString(thread) {
		return ""
	}
	files, _ := filepath.Glob(filepath.Join(codexHome(), "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if len(files) == 0 {
		return ""
	}
	sort.Strings(files)
	return files[len(files)-1]
}

// seeCodexThread lê o último rate_limits do registo da conversa do Codex.
func (a *accounts) seeCodexThread(thread string) {
	if a == nil {
		return
	}
	path := codexLog(thread)
	if path == "" {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	var last []byte
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"rate_limits"`)) {
			last = append(last[:0], line...)
		}
		if err != nil {
			break
		}
	}
	if last == nil {
		return
	}
	type window struct {
		Used     float64 `json:"used_percent"`
		Minutes  int     `json:"window_minutes"`
		ResetsAt int64   `json:"resets_at"`
	}
	var e struct {
		Payload struct {
			Limits *struct {
				Primary   *window `json:"primary"`
				Secondary *window `json:"secondary"`
				Plan      string  `json:"plan_type"`
				Reached   *string `json:"rate_limit_reached_type"`
			} `json:"rate_limits"`
		} `json:"payload"`
	}
	if json.Unmarshal(last, &e) != nil || e.Payload.Limits == nil {
		return
	}
	l := e.Payload.Limits
	u := AccountUsage{Engine: EngineCodex, Plan: l.Plan, Status: "allowed"}
	if l.Reached != nil && *l.Reached != "" {
		u.Status = "rejected"
	}
	for _, w := range []*window{l.Primary, l.Secondary} {
		if w != nil {
			u.Windows = append(u.Windows, AccountWindow{Name: windowName(w.Minutes), Used: w.Used, ResetsAt: unixTime(w.ResetsAt)})
		}
	}
	a.put(u)
}

// windowName dá às janelas do Codex os nomes que o Claude usa.
func windowName(minutes int) string {
	switch minutes {
	case 300:
		return "five_hour"
	case 10080:
		return "seven_day"
	}
	return fmt.Sprintf("%d_min", minutes)
}
