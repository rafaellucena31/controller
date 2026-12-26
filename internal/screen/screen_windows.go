package screen

import (
	"errors"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procGetSystemMetrics   = user32.NewProc("GetSystemMetrics")
	procGetDC              = user32.NewProc("GetDC")
	procReleaseDC          = user32.NewProc("ReleaseDC")
	procSetThreadDpiCtx    = user32.NewProc("SetThreadDpiAwarenessContext")
	procGetCursorInfo      = user32.NewProc("GetCursorInfo")
	procGetIconInfo        = user32.NewProc("GetIconInfo")
	procDrawIconEx         = user32.NewProc("DrawIconEx")
	procSendInput          = user32.NewProc("SendInput")
	procCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject       = gdi32.NewProc("SelectObject")
	procBitBlt             = gdi32.NewProc("BitBlt")
	procStretchBlt         = gdi32.NewProc("StretchBlt")
	procSetStretchBltMode  = gdi32.NewProc("SetStretchBltMode")
	procSetBrushOrgEx      = gdi32.NewProc("SetBrushOrgEx")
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

type cursorInfo struct {
	Size   uint32
	Flags  uint32
	Cursor uintptr
	X, Y   int32
}

type iconInfo struct {
	Icon     int32
	HotX     uint32
	HotY     uint32
	Mask     uintptr
	ColorBmp uintptr
}

// Supported diz se este sistema tem ecrã da máquina.
func Supported() bool { return true }

func metric(i int) int {
	v, _, _ := procGetSystemMetrics.Call(uintptr(i))
	return int(int32(v))
}

// physical põe o fio de execução a ver píxeis verdadeiros: sem isto, num ecrã
// com escala (125%, 150%) a captura vinha reduzida e o rato ia parar ao lado.
// Chama-se com o fio preso (runtime.LockOSThread); devolve como desfazer.
func physical() func() {
	if procSetThreadDpiCtx.Find() != nil {
		return func() {}
	}
	const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	old, _, _ := procSetThreadDpiCtx.Call(perMonitorV2)
	if old == 0 {
		return func() {}
	}
	return func() { procSetThreadDpiCtx.Call(old) }
}

// Capture copia o ecrã principal de quem tem sessão iniciada, reduzido ao lado
// pedido, com o ponteiro do rato desenhado. Só funciona num processo dessa
// sessão (o COMPILOT corre nela; um serviço não). Usa a duplicação do ecrã
// (dup_windows.go) e, onde ela não dá, a cópia de sempre.
func Capture(o Options) (*Shot, error) {
	o = o.Clean()
	if s, ok := theDup.capture(o); ok {
		return s, nil
	}
	return captureGDI(o)
}

// captureGDI é a cópia pelo GDI: mais lenta (o BitBlt do ecrã custa dezenas de
// milissegundos), mas funciona em todo o lado, incluindo o ecrã bloqueado.
func captureGDI(o Options) (*Shot, error) {
	o = o.Clean()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer physical()()

	sw, sh := metric(0), metric(1) // SM_CXSCREEN, SM_CYSCREEN
	if sw <= 0 || sh <= 0 {
		return nil, errors.New("esta máquina não tem ecrã para mostrar")
	}
	w, h := Fit(sw, sh, o.Side)
	screen, _, _ := procGetDC.Call(0)
	if screen == 0 {
		return nil, errors.New("não cheguei ao ecrã (há alguém com sessão iniciada nesta máquina?)")
	}
	defer procReleaseDC.Call(0, screen)
	mem, _, _ := procCreateCompatibleDC.Call(screen)
	if mem == 0 {
		return nil, errors.New("não consegui preparar a captura do ecrã")
	}
	defer procDeleteDC.Call(mem)
	bmp, _, _ := procCreateCompatBitmap.Call(screen, uintptr(w), uintptr(h))
	if bmp == 0 {
		return nil, errors.New("não consegui preparar a captura do ecrã")
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(mem, bmp)
	const srcCopy, captureBlt, halftone = 0x00CC0020, 0x40000000, 4
	var ok uintptr
	if w == sw && h == sh {
		ok, _, _ = procBitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), screen, 0, 0, srcCopy|captureBlt)
	} else {
		// HALFTONE faz a média dos píxeis: o texto reduzido continua legível.
		procSetStretchBltMode.Call(mem, halftone)
		procSetBrushOrgEx.Call(mem, 0, 0, 0)
		ok, _, _ = procStretchBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), screen, 0, 0, uintptr(sw), uintptr(sh), srcCopy|captureBlt)
	}
	if ok != 0 {
		drawCursor(mem, w, h, sw, sh)
	}
	procSelectObject.Call(mem, old)
	if ok == 0 {
		return nil, errors.New("o ecrã não se deixou copiar (pode estar bloqueado, ou sem sessão iniciada)")
	}
	// Altura negativa: as linhas vêm de cima para baixo.
	bi := bitmapInfoHeader{Size: uint32(unsafe.Sizeof(bitmapInfoHeader{})), Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}
	pix := make([]byte, w*h*4)
	n, _, _ := procGetDIBits.Call(screen, bmp, 0, uintptr(h), uintptr(unsafe.Pointer(&pix[0])), uintptr(unsafe.Pointer(&bi)), 0)
	if n == 0 {
		return nil, errors.New("não consegui ler a captura do ecrã")
	}
	// O Windows dá BGRA com o canal alfa a zero.
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+2], pix[i+3] = pix[i+2], pix[i], 0xff
	}
	return &Shot{Width: w, Height: h, ScreenW: sw, ScreenH: sh, Pix: pix}, nil
}

// drawCursor desenha o ponteiro do rato na captura: o BitBlt não o traz, e sem
// ele quem está a ver não sabe onde vai clicar.
func drawCursor(dc uintptr, w, h, sw, sh int) {
	ci := cursorInfo{Size: uint32(unsafe.Sizeof(cursorInfo{}))}
	const showing = 1
	if ok, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); ok == 0 || ci.Flags&showing == 0 || ci.Cursor == 0 {
		return
	}
	var ii iconInfo
	if ok, _, _ := procGetIconInfo.Call(ci.Cursor, uintptr(unsafe.Pointer(&ii))); ok != 0 {
		// GetIconInfo cria cópias dos mapas de bits: são de quem chama.
		if ii.Mask != 0 {
			procDeleteObject.Call(ii.Mask)
		}
		if ii.ColorBmp != 0 {
			procDeleteObject.Call(ii.ColorBmp)
		}
	}
	x := int(ci.X)*w/sw - int(ii.HotX)
	y := int(ci.Y)*h/sh - int(ii.HotY)
	const diNormal = 3
	procDrawIconEx.Call(dc, uintptr(int32(x)), uintptr(int32(y)), ci.Cursor, 0, 0, 0, 0, diNormal)
}

// As duas formas da estrutura INPUT do Windows. O bloco interior fica
// alinhado como a união de lá (8 bytes em 64 bits), e os dois têm o mesmo
// tamanho.
type mouseInput struct {
	typ uint32
	mi  struct {
		dx, dy    int32
		mouseData uint32
		flags     uint32
		time      uint32
		extra     uintptr
	}
}

type keybdInput struct {
	typ uint32
	ki  struct {
		vk, scan uint16
		flags    uint32
		time     uint32
		extra    uintptr
		_        [8]byte
	}
}

// sendInput é o SendInput do Windows; os testes trocam-no.
var sendInput = func(in []mouseInput) (int, error) {
	n, _, err := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if int(n) != len(in) {
		return int(n), err
	}
	return int(n), nil
}

// Send entrega os eventos ao sistema, pela ordem dada. Uma janela a correr
// como administrador e o ecrã de bloqueio não os aceitam.
func Send(events []Event) error {
	if err := CheckAll(events); err != nil {
		return err
	}
	steps := plan(events)
	if len(steps) == 0 {
		return nil
	}
	in := make([]mouseInput, len(steps))
	for i, s := range steps {
		if s.mouse {
			in[i].typ = 0 // INPUT_MOUSE
			in[i].mi.dx, in[i].mi.dy, in[i].mi.mouseData, in[i].mi.flags = s.x, s.y, uint32(s.data), s.flags
			continue
		}
		k := (*keybdInput)(unsafe.Pointer(&in[i]))
		k.typ = 1 // INPUT_KEYBOARD
		k.ki.vk, k.ki.scan, k.ki.flags = s.vk, s.scan, s.flags
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer physical()()
	if n, _ := sendInput(in); n != len(in) {
		return errors.New("o Windows não aceitou o rato ou o teclado (uma janela de administrador ou o ecrã de bloqueio à frente?)")
	}
	return nil
}
