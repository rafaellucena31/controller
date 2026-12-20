package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// Estados de uma proposta.
const (
	Pending  = "pending"
	Accepted = "accepted"
	Rejected = "rejected"
)

// Marcas de uma proposta, para quem a revê.
const (
	FlagSecret    = "secret"    // parece ter um segredo
	FlagNoQuote   = "no-quote"  // a citação não está na conversa (extração)
	FlagReread    = "reread"    // de uma conversa relida: pode repetir o que já foi lido
	FlagPast      = "past"      // de «Processar conversas anteriores»
	FlagGuest     = "guest"     // de um convidado de coworking: aceita-se uma a uma
	FlagConnector = "connector" // a conversa leu memória externa
)

// ErrDecided é decidir (aceitar, rejeitar, editar) uma proposta já decidida.
var ErrDecided = errors.New("a proposta já foi decidida")

// Proposal é uma alteração à espera de aprovação em "Por rever": as notas da
// empresa, as importadas, e o que a extração automática não grava sozinha.
// Base é a versão da nota em que a proposta se baseia (para alterar ou
// apagar): se a nota mudou entretanto, aceitar dá conflito.
type Proposal struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Scope   Scope     `json:"scope"`
	Action  string    `json:"action"` // create, update ou delete
	Note    Note      `json:"note"`
	Base    string    `json:"base,omitempty"`
	Origin  Origin    `json:"origin"`
	Reason  string    `json:"reason,omitempty"`
	Flags   []string  `json:"flags,omitempty"`
	// Quote e Confidence vêm da extração automática: a frase da conversa que
	// justifica a nota e a confiança do modelo (high, medium, low).
	Quote      string    `json:"quote,omitempty"`
	Confidence string    `json:"confidence,omitempty"`
	Status     string    `json:"status"`
	Decided    time.Time `json:"decided,omitzero"`
	// Result é a versão da nota depois de aceite; Why é o motivo da rejeição.
	Result string `json:"result,omitempty"`
	Why    string `json:"why,omitempty"`
}

func (s *Store) reviewDir(key string) string { return filepath.Join(s.instDir(key), "review") }

func validProposal(p Proposal) error {
	switch p.Action {
	case ActCreate, ActUpdate:
		if err := p.Note.Validate(); err != nil {
			return err
		}
	case ActDelete:
		if err := ValidName(p.Note.Name); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: ação %q", ErrInvalid, p.Action)
	}
	if p.Action != ActCreate && p.Base == "" {
		return fmt.Errorf("%w: para alterar ou apagar é preciso a versão lida", ErrInvalid)
	}
	if !p.Scope.IsCompany() && !projectRE.MatchString(p.Scope.Project) {
		return fmt.Errorf("%w: projeto %q", ErrInvalid, p.Scope.Project)
	}
	return nil
}

// Propose guarda uma proposta. Não precisa da vez da instância: cada proposta
// é um ficheiro novo com nome único, escrito por temporário + rename, por isso
// pode ser chamada por outro processo (a importação) com o hub a correr.
func (s *Store) Propose(inst string, p Proposal) (Proposal, error) {
	key, err := InstanceKey(inst)
	if err != nil {
		return Proposal{}, err
	}
	p.ID, p.Status, p.Created = newID(), Pending, s.now()
	p.Decided, p.Result, p.Why = time.Time{}, "", ""
	p.Note.Version = ""
	if err := validProposal(p); err != nil {
		return Proposal{}, err
	}
	return p, s.saveProposal(key, p)
}

// ProposeWithApproval guarda a proposta e, se a opção estiver ligada, decide-a
// antes de libertar a instância. Uma falha de aplicação deixa-a para revisão.
func (s *Store) ProposeWithApproval(inst string, p Proposal) (Proposal, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Proposal{}, err
	}
	defer unlock()
	p, err = s.Propose(inst, p)
	if err != nil || slices.Contains(p.Flags, FlagSecret) || slices.Contains(p.Flags, FlagGuest) {
		return p, err
	}
	cfg, err := s.extractConfigLocked(key)
	if err != nil {
		return p, err
	}
	// A leitura automática tem a sua própria opção, mesmo quando a
	// conversa lida tem fontes externas.
	option := FlagConnector
	enabled := cfg.AutoAcceptConnector && slices.Contains(p.Flags, FlagConnector)
	if p.Origin.Author == "extract" {
		option, enabled = "extract", cfg.AutoAcceptExtract
	}
	if !enabled {
		return p, nil
	}
	done, err := s.acceptLocked(key, p.ID, option)
	if errors.Is(err, ErrConflict) || errors.Is(err, ErrExists) || errors.Is(err, ErrNotFound) {
		return p, nil
	}
	return done, err
}

func (s *Store) saveProposal(key string, p Proposal) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.root, "tmp"), filepath.Join(s.reviewDir(key), p.ID+".json"), b)
}

func (s *Store) proposalsLocked(key string) ([]Proposal, error) {
	entries, err := os.ReadDir(s.reviewDir(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Proposal
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := readFile(filepath.Join(s.reviewDir(key), e.Name()))
		if err != nil {
			continue
		}
		var p Proposal
		if json.Unmarshal(b, &p) == nil && p.ID+".json" == e.Name() {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, nil
}

// Proposals devolve as propostas com o estado pedido ("" = todas), das mais
// antigas para as mais recentes.
func (s *Store) Proposals(inst, status string) ([]Proposal, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return nil, err
	}
	defer unlock()
	all, err := s.proposalsLocked(key)
	if err != nil || status == "" {
		return all, err
	}
	var out []Proposal
	for _, p := range all {
		if p.Status == status {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *Store) pendingLocked(key, id string) (Proposal, error) {
	if !projectRE.MatchString(id) {
		return Proposal{}, ErrNotFound
	}
	b, err := readFile(filepath.Join(s.reviewDir(key), id+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return Proposal{}, ErrNotFound
	}
	if err != nil {
		return Proposal{}, err
	}
	var p Proposal
	if err := json.Unmarshal(b, &p); err != nil {
		return Proposal{}, err
	}
	if p.Status != Pending {
		return p, ErrDecided
	}
	return p, nil
}

// EditProposal muda o texto de uma proposta pendente e, numa nota nova, o
// scope (passar de projeto para empresa ou ao contrário).
func (s *Store) EditProposal(inst, id string, n Note, sc Scope) (Proposal, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Proposal{}, err
	}
	defer unlock()
	p, err := s.pendingLocked(key, id)
	if err != nil {
		return Proposal{}, err
	}
	if sc != p.Scope && p.Action != ActCreate {
		return Proposal{}, fmt.Errorf("%w: só uma nota nova pode mudar de scope", ErrInvalid)
	}
	if p.Action == ActDelete {
		return Proposal{}, fmt.Errorf("%w: uma remoção não se edita", ErrInvalid)
	}
	if p.Action == ActUpdate && n.Name != p.Note.Name {
		return Proposal{}, fmt.Errorf("%w: uma alteração não muda o nome da nota", ErrInvalid)
	}
	n.Version = ""
	p.Note, p.Scope = n, sc
	if err := validProposal(p); err != nil {
		return Proposal{}, err
	}
	return p, s.saveProposal(key, p)
}

// Accept aplica uma proposta pendente. A nota fica com a origem da proposta
// (quem a propôs) e o diário regista-a; o aceite em si fica na proposta.
// Se a nota mudou desde a proposta dá ErrConflict; se o nome de uma nota nova
// já foi usado, ErrExists. Em ambos os casos a proposta fica pendente.
func (s *Store) Accept(inst, id string) (Proposal, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Proposal{}, err
	}
	defer unlock()
	return s.acceptLocked(key, id, "")
}

// AcceptOver aceita uma alteração ou remoção cuja nota mudou depois de a
// proposta ser feita. seen é a versão atual da nota, que quem decide acabou de
// ver: a proposta passa a assentar nela e substitui-a. Se a nota voltou a
// mudar entretanto dá ErrConflict (e a proposta fica pendente, como antes).
func (s *Store) AcceptOver(inst, id, seen string) (Proposal, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Proposal{}, err
	}
	defer unlock()
	p, err := s.pendingLocked(key, id)
	if err != nil {
		return p, err
	}
	if p.Action == ActCreate || seen == "" {
		return p, fmt.Errorf("%w: só uma alteração ou uma remoção se aceita por cima de outra versão", ErrInvalid)
	}
	cur, err := s.readLocked(key, p.Scope, p.Note.Name)
	if err != nil {
		return p, err
	}
	if cur.Version != seen {
		return p, ErrConflict
	}
	p.Base = seen
	if err := s.saveProposal(key, p); err != nil {
		return p, err
	}
	return s.acceptLocked(key, id, "")
}

func (s *Store) acceptLocked(key, id, auto string) (Proposal, error) {
	p, err := s.pendingLocked(key, id)
	if err != nil {
		return p, err
	}
	p.Origin.AutoAccepted = auto
	var out Note
	switch p.Action {
	case ActCreate:
		out, err = s.putLocked(key, p.Scope, p.Note, "")
		if err == nil {
			err = s.appendLocked(key, Entry{Scope: p.Scope, Name: out.Name, Action: ActCreate, Origin: p.Origin, Version: out.Version})
		}
	case ActUpdate:
		out, err = s.updateLocked(key, p.Scope, p.Note, p.Base, p.Origin)
	case ActDelete:
		_, err = s.deleteLocked(key, p.Scope, p.Note.Name, p.Base, p.Origin)
	}
	if err != nil {
		return p, err
	}
	p.Status, p.Decided, p.Result = Accepted, s.now(), out.Version
	return p, s.saveProposal(key, p)
}

// AcceptAll aceita todas as propostas pendentes que se possam aplicar e
// devolve as que ficaram por aceitar (conflito, nome ocupado...).
func (s *Store) AcceptAll(inst string) (accepted []Proposal, failed map[string]error, err error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	all, err := s.proposalsLocked(key)
	if err != nil {
		return nil, nil, err
	}
	failed = map[string]error{}
	for _, p := range all {
		if p.Status != Pending || slices.Contains(p.Flags, FlagGuest) || slices.Contains(p.Flags, FlagConnector) {
			continue // convidados e conectores exigem aceitação individual
		}
		if done, err := s.acceptLocked(key, p.ID, ""); err != nil {
			failed[p.ID] = err
		} else {
			accepted = append(accepted, done)
		}
	}
	return accepted, failed, nil
}

// Reject rejeita uma proposta pendente. Fica guardada com o motivo, para que
// não volte a ser proposta.
func (s *Store) Reject(inst, id, why string) (Proposal, error) {
	key, unlock, err := s.lock(inst)
	if err != nil {
		return Proposal{}, err
	}
	defer unlock()
	p, err := s.pendingLocked(key, id)
	if err != nil {
		return p, err
	}
	p.Status, p.Decided, p.Why = Rejected, s.now(), strings.TrimSpace(why)
	return p, s.saveProposal(key, p)
}
