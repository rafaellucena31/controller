package hub

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"app/internal/memory"
)

func setApproval(t *testing.T, f *memFixture, connector, extract bool) {
	t.Helper()
	c, err := f.mem.ExtractConfig(memInstA)
	if err != nil {
		t.Fatal(err)
	}
	c.AutoAcceptConnector, c.AutoAcceptExtract = connector, extract
	if _, _, err := f.mem.SetExtractConfig(memInstA, c); err != nil {
		t.Fatal(err)
	}
}

func TestAutoAcceptConfig(t *testing.T) {
	f := newMemFixture(t)
	lc := dialHub(t, f.h, memInstA)
	var info extractInfo
	if err := call(t, lc, "memory.config.get", nil, &info, nil); err != nil || info.Config.AutoAcceptConnector || info.Config.AutoAcceptExtract {
		t.Fatalf("omissão: %+v %v", info, err)
	}
	// A app envia sempre a configuração inteira, com a alteração feita.
	set := func(change func(c map[string]any)) error {
		t.Helper()
		var cur extractInfo
		if err := call(t, lc, "memory.config.get", nil, &cur, nil); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(cur.Config)
		if err != nil {
			t.Fatal(err)
		}
		var c map[string]any
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		change(c)
		return call(t, lc, "memory.config.set", c, &info, nil)
	}
	if err := set(func(c map[string]any) { c["auto_accept_connector"] = true }); err != nil || !info.Config.AutoAcceptConnector {
		t.Fatalf("só memória externa: %+v %v", info, err)
	}
	on := func(c map[string]any) { c["auto_accept_extract"] = true }
	if err := set(on); err == nil || !strings.Contains(err.Error(), "--memory-extract") {
		t.Fatalf("sem extração: %v", err)
	}
	f.h.cfg.MemoryExtract = true
	if err := set(on); err != nil {
		t.Fatal(err)
	}
	if err := set(func(c map[string]any) { c["past_claude_model"] = "opus" }); err != nil {
		t.Fatal(err)
	}
	// A app antiga altera o limite sem enviar os dois campos novos, e limpa
	// um modelo deixando o campo de fora (volta ao valor por omissão).
	old := func(c map[string]any) {
		delete(c, "auto_accept_connector")
		delete(c, "auto_accept_extract")
		delete(c, "past_claude_model")
		c["daily"] = 27
	}
	if err := set(old); err != nil {
		t.Fatal(err)
	}
	mem, err := memory.Open(f.mem.Root())
	if err != nil {
		t.Fatal(err)
	}
	c, err := mem.ExtractConfig(memInstA)
	if err != nil || !c.AutoAcceptConnector || !c.AutoAcceptExtract || c.Daily != 27 || c.PastClaudeModel == "opus" {
		t.Fatalf("reinício: %+v %v", c, err)
	}
	if c, err := mem.ExtractConfig(memInstB); err != nil || c.AutoAcceptConnector || c.AutoAcceptExtract {
		t.Fatalf("outra instância: %+v %v", c, err)
	}
	if err := set(func(c map[string]any) { c["auto_accept_connector"] = false }); err != nil || info.Config.AutoAcceptConnector || !info.Config.AutoAcceptExtract {
		t.Fatalf("desligar só uma: %+v %v", info, err)
	}
	if err := set(old); err != nil || info.Config.AutoAcceptConnector || !info.Config.AutoAcceptExtract {
		t.Fatalf("a app antiga não preservou as opções independentes: %+v %v", info.Config, err)
	}
}

func TestAutoAcceptConversation(t *testing.T) {
	f := newMemFixture(t)
	m := f.session(t, roleMain)
	setApproval(t, f, true, false)
	a := connectorArgs("normal", "")
	a["scope"] = "empresa"
	if out, bad := callMem(t, m, "memory_write", a); bad || !strings.Contains(out, "Por rever") {
		t.Fatal(out)
	}
	markForTest(t, f.h, "s-gel", sourceA, sourceB)
	for _, scope := range []string{"projeto", "empresa"} {
		var version string
		for _, action := range []string{"create", "update", "delete"} {
			tool, want := "memory_write", "saved"
			if action == "delete" {
				tool, want = "memory_delete", "deleted"
			}
			a := connectorArgs(scope, version)
			a["scope"], a["body"] = scope, action
			out, bad := callMem(t, m, tool, a)
			if bad || !strings.Contains(out, want) || strings.Contains(out, "Por rever") {
				t.Fatal(out)
			}
			j, err := f.mem.Journal(memInstA, memory.Filter{Name: scope})
			if err != nil || len(j) == 0 || j[0].Action != action || j[0].Origin.AutoAccepted != "connector" ||
				j[0].Origin.Sources != sourcesAB || j[0].PrevVersion != version || j[0].Scope.IsCompany() != (scope == "empresa") {
				t.Fatalf("%s: %+v %v", action, j, err)
			}
			version = j[0].Version
			if action != "delete" && (version == "" || !strings.Contains(out, version)) {
				t.Fatal(out)
			}
			if action == "update" {
				if text, bad := callMem(t, m, "memory_read", a); bad || !strings.Contains(text, "approved automatically") || strings.Contains(text, "approved by the user") {
					t.Fatal(text)
				}
			}
		}
	}
	ps, err := f.mem.Proposals(memInstA, memory.Accepted)
	if err != nil || len(ps) != 6 {
		t.Fatalf("aceites: %+v %v", ps, err)
	}
	if _, err := f.mem.Accept(memInstA, ps[0].ID); !errors.Is(err, memory.ErrDecided) {
		t.Fatalf("aceitou duas vezes: %v", err)
	}
	if ps, err := f.mem.Proposals(memInstA, memory.Pending); err != nil || len(ps) != 1 || ps[0].Note.Name != "normal" {
		t.Fatalf("pendentes: %+v %v", ps, err)
	}
}

func TestAutoAcceptIndependent(t *testing.T) {
	f := newSchedFixture(t)
	markForTest(t, f.h, "s-gel", sourceA)
	setApproval(t, f.memFixture, true, false)
	job := extractJob{Inst: memInstA, Session: Session{ID: "s-gel"}, Project: f.gel}
	c := candidate{Action: "create", Name: "extraida", Type: "project", Description: "d", Body: "texto"}
	if err := f.h.applyExtraction(job, extraction{Candidates: []candidate{c}}); err != nil {
		t.Fatal(err)
	}
	connectorProposals(t, f.memFixture, 1)
	setApproval(t, f.memFixture, false, true)
	if out, bad := callMem(t, f.session(t, roleMain), "memory_write", connectorArgs("direta", "")); bad || !strings.Contains(out, "Por rever") {
		t.Fatal(out)
	}
	// Ligar uma opção não decide propostas antigas.
	ps := connectorProposals(t, f.memFixture, 2)
	if done, err := f.mem.Accept(memInstA, ps[0].ID); err != nil || done.Origin.AutoAccepted != "" {
		t.Fatalf("aceitação manual: %+v %v", done, err)
	}
}

func TestAutoAcceptExceptions(t *testing.T) {
	f := newSchedFixture(t)
	setApproval(t, f.memFixture, true, true)
	markForTest(t, f.h, "s-gel", sourceA)
	m := f.session(t, roleMain)
	sc := memory.ProjectScope(f.gel.ID)
	n, err := f.mem.Create(memInstA, sc, memory.Note{Name: "ocupado", Description: "d", Type: "project", Body: "antes"}, memUser)
	if err != nil {
		t.Fatal(err)
	}
	secret := connectorArgs("segredo", "")
	secret["body"] = "password=hunter2hunter2"
	// Nome ocupado e versão antiga: o modelo sabe logo, sem proposta.
	for _, a := range []map[string]any{connectorArgs(n.Name, ""), connectorArgs(n.Name, "antiga")} {
		if out, bad := callMem(t, m, "memory_write", a); !bad || strings.Contains(out, "Por rever") {
			t.Fatal(out)
		}
	}
	for _, a := range []map[string]any{connectorArgs("apagada", "antiga"), secret} {
		if out, bad := callMem(t, m, "memory_write", a); bad || !strings.Contains(out, "Por rever") {
			t.Fatal(out)
		}
	}
	// A corrida entre a verificação e a aprovação: a nota aparece ou muda
	// depois de a ferramenta ter conferido. A proposta fica para o dono.
	raced := memory.Origin{Session: "s-gel", Author: "claude", Sources: memory.ConnectorMark{Sources: []memory.ConnectorSource{sourceA}}.SourceText()}
	for _, p := range []memory.Proposal{
		{Scope: sc, Action: memory.ActCreate, Note: memory.Note{Name: n.Name, Description: "d", Type: "project", Body: "outra"}, Origin: raced, Flags: []string{memory.FlagConnector}},
		{Scope: sc, Action: memory.ActUpdate, Base: "antiga", Note: memory.Note{Name: n.Name, Description: "d", Type: "project", Body: "outra"}, Origin: raced, Flags: []string{memory.FlagConnector}},
	} {
		if q, err := f.mem.ProposeWithApproval(memInstA, p); err != nil || q.Status != memory.Pending {
			t.Fatalf("%+v %v", q, err)
		}
	}
	m.taint(guestMark{by: "Ana"}, "")
	if out, bad := callMem(t, m, "memory_delete", connectorArgs(n.Name, n.Version)); bad || !strings.Contains(out, "Por rever") {
		t.Fatal(out)
	}
	ps := connectorProposals(t, f.memFixture, 5)
	for _, flag := range []string{memory.FlagSecret, memory.FlagGuest} {
		if !slices.ContainsFunc(ps, func(p memory.Proposal) bool { return slices.Contains(p.Flags, flag) }) {
			t.Fatalf("falta %s: %+v", flag, ps)
		}
	}
	if j, err := f.mem.Journal(memInstA, memory.Filter{}); err != nil || len(j) != 1 || j[0].Version != n.Version {
		t.Fatalf("gravou uma exceção: %+v %v", j, err)
	}
}

func TestAutoAcceptCorrection(t *testing.T) {
	f := newSchedFixture(t)
	setApproval(t, f.memFixture, true, false)
	markForTest(t, f.h, "s-gel", sourceA)
	_, err := f.mem.Create(memInstA, memory.Company(), memory.Note{Name: "docs", Type: "project", Description: "d", Body: "antiga"}, memUser)
	if err != nil {
		t.Fatal(err)
	}
	f.h.cfg.Backend = backendFunc(func(Turn) TurnResult {
		return TurnResult{Text: `{"action":"update","description":"d","body":"corrigida","reason":"motivo"}`}
	})
	var c Correction
	req := map[string]string{"session": "s-gel", "name": "docs", "instruction": "corrige"}
	if err := call(t, dialHub(t, f.h, memInstA), "memory.correct", req, &c, nil); err != nil || c.Action != "none" || !c.Applied || c.Proposal != "" {
		t.Fatalf("%+v %v", c, err)
	}
	if j, err := f.mem.Journal(memInstA, memory.Filter{}); err != nil || len(j) != 2 || j[0].Origin.AutoAccepted != "connector" || j[0].Origin.Why != "motivo" {
		t.Fatalf("%+v %v", j, err)
	}
}

func TestAutoAcceptExtraction(t *testing.T) {
	f := newSchedFixture(t)
	f.h.extract.run = f.h.readChunk
	setApproval(t, f.memFixture, false, true)
	markForTest(t, f.h, "s-gel", sourceA)
	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "uma frase longa para citar", "ok")
	answer := `{"candidates":[
		{"name":"local","description":"d","type":"project","body":"um","confidence":"low","quote":"não consta","reason":"motivo"},
		{"name":"geral","scope":"company","description":"d","type":"project","body":"um","confidence":"high","quote":"uma frase longa para citar"},
		{"name":"senha","description":"d","type":"project","body":"password=hunter2hunter2"}]}`
	f.h.cfg.Backend = backendFunc(func(Turn) TurnResult { return TurnResult{Text: answer} })
	f.tick()
	ps, err := f.mem.Proposals(memInstA, memory.Accepted)
	if err != nil || len(ps) != 2 {
		t.Fatalf("ciclo: %+v %v", ps, err)
	}
	for _, p := range ps {
		if p.Origin.AutoAccepted != "extract" || p.Origin.Sources != "c1/als/gel" || p.Result == "" ||
			slices.Contains(p.Flags, memory.FlagNoQuote) != (p.Note.Name == "local") {
			t.Fatalf("%+v", p)
		}
	}
	p := connectorProposals(t, f.memFixture, 1)[0]
	if !slices.Contains(p.Flags, memory.FlagSecret) {
		t.Fatalf("%+v", p)
	}
	j, err := f.mem.Journal(memInstA, memory.Filter{Name: "local"})
	if err != nil || len(j) != 1 || j[0].Origin.AutoAccepted != "extract" || j[0].Origin.Why != "motivo — «não consta»" || j[0].Origin.Sources != "c1/als/gel" {
		t.Fatalf("%+v %v", j, err)
	}

	writeTranscript(t, f.home, f.gel.Dir, "s-gel", "uma frase longa para citar", "ok", "outra mensagem", "ok")
	bases := map[string]string{}
	for _, p := range ps {
		bases[p.Note.Name] = p.Result
	}
	answer = `{"candidates":[
		{"action":"update","base":"` + bases["local"] + `","name":"local","description":"d","type":"project","body":"dois","confidence":"medium"},
		{"action":"update","base":"` + bases["geral"] + `","name":"geral","scope":"company","description":"d","type":"project","body":"dois","confidence":"low"}]}`
	if _, err := f.h.memExtractRun(memInstA, []byte(`{"session":"s-gel"}`)); err != nil {
		t.Fatal(err)
	}
	for name, scope := range map[string]memory.Scope{"local": memory.ProjectScope(f.gel.ID), "geral": memory.Company()} {
		j, err := f.mem.Journal(memInstA, memory.Filter{Name: name, Scope: &scope})
		if err != nil || len(j) != 2 || j[0].Action != "update" || j[0].Origin.AutoAccepted != "extract" || j[0].Prev == nil || j[0].Prev.Body != "um" {
			t.Fatalf("Ler agora: %+v %v", j, err)
		}
	}
}

func TestExtractionUpdateWithoutBase(t *testing.T) {
	f := newSchedFixture(t)
	setApproval(t, f.memFixture, false, true)
	job := extractJob{Inst: memInstA, Session: Session{ID: "s-gel"}, Project: f.gel}
	sc := memory.ProjectScope(f.gel.ID)
	c := candidate{Action: "update", Name: "local", Type: "project", Description: "d", Body: "original"}
	n, err := f.mem.Create(memInstA, sc, c.note(), memory.Origin{})
	if err != nil {
		t.Fatal(err)
	}
	c.Body = "proposta"
	if err := f.h.applyExtraction(job, extraction{Candidates: []candidate{c}}); err != nil {
		t.Fatal(err)
	}
	if cur, err := f.mem.Read(memInstA, sc, c.Name); err != nil || cur.Version != n.Version {
		t.Fatalf("nota alterada: %+v %v", cur, err)
	}
	ps, err := f.mem.Proposals(memInstA, memory.Pending)
	if err != nil || len(ps) != 1 || ps[0].Base != n.Version || ps[0].Action != "update" {
		t.Fatalf("pendentes: %+v %v", ps, err)
	}
	if _, err := f.mem.Accept(memInstA, ps[0].ID); err != nil {
		t.Fatal(err)
	}
}

func TestExtractionPendingBaseAndSources(t *testing.T) {
	del := memory.Proposal{Action: memory.ActDelete, Base: "A", Note: memory.Note{Name: "local"}}
	other := del
	other.Base = "B"
	if !sameProposal(del, del) || sameProposal(del, other) {
		t.Fatal("a remoção só é equivalente com a mesma base")
	}
	f := newSchedFixture(t)
	job := extractJob{Inst: memInstA, Session: Session{ID: "s-gel"}, Project: f.gel}
	sc := memory.ProjectScope(f.gel.ID)
	c := candidate{Action: "update", Name: "local", Type: "project", Description: "d", Body: "A"}
	a, err := f.mem.Create(memInstA, sc, c.note(), memory.Origin{})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(base string, mark memory.ConnectorMark, want int) {
		t.Helper()
		c.Base, c.Body = base, "proposta"
		for range 2 {
			if err := f.h.applyExtraction(job, extraction{Candidates: []candidate{c}, mark: &mark}); err != nil {
				t.Fatal(err)
			}
		}
		ps, err := f.mem.Proposals(memInstA, memory.Pending)
		if err != nil || len(ps) != want || !slices.ContainsFunc(ps, func(p memory.Proposal) bool {
			return p.Base == base && p.Origin.Sources == mark.SourceText()
		}) {
			t.Fatalf("base %s, fontes %q: %+v %v", base, mark.SourceText(), ps, err)
		}
	}
	apply(a.Version, memory.ConnectorMark{}, 1)
	c.Body = "B"
	b, err := f.mem.Update(memInstA, sc, c.note(), a.Version, memory.Origin{})
	if err != nil {
		t.Fatal(err)
	}
	apply(b.Version, memory.ConnectorMark{}, 2)
	apply(b.Version, memory.ConnectorMark{Sources: []memory.ConnectorSource{sourceA}}, 3)
}

func TestAutoAcceptExtractionExceptions(t *testing.T) {
	f := newSchedFixture(t)
	setApproval(t, f.memFixture, false, true)
	job := extractJob{Inst: memInstA, Session: Session{ID: "s-gel"}, Project: f.gel, Reread: true}
	apply := func(action, name, body, base string) {
		t.Helper()
		c := candidate{Action: action, Name: name, Type: "project", Description: "d", Body: body, Base: base}
		if err := f.h.applyExtraction(job, extraction{Candidates: []candidate{c}}); err != nil {
			t.Fatal(err)
		}
	}
	apply("create", "local", "um", "")
	apply("create", "local", "dois", "")
	apply("update", "local", "três", "antiga")
	apply("update", "apagada", "texto", "antiga")
	f.h.cfg.MemoryExtract = false
	apply("create", "desligada", "texto", "")
	f.h.cfg.MemoryExtract = true
	if err := f.mem.MarkGuest(memInstA, "s-gel"); err != nil {
		t.Fatal(err)
	}
	apply("create", "convidado", "texto", "")
	ps, err := f.mem.Proposals(memInstA, memory.Pending)
	if err != nil || len(ps) != 5 || !slices.ContainsFunc(ps, func(p memory.Proposal) bool { return slices.Contains(p.Flags, memory.FlagGuest) }) {
		t.Fatalf("pendentes: %+v %v", ps, err)
	}
	j, err := f.mem.Journal(memInstA, memory.Filter{})
	if err != nil || len(j) != 1 || j[0].Name != "local" || j[0].Origin.AutoAccepted != "extract" {
		t.Fatalf("diário: %+v %v", j, err)
	}
}

func TestAutoAcceptBackfill(t *testing.T) {
	f, _, _ := backfillFixture(t)
	setApproval(t, f.memFixture, false, true)
	if err := call(t, dialHub(t, f.h, memInstA), "memory.backfill.start", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if st := waitBackfill(t, f); st.Done != 2 || st.Error != "" {
		t.Fatalf("%+v", st)
	}
	ps, err := f.mem.Proposals(memInstA, memory.Accepted)
	if err != nil || len(ps) != 2 {
		t.Fatalf("%+v %v", ps, err)
	}
	for _, p := range ps {
		if !slices.Contains(p.Flags, memory.FlagPast) || p.Origin.AutoAccepted != "extract" {
			t.Fatalf("%+v", p)
		}
	}
}
