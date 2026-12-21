//go:build !windows

package screen

// Supported diz se este sistema tem ecrã da máquina.
func Supported() bool { return false }

// Capture copia o ecrã principal, reduzido ao lado pedido.
func Capture(Options) (*Shot, error) { return nil, ErrUnsupported }

// Send entrega os eventos ao sistema, pela ordem dada.
func Send([]Event) error { return ErrUnsupported }
