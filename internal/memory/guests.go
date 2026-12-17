package memory

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Conversas onde escreveu um convidado de coworking (sem «pode corrigir a
// memória»). A memória automática não grava sozinha nada que venha de uma
// delas: tudo o que tirar dali vai para «Por rever», marcado. Um ficheiro
// vazio por conversa, em guests/; fica até a conversa ser apagada.

func (s *Store) guestFile(inst, session string) (string, error) {
	key, err := InstanceKey(inst)
	if err != nil {
		return "", err
	}
	if !sessionRE.MatchString(session) {
		return "", ErrInvalid
	}
	return filepath.Join(s.instDir(key), "guests", session), nil
}

// MarkGuest regista que um convidado escreveu na conversa.
func (s *Store) MarkGuest(inst, session string) error {
	path, err := s.guestFile(inst, session)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}

// HasGuest diz se um convidado escreveu na conversa. Na dúvida (erro a ler),
// diz que sim.
func (s *Store) HasGuest(inst, session string) bool {
	path, err := s.guestFile(inst, session)
	if err != nil {
		return true
	}
	_, err = os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// ForgetGuest esquece a marca (a conversa foi apagada).
func (s *Store) ForgetGuest(inst, session string) {
	if path, err := s.guestFile(inst, session); err == nil {
		os.Remove(path)
	}
}
