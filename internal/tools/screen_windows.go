package tools

import (
	"context"
	"errors"
	"image"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	user32 = syscall.NewLazyDLL("user32.dll")
	gdi32  = syscall.NewLazyDLL("gdi32.dll")

	procGetSystemMetrics   = user32.NewProc("GetSystemMetrics")
	procGetDC              = user32.NewProc("GetDC")
	procReleaseDC          = user32.NewProc("ReleaseDC")
	procSetThreadDpiCtx    = user32.NewProc("SetThreadDpiAwarenessContext")
	procCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject       = gdi32.NewProc("SelectObject")
	procBitBlt             = gdi32.NewProc("BitBlt")
	procGetDIBits          = gdi32.NewProc("GetDIBits")
	procDeleteObject       = gdi32.NewProc("DeleteObject")
	procDeleteDC           = gdi32.NewProc("DeleteDC")
)

type bitmapInfoHeader struct {
	Size          uint32
	Width, Height int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

func metric(i int) int {
	v, _, _ := procGetSystemMetrics.Call(uintptr(i))
	return int(int32(v))
}

// captureScreen copia o ecrã do utilizador com sessão iniciada: o monitor
// principal ou, com all, todos. Só funciona num processo que corra nessa
// sessão (o COMPILOT corre; um serviço não).
func captureScreen(_ context.Context, all bool) (image.Image, error) {
	// O modo de DPI é do fio de execução: sem isto, num ecrã com escala (125%,
	// 150%) a captura vinha reduzida e desfocada.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if procSetThreadDpiCtx.Find() == nil {
		const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
		if old, _, _ := procSetThreadDpiCtx.Call(perMonitorV2); old != 0 {
			defer procSetThreadDpiCtx.Call(old)
		}
	}
	x, y, w, h := 0, 0, metric(0), metric(1) // SM_CXSCREEN, SM_CYSCREEN
	if all {
		x, y, w, h = metric(76), metric(77), metric(78), metric(79) // SM_*VIRTUALSCREEN
	}
	if w <= 0 || h <= 0 {
		return nil, errors.New("this machine has no screen to capture")
	}
	screen, _, _ := procGetDC.Call(0)
	if screen == 0 {
		return nil, errors.New("could not reach the screen (is a user signed in on this machine?)")
	}
	defer procReleaseDC.Call(0, screen)
	mem, _, _ := procCreateCompatibleDC.Call(screen)
	if mem == 0 {
		return nil, errors.New("could not prepare the screen capture")
	}
	defer procDeleteDC.Call(mem)
	bmp, _, _ := procCreateCompatBitmap.Call(screen, uintptr(w), uintptr(h))
	if bmp == 0 {
		return nil, errors.New("could not prepare the screen capture")
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(mem, bmp)
	const srcCopy, captureBlt = 0x00CC0020, 0x40000000
	ok, _, _ := procBitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), screen, uintptr(int32(x)), uintptr(int32(y)), srcCopy|captureBlt)
	procSelectObject.Call(mem, old)
	if ok == 0 {
		return nil, errors.New("the screen could not be captured (it may be locked, or no user is signed in)")
	}
	// Altura negativa: as linhas vêm de cima para baixo.
	bi := bitmapInfoHeader{Size: uint32(unsafe.Sizeof(bitmapInfoHeader{})), Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}
	pix := make([]byte, w*h*4)
	n, _, _ := procGetDIBits.Call(screen, bmp, 0, uintptr(h), uintptr(unsafe.Pointer(&pix[0])), uintptr(unsafe.Pointer(&bi)), 0)
	if n == 0 {
		return nil, errors.New("the screen could not be read")
	}
	// O Windows dá BGRA com o canal alfa a zero.
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+2], pix[i+3] = pix[i+2], pix[i], 0xff
	}
	return &image.RGBA{Pix: pix, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}, nil
}
