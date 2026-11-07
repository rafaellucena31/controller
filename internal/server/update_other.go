//go:build !windows

package server

import "errors"

// triggerUpdate só está implementado no Windows, onde a tarefa agendada faz a
// troca. No Linux/WSL a atualização faz-se pelo systemd ou substituindo o
// binário e reiniciando o serviço.
func triggerUpdate(string) error {
	return errors.New("atualização remota só suportada no Windows")
}
