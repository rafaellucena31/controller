//go:build !windows

package tools

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// captureScreen no macOS usa o screencapture do sistema (o Terminal ou a app
// que lança o agent precisa da permissão «Gravação do ecrã»). Com vários
// monitores só o principal é capturado.
func captureScreen(ctx context.Context, _ bool) (image.Image, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("screenshots are not supported on this machine's system")
	}
	f, err := os.CreateTemp("", "compilot-screen-*.png")
	if err != nil {
		return nil, err
	}
	f.Close()
	defer os.Remove(f.Name())
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "screencapture", "-x", "-t", "png", f.Name()).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("screencapture failed: %v %s", err, strings.TrimSpace(string(out)))
	}
	r, err := os.Open(f.Name())
	if err != nil {
		return nil, err
	}
	defer r.Close()
	pic, err := png.Decode(r)
	if err != nil {
		return nil, errors.New("the screen could not be captured (does this app have the Screen Recording permission?)")
	}
	return pic, nil
}
