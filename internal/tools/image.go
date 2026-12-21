package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // só para ler as dimensões
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"time"
)

// As ferramentas que mostram uma imagem ao utilizador, na conversa. O agent só
// as anuncia a um hub que as saiba entregar (tool.list com "images").
const (
	ShowImageTool  = "show_image"
	ScreenshotTool = "screenshot"

	// MaxImageBytes é o maior ficheiro que show_image aceita; uma captura que
	// passe disto em PNG segue em JPEG.
	MaxImageBytes = 8 << 20
)

// Image é uma imagem para mostrar ao utilizador.
type Image struct {
	Name      string
	MediaType string // image/png, image/jpeg, image/gif ou image/webp
	Data      []byte
	Width     int // 0 = não se sabe
	Height    int
}

// IsImageTool diz se a ferramenta devolve uma imagem (ver InvokeImage).
func IsImageTool(name string) bool { return name == ShowImageTool || name == ScreenshotTool }

// ImageSpecs são as ferramentas de imagem deste conjunto. A captura do ecrã
// mostra o que estiver à vista, fora das pastas autorizadas: só existe num
// pedido que também pode correr comandos.
func (s *Set) ImageSpecs() []Spec {
	if len(s.Roots) == 0 {
		return nil
	}
	specs := []Spec{{ShowImageTool,
		fmt.Sprintf("Show an image file from the remote machine to the user: it appears in the conversation, and you see it too. Use it when the user asks to see an image that is in a file (a picture, a chart, a diagram, a saved screenshot). PNG, JPEG, GIF or WebP, up to %d MB.", MaxImageBytes>>20),
		schema(`"path":{"type":"string","description":"Image file. Absolute, or relative to the first allowed folder."}`, "path")}}
	if s.Write {
		specs = append(specs, Spec{ScreenshotTool,
			"Take a screenshot of the remote machine's screen and show it to the user in the conversation; you see it too. Use it when the user asks for a screenshot (um print) or to see what is on that machine's screen. It captures whatever is visible there, so only take one when it was asked for or the task needs it.",
			schema(`"all":{"type":"boolean","description":"Capture every monitor in one image. Default: only the main monitor."}`)})
	}
	return specs
}

// InvokeImage executa uma ferramenta de imagem. O texto é o que o modelo lê;
// a imagem (nil em caso de erro) é para o utilizador e para o modelo.
func (s *Set) InvokeImage(ctx context.Context, name string, args json.RawMessage) (text string, img *Image, isErr bool) {
	if len(s.Roots) == 0 {
		return "no folders are authorized on this machine", nil, true
	}
	var err error
	switch name {
	case ShowImageTool:
		text, img, err = s.showImage(args)
	case ScreenshotTool:
		if !s.Write {
			err = fmt.Errorf("%s is not available: this request is read-only", name)
			break
		}
		text, img, err = s.screenshot(ctx, args)
	default:
		err = fmt.Errorf("unknown tool %q", name)
	}
	if err != nil {
		return "error: " + err.Error(), nil, true
	}
	return text, img, false
}

func (s *Set) showImage(args json.RawMessage) (string, *Image, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := decode(args, &in); err != nil {
		return "", nil, err
	}
	if in.Path == "" {
		return "", nil, errors.New("path is required")
	}
	p, err := s.resolve(in.Path)
	if err != nil {
		return "", nil, err
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", nil, err
	}
	if st.IsDir() {
		return "", nil, fmt.Errorf("%s is a folder", p)
	}
	if st.Size() > MaxImageBytes {
		return "", nil, fmt.Errorf("%s has %d MB: the limit to show an image is %d MB", p, st.Size()>>20, MaxImageBytes>>20)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", nil, err
	}
	mt := ImageType(data)
	if mt == "" {
		return "", nil, fmt.Errorf("%s is not a PNG, JPEG, GIF or WebP image", p)
	}
	img := &Image{Name: filepath.Base(p), MediaType: mt, Data: data}
	img.Width, img.Height = ImageSize(data)
	return fmt.Sprintf("shown to the user: %s (%s)", p, describeImage(img)), img, nil
}

func (s *Set) screenshot(ctx context.Context, args json.RawMessage) (string, *Image, error) {
	var in struct {
		All bool `json:"all"`
	}
	if err := decode(args, &in); err != nil {
		return "", nil, err
	}
	pic, err := grabScreen(ctx, in.All)
	if err != nil {
		return "", nil, err
	}
	img, err := encodeScreenshot(pic, time.Now())
	if err != nil {
		return "", nil, err
	}
	what := "the main monitor"
	if in.All {
		what = "all monitors"
	}
	return fmt.Sprintf("screenshot of %s taken and shown to the user (%s)", what, describeImage(img)), img, nil
}

// grabScreen tira a captura; os testes trocam-no por um ecrã de faz-de-conta.
var grabScreen = captureScreen

// encodeScreenshot guarda a captura em PNG (o texto fica nítido); se passar do
// limite, em JPEG.
func encodeScreenshot(pic image.Image, at time.Time) (*Image, error) {
	b := pic.Bounds()
	if b.Dx() == 0 || b.Dy() == 0 {
		return nil, errors.New("the screen capture came back empty")
	}
	img := &Image{Name: "screenshot-" + at.Format("20060102-150405") + ".png", MediaType: "image/png", Width: b.Dx(), Height: b.Dy()}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, pic); err != nil {
		return nil, err
	}
	if buf.Len() > MaxImageBytes {
		buf.Reset()
		if err := jpeg.Encode(&buf, pic, &jpeg.Options{Quality: 85}); err != nil {
			return nil, err
		}
		img.Name, img.MediaType = img.Name[:len(img.Name)-len(".png")]+".jpg", "image/jpeg"
	}
	img.Data = buf.Bytes()
	return img, nil
}

func describeImage(img *Image) string {
	size := fmt.Sprintf("%d KB", (len(img.Data)+1023)>>10)
	if img.Width > 0 {
		return fmt.Sprintf("%dx%d, %s", img.Width, img.Height, size)
	}
	return size
}

// ImageType reconhece o formato pelos primeiros bytes; "" = não é uma imagem
// que se mostre.
func ImageType(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "image/gif"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

// ImageSize lê a largura e a altura sem descodificar a imagem (0, 0 se não
// conseguir; o WebP não é lido).
func ImageSize(b []byte) (w, h int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}
