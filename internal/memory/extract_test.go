package memory

import (
	"errors"
	"testing"
	"time"
)

const instB = "446924c2-a58f-43df-b448-7ab229407a05"

func TestSessionState(t *testing.T) {
	s := open(t)
	if _, ok, err := s.SessionState(instA, "s1"); ok || err != nil {
		t.Fatalf("sem estado: %v %v", ok, err)
	}
	h := HashMessages([][2]string{{"user", "olá"}, {"assistant", "bom dia"}})
	st := SessionState{Session: "s1", Project: "p1", Cursor: Cursor{Messages: 2, Hash: h}, Baseline: &Cursor{Messages: 2, Hash: h}, Summary: "resumo"}
	if err := s.PutSessionState(instA, st); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.SessionState(instA, "s1")
	if !ok || err != nil || got.Cursor != st.Cursor || got.Baseline == nil || *got.Baseline != *st.Baseline || got.Summary != "resumo" {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	// Outra instância não vê o estado desta.
	if _, ok, _ := s.SessionState(instB, "s1"); ok {
		t.Fatal("estado visto noutra instância")
	}
	s.PutSessionState(instA, SessionState{Session: "fork-abc", Project: "p1"})
	all, _ := s.SessionStates(instA)
	if len(all) != 2 {
		t.Fatalf("%+v", all)
	}
	if err := s.DeleteSessionState(instA, "s1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.SessionState(instA, "s1"); ok {
		t.Fatal("estado apagado")
	}
	if err := s.DeleteSessionState(instA, "s1"); err != nil {
		t.Fatal("apagar duas vezes não é erro")
	}
	for _, bad := range []string{"", "../x", `a\b`, "a.b"} {
		if err := s.PutSessionState(instA, SessionState{Session: bad}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestHashMessages(t *testing.T) {
	a := HashMessages([][2]string{{"user", "ab"}, {"assistant", "c"}})
	b := HashMessages([][2]string{{"user", "a"}, {"assistant", "bc"}})
	if a == b {
		t.Fatal("fronteiras diferentes deram o mesmo hash")
	}
	if HashMessages(nil) == a || HashMessages([][2]string{{"user", "ab"}, {"assistant", "c"}}) != a {
		t.Fatal("hash instável")
	}
}

func TestExtractConfig(t *testing.T) {
	s := open(t)
	clock := time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local)
	s.now = func() time.Time { return clock }
	c, err := s.ExtractConfig(instA)
	if err != nil || c != DefaultExtractConfig() || c.Enabled {
		t.Fatalf("omissão: %+v %v", c, err)
	}
	c.Enabled, c.Engine, c.CodexModel = true, ExtractAuto, "gpt-x"
	got, on, err := s.SetExtractConfig(instA, c)
	if err != nil || !on || !got.EnabledAt.Equal(clock) {
		t.Fatalf("ligar: %+v %v %v", got, on, err)
	}
	// Gravar de novo, ligada, não muda EnabledAt nem diz que acabou de ligar.
	clock = clock.Add(time.Hour)
	got, on, _ = s.SetExtractConfig(instA, got)
	if on || !got.EnabledAt.Equal(clock.Add(-time.Hour)) {
		t.Fatalf("regravar: %+v %v", got, on)
	}
	if r, _ := s.ExtractConfig(instA); r.Engine != ExtractAuto || r.CodexModel != "gpt-x" || !r.Enabled {
		t.Fatalf("%+v", r)
	}
	// A outra instância continua com as de omissão.
	if r, _ := s.ExtractConfig(instB); r.Enabled {
		t.Fatal("definições partilhadas entre instâncias")
	}
	for name, bad := range map[string]ExtractConfig{
		"motor":  {Engine: "gemini", Threshold: 90, Daily: 40},
		"pct 0":  {Engine: ExtractClaude, Threshold: 0, Daily: 40},
		"pct":    {Engine: ExtractClaude, Threshold: 101, Daily: 40},
		"limite": {Engine: ExtractClaude, Threshold: 90, Daily: -1},
	} {
		if _, _, err := s.SetExtractConfig(instA, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.ExtractConfig(""); !errors.Is(err, ErrNoInstance) {
		t.Fatal("sem instância")
	}
}

func TestUsageToday(t *testing.T) {
	s := open(t)
	clock := time.Date(2026, 12, 17, 23, 0, 0, 0, time.Local)
	s.now = func() time.Time { return clock }
	s.AddUsage(instA, 1, 60)
	u, _ := s.AddUsage(instA, 1, 30)
	if u.Runs != 2 || u.KB != 90 || u.Day != "2026-12-17" {
		t.Fatalf("%+v", u)
	}
	if u, _ := s.UsageToday(instB); u.Runs != 0 {
		t.Fatal("uso partilhado entre instâncias")
	}
	clock = clock.Add(2 * time.Hour) // passou a meia-noite
	if u, _ := s.UsageToday(instA); u.Runs != 0 || u.Day != "2026-12-18" {
		t.Fatalf("dia novo: %+v", u)
	}
}
