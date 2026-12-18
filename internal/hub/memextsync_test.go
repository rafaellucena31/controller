package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"app/internal/memory"
	"app/internal/memshare"
)

// A WS começa só com a empresa da ALS. Os dois ciclos usam o mesmo relógio.
func mirrorRig(t *testing.T) (*extRig, string) {
	t.Helper()
	r := newExtRig(t)
	r.f.h.exts.now = r.f.h.conns.now
	v, err := r.add(map[string][]string{"*": {"empresa"}}, nil)
	if err != nil || v.State != memory.ExtCurrent || !v.Checked.Equal(r.clock) || v.Error != "" {
		t.Fatalf("adicionar: %+v, %v", v, err)
	}
	return r, v.ID
}

func (r *extRig) visit(want int32) {
	r.t.Helper()
	r.clock = r.clock.Add(5 * time.Minute)
	r.total.Store(0)
	r.f.h.extTick(r.t.Context())
	if n := r.total.Load(); n != want {
		r.t.Fatalf("ciclo: %d pedidos, esperava %d", n, want)
	}
}

func (r *extRig) syncNow(id string, want int32) extView {
	r.t.Helper()
	r.total.Store(0)
	var raw json.RawMessage
	if err := call(r.t, r.ws, "memory.ext.sync", map[string]string{"id": id}, &raw, nil); err != nil {
		r.t.Fatal(err)
	}
	e := r.ext(id)
	if strings.Contains(string(raw), e.ReadToken) || strings.Contains(string(raw), e.EncKey) {
		r.t.Fatal("sync devolveu chaves")
	}
	var v extView
	if err := json.Unmarshal(raw, &v); err != nil || v.ID != id || r.total.Load() != want {
		r.t.Fatalf("sync: %+v, %v, %d pedidos, esperava %d", v, err, r.total.Load(), want)
	}
	return v
}

// Interceta pedidos já dentro do túnel, a caminho do relay real.
func (r *extRig) intercept(fn func(http.ResponseWriter, *http.Request, http.Handler)) func() {
	old := r.relay.Load()
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fn(w, req, *old)
	})
	r.relay.Store(&h)
	return func() { r.relay.Store(old) }
}

func TestExtCycleManifest(t *testing.T) {
	r, id := mirrorRig(t)
	before := r.ext(id)
	var unchanged atomic.Int32
	restore := r.intercept(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		if strings.HasSuffix(req.URL.Path, "/manifest") {
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, req)
			if req.Header.Get("If-None-Match") == before.ETag && rec.Code == http.StatusNotModified {
				unchanged.Add(1)
			}
			for key, values := range rec.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(rec.Code)
			return
		}
		next.ServeHTTP(w, req)
	})
	r.visit(1)
	if e := r.ext(id); e.Gen != before.Gen || !e.Checked.Equal(r.clock) || !e.Synced.Equal(before.Synced) {
		t.Fatal("o 304 mudou a geração ou não atualizou a verificação")
	}
	// De-para gravado antes de uma queda, ainda sem a descarga.
	gel := r.f.gel.ID
	if _, err := r.f.mem.UpdateExternal(memInstB, id, func(e *memory.External) error {
		e.Links["*"] = append(e.Links["*"], gel)
		e.Names[gel] = "gel"
		e.Rev++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.visit(2)
	restore()
	if unchanged.Load() != 2 || r.body(id, gel, "docs") != "C:\\docs" || r.body(id, "empresa", "regras") != "R" {
		t.Fatal("304: não completou só o de-para")
	}
	gen := r.ext(id).Gen
	r.note(memory.Company(), "regras", "nova")
	r.tick(5 * time.Minute)
	r.visit(2)
	dir := filepath.Join(r.f.mem.Root(), "instances", extInstKey(t), "external", id, "mirror")
	gs, err := os.ReadDir(dir)
	if e := r.ext(id); err != nil || len(gs) != 1 || gs[0].Name() != e.Gen || e.Gen == gen || e.MirrorSeq != 2 || r.body(id, "empresa", "regras") != "nova" {
		t.Fatal("não trocou a geração ou ficou a antiga")
	}
	if _, err := r.f.mem.UpdateExternal(memInstB, id, func(e *memory.External) error { e.Seq = 99; return nil }); err != nil {
		t.Fatal(err)
	}
	r.visit(1)
	if e := r.ext(id); e.State != memory.ExtStale || !strings.Contains(e.Error, "anterior") || e.Seq != 99 || e.Gen != gs[0].Name() || r.body(id, "empresa", "regras") != "nova" {
		t.Fatal("aceitou uma geração anterior")
	}
}

func TestExtCycleStale(t *testing.T) {
	r, id := mirrorRig(t)
	before := r.ext(id)
	stale := func(reason string, since, checked time.Time) {
		t.Helper()
		var list []extView
		if err := call(t, r.ws, "memory.ext.list", nil, &list, nil); err != nil || len(list) != 1 {
			t.Fatalf("lista: %v, %v", list, err)
		}
		if v := list[0]; v.State != memory.ExtStale || v.Reason != reason || v.Error == "" || v.Frozen != "" ||
			!v.Checked.Equal(checked) || !v.StaleAt.Equal(since) || r.ext(id).Gen != before.Gen || r.body(id, "empresa", "regras") != "R" {
			t.Fatalf("desatualizada: %+v", v)
		}
	}
	recoverCycle := func() {
		t.Helper()
		r.visit(1)
		if e := r.ext(id); e.State != memory.ExtCurrent || e.Error != "" || e.Reason != "" || !e.StaleAt.IsZero() || !e.Checked.Equal(r.clock) {
			t.Fatal("não recuperou com 304")
		}
	}
	r.mode.Store(rigDown)
	r.visit(1)
	since := r.clock
	stale("network", since, before.Checked)
	r.mode.Store(rigUp)
	restore := r.intercept(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"bad_token"}`))
	})
	r.visit(1)
	stale("foreign", since, before.Checked)
	restore()
	recoverCycle()
	old := r.relay.Load()
	r.swapRelay()
	r.visit(1)
	stale("unknown_connector", r.clock, r.clock)
	r.relay.Store(old)
	recoverCycle()
}

func (r *extRig) refuse() func() {
	return r.intercept(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		req.Header.Del("Authorization")
		next.ServeHTTP(w, req)
	})
}

func TestExtCycleBadToken(t *testing.T) {
	r, id := mirrorRig(t)
	before := r.ext(id)
	gen := before.Gen
	restore := r.refuse()
	r.visit(1)
	restore()
	since := r.clock
	frozen := func() {
		t.Helper()
		e := r.ext(id)
		if e.State != memory.ExtFrozen || e.Reason != "bad_token" || e.Frozen != "bad_token" || !e.FrozenAt.Equal(since) ||
			e.Gen != gen || e.FrozenGen != gen || r.body(id, "empresa", "regras") != "R" {
			t.Fatal("perdeu o congelamento ou a cópia")
		}
	}
	frozen()
	if !r.ext(id).Checked.Equal(since) {
		t.Fatal("não contou a recusa do relay")
	}
	r.visit(0)
	// Um pedido manual que já estava à espera da vez quando congelou.
	if err := r.f.h.extSync(t.Context(), before, extManual); err != nil || r.total.Load() != 0 {
		t.Fatalf("pedido pendente: %v, %d pedidos", err, r.total.Load())
	}
	current := r.ext(id)
	// Mudar o de-para também passa por extSync, já com a revisão atual.
	for _, links := range []map[string][]string{{}, {"*": {"empresa"}}} {
		var v extView
		if err := call(t, r.ws, "memory.ext.setLinks", map[string]any{"id": id, "links": links}, &v, nil); err != nil {
			t.Fatal(err)
		}
		if v.Error != current.Error || r.total.Load() != 0 || len(v.Links) != len(links) {
			t.Fatalf("de-para com bad_token: %+v, %d pedidos", v, r.total.Load())
		}
		frozen()
	}
	if err := r.f.h.extSync(t.Context(), r.ext(id), extCycle); err != nil || r.total.Load() != 0 {
		t.Fatalf("ciclo com bad_token: %v, %d pedidos", err, r.total.Load())
	}
	r.mode.Store(rigDown)
	if v := r.syncNow(id, 1); v.Frozen != "bad_token" || !v.Checked.Equal(since) {
		t.Fatalf("sem rede: %+v", v)
	}
	r.mode.Store(rigUp)
	r.note(memory.Company(), "regras", "nova")
	r.tick(5 * time.Minute)
	// Manifesto válido, mas o pacote não confere.
	restore = r.intercept(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		if strings.Contains(req.URL.Path, "/o/") {
			w.Header().Set(memshare.HeaderMem, "1")
			w.Write([]byte("inválido"))
			return
		}
		next.ServeHTTP(w, req)
	})
	if v := r.syncNow(id, 2); v.Seq != 2 || v.State != memory.ExtFrozen || !v.Checked.Equal(r.clock) {
		t.Fatalf("geração incompleta: %+v", v)
	}
	restore()
	frozen()
	r.visit(0)
	if v := r.syncNow(id, 2); v.State != memory.ExtCurrent || v.Frozen != "" || v.Error != "" || !v.FrozenAt.IsZero() ||
		r.ext(id).FrozenGen != "" || r.body(id, "empresa", "regras") != "nova" {
		t.Fatalf("não descongelou com a geração completa: %+v", v)
	}
	r.visit(1)
}

func TestExtCycleRevokedLinks(t *testing.T) {
	r, id := mirrorRig(t)
	gen := r.ext(id).Gen
	if err := call(t, r.lc, "memory.conn.revoke", map[string]string{"id": id}, nil, nil); err != nil {
		t.Fatal(err)
	}
	r.visit(1)
	since := r.clock
	r.visit(0)
	r.syncNow(id, 0)
	r.restart()
	r.f.h.exts.now = r.f.h.conns.now
	r.ws = dialHub(t, r.f.h, memInstB)
	if err := r.f.mem.CleanExternals(); err != nil {
		t.Fatal(err)
	}
	r.visit(0)
	if v := r.syncNow(id, 0); v.Frozen != "revoked" || v.State != memory.ExtFrozen || v.Reason != "revoked" || !v.FrozenAt.Equal(since) || !v.Checked.Equal(since) {
		t.Fatalf("revogada: %+v", v)
	}
	set := func(ids ...string) error {
		t.Helper()
		var v extView
		gel := r.f.gel.ID
		err := call(t, r.ws, "memory.ext.setLinks", map[string]any{"id": id, "links": map[string][]string{"*": ids}, "names": map[string]string{gel: "gel"}}, &v, nil)
		if err == nil && (v.Frozen != "revoked" || !v.FrozenAt.Equal(since) || len(v.Links["*"]) != len(ids)) {
			t.Fatalf("de-para: %+v", v)
		}
		return err
	}
	if err := set(); err != nil {
		t.Fatal(err)
	}
	if err := set("empresa"); err != nil {
		t.Fatal(err)
	}
	if err := set(r.f.gel.ID); err == nil {
		t.Fatal("ligou um projeto fora da cópia")
	}
	if e := r.ext(id); e.FrozenGen != gen || e.Gen != gen || r.total.Load() != 0 || r.body(id, "empresa", "regras") != "R" {
		t.Fatal("o de-para fez pedidos ou perdeu a cópia")
	}
}

func TestExtCycleGoneBlob(t *testing.T) {
	for _, twice := range []bool{false, true} {
		name := "uma vez"
		if twice {
			name = "duas vezes"
		}
		t.Run(name, func(t *testing.T) {
			r, id := mirrorRig(t)
			r.note(memory.Company(), "regras", "nova")
			r.tick(5 * time.Minute)
			// A ALS publica de novo entre o manifesto e a descarga.
			// O próprio relay retira o blob e devolve gone_blob.
			now := r.clock
			r.f.h.exts.now = func() time.Time { return now }
			arrived, gate := make(chan struct{}), make(chan struct{})
			var manifests, blobs atomic.Int32
			restore := r.intercept(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
				if req.Method == http.MethodGet {
					switch {
					case strings.HasSuffix(req.URL.Path, "/manifest"):
						manifests.Add(1)
					case strings.Contains(req.URL.Path, "/o/"):
						n := blobs.Add(1)
						if n == 1 || n == 2 && twice {
							arrived <- struct{}{}
							<-gate
						}
					}
				}
				next.ServeHTTP(w, req)
			})
			defer restore()
			done := make(chan struct{})
			go func() { r.f.h.extTick(t.Context()); close(done) }()
			for _, body := range []string{"terceira", "quarta"} {
				select {
				case <-arrived:
				case <-done:
					t.Fatal("não pediu o pacote")
				case <-time.After(5 * time.Second):
					t.Fatal("não chegou ao relay")
				}
				r.note(memory.Company(), "regras", body)
				r.tick(5 * time.Minute)
				gate <- struct{}{}
				if !twice {
					break
				}
			}
			<-done
			if manifests.Load() != 2 || blobs.Load() != 2 {
				t.Fatalf("manifestos %d, pacotes %d", manifests.Load(), blobs.Load())
			}
			e := r.ext(id)
			if twice {
				if e.State != memory.ExtStale || e.Reason != "gone_blob" || e.MirrorSeq != 1 || r.body(id, "empresa", "regras") != "R" {
					t.Fatal("duas falhas não conservaram o espelho")
				}
				r.visit(2)
				if r.ext(id).State != memory.ExtCurrent || r.body(id, "empresa", "regras") != "quarta" {
					t.Fatal("não recuperou na volta seguinte")
				}
			} else if e.State != memory.ExtCurrent || e.MirrorSeq != 3 || r.body(id, "empresa", "regras") != "terceira" {
				t.Fatal("não concluiu com o manifesto novo")
			}
		})
	}
}

func TestExtCycleRemove(t *testing.T) {
	r, id := mirrorRig(t)
	r.note(memory.Company(), "regras", "nova")
	r.tick(5 * time.Minute)
	arrived, gate := make(chan struct{}), make(chan struct{})
	restore := r.intercept(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		if strings.Contains(req.URL.Path, "/o/") {
			close(arrived)
			<-gate
		}
		next.ServeHTTP(w, req)
	})
	defer restore()
	done := make(chan struct{})
	go func() { r.f.h.extTick(t.Context()); close(done) }()
	select {
	case <-arrived:
	case <-done:
		t.Fatal("não pediu o pacote")
	case <-time.After(5 * time.Second):
		t.Fatal("não chegou ao relay")
	}
	r.total.Store(0)
	r.f.h.extTick(t.Context())
	if r.total.Load() != 0 {
		t.Error("o ciclo disputou a vez")
	}
	err := call(t, r.ws, "memory.ext.remove", map[string]string{"id": id}, nil, nil)
	close(gate)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.f.mem.External(memInstB, id); !errors.Is(err, memory.ErrNoExternal) {
		t.Fatalf("reapareceu: %v", err)
	}
	r.visit(0)
}

func TestExtCycleIndependent(t *testing.T) {
	r, id := mirrorRig(t)
	second := r.create(map[string]any{"name": "Outra", "company": true, "password": syncPW})
	r.tick(5 * time.Minute)
	var v extView
	if err := call(t, r.ws, "memory.ext.add", map[string]any{"link": second.Link, "password": syncPW, "alias": "outra"}, &v, nil); err != nil {
		t.Fatal(err)
	}
	r.clock = r.clock.Add(5 * time.Minute)
	blocked, seen, gate := make(chan struct{}), make(chan struct{}), make(chan struct{})
	restore := r.intercept(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		if strings.Contains(req.URL.Path, id) {
			close(blocked)
			<-gate
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		next.ServeHTTP(w, req)
		close(seen)
	})
	defer restore()
	done := make(chan struct{})
	go func() { r.f.h.extTick(t.Context()); close(done) }()
	for _, ch := range []chan struct{}{blocked, seen} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			close(gate)
			<-done
			t.Fatal("uma memória impediu a visita da outra")
		}
	}
	close(gate)
	<-done
	if e := r.ext(v.ID); !e.Checked.Equal(r.clock) || e.State != memory.ExtCurrent || r.ext(id).State != memory.ExtStale {
		t.Fatal("não visitou as duas independentemente")
	}
}

func TestExtCycleEmpty(t *testing.T) {
	r := newExtRig(t)
	r.visit(0)
	r.visit(0)
	stop := r.f.h.StartExternals(context.Background())
	stop()
	if r.total.Load() != 0 {
		t.Fatal("fez pedidos sem memórias externas")
	}
}

func TestExtCycleStop(t *testing.T) {
	r, id := mirrorRig(t)
	before := r.ext(id)
	arrived, gate := make(chan struct{}), make(chan struct{})
	restore := r.intercept(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		close(arrived)
		<-gate
		next.ServeHTTP(w, req)
	})
	defer restore()
	defer close(gate)
	stop := r.f.h.StartExternals(t.Context())
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("não visitou no arranque")
	}
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("não cancelou a visita")
	}
	if e := r.ext(id); e.Gen != before.Gen || e.State != memory.ExtCurrent || !e.Checked.Equal(before.Checked) {
		t.Fatal("o cancelamento alterou o espelho")
	}
}

func TestExtCycleFrozenPromotion(t *testing.T) {
	r, id := mirrorRig(t)
	old := r.ext(id)
	restore := r.refuse()
	r.visit(1)
	restore()
	e := r.ext(id)
	// Uma atualização normal não pode limpar o congelamento, mesmo que
	// deixe todos os campos coerentes com o estado anterior à recusa.
	_, err := r.f.mem.UpdateExternal(memInstB, id, func(x *memory.External) error {
		x.State, x.Reason = old.State, old.Reason
		x.Frozen, x.FrozenGen, x.FrozenAt = "", "", time.Time{}
		return nil
	})
	if !errors.Is(err, memory.ErrExtChanged) {
		t.Fatalf("descongelamento sem promoção: %v", err)
	}
	for _, rev := range []uint64{old.Rev, e.Rev} {
		g, err := r.f.mem.NewExtStaging()
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.f.mem.PromoteExternal(memInstB, id, e.Epoch, rev, g, func(x *memory.External) error {
			t.Fatal("entrou numa promoção normal com o espelho congelado")
			return nil
		})
		if !errors.Is(err, memory.ErrExtChanged) {
			t.Fatalf("promoção pendente: %v", err)
		}
	}
	// Mesmo um 304 tem de conferir os ficheiros antes de descongelar.
	dir := filepath.Join(r.f.mem.Root(), "instances", extInstKey(t), "external", id, "mirror", e.Gen)
	file := filepath.Join(dir, "p-empresa.json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if v := r.syncNow(id, 1); v.Frozen != "bad_token" || r.ext(id).Gen != old.Gen {
		t.Fatal("um 304 descongelou uma geração incompleta")
	}
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if v := r.syncNow(id, 1); v.State != memory.ExtCurrent || r.body(id, "empresa", "regras") != "R" {
		t.Fatal("não descongelou a geração validada")
	}
}

func TestExtCycleLegacy(t *testing.T) {
	r, id := mirrorRig(t)
	path := filepath.Join(r.f.mem.Root(), "instances", extInstKey(t), "external", id, "conn.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "state")
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if e := r.ext(id); e.State != memory.ExtCurrent || r.body(id, "empresa", "regras") != "R" {
		t.Fatal("conn.json do passo 10 não abriu em dia")
	}
	r.visit(1)
}
