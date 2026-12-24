//go:build !windows

package screen

// LoginEnv só faz diferença no Windows.
func LoginEnv() Env { return DefaultEnv() }
