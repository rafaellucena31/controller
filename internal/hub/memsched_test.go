package hub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rafaellucena31/controller/internal/memory"
)

// schedFixture: memória com extração ligada na instância A, relógio falso
// (meia hora à frente: as conversas estão paradas) e um leitor falso.
type schedFixture struct {
	*memFixture
	home  string
	clock time.Time
	jobs  []extractJob
	fail  error
}

func newSchedFixture(t *testing.T) *schedFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	f := &schedFixture{memFixture: newMemFixture(t), home: home, clock: time.Now().Add(30 * time.Minute)}
	f.h.cfg.MemoryExtract = true
	f.h.extract.now = func() time.Time { return f.clock }
	f.h.extract.run = func(_ context.Context, job extractJob) error {
		f.jobs = append(f.jobs, job)
		if f.fail != nil {
			return f.fail
		}
		// Como o leitor verdadeiro: resumo novo e o cursor no fim do bocado.
		st := job.State
		st.Summary = fmt.Sprintf("resumo até %d", job.To)
		st.Cursor = cursorAt(job.Msgs, job.To)
		return f.mem.PutSessionState(job.Inst, st)
	}
	c := memory.DefaultExtractConfig()
	c.Enabled = true
	if _, _, err := f.mem.SetExtractConfig(memInstA, c); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *schedFixture) tick() (extractJob, bool) {
	n := len(f.jobs)
	f.h.extractTick(context.Background())
	if len(f.jobs) == n {
		return extractJob{}, false
	}
	return f.jobs[len(f.jobs)-1], true
}

func TestExtractPick(t *testing.T) {
	f := newSchedFixture(t)
	// Sem mensagens: nada a ler.
	if _, ok := f.tick(); ok {
		t.Fatal("leu conversas vazias")
	}
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b", "c", "d")

	// Conversa ativa há menos de 20 minutos: espera.
	real := f.clock
	f.clock = time.Now().Add(5 * time.Minute)
	if _, ok := f.tick(); ok {
		t.Fatal("leu uma conversa ativa")
	}
	f.clock = real

	// Hub ocupado: espera.
	f.h.mu.Lock()
	f.h.running["outra"] = runningTurn{}
	f.h.mu.Unlock()
	if _, ok := f.tick(); ok {
		t.Fatal("leu com o hub ocupado")
	}
	f.h.mu.Lock()
	delete(f.h.running, "outra")
	f.h.mu.Unlock()

	// Uma conversa sem estado (nasceu depois de ligar) lê-se desde o início.
	job, ok := f.tick()
	if !ok || job.Session.ID != "s-gel" || job.From != 0 || len(job.Msgs) != 4 || job.Reread || job.Inst != memInstA {
		t.Fatalf("%+v %v", job, ok)
	}
	if u, _ := f.mem.UsageToday(memInstA); u.Runs != 1 {
		t.Fatalf("uso: %+v", u)
	}
	// Lida até ao fim: só volta com pelo menos 2 mensagens novas.
	if _, ok := f.tick(); ok {
		t.Fatal("leu sem mensagens novas")
	}
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b", "c", "d", "e")
	if _, ok := f.tick(); ok {
		t.Fatal("leu com uma só mensagem nova")
	}
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b", "c", "d", "e", "f")
	if job, ok := f.tick(); !ok || job.From != 4 || job.Reread {
		t.Fatalf("mensagens novas: %+v %v", job, ok)
	}
	// Conversa reescrita: o hash não bate e lê-se de novo desde o início.
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "A", "b", "c", "d", "e", "f", "g", "h")
	if job, ok := f.tick(); !ok || job.From != 0 || !job.Reread {
		t.Fatalf("reescrita: %+v %v", job, ok)
	}

	// Limite diário: parou.
	c, _ := f.mem.ExtractConfig(memInstA)
	c.Daily = 4
	f.mem.SetExtractConfig(memInstA, c)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "A", "b", "c", "d", "e", "f", "g", "h", "i", "j")
	if _, ok := f.tick(); !ok {
		t.Fatal("a 4.ª execução devia correr")
	}
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "A", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l")
	if _, ok := f.tick(); ok {
		t.Fatal("passou o limite diário")
	}
	// Desligada: nada.
	c.Daily, c.Enabled = 40, false
	f.mem.SetExtractConfig(memInstA, c)
	if _, ok := f.tick(); ok {
		t.Fatal("leu com a extração desligada")
	}
	// Sem --memory-extract: nada, mesmo ligada.
	c.Enabled = true
	f.mem.SetExtractConfig(memInstA, c)
	f.h.cfg.MemoryExtract = false
	if _, ok := f.tick(); ok {
		t.Fatal("leu sem --memory-extract")
	}
}

func TestExtractPickOldestAndInstances(t *testing.T) {
	f := newSchedFixture(t)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b")
	writeTranscript(t, f.home, f.quote.Dir, "s-quote", "x", "y")
	writeTranscript(t, f.home, f.alheio.Dir, "s-alheio", "w", "z") // instância B, desligada
	// O QUOTE está parado há mais tempo.
	old := time.Now().Add(-2 * time.Hour)
	setActivity(t, f, f.quote, "s-quote", old)
	if job, ok := f.tick(); !ok || job.Session.ID != "s-quote" {
		t.Fatalf("%+v", job)
	}
	if job, ok := f.tick(); !ok || job.Session.ID != "s-gel" {
		t.Fatalf("%+v", job)
	}
	if job, ok := f.tick(); ok {
		t.Fatalf("instância B desligada: %+v", job)
	}
}

// setActivity põe a última atividade de uma conversa no passado (índice e ficheiro).
func setActivity(t *testing.T, f *schedFixture, p Project, id string, at time.Time) {
	t.Helper()
	f.st.mu.Lock()
	for i := range f.st.data.Sessions {
		if f.st.data.Sessions[i].ID == id {
			f.st.data.Sessions[i].Updated = at
		}
	}
	f.st.save()
	f.st.mu.Unlock()
	if err := chtimes(f.home, p.Dir, id, at); err != nil {
		t.Fatal(err)
	}
}

func TestExtractForkStart(t *testing.T) {
	f := newSchedFixture(t)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b", "c", "d")
	// Um fork novo (com ForkAt) começa onde a original estava.
	f.st.TouchSession("s-fork", f.gel.ID, "fork")
	f.st.SetSessionFork("s-fork", memInstA, "s-gel", 4)
	writeTranscript(t, f.home, f.gel.Dir, "s-fork", "a", "b", "c", "d", "e", "f")
	s, p, _ := f.st.SessionIn("s-fork", memInstA)
	job, ok := f.h.jobFor(memInstA, p, s, f.clock, false)
	if !ok || job.From != 4 {
		t.Fatalf("fork: %+v %v", job, ok)
	}
	// Um fork antigo (sem ForkAt): o prefixo comum com uma conversa anterior.
	time.Sleep(5 * time.Millisecond)
	f.st.TouchSession("s-velho", f.gel.ID, "fork antigo")
	writeTranscript(t, f.home, f.gel.Dir, "s-velho", "a", "b", "c", "X", "Y")
	s, p, _ = f.st.SessionIn("s-velho", memInstA)
	if job, ok := f.h.jobFor(memInstA, p, s, f.clock, false); !ok || job.From != 3 {
		t.Fatalf("fork antigo: %+v %v", job, ok)
	}
	// Uma conversa que só partilha a primeira mensagem não é um fork.
	time.Sleep(5 * time.Millisecond)
	f.st.TouchSession("s-outra", f.gel.ID, "outra")
	writeTranscript(t, f.home, f.gel.Dir, "s-outra", "a", "Z", "W")
	s, p, _ = f.st.SessionIn("s-outra", memInstA)
	if job, ok := f.h.jobFor(memInstA, p, s, f.clock, false); !ok || job.From != 0 {
		t.Fatalf("não é fork: %+v %v", job, ok)
	}
}

func TestExtractFailureBackoff(t *testing.T) {
	f := newSchedFixture(t)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b")
	f.fail = errors.New("o Claude não respondeu")
	if _, ok := f.tick(); !ok {
		t.Fatal("não leu")
	}
	st, ok, _ := f.mem.SessionState(memInstA, "s-gel")
	if !ok || st.Failures != 1 || !st.NextTry.Equal(f.clock.Add(5*time.Minute)) || st.LastError == "" || st.Cursor.Messages != 0 {
		t.Fatalf("1.ª falha: %+v", st)
	}
	// Antes da hora, não tenta.
	if _, ok := f.tick(); ok {
		t.Fatal("tentou antes da hora")
	}
	f.clock = f.clock.Add(6 * time.Minute)
	f.tick()
	st, _, _ = f.mem.SessionState(memInstA, "s-gel")
	if st.Failures != 2 || !st.NextTry.Equal(f.clock.Add(10*time.Minute)) {
		t.Fatalf("2.ª falha: %+v", st)
	}
	// Muitas falhas: no máximo 6 horas.
	st.Failures = 20
	f.mem.PutSessionState(memInstA, st)
	f.clock = f.clock.Add(time.Hour)
	f.tick()
	st, _, _ = f.mem.SessionState(memInstA, "s-gel")
	if !st.NextTry.Equal(f.clock.Add(extractMaxWait)) {
		t.Fatalf("teto: %v", st.NextTry.Sub(f.clock))
	}
}

// Só uma leitura de cada vez.
func TestExtractOneAtATime(t *testing.T) {
	f := newSchedFixture(t)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b")
	writeTranscript(t, f.home, f.quote.Dir, "s-quote", "x", "y")
	inside := make(chan struct{})
	release := make(chan struct{})
	runs := 0
	f.h.extract.run = func(context.Context, extractJob) error {
		runs++
		close(inside)
		<-release
		return nil
	}
	done := make(chan struct{})
	go func() { f.h.extractTick(context.Background()); close(done) }()
	<-inside
	f.h.extractTick(context.Background()) // a primeira ainda corre: não faz nada
	close(release)
	<-done
	if runs != 1 {
		t.Fatalf("%d leituras", runs)
	}
}

func chtimes(home, dir, id string, at time.Time) error {
	return os.Chtimes(filepath.Join(home, ".claude", "projects", encodeDir(dir), id+".jsonl"), at, at)
}

// Uma conversa grande lê-se em bocados de 60 KB, cada um com o resumo do
// anterior; cada bocado conta como uma execução.
func TestExtractChunks(t *testing.T) {
	f := newSchedFixture(t)
	big := strings.Repeat("x", 25<<10)
	msgs := make([]string, 8) // 200 KB: 4 bocados de 2 mensagens
	for i := range msgs {
		msgs[i] = big
	}
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", msgs...)
	f.tick()
	if len(f.jobs) != 4 {
		t.Fatalf("%d bocados", len(f.jobs))
	}
	for i, j := range f.jobs {
		if j.From != 2*i || j.To != 2*i+2 {
			t.Fatalf("bocado %d: %d–%d", i, j.From, j.To)
		}
		want := ""
		if i > 0 {
			want = fmt.Sprintf("resumo até %d", 2*i)
		}
		if j.State.Summary != want {
			t.Fatalf("bocado %d: resumo %q", i, j.State.Summary)
		}
	}
	if u, _ := f.mem.UsageToday(memInstA); u.Runs != 4 || u.KB != 200 {
		t.Fatalf("uso: %+v", u)
	}

	// O limite diário pára a meio; o cursor fica no último bocado lido.
	g := newSchedFixture(t)
	writeTranscript(t, g.home, g.gel.Dir, "s-gel", msgs...)
	c, _ := g.mem.ExtractConfig(memInstA)
	c.Daily = 3
	g.mem.SetExtractConfig(memInstA, c)
	g.tick()
	if st, _, _ := g.mem.SessionState(memInstA, "s-gel"); len(g.jobs) != 3 || st.Cursor.Messages != 6 {
		t.Fatalf("limite: %d bocados, cursor %d", len(g.jobs), st.Cursor.Messages)
	}

	// O hub fica ocupado a meio: pára e continua numa volta seguinte.
	k := newSchedFixture(t)
	writeTranscript(t, k.home, k.gel.Dir, "s-gel", msgs...)
	run := k.h.extract.run
	k.h.extract.run = func(ctx context.Context, job extractJob) error {
		if job.From == 2 {
			k.h.mu.Lock()
			k.h.running["outra"] = runningTurn{}
			k.h.mu.Unlock()
		}
		return run(ctx, job)
	}
	k.tick()
	if len(k.jobs) != 2 {
		t.Fatalf("ocupado: %d bocados", len(k.jobs))
	}
	k.h.mu.Lock()
	delete(k.h.running, "outra")
	k.h.mu.Unlock()
	k.tick()
	if len(k.jobs) != 4 || k.jobs[2].From != 4 || k.jobs[2].State.Summary != "resumo até 4" {
		t.Fatalf("retoma: %+v", k.jobs[len(k.jobs)-1])
	}
}

// Uma conversa reescrita depois da linha de base relê-se desde a linha de
// base, sem o resumo antigo.
func TestExtractRereadFromBaseline(t *testing.T) {
	f := newSchedFixture(t)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b", "c", "d")
	msgs, _ := History(f.gel.Dir, "s-gel")
	b := cursorAt(msgs, 2)
	f.mem.PutSessionState(memInstA, memory.SessionState{Session: "s-gel", Project: f.gel.ID, Baseline: &b, Cursor: cursorAt(msgs, 4), Summary: "velho"})
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b", "C", "D", "e")
	job, ok := f.tick()
	if !ok || !job.Reread || job.From != 2 || job.State.Summary != "" {
		t.Fatalf("%+v %v", job, ok)
	}
}

// «Ler agora»: lê já, mesmo com uma só mensagem nova e depois de uma falha.
func TestExtractRunNow(t *testing.T) {
	f := newSchedFixture(t)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "a", "b", "c")
	msgs, _ := History(f.gel.Dir, "s-gel")
	f.mem.PutSessionState(memInstA, memory.SessionState{Session: "s-gel", Project: f.gel.ID, Cursor: cursorAt(msgs, 2), NextTry: f.clock.Add(time.Hour), Failures: 2})
	lc := dialHub(t, f.h, memInstA)
	var st memSessionState
	if err := call(t, lc, "memory.extract.run", map[string]any{"session": "s-gel"}, &st, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.jobs) != 1 || f.jobs[0].From != 2 || st.Read != 3 || st.Summary != "resumo até 3" {
		t.Fatalf("%+v %+v", f.jobs, st)
	}
	// Conta no limite diário.
	if u, _ := f.mem.UsageToday(memInstA); u.Runs != 1 {
		t.Fatalf("uso: %+v", u)
	}
	// Ocupada: recusado.
	f.h.mu.Lock()
	f.h.running["s-gel"] = runningTurn{}
	f.h.mu.Unlock()
	if err := call(t, lc, "memory.extract.run", map[string]any{"session": "s-gel"}, nil, nil); err == nil || !strings.Contains(err.Error(), "pedido em curso") {
		t.Fatalf("ocupada: %v", err)
	}
	// Outra instância: não existe.
	ws := dialHub(t, f.h, memInstB)
	if err := call(t, ws, "memory.extract.run", map[string]any{"session": "s-gel"}, nil, nil); err == nil {
		t.Fatal("outra instância")
	}
}
