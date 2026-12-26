// Package screen é o «ecrã da máquina»: capturas do ecrã principal para outro
// dispositivo do mesmo utilizador ver, e o rato e o teclado que ele manda de
// volta. Quem decide se isto se pode usar é o agent (internal/agent/screen.go);
// aqui só está o que fala com o sistema.
package screen

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/jpeg"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// DefaultSide e DefaultQuality são o tamanho (lado maior, em píxeis) e a
	// qualidade JPEG de uma imagem quando quem pede não escolhe.
	DefaultSide    = 1600
	DefaultQuality = 60
	// MinSide e MaxSide limitam o lado maior que se pode pedir.
	MinSide = 320
	MaxSide = 2560
	// MaxText é o texto que cabe num só evento, em caracteres.
	MaxText = 2000
	// MaxEvents é quantos eventos cabem num pedido.
	MaxEvents = 200
)

// ErrUnsupported diz que este sistema não tem ecrã da máquina.
var ErrUnsupported = errors.New("o ecrã da máquina só existe no Windows")

// Options é o que se pede a uma captura.
type Options struct {
	Side    int // lado maior da imagem; 0 = DefaultSide
	Quality int // qualidade JPEG, 1 a 100; 0 = DefaultQuality
}

// Clean põe as opções dentro dos limites.
func (o Options) Clean() Options {
	if o.Side == 0 {
		o.Side = DefaultSide
	}
	o.Side = min(max(o.Side, MinSide), MaxSide)
	if o.Quality == 0 {
		o.Quality = DefaultQuality
	}
	o.Quality = min(max(o.Quality, 20), 90)
	return o
}

// Shot é uma captura do ecrã principal ainda por comprimir.
type Shot struct {
	// Width e Height são os da imagem; ScreenW e ScreenH, os do ecrã.
	Width, Height    int
	ScreenW, ScreenH int
	// Pix é a imagem em RGBA, linha a linha, de cima para baixo.
	Pix []byte
	// Fast: a captura seguinte custa pouco (duplicação do ecrã), por isso
	// pode-se olhar para o ecrã mais vezes à espera de uma mudança.
	Fast bool
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Sum resume a imagem num número: duas capturas iguais dão o mesmo, e assim
// sabe-se que o ecrã não mudou sem a comprimir nem mandar.
func (s *Shot) Sum() uint32 {
	return crc32.Update(uint32(s.Width)<<16^uint32(s.Height), castagnoli, s.Pix)
}

// JPEG comprime a imagem.
func (s *Shot) JPEG(quality int) ([]byte, error) {
	return s.JPEGRect(image.Rect(0, 0, s.Width, s.Height), quality)
}

// JPEGRect comprime só um retângulo da imagem.
func (s *Shot) JPEGRect(r image.Rectangle, quality int) ([]byte, error) {
	if s.Width <= 0 || s.Height <= 0 || len(s.Pix) != s.Width*s.Height*4 {
		return nil, errors.New("captura mal formada")
	}
	full := image.Rect(0, 0, s.Width, s.Height)
	if r.Empty() || !r.In(full) {
		return nil, errors.New("retângulo fora da captura")
	}
	var buf bytes.Buffer
	img := (&image.RGBA{Pix: s.Pix, Stride: s.Width * 4, Rect: full}).SubImage(r)
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// patchGrid é a grelha a que se acerta um retângulo mudado: os blocos do
// JPEG têm 16 píxeis, e assim o bocado novo assenta nos blocos da imagem
// inteira, sem costuras à volta.
const patchGrid = 16

// Diff dá o retângulo, acertado à grelha, onde b difere de a (duas capturas
// do mesmo tamanho). Vazio se forem iguais ou de tamanhos diferentes.
func Diff(a, b *Shot) image.Rectangle {
	if a == nil || b == nil || a.Width != b.Width || a.Height != b.Height || len(a.Pix) != len(b.Pix) || len(b.Pix) != b.Width*b.Height*4 {
		return image.Rectangle{}
	}
	w, h, stride := b.Width, b.Height, b.Width*4
	row := func(y int) ([]byte, []byte) { return a.Pix[y*stride : (y+1)*stride], b.Pix[y*stride : (y+1)*stride] }
	top := 0
	for ; top < h; top++ {
		if x, y := row(top); !bytes.Equal(x, y) {
			break
		}
	}
	if top == h {
		return image.Rectangle{}
	}
	bottom := h - 1
	for ; bottom > top; bottom-- {
		if x, y := row(bottom); !bytes.Equal(x, y) {
			break
		}
	}
	left, right := w, -1
	for y := top; y <= bottom; y++ {
		x, z := row(y)
		// Só se procura fora do que já se sabe que mudou.
		for i := 0; i < left*4; i++ {
			if x[i] != z[i] {
				left = i / 4
				break
			}
		}
		for i := stride - 1; i >= (right+1)*4; i-- {
			if x[i] != z[i] {
				right = i / 4
				break
			}
		}
	}
	r := image.Rect(left/patchGrid*patchGrid, top/patchGrid*patchGrid,
		(right/patchGrid+1)*patchGrid, (bottom/patchGrid+1)*patchGrid)
	return r.Intersect(image.Rect(0, 0, w, h))
}

// Fit dá o tamanho de uma imagem de w por h reduzida para o lado maior não
// passar de side, sem a deformar. Nunca aumenta.
func Fit(w, h, side int) (int, int) {
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	long := max(w, h)
	if long <= side {
		return w, h
	}
	return max(1, (w*side+long/2)/long), max(1, (h*side+long/2)/long)
}

// Event é um gesto do rato ou do teclado vindo de quem está a ver.
type Event struct {
	// Type: move, down, up, click, double, wheel, key ou text.
	Type string `json:"type"`
	// X e Y são a posição no ecrã principal, de 0 (esquerda, cima) a 1.
	X float64 `json:"x,omitempty"`
	Y float64 `json:"y,omitempty"`
	// Button: left (omissão), right ou middle.
	Button string `json:"button,omitempty"`
	// Delta é a roda: positivo desloca para cima; 120 é um dente.
	Delta int `json:"delta,omitempty"`
	// Key é o nome de uma tecla (ver Keys); Mods, as que ficam carregadas
	// com ela: ctrl, alt, shift, win.
	Key  string   `json:"key,omitempty"`
	Mods []string `json:"mods,omitempty"`
	// Text é texto a escrever tal como vem.
	Text string `json:"text,omitempty"`
}

// keys são as teclas com nome e o código virtual de cada uma no Windows.
var keys = map[string]uint16{
	"Enter": 0x0D, "Tab": 0x09, "Escape": 0x1B, "Backspace": 0x08, "Delete": 0x2E, "Space": 0x20,
	"ArrowLeft": 0x25, "ArrowUp": 0x26, "ArrowRight": 0x27, "ArrowDown": 0x28,
	"Home": 0x24, "End": 0x23, "PageUp": 0x21, "PageDown": 0x22,
	"F1": 0x70, "F2": 0x71, "F3": 0x72, "F4": 0x73, "F5": 0x74, "F6": 0x75,
	"F7": 0x76, "F8": 0x77, "F9": 0x78, "F10": 0x79, "F11": 0x7A, "F12": 0x7B,
}

// mods são as teclas que se seguram com outra.
var mods = map[string]uint16{"ctrl": 0x11, "alt": 0x12, "shift": 0x10, "win": 0x5B}

// keyCode dá o código virtual de uma tecla: uma das que têm nome, ou uma
// letra ou um algarismo (para atalhos como Ctrl+V).
func keyCode(name string) (uint16, bool) {
	if vk, ok := keys[name]; ok {
		return vk, true
	}
	if len(name) == 1 {
		switch c := name[0]; {
		case c >= 'a' && c <= 'z':
			return uint16(c - 'a' + 'A'), true
		case c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			return uint16(c), true
		}
	}
	return 0, false
}

// Check valida um evento antes de ele chegar ao sistema.
func (e Event) Check() error {
	pos := func() error {
		if !(e.X >= 0 && e.X <= 1 && e.Y >= 0 && e.Y <= 1) {
			return fmt.Errorf("posição fora do ecrã (%v, %v)", e.X, e.Y)
		}
		return nil
	}
	button := func() error {
		switch e.Button {
		case "", "left", "right", "middle":
			return nil
		}
		return fmt.Errorf("botão desconhecido: %q", e.Button)
	}
	switch e.Type {
	case "move":
		return pos()
	case "down", "up", "click", "double":
		if err := button(); err != nil {
			return err
		}
		return pos()
	case "wheel":
		if e.Delta == 0 || e.Delta < -12000 || e.Delta > 12000 {
			return fmt.Errorf("roda fora dos limites: %d", e.Delta)
		}
		return pos()
	case "key":
		if _, ok := keyCode(e.Key); !ok {
			return fmt.Errorf("tecla desconhecida: %q", e.Key)
		}
		if len(e.Mods) > len(mods) {
			return errors.New("teclas a mais")
		}
		for _, m := range e.Mods {
			if _, ok := mods[m]; !ok {
				return fmt.Errorf("tecla desconhecida: %q", m)
			}
		}
		return nil
	case "text":
		if e.Text == "" || utf8.RuneCountInString(e.Text) > MaxText || !utf8.ValidString(e.Text) {
			return errors.New("texto vazio, grande demais ou mal formado")
		}
		return nil
	}
	return fmt.Errorf("evento desconhecido: %q", e.Type)
}

// CheckAll valida um pedido inteiro: ou vão todos os eventos, ou nenhum.
func CheckAll(events []Event) error {
	if len(events) == 0 {
		return errors.New("sem eventos")
	}
	if len(events) > MaxEvents {
		return errors.New("eventos a mais num só pedido")
	}
	for i, e := range events {
		if err := e.Check(); err != nil {
			return fmt.Errorf("evento %d: %w", i+1, err)
		}
	}
	return nil
}

// As marcas do SendInput do Windows (MOUSEEVENTF_* e KEYEVENTF_*).
const (
	mouseMove     = 0x0001
	mouseLeftDown = 0x0002
	mouseLeftUp   = 0x0004
	mouseRightDn  = 0x0008
	mouseRightUp  = 0x0010
	mouseMidDown  = 0x0020
	mouseMidUp    = 0x0040
	mouseWheel    = 0x0800
	mouseAbsolute = 0x8000

	keyExtended = 0x0001
	keyUp       = 0x0002
	keyUnicode  = 0x0004
)

// step é uma entrada para o sistema, ainda sem a forma dele.
type step struct {
	mouse    bool
	x, y     int32 // rato: posição de 0 a 65535 no ecrã principal
	data     int32 // rato: a roda
	flags    uint32
	vk, scan uint16 // teclado: código virtual, ou o carácter (com keyUnicode)
}

// extended são as teclas que o Windows só reconhece com a marca de tecla
// estendida (sem ela, as setas contam como as do teclado numérico).
var extended = map[uint16]bool{0x25: true, 0x26: true, 0x27: true, 0x28: true, 0x24: true, 0x23: true, 0x21: true, 0x22: true, 0x2E: true, 0x5B: true}

func buttonFlags(name string) (down, up uint32) {
	switch name {
	case "right":
		return mouseRightDn, mouseRightUp
	case "middle":
		return mouseMidDown, mouseMidUp
	}
	return mouseLeftDown, mouseLeftUp
}

func keyStep(vk uint16, up bool) step {
	s := step{vk: vk}
	if extended[vk] {
		s.flags |= keyExtended
	}
	if up {
		s.flags |= keyUp
	}
	return s
}

// plan traduz eventos já validados nas entradas a dar ao sistema, por ordem.
func plan(events []Event) []step {
	var out []step
	at := func(e Event, flags uint32, data int32) step {
		x := int32(e.X*65535 + 0.5)
		y := int32(e.Y*65535 + 0.5)
		return step{mouse: true, x: x, y: y, data: data, flags: mouseMove | mouseAbsolute | flags}
	}
	for _, e := range events {
		down, up := buttonFlags(e.Button)
		switch e.Type {
		case "move":
			out = append(out, at(e, 0, 0))
		case "down":
			out = append(out, at(e, down, 0))
		case "up":
			out = append(out, at(e, up, 0))
		case "click":
			out = append(out, at(e, down, 0), at(e, up, 0))
		case "double":
			out = append(out, at(e, down, 0), at(e, up, 0), at(e, down, 0), at(e, up, 0))
		case "wheel":
			out = append(out, at(e, mouseWheel, int32(e.Delta)))
		case "key":
			vk, _ := keyCode(e.Key)
			for _, m := range e.Mods {
				out = append(out, keyStep(mods[m], false))
			}
			out = append(out, keyStep(vk, false), keyStep(vk, true))
			for i := len(e.Mods) - 1; i >= 0; i-- {
				out = append(out, keyStep(mods[e.Mods[i]], true))
			}
		case "text":
			for _, r := range e.Text {
				switch r {
				case '\r':
				case '\n':
					out = append(out, keyStep(keys["Enter"], false), keyStep(keys["Enter"], true))
				case '\t':
					out = append(out, keyStep(keys["Tab"], false), keyStep(keys["Tab"], true))
				default:
					for _, u := range utf16.Encode([]rune{r}) {
						out = append(out, step{scan: u, flags: keyUnicode}, step{scan: u, flags: keyUnicode | keyUp})
					}
				}
			}
		}
	}
	return out
}
