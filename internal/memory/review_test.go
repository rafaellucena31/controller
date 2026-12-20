package memory

import (
	"errors"
	"sync"
	"testing"
)

var bot = Origin{Session: "conv-1", Author: "claude"}

func TestProposeAcceptCreate(t *testing.T) {
	s := open(t)
	p, err := s.Propose(instA, Proposal{Scope: Company(), Action: ActCreate, Note: note("commits"), Origin: bot, Reason: "convenção"})
	if err != nil || p.Status != Pending || p.ID == "" {
		t.Fatalf("%+v %v", p, err)
	}
	// Enquanto pendente, a nota não existe.
	if _, err := s.Read(instA, Company(), "commits"); !errors.Is(err, ErrNotFound) {
		t.Fatal("a proposta gravou a nota")
	}
	pend, _ := s.Proposals(instA, Pending)
	if len(pend) != 1 {
		t.Fatalf("%+v", pend)
	}
	done, err := s.Accept(instA, p.ID)
	if err != nil || done.Status != Accepted || done.Result == "" {
		t.Fatalf("%+v %v", done, err)
	}
	n, err := s.Read(instA, Company(), "commits")
	if err != nil || n.Version != done.Result {
		t.Fatalf("%+v %v", n, err)
	}
	// O diário regista quem propôs.
	j, _ := s.Journal(instA, Filter{Name: "commits"})
	if len(j) != 1 || j[0].Origin != bot {
		t.Fatalf("%+v", j)
	}
	// Só se aceita uma vez.
	if _, err := s.Accept(instA, p.ID); !errors.Is(err, ErrDecided) {
		t.Fatalf("aceitar outra vez: %v", err)
	}
	if pend, _ := s.Proposals(instA, Pending); len(pend) != 0 {
		t.Fatalf("%+v", pend)
	}
}

func TestProposalConflict(t *testing.T) {
	s := open(t)
	n, _ := s.Create(instA, Company(), note("x"), me)
	upd := note("x")
	upd.Body = "proposta"
	p, err := s.Propose(instA, Proposal{Scope: Company(), Action: ActUpdate, Note: upd, Base: n.Version, Origin: bot})
	if err != nil {
		t.Fatal(err)
	}
	// A nota muda antes de a proposta ser aceite.
	mid := note("x")
	mid.Body = "entretanto"
	s.Update(instA, Company(), mid, n.Version, me)
	if _, err := s.Accept(instA, p.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("aceitar sobre nota mudada: %v", err)
	}
	if got, _ := s.Read(instA, Company(), "x"); got.Body != "entretanto" {
		t.Fatalf("o conflito mudou a nota: %q", got.Body)
	}
	// Continua pendente e pode ser rejeitada.
	r, err := s.Reject(instA, p.ID, "  desatualizada ")
	if err != nil || r.Status != Rejected || r.Why != "desatualizada" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.Reject(instA, p.ID, ""); !errors.Is(err, ErrDecided) {
		t.Fatalf("rejeitar outra vez: %v", err)
	}
	if rej, _ := s.Proposals(instA, Rejected); len(rej) != 1 {
		t.Fatalf("%+v", rej)
	}
}

func TestProposalNameTaken(t *testing.T) {
	s := open(t)
	p, _ := s.Propose(instA, Proposal{Scope: Company(), Action: ActCreate, Note: note("x"), Origin: bot})
	s.Create(instA, Company(), note("x"), me)
	if _, err := s.Accept(instA, p.ID); !errors.Is(err, ErrExists) {
		t.Fatalf("%v", err)
	}
	// Editar e mudar o nome resolve.
	n := note("x-2")
	if _, err := s.EditProposal(instA, p.ID, n, Company()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accept(instA, p.ID); err != nil {
		t.Fatal(err)
	}
}

func TestProposalDelete(t *testing.T) {
	s := open(t)
	n, _ := s.Create(instA, Company(), note("x"), me)
	if _, err := s.Propose(instA, Proposal{Scope: Company(), Action: ActDelete, Note: Note{Name: "x"}, Origin: bot}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("apagar sem versão: %v", err)
	}
	p, err := s.Propose(instA, Proposal{Scope: Company(), Action: ActDelete, Note: Note{Name: "x"}, Base: n.Version, Origin: bot})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accept(instA, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(instA, Company(), "x"); !errors.Is(err, ErrNotFound) {
		t.Fatal("não apagou")
	}
	if trash, _ := s.Trash(instA); len(trash) != 1 {
		t.Fatalf("%+v", trash)
	}
}

func TestEditProposalScope(t *testing.T) {
	s := open(t)
	p, _ := s.Propose(instA, Proposal{Scope: ProjectScope("p1"), Action: ActCreate, Note: note("x"), Origin: bot})
	bad := note("x")
	bad.Description = "a\nb"
	if _, err := s.EditProposal(instA, p.ID, bad, Company()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
	if _, err := s.EditProposal(instA, p.ID, note("x"), Company()); err != nil {
		t.Fatal(err)
	}
	s.Accept(instA, p.ID)
	if _, err := s.Read(instA, Company(), "x"); err != nil {
		t.Fatalf("não foi para a empresa: %v", err)
	}
	// Uma alteração não muda de scope.
	n, _ := s.Read(instA, Company(), "x")
	u, _ := s.Propose(instA, Proposal{Scope: Company(), Action: ActUpdate, Note: note("x"), Base: n.Version, Origin: bot})
	if _, err := s.EditProposal(instA, u.ID, note("x"), ProjectScope("p1")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
}

func TestAcceptAll(t *testing.T) {
	s := open(t)
	s.Create(instA, Company(), note("ocupado"), me)
	for _, name := range []string{"a", "b", "ocupado"} {
		s.Propose(instA, Proposal{Scope: Company(), Action: ActCreate, Note: note(name), Origin: bot})
	}
	acc, failed, err := s.AcceptAll(instA)
	if err != nil || len(acc) != 2 || len(failed) != 1 {
		t.Fatalf("%d aceites, %v falhadas, %v", len(acc), failed, err)
	}
	for _, e := range failed {
		if !errors.Is(e, ErrExists) {
			t.Fatal(e)
		}
	}
}

// Duas aceitações ao mesmo tempo: só uma aplica a proposta.
func TestConcurrentAccept(t *testing.T) {
	s := open(t)
	p, _ := s.Propose(instA, Proposal{Scope: Company(), Action: ActCreate, Note: note("x"), Origin: bot})
	var wg sync.WaitGroup
	res := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Accept(instA, p.ID)
			res <- err
		}()
	}
	wg.Wait()
	close(res)
	ok, decided := 0, 0
	for err := range res {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrDecided):
			decided++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || decided != 1 {
		t.Fatalf("ok=%d decidida=%d", ok, decided)
	}
	if j, _ := s.Journal(instA, Filter{Name: "x"}); len(j) != 1 {
		t.Fatalf("%d entradas no diário", len(j))
	}
}

func TestProposeValidation(t *testing.T) {
	s := open(t)
	cases := []Proposal{
		{Scope: Company(), Action: "mover", Note: note("x")},
		{Scope: Company(), Action: ActCreate, Note: Note{Name: "x"}},
		{Scope: ProjectScope("../x"), Action: ActCreate, Note: note("x")},
		{Scope: Company(), Action: ActUpdate, Note: note("x")},
	}
	for i, p := range cases {
		if _, err := s.Propose(instA, p); !errors.Is(err, ErrInvalid) {
			t.Errorf("caso %d: %v", i, err)
		}
	}
	if _, err := s.Propose("", Proposal{Scope: Company(), Action: ActCreate, Note: note("x")}); !errors.Is(err, ErrNoInstance) {
		t.Fatal(err)
	}
	if _, err := s.Accept(instA, `..\x`); !errors.Is(err, ErrNotFound) {
		t.Fatalf("id inválido: %v", err)
	}
}

// Uma proposta feita sobre uma versão antiga da nota não fica presa: quem
// decide vê a versão de agora e aceita por cima dela.
func TestAcceptOverChangedNote(t *testing.T) {
	s := open(t)
	n, _ := s.Create(instA, Company(), note("x"), me)
	upd := note("x")
	upd.Body = "proposta"
	p, _ := s.Propose(instA, Proposal{Scope: Company(), Action: ActUpdate, Note: upd, Base: n.Version, Origin: bot})
	mid := note("x")
	mid.Body = "entretanto"
	cur, _ := s.Update(instA, Company(), mid, n.Version, me)
	if _, err := s.Accept(instA, p.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("aceitar sobre nota mudada: %v", err)
	}

	// Sem dizer que versão se viu, ou com a que já não é a atual, nada muda.
	if _, err := s.AcceptOver(instA, p.ID, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("sem versão vista: %v", err)
	}
	if _, err := s.AcceptOver(instA, p.ID, n.Version); !errors.Is(err, ErrConflict) {
		t.Fatalf("com a versão antiga: %v", err)
	}
	if got, _ := s.Read(instA, Company(), "x"); got.Body != "entretanto" {
		t.Fatalf("uma recusa mudou a nota: %q", got.Body)
	}
	if pend, _ := s.Proposals(instA, Pending); len(pend) != 1 || pend[0].Base != n.Version {
		t.Fatalf("a proposta devia continuar pendente e como estava: %+v", pend)
	}

	done, err := s.AcceptOver(instA, p.ID, cur.Version)
	if err != nil || done.Status != Accepted || done.Base != cur.Version {
		t.Fatalf("%+v %v", done, err)
	}
	got, _ := s.Read(instA, Company(), "x")
	if got.Body != "proposta" || got.Version != done.Result {
		t.Fatalf("a nota ficou %q (versão %s, resultado %s)", got.Body, got.Version, done.Result)
	}
	// O diário guarda o que lá estava, para se poder voltar atrás.
	j, _ := s.Journal(instA, Filter{Name: "x"})
	last := j[0]
	for _, e := range j {
		if e.Version == got.Version {
			last = e
		}
	}
	if last.Origin != bot || last.Prev == nil || last.Prev.Body != "entretanto" {
		t.Fatalf("diário: %+v", last)
	}
	if _, err := s.AcceptOver(instA, p.ID, got.Version); !errors.Is(err, ErrDecided) {
		t.Fatalf("aceitar outra vez: %v", err)
	}

	// Uma remoção também; uma nota nova não tem versão por cima da qual aceitar.
	del, _ := s.Propose(instA, Proposal{Scope: Company(), Action: ActDelete, Note: Note{Name: "x"}, Base: n.Version, Origin: bot})
	if _, err := s.AcceptOver(instA, del.ID, got.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(instA, Company(), "x"); !errors.Is(err, ErrNotFound) {
		t.Fatal("não apagou")
	}
	nw, _ := s.Propose(instA, Proposal{Scope: Company(), Action: ActCreate, Note: note("y"), Origin: bot})
	if _, err := s.AcceptOver(instA, nw.ID, "qualquer"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nota nova: %v", err)
	}
	// A nota foi apagada entretanto: a alteração já não tem onde assentar.
	z, _ := s.Create(instA, Company(), note("z"), me)
	zu := note("z")
	zu.Body = "outra"
	zp, _ := s.Propose(instA, Proposal{Scope: Company(), Action: ActUpdate, Note: zu, Base: z.Version, Origin: bot})
	s.Delete(instA, Company(), "z", z.Version, me)
	if _, err := s.AcceptOver(instA, zp.ID, z.Version); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nota apagada: %v", err)
	}
	// Outra instância não aceita o que não é dela.
	if _, err := s.AcceptOver(instB, zp.ID, z.Version); err == nil {
		t.Fatal("outra instância aceitou")
	}
}
