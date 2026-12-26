package screen

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// A captura rápida: a «duplicação do ecrã» do Windows (DXGI Desktop
// Duplication). O sistema entrega a imagem que já compôs para o monitor, em
// vez de a mandar copiar outra vez (o BitBlt do ecrã custa dezenas de
// milissegundos), e só quando ela muda. Não serve em todo o lado (um ecrã
// rodado ou em HDR, o ecrã bloqueado, uma sessão sem placa gráfica): aí
// Capture continua a usar a cópia de sempre (captureGDI).

var (
	dxgi  = syscall.NewLazyDLL("dxgi.dll")
	d3d11 = syscall.NewLazyDLL("d3d11.dll")

	procCreateDXGIFactory1 = dxgi.NewProc("CreateDXGIFactory1")
	procD3D11CreateDevice  = d3d11.NewProc("D3D11CreateDevice")
	procCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	procGetObject          = gdi32.NewProc("GetObjectW")
	procGdiFlush           = gdi32.NewProc("GdiFlush")
)

type guid struct {
	a    uint32
	b, c uint16
	d    [8]byte
}

var (
	iidFactory1  = guid{0x770aae78, 0xf26f, 0x4dba, [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	iidOutput1   = guid{0x00cddea8, 0x939b, 0x4b83, [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
	iidTexture2D = guid{0x6f15aaf2, 0xd208, 0x4e89, [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
)

// As posições dos métodos nas tabelas das interfaces (as três primeiras são
// sempre QueryInterface, AddRef e Release).
const (
	vQueryInterface = 0
	vRelease        = 2

	vFactoryEnumAdapters = 7
	vAdapterEnumOutputs  = 7
	vOutputGetDesc       = 7
	vOutput1Duplicate    = 22

	vDuplGetDesc      = 7
	vDuplAcquireFrame = 8
	vDuplReleaseFrame = 14

	vDeviceCreateTexture2D = 5
	vTextureGetDesc        = 10
	vContextMap            = 14
	vContextUnmap          = 15
	vContextCopyResource   = 47
)

const (
	hrWaitTimeout = 0x887A0027 // DXGI_ERROR_WAIT_TIMEOUT: não há imagem nova
	hrNotFound    = 0x887A0002 // DXGI_ERROR_NOT_FOUND: acabou a lista

	formatBGRA8  = 87 // DXGI_FORMAT_B8G8R8A8_UNORM
	usageStaging = 3
	cpuRead      = 0x20000
	mapRead      = 1
)

type outputDesc struct {
	Name     [32]uint16
	Left     int32
	Top      int32
	Right    int32
	Bottom   int32
	Attached int32
	Rotation uint32
	Monitor  uintptr
}

type frameInfo struct {
	LastPresent     int64
	LastMouse       int64
	Accumulated     uint32
	RectsCoalesced  int32
	ProtectedMasked int32
	PointerX        int32
	PointerY        int32
	PointerVisible  int32
	MetadataSize    uint32
	PointerShape    uint32
}

type texture2DDesc struct {
	Width, Height  uint32
	MipLevels      uint32
	ArraySize      uint32
	Format         uint32
	SampleCount    uint32
	SampleQuality  uint32
	Usage          uint32
	BindFlags      uint32
	CPUAccessFlags uint32
	MiscFlags      uint32
}

type mappedSubresource struct {
	Data       unsafe.Pointer
	RowPitch   uint32
	DepthPitch uint32
}

type bitmapObject struct {
	Type       int32
	Width      int32
	Height     int32
	WidthBytes int32
	Planes     uint16
	BitsPixel  uint16
	Bits       uintptr
}

// comObj é um objeto COM: começa pelo ponteiro para a tabela dos métodos.
type comObj struct{ vtbl *[64]uintptr }

func (o *comObj) ptr() uintptr { return uintptr(unsafe.Pointer(o)) }

// com chama o método n de um objeto COM e devolve o HRESULT.
func com(obj *comObj, n int, args ...uintptr) uint32 {
	r, _, _ := syscall.SyscallN(obj.vtbl[n], append([]uintptr{obj.ptr()}, args...)...)
	return uint32(r)
}

func release(objs ...**comObj) {
	for _, o := range objs {
		if *o != nil {
			com(*o, vRelease)
			*o = nil
		}
	}
}

func failed(hr uint32) bool { return hr&0x80000000 != 0 }

// dup é a duplicação do ecrã principal, aberta enquanto houver quem peça
// imagens.
type dup struct {
	mu sync.Mutex

	device, context, dupl, staging *comObj
	w, h                           int

	// A última imagem do ecrã (BGRA, sem o ponteiro do rato). Sem imagem nova
	// é esta que vale.
	frame []byte
	have  bool
	tmp   []byte // espaço de trabalho da redução

	// A última captura entregue e o que a fez: se nada mudou, entrega-se a
	// mesma, sem a refazer.
	last     *Shot
	lastSide int
	lastCur  cursorState

	off   time.Time // não se tenta abrir outra vez antes disto
	fails int       // quantas vezes seguidas não deu
	idle  *time.Timer
}

type cursorState struct {
	handle  uintptr
	x, y    int32
	showing bool
}

var theDup dup

// dupIdle: sem pedidos durante este tempo, a duplicação fecha-se (não fica a
// ocupar a placa gráfica com ninguém a ver).
const dupIdle = 10 * time.Second

// dupRetry: depois de falhar, só se tenta abrir outra vez passado este tempo,
// cada vez mais (há máquinas onde o Windows a recusa sempre: tentar custa
// dezenas de milissegundos, que não se gastam a cada imagem).
var dupRetry = []time.Duration{3 * time.Second, 15 * time.Second, time.Minute, 5 * time.Minute}

func (d *dup) close() {
	release(&d.staging, &d.dupl, &d.context, &d.device)
	d.frame, d.have, d.last, d.tmp = nil, false, nil, nil
}

// open abre a duplicação do ecrã principal: procura a placa a que ele está
// ligado e cria nela o dispositivo (num portátil com duas placas, o ecrã pode
// não estar na primeira).
func (d *dup) open() error {
	if procCreateDXGIFactory1.Find() != nil || procD3D11CreateDevice.Find() != nil {
		return errors.New("este Windows não tem duplicação do ecrã")
	}
	var factory *comObj
	if hr, _, _ := procCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidFactory1)), uintptr(unsafe.Pointer(&factory))); failed(uint32(hr)) {
		return fmt.Errorf("CreateDXGIFactory1: %#x", uint32(hr))
	}
	defer release(&factory)
	for a := 0; ; a++ {
		var adapter *comObj
		if hr := com(factory, vFactoryEnumAdapters, uintptr(a), uintptr(unsafe.Pointer(&adapter))); failed(hr) {
			if hr == hrNotFound {
				return errors.New("não encontrei o ecrã principal em nenhuma placa gráfica")
			}
			return fmt.Errorf("EnumAdapters: %#x", hr)
		}
		err, found := d.openOn(adapter)
		release(&adapter)
		if found {
			return err
		}
	}
}

// openOn procura o ecrã principal nesta placa (found) e abre-o.
func (d *dup) openOn(adapter *comObj) (err error, found bool) {
	for o := 0; ; o++ {
		var output *comObj
		if hr := com(adapter, vAdapterEnumOutputs, uintptr(o), uintptr(unsafe.Pointer(&output))); failed(hr) {
			return nil, false
		}
		var desc outputDesc
		hr := com(output, vOutputGetDesc, uintptr(unsafe.Pointer(&desc)))
		if failed(hr) || desc.Attached == 0 || desc.Left != 0 || desc.Top != 0 {
			release(&output)
			continue
		}
		defer release(&output)
		const rotationIdentity = 1
		if desc.Rotation > rotationIdentity {
			return errors.New("o ecrã está rodado"), true
		}
		var device, context *comObj
		const sdkVersion = 7
		if hr, _, _ := procD3D11CreateDevice.Call(adapter.ptr(), 0, 0, 0, 0, 0, sdkVersion,
			uintptr(unsafe.Pointer(&device)), 0, uintptr(unsafe.Pointer(&context))); failed(uint32(hr)) {
			return fmt.Errorf("D3D11CreateDevice: %#x", uint32(hr)), true
		}
		var output1, dupl *comObj
		if hr := com(output, vQueryInterface, uintptr(unsafe.Pointer(&iidOutput1)), uintptr(unsafe.Pointer(&output1))); failed(hr) {
			release(&context, &device)
			return fmt.Errorf("IDXGIOutput1: %#x", hr), true
		}
		hr = com(output1, vOutput1Duplicate, device.ptr(), uintptr(unsafe.Pointer(&dupl)))
		release(&output1)
		if failed(hr) {
			release(&context, &device)
			return fmt.Errorf("DuplicateOutput: %#x", hr), true
		}
		var dd [40]byte // DXGI_OUTDUPL_DESC (36 bytes)
		com(dupl, vDuplGetDesc, uintptr(unsafe.Pointer(&dd[0])))
		format := *(*uint32)(unsafe.Pointer(&dd[16]))
		rotation := *(*uint32)(unsafe.Pointer(&dd[28]))
		if format != formatBGRA8 || rotation > rotationIdentity {
			release(&dupl, &context, &device)
			return fmt.Errorf("formato do ecrã que não sei ler (%d, rotação %d)", format, rotation), true
		}
		d.device, d.context, d.dupl = device, context, dupl
		d.w, d.h = int(desc.Right-desc.Left), int(desc.Bottom-desc.Top)
		d.frame, d.have, d.last = nil, false, nil
		return nil, true
	}
}

// next traz a imagem nova do ecrã para d.frame, se houver. wait é quanto se
// espera por ela (só na primeira é preciso: as seguintes podem não existir).
func (d *dup) next(wait time.Duration) error {
	var info frameInfo
	var resource *comObj
	hr := com(d.dupl, vDuplAcquireFrame, uintptr(wait/time.Millisecond), uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&resource)))
	if hr == hrWaitTimeout {
		if d.have {
			return nil
		}
		return errors.New("o ecrã ainda não deu imagem")
	}
	if failed(hr) {
		return fmt.Errorf("AcquireNextFrame: %#x", hr)
	}
	defer com(d.dupl, vDuplReleaseFrame)
	defer release(&resource)
	if d.have && info.LastPresent == 0 {
		return nil // só o rato mexeu: a imagem é a mesma
	}
	var tex *comObj
	if hr := com(resource, vQueryInterface, uintptr(unsafe.Pointer(&iidTexture2D)), uintptr(unsafe.Pointer(&tex))); failed(hr) {
		return fmt.Errorf("ID3D11Texture2D: %#x", hr)
	}
	defer release(&tex)
	var td texture2DDesc
	com(tex, vTextureGetDesc, uintptr(unsafe.Pointer(&td)))
	if td.Format != formatBGRA8 || int(td.Width) != d.w || int(td.Height) != d.h {
		return fmt.Errorf("a imagem do ecrã mudou de forma (%dx%d, formato %d)", td.Width, td.Height, td.Format)
	}
	if d.staging == nil {
		sd := texture2DDesc{Width: td.Width, Height: td.Height, MipLevels: 1, ArraySize: 1, Format: td.Format,
			SampleCount: 1, Usage: usageStaging, CPUAccessFlags: cpuRead}
		if hr := com(d.device, vDeviceCreateTexture2D, uintptr(unsafe.Pointer(&sd)), 0, uintptr(unsafe.Pointer(&d.staging))); failed(hr) {
			return fmt.Errorf("CreateTexture2D: %#x", hr)
		}
	}
	com(d.context, vContextCopyResource, d.staging.ptr(), tex.ptr())
	var m mappedSubresource
	if hr := com(d.context, vContextMap, d.staging.ptr(), 0, mapRead, 0, uintptr(unsafe.Pointer(&m))); failed(hr) {
		return fmt.Errorf("Map: %#x", hr)
	}
	defer com(d.context, vContextUnmap, d.staging.ptr(), 0)
	pitch := int(m.RowPitch)
	if m.Data == nil || pitch < d.w*4 {
		return errors.New("a imagem do ecrã veio mal formada")
	}
	if len(d.frame) != d.w*d.h*4 {
		d.frame = make([]byte, d.w*d.h*4)
	}
	src := unsafe.Slice((*byte)(m.Data), pitch*(d.h-1)+d.w*4)
	for y := 0; y < d.h; y++ {
		copy(d.frame[y*d.w*4:(y+1)*d.w*4], src[y*pitch:y*pitch+d.w*4])
	}
	d.have = true
	d.last = nil
	return nil
}

// cursor diz onde está o ponteiro do rato agora.
func cursorNow() (cursorState, cursorInfo) {
	ci := cursorInfo{Size: uint32(unsafe.Sizeof(cursorInfo{}))}
	const showing = 1
	if ok, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); ok == 0 || ci.Flags&showing == 0 || ci.Cursor == 0 {
		return cursorState{}, ci
	}
	return cursorState{handle: ci.Cursor, x: ci.X, y: ci.Y, showing: true}, ci
}

// stamp desenha o ponteiro do rato em d.frame e devolve como o tirar outra
// vez (a imagem guardada fica sem ele: o rato pode mexer sem ela mudar). É o
// Windows que o desenha, num pedaço à parte com o fundo que lá está, para os
// ponteiros que invertem as cores (o de texto) saírem certos.
func (d *dup) stamp(cur cursorState) (undo func()) {
	undo = func() {}
	if !cur.showing {
		return
	}
	var ii iconInfo
	if ok, _, _ := procGetIconInfo.Call(cur.handle, uintptr(unsafe.Pointer(&ii))); ok == 0 {
		return
	}
	cw, ch := 0, 0
	var bo bitmapObject
	if ii.Mask != 0 {
		if n, _, _ := procGetObject.Call(ii.Mask, unsafe.Sizeof(bo), uintptr(unsafe.Pointer(&bo))); n != 0 {
			cw, ch = int(bo.Width), int(bo.Height)
			if ii.ColorBmp == 0 {
				ch /= 2 // sem cor, a máscara traz as duas metades uma por cima da outra
			}
		}
		procDeleteObject.Call(ii.Mask)
	}
	if ii.ColorBmp != 0 {
		procDeleteObject.Call(ii.ColorBmp)
	}
	if cw <= 0 || ch <= 0 || cw > 512 || ch > 512 {
		return
	}
	left, top := int(cur.x)-int(ii.HotX), int(cur.y)-int(ii.HotY)
	// A parte do ponteiro que cai dentro do ecrã.
	x0, y0, x1, y1 := max(left, 0), max(top, 0), min(left+cw, d.w), min(top+ch, d.h)
	if x0 >= x1 || y0 >= y1 {
		return
	}
	w, h := x1-x0, y1-y0
	mem, _, _ := procCreateCompatibleDC.Call(0)
	if mem == 0 {
		return
	}
	defer procDeleteDC.Call(mem)
	bi := bitmapInfoHeader{Size: uint32(unsafe.Sizeof(bitmapInfoHeader{})), Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}
	var bits unsafe.Pointer
	bmp, _, _ := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		return
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(mem, bmp)
	defer procSelectObject.Call(mem, old)
	piece := unsafe.Slice((*byte)(bits), w*h*4)
	saved := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		row := d.frame[((y0+y)*d.w+x0)*4 : ((y0+y)*d.w+x0+w)*4]
		copy(saved[y*w*4:], row)
		copy(piece[y*w*4:], row)
	}
	const diNormal = 3
	procDrawIconEx.Call(mem, uintptr(int32(left-x0)), uintptr(int32(top-y0)), cur.handle, 0, 0, 0, 0, diNormal)
	procGdiFlush.Call()
	for y := 0; y < h; y++ {
		copy(d.frame[((y0+y)*d.w+x0)*4:((y0+y)*d.w+x0+w)*4], piece[y*w*4:(y+1)*w*4])
	}
	return func() {
		for y := 0; y < h; y++ {
			copy(d.frame[((y0+y)*d.w+x0)*4:((y0+y)*d.w+x0+w)*4], saved[y*w*4:(y+1)*w*4])
		}
	}
}

// capture dá a captura pela duplicação do ecrã. ok false = não deu: quem
// chama usa a cópia de sempre.
func (d *dup) capture(o Options) (shot *Shot, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if time.Now().Before(d.off) {
		return nil, false
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer physical()()
	fail := func() (*Shot, bool) {
		d.close()
		d.off = time.Now().Add(dupRetry[min(d.fails, len(dupRetry)-1)])
		d.fails++
		return nil, false
	}
	wait := time.Duration(0)
	if d.dupl == nil {
		if err := d.open(); err != nil {
			return fail()
		}
		wait = 250 * time.Millisecond // a primeira imagem demora um instante
	}
	if d.idle == nil {
		d.idle = time.AfterFunc(dupIdle, func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.close()
		})
	} else {
		d.idle.Reset(dupIdle)
	}
	if err := d.next(wait); err != nil {
		return fail()
	}
	cur, _ := cursorNow()
	if d.last != nil && d.lastSide == o.Side && d.lastCur == cur {
		return d.last, true // nem o ecrã nem o rato mudaram
	}
	w, h := Fit(d.w, d.h, o.Side)
	undo := d.stamp(cur)
	var pix []byte
	pix, d.tmp = scaleBGRA(d.frame, d.w, d.h, d.w*4, w, h, d.tmp)
	undo()
	d.last, d.lastSide, d.lastCur = &Shot{Width: w, Height: h, ScreenW: d.w, ScreenH: d.h, Pix: pix, Fast: true}, o.Side, cur
	d.fails = 0
	return d.last, true
}
