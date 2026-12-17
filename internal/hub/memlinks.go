package hub

import (
	"errors"
	"fmt"
	"slices"
)

// Ligações de memória: um projeto pode ler a memória de outros projetos da
// mesma instância. A lista do projeto é a que as conversas novas usam; uma
// conversa pode ter a sua própria (Session.MemoryFrom não nil), que substitui
// a do projeto. As listas nunca são alteradas no lugar (cada alteração grava
// uma lista nova), por isso as cópias devolvidas pelo Store podem partilhá-las.

// validLinks confere uma lista de ligações: só projetos da instância, sem o
// próprio e sem repetidos. Chamar com s.mu.
func (s *Store) validLinks(instance, self string, from []string) ([]string, error) {
	out := []string{}
	for _, id := range from {
		if id == self || slices.Contains(out, id) {
			continue
		}
		ok := false
		for _, p := range s.data.Projects {
			ok = ok || p.ID == id && p.Instance == instance
		}
		if !ok {
			return nil, fmt.Errorf("o projeto %q não existe nesta instância", id)
		}
		out = append(out, id)
	}
	return out, nil
}

// SetProjectMemory muda os projetos cuja memória um projeto lê.
func (s *Store) SetProjectMemory(id, instance string, from []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	links, err := s.validLinks(instance, id, from)
	if err != nil {
		return nil, err
	}
	for i := range s.data.Projects {
		if p := &s.data.Projects[i]; p.ID == id && p.Instance == instance {
			p.MemoryFrom = links
			return links, s.save()
		}
	}
	return nil, errors.New("projeto desconhecido")
}

// SetSessionMemory muda os projetos cuja memória uma conversa lê. nil volta
// a seguir o projeto; uma lista vazia é "nenhum".
// SetSessionFork regista de onde nasceu uma conversa feita por fork.
func (s *Store) SetSessionFork(id, instance, from string, at int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for i := range s.data.Sessions {
		x := &s.data.Sessions[i]
		if x.ID == id && s.inInstance(x.Project, instance) {
			x.ForkOf, x.ForkAt = from, at
			return s.save()
		}
	}
	return errors.New("sessão desconhecida")
}

func (s *Store) SetSessionMemory(id, instance string, from *[]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for i := range s.data.Sessions {
		x := &s.data.Sessions[i]
		if x.ID != id {
			continue
		}
		if !s.inInstance(x.Project, instance) {
			break
		}
		if from == nil {
			x.MemoryFrom = nil
			return s.save()
		}
		links, err := s.validLinks(instance, x.Project, *from)
		if err != nil {
			return err
		}
		x.MemoryFrom = &links
		return s.save()
	}
	return errors.New("sessão desconhecida")
}

func (s *Store) inInstance(project, instance string) bool {
	for _, p := range s.data.Projects {
		if p.ID == project && p.Instance == instance {
			return true
		}
	}
	return false
}

// SessionIn procura uma sessão e o seu projeto, só se o projeto for da
// instância. Uma sessão de outra instância é tratada como inexistente.
func (s *Store) SessionIn(id, instance string) (Session, Project, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for _, x := range s.data.Sessions {
		if x.ID != id {
			continue
		}
		for _, p := range s.data.Projects {
			if p.ID == x.Project && p.Instance == instance {
				return x, p, true
			}
		}
		break
	}
	return Session{}, Project{}, false
}

// MemoryLinks é a lista de projetos cuja memória uma conversa lê: a da
// conversa, se tiver uma, senão a do projeto; só os que ainda existem na
// instância do projeto. sess pode ser nil (conversa nova).
func (s *Store) MemoryLinks(sess *Session, p Project) []string {
	from := p.MemoryFrom
	if sess != nil && sess.MemoryFrom != nil {
		from = *sess.MemoryFrom
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	out := []string{}
	for _, id := range from {
		if id != p.ID && s.inInstance(id, p.Instance) {
			out = append(out, id)
		}
	}
	return out
}

// MemoryRead é o valor de ChatRequest.Memory e RemoteConf.Memory para um
// pedido que só pode ler a memória.
const MemoryRead = "read"

func (h *Hub) projectSetMemory(inst string, data []byte) ([]byte, error) {
	var req struct {
		Project    string   `json:"project"`
		MemoryFrom []string `json:"memory_from"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	links, err := h.cfg.Store.SetProjectMemory(req.Project, inst, req.MemoryFrom)
	if err != nil {
		return nil, err
	}
	return reply(map[string]any{"memory_from": links})
}

// sessionSetMemory muda as memórias ligadas de uma conversa. memory_from a
// null (ou ausente) volta a seguir o projeto; [] é "nenhuma".
func (h *Hub) sessionSetMemory(inst string, data []byte) ([]byte, error) {
	var req struct {
		Session    string    `json:"session"`
		MemoryFrom *[]string `json:"memory_from"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if err := h.cfg.Store.SetSessionMemory(req.Session, inst, req.MemoryFrom); err != nil {
		return nil, err
	}
	s, p, _ := h.cfg.Store.SessionIn(req.Session, inst)
	return reply(map[string]any{"memory_from": s.MemoryFrom, "effective": h.cfg.Store.MemoryLinks(&s, p)})
}
