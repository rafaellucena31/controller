//go:build !windows

package desk

import (
	"context"
	"errors"
)

// Local responde aos pedidos screen.*. Só há ecrã no Windows.
func Local(func(string, ...any)) (call func(context.Context, string, []byte) ([]byte, error), stop func(), err error) {
	return nil, nil, errors.New("--screen só funciona no Windows")
}
