package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	pic := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range w * h {
		pic.Set(i%w, i/w, color.RGBA{uint8(i), 80, 200, 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, pic); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func imageArgs(path string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"path": path})
	return b
}

func TestShowImage(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	s, err := New([]string{dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	data := pngBytes(t, 40, 25)
	os.WriteFile(filepath.Join(dir, "grafico.png"), data, 0600)
	os.WriteFile(filepath.Join(dir, "notas.txt"), []byte("texto"), 0600)
	os.WriteFile(filepath.Join(outside, "fora.png"), data, 0600)
	big := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, MaxImageBytes)...)
	os.WriteFile(filepath.Join(dir, "enorme.png"), big, 0600)

	// Num pedido só de leitura também se mostra uma imagem das pastas autorizadas.
	text, img, failed := s.InvokeImage(t.Context(), ShowImageTool, imageArgs("grafico.png"))
	if failed || img == nil {
		t.Fatalf("falhou: %s", text)
	}
	if img.Name != "grafico.png" || img.MediaType != "image/png" || img.Width != 40 || img.Height != 25 || !bytes.Equal(img.Data, data) {
		t.Errorf("imagem %s %s %dx%d (%d bytes)", img.Name, img.MediaType, img.Width, img.Height, len(img.Data))
	}
	if !strings.Contains(text, "shown to the user") || !strings.Contains(text, "grafico.png") || !strings.Contains(text, "40x25") {
		t.Errorf("texto %q", text)
	}

	for name, c := range map[string]struct{ path, want string }{
		"fora das pastas": {filepath.Join(outside, "fora.png"), "outside the allowed folders"},
		"não é imagem":    {"notas.txt", "is not a PNG, JPEG, GIF or WebP image"},
		"é uma pasta":     {dir, "is a folder"},
		"não existe":      {"nada.png", "does not exist"},
		"grande demais":   {"enorme.png", "the limit to show an image is 8 MB"},
		"sem caminho":     {"", "path is required"},
	} {
		text, img, failed := s.InvokeImage(t.Context(), ShowImageTool, imageArgs(c.path))
		if !failed || img != nil || !strings.Contains(text, c.want) {
			t.Errorf("%s: falhou=%v imagem=%v texto=%q", name, failed, img != nil, text)
		}
	}
	if text, _, failed := s.InvokeImage(t.Context(), "read_file", imageArgs("grafico.png")); !failed || !strings.Contains(text, "unknown tool") {
		t.Errorf("ferramenta alheia: %q", text)
	}
	// O tamanho que o modelo lê arredonda para cima: 1025 bytes são 2 KB.
	odd := append(pngBytes(t, 2, 2), make([]byte, 1025)...)[:1025]
	os.WriteFile(filepath.Join(dir, "pequena.png"), odd, 0600)
	if text, _, failed := s.InvokeImage(t.Context(), ShowImageTool, imageArgs("pequena.png")); failed || !strings.HasSuffix(text, "(2x2, 2 KB)") {
		t.Errorf("tamanho no texto: %q", text)
	}
	// Sem pastas autorizadas não há imagens, nem com um caminho absoluto.
	none := &Set{Write: true}
	for _, tool := range []string{ShowImageTool, ScreenshotTool} {
		if text, img, failed := none.InvokeImage(t.Context(), tool, imageArgs(filepath.Join(dir, "grafico.png"))); !failed || img != nil || !strings.Contains(text, "no folders are authorized") {
			t.Errorf("%s sem pastas: %q", tool, text)
		}
	}
}

// A captura passa pelo ecrã de faz-de-conta: o que se prova é o que a
// ferramenta pede e o que responde.
func TestScreenshotTool(t *testing.T) {
	real := grabScreen
	t.Cleanup(func() { grabScreen = real })
	var asked []bool
	grabScreen = func(_ context.Context, all bool) (image.Image, error) {
		asked = append(asked, all)
		if all {
			return image.NewRGBA(image.Rect(0, 0, 300, 100)), nil
		}
		return image.NewRGBA(image.Rect(0, 0, 120, 100)), nil
	}
	s, err := New([]string{t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Write = true
	for _, c := range []struct {
		args, what string
		all        bool
		width      int
	}{
		{``, "the main monitor", false, 120},
		{`{}`, "the main monitor", false, 120},
		{`{"all":false}`, "the main monitor", false, 120},
		{`{"all":true}`, "all monitors", true, 300},
	} {
		asked = nil
		text, img, failed := s.InvokeImage(t.Context(), ScreenshotTool, json.RawMessage(c.args))
		if failed || img == nil {
			t.Fatalf("%s: %s", c.args, text)
		}
		if len(asked) != 1 || asked[0] != c.all {
			t.Errorf("%s: pediu %v", c.args, asked)
		}
		if img.Width != c.width || img.Height != 100 || img.MediaType != "image/png" || !strings.HasPrefix(img.Name, "screenshot-") || !strings.HasSuffix(img.Name, ".png") {
			t.Errorf("%s: %s %s %dx%d", c.args, img.Name, img.MediaType, img.Width, img.Height)
		}
		if w, h := ImageSize(img.Data); w != c.width || h != 100 {
			t.Errorf("%s: os bytes são de %dx%d", c.args, w, h)
		}
		if !strings.HasPrefix(text, "screenshot of "+c.what+" taken and shown to the user ("+strconv.Itoa(c.width)+"x100, ") {
			t.Errorf("%s: texto %q", c.args, text)
		}
	}
	grabScreen = func(context.Context, bool) (image.Image, error) { return nil, errors.New("no screen here") }
	if text, img, failed := s.InvokeImage(t.Context(), ScreenshotTool, nil); !failed || img != nil || text != "error: no screen here" {
		t.Errorf("sem ecrã: %q", text)
	}
	if text, _, failed := s.InvokeImage(t.Context(), ScreenshotTool, json.RawMessage(`{"all":"sim"}`)); !failed || !strings.HasPrefix(text, "error: ") {
		t.Errorf("argumentos errados: %q", text)
	}
}

func specNames(specs []Spec) string {
	var names []string
	for _, s := range specs {
		names = append(names, s.Name)
	}
	return strings.Join(names, ",")
}

func TestImageSpecs(t *testing.T) {
	s, err := New([]string{t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A captura do ecrã mostra o que estiver à vista, fora das pastas: só com escrita.
	if got := specNames(s.ImageSpecs()); got != "show_image" {
		t.Errorf("só leitura: %s", got)
	}
	if text, img, failed := s.InvokeImage(t.Context(), ScreenshotTool, nil); !failed || img != nil || !strings.Contains(text, "read-only") {
		t.Errorf("captura num pedido só de leitura: %q", text)
	}
	s.Write = true
	if got := specNames(s.ImageSpecs()); got != "show_image,screenshot" {
		t.Errorf("com escrita: %s", got)
	}
	// Quem lista as ferramentas sem pedir as de imagem (um hub anterior) não as recebe.
	if got := specNames(s.List()); strings.Contains(got, "show_image") || strings.Contains(got, "screenshot") {
		t.Errorf("List traz as de imagem: %s", got)
	}
	if got := (&Set{}).ImageSpecs(); got != nil {
		t.Errorf("sem pastas: %v", got)
	}
	if !IsImageTool("show_image") || !IsImageTool("screenshot") || IsImageTool("read_file") {
		t.Error("IsImageTool")
	}
}

func TestEncodeScreenshot(t *testing.T) {
	at := time.Date(2026, 12, 21, 0, 55, 1, 0, time.UTC)
	img, err := encodeScreenshot(image.NewRGBA(image.Rect(0, 0, 64, 48)), at)
	if err != nil {
		t.Fatal(err)
	}
	if img.Name != "screenshot-20261221-005501.png" || img.MediaType != "image/png" || img.Width != 64 || img.Height != 48 || ImageType(img.Data) != "image/png" {
		t.Errorf("%s %s %dx%d", img.Name, img.MediaType, img.Width, img.Height)
	}
	// Ruído não comprime em PNG: acima do limite a captura segue em JPEG.
	noise := image.NewRGBA(image.Rect(0, 0, 2200, 1400))
	rand.New(rand.NewSource(1)).Read(noise.Pix)
	img, err = encodeScreenshot(noise, at)
	if err != nil {
		t.Fatal(err)
	}
	if img.Name != "screenshot-20261221-005501.jpg" || img.MediaType != "image/jpeg" || ImageType(img.Data) != "image/jpeg" || len(img.Data) > MaxImageBytes {
		t.Errorf("%s %s %d bytes", img.Name, img.MediaType, len(img.Data))
	}
	for _, r := range []image.Rectangle{image.Rect(0, 0, 0, 0), image.Rect(0, 0, 10, 0), image.Rect(0, 0, 0, 10)} {
		if _, err := encodeScreenshot(image.NewRGBA(r), at); err == nil || !strings.Contains(err.Error(), "came back empty") {
			t.Errorf("uma captura vazia (%v): %v", r, err)
		}
	}
}

func TestImageType(t *testing.T) {
	for want, b := range map[string]string{
		"image/png":  "\x89PNG\r\n\x1a\n....",
		"image/jpeg": "\xff\xd8\xff\xe0....",
		"image/gif":  "GIF89a....",
		"image/webp": "RIFF\x10\x00\x00\x00WEBPVP8 ",
	} {
		if got := ImageType([]byte(b)); got != want {
			t.Errorf("%q: %q", want, got)
		}
	}
	if got := ImageType([]byte("GIF87a....")); got != "image/gif" {
		t.Errorf("GIF87a: %q", got)
	}
	for _, b := range []string{"", "RIFF\x10\x00\x00\x00WAVEfmt ", "%PDF-1.7", "<svg xmlns", "GIF", "\xff\xd8\x00\x00", "XXXX\x10\x00\x00\x00WEBPVP8 ", "RIFF\x10\x00\x00\x00WEB"} {
		if got := ImageType([]byte(b)); got != "" {
			t.Errorf("%q passou por %s", b, got)
		}
	}
	if w, h := ImageSize([]byte("lixo")); w != 0 || h != 0 {
		t.Errorf("dimensões de lixo: %dx%d", w, h)
	}
}

// A captura a sério só se consegue testar numa sessão com ecrã.
func TestCaptureScreen(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("só no Windows")
	}
	pic, err := captureScreen(t.Context(), false)
	if err != nil {
		t.Skipf("sem ecrã para capturar: %v", err)
	}
	b := pic.Bounds()
	if b.Dx() < 200 || b.Dy() < 200 {
		t.Fatalf("captura de %dx%d", b.Dx(), b.Dy())
	}
	rgba := pic.(*image.RGBA)
	for i := 3; i < len(rgba.Pix); i += 4 {
		if rgba.Pix[i] != 0xff {
			t.Fatalf("pixel %d com alfa %d", i/4, rgba.Pix[i])
		}
	}
	all, err := captureScreen(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if ab := all.Bounds(); ab.Dx() < b.Dx() || ab.Dy() < b.Dy() {
		t.Errorf("todos os monitores (%dx%d) menor do que o principal (%dx%d)", ab.Dx(), ab.Dy(), b.Dx(), b.Dy())
	}
}
