package hub

// Imagens na conversa: o que show_image e screenshot (internal/tools/image.go)
// devolvem é guardado no hub, dado ao modelo e anunciado a quem acompanha o
// pedido; a app vai buscar os bytes depois.
//
//	modelo ── show_image / screenshot ──► agent da máquina ── ToolResult{images} ──► hub
//	hub: guarda a imagem, junta-a ao registo da conversa e emite
//	     {"type":"compilot_image","image":{id,...},"tool_use_id":...}
//	app ── image.get {id, offset} ──► hub     (os bytes, aos blocos)
//	app ── session.history ──► mensagens com "images" (as mesmas referências)
//
// O id leva a instância: uma imagem só é entregue a quem é da instância da
// conversa onde apareceu. As imagens de uma conversa são apagadas com ela.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"app/internal/tools"
)

const (
	// modelImageSide é o lado maior da cópia que o modelo recebe: acima disto
	// a imagem é reduzida (o utilizador fica sempre com a original).
	modelImageSide = 1568
	// modelImageBytes: uma imagem pequena em pixels mas pesada também é recodificada.
	modelImageBytes = 1 << 20
	// maxToolImage é o maior número de bytes de imagem aceite numa resposta de
	// uma ferramenta (o limite do agent, com folga).
	maxToolImage = tools.MaxImageBytes + (1 << 20)
	// maxImagePixels evita descodificar uma imagem absurda só para a reduzir.
	maxImagePixels = 64 << 20
)

// ImageRef é uma imagem mostrada numa conversa.
type ImageRef struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	MediaType string    `json:"media_type"`
	Size      int       `json:"size"`
	Width     int       `json:"width,omitempty"`
	Height    int       `json:"height,omitempty"`
	Time      time.Time `json:"time"`
	// Host é a máquina de onde veio (o nome que o Windows lhe dá).
	Host string `json:"host,omitempty"`
}

var imageIDRe = regexp.MustCompile(`^[0-9a-f]{16}-[0-9a-f]{32}$`)

func instanceTag(inst string) string {
	sum := sha256.Sum256([]byte(inst))
	return hex.EncodeToString(sum[:8])
}

func (h *Hub) imagesDir() string { return filepath.Join(h.cfg.Store.dir, "images") }

func (h *Hub) imageBlob(id string) string { return filepath.Join(h.imagesDir(), "blobs", id) }

// imagesPath é o registo das imagens de uma conversa.
func (h *Hub) imagesPath(session string) string {
	return filepath.Join(h.imagesDir(), fmt.Sprintf("%x.json", sha256.Sum256([]byte(session))))
}

// readImages lê o registo de uma conversa (quem chama tem o lockFiles dela).
func (h *Hub) readImages(session string) []ImageRef {
	b, err := os.ReadFile(h.imagesPath(session))
	if err != nil {
		return nil
	}
	var out []ImageRef
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// forgetImages apaga as imagens de uma conversa (quem chama tem o lockFiles
// dela). Um fork herda as imagens da conversa de origem, por isso os bytes de
// uma imagem só saem quando mais nenhuma conversa a mostra.
func (h *Hub) forgetImages(session string) {
	mine := h.readImages(session)
	if err := os.Remove(h.imagesPath(session)); err != nil && !os.IsNotExist(err) {
		h.cfg.Log.Printf("apagar registo de imagens: %v", err)
	}
	if len(mine) == 0 {
		return
	}
	used := map[string]bool{}
	entries, _ := os.ReadDir(h.imagesDir())
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(h.imagesDir(), e.Name()))
		if err != nil {
			continue
		}
		var refs []ImageRef
		if json.Unmarshal(b, &refs) != nil {
			continue
		}
		for _, r := range refs {
			used[r.ID] = true
		}
	}
	for _, r := range mine {
		if imageIDRe.MatchString(r.ID) && !used[r.ID] {
			os.Remove(h.imageBlob(r.ID))
		}
	}
}

// saveImages grava o registo das imagens (quem chama tem l.mu). Um fork ainda
// sem id fica em memória até finish.
func (l *fileLog) saveImages() {
	if l.session == "" || len(l.images) == 0 {
		return
	}
	path := l.hub.imagesPath(l.session)
	b, err := json.Marshal(l.images)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0700)
	}
	if err == nil {
		unlock := l.hub.lockFiles(l.session)
		err = writeFileLog(path, b, os.Rename)
		unlock()
	}
	if err != nil {
		l.hub.cfg.Log.Printf("gravar registo de imagens: %v", err)
	}
}

// watch diz a quem entregar os eventos das imagens deste pedido.
func (l *fileLog) watch(emit func([]byte)) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.emit = emit
	l.mu.Unlock()
}

// shown guarda uma imagem devolvida por uma ferramenta, junta-a à conversa e
// avisa quem acompanha o pedido. Devolve false se não for uma imagem que se
// possa mostrar (o modelo fica a sabê-lo pelo texto).
func (l *fileLog) shown(img ToolImage, host, toolUse string) (ImageRef, bool) {
	if l == nil {
		return ImageRef{}, false
	}
	mt := tools.ImageType(img.Data)
	if mt == "" || len(img.Data) > maxToolImage {
		return ImageRef{}, false
	}
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return ImageRef{}, false
	}
	ref := ImageRef{
		ID:   instanceTag(l.project.Instance) + "-" + hex.EncodeToString(rnd[:]),
		Name: filepath.Base(filepath.FromSlash(img.Name)), MediaType: mt, Size: len(img.Data),
		Time: time.Now().UTC(), Host: host,
	}
	if ref.Name == "." || ref.Name == string(filepath.Separator) {
		ref.Name = "imagem"
	}
	// As dimensões lidas aqui: as que o agent diz só servem se não se souber.
	if ref.Width, ref.Height = tools.ImageSize(img.Data); ref.Width == 0 {
		ref.Width, ref.Height = img.Width, img.Height
	}
	blob := l.hub.imageBlob(ref.ID)
	err := os.MkdirAll(filepath.Dir(blob), 0700)
	if err == nil {
		err = os.WriteFile(blob, img.Data, 0600)
	}
	if err != nil {
		l.hub.cfg.Log.Printf("guardar imagem: %v", err)
		return ImageRef{}, false
	}
	l.mu.Lock()
	l.images = append(l.images, ref)
	l.saveImages()
	emit := l.emit
	l.mu.Unlock()
	if emit != nil {
		ev := map[string]any{"type": "compilot_image", "image": ref}
		if toolUse != "" {
			ev["tool_use_id"] = toolUse
		}
		if b, err := json.Marshal(ev); err == nil {
			emit(b)
		}
	}
	return ref, true
}

// imageGet dá um bloco dos bytes de uma imagem mostrada numa conversa desta
// instância.
func (h *Hub) imageGet(inst string, data []byte) ([]byte, error) {
	var req struct {
		ID     string `json:"id"`
		Offset int64  `json:"offset"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	// Um id de outra instância responde como se não existisse.
	if !imageIDRe.MatchString(req.ID) || req.ID[:16] != instanceTag(inst) || req.Offset < 0 {
		return nil, errors.New("imagem desconhecida")
	}
	f, err := os.Open(h.imageBlob(req.ID))
	if err != nil {
		return nil, errors.New("imagem desconhecida")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if req.Offset > st.Size() {
		return nil, errors.New("pedido fora da imagem")
	}
	buf := make([]byte, min(int64(tools.TransferBlock), st.Size()-req.Offset))
	if _, err := f.ReadAt(buf, req.Offset); err != nil && len(buf) > 0 {
		return nil, err
	}
	out := struct {
		ID     string `json:"id"`
		Offset int64  `json:"offset"`
		Size   int64  `json:"size"`
		Data   []byte `json:"data"`
		EOF    bool   `json:"eof"`
	}{req.ID, req.Offset, st.Size(), buf, req.Offset+int64(len(buf)) >= st.Size()}
	return reply(out)
}

// withImages junta as imagens da conversa às mensagens do histórico. Uma
// imagem fica na primeira resposta escrita depois dela (é onde o modelo fala
// do que mostrou); sem nenhuma, na última resposta. Com um pedido a correr,
// as imagens sem resposta a seguir são desse pedido e chegam por chat.attach.
func withImages(msgs []Message, images []ImageRef, running bool) []Message {
	if len(images) == 0 || len(msgs) == 0 {
		return msgs
	}
	out := append([]Message(nil), msgs...)
	last := -1
	for i, m := range out {
		if m.Role == "assistant" {
			last = i
		}
	}
	for _, img := range images {
		at := -1
		for i, m := range out {
			if m.Role == "assistant" && !m.Time.Before(img.Time) {
				at = i
				break
			}
		}
		if at < 0 {
			if running || last < 0 {
				continue
			}
			at = last
		}
		out[at].Images = append(append([]ImageRef(nil), out[at].Images...), img)
	}
	return out
}

// sessionImages são as imagens de uma conversa.
func (h *Hub) sessionImages(session string) []ImageRef {
	defer h.lockFiles(session)()
	return h.readImages(session)
}

// modelContent são os blocos MCP de uma imagem para o modelo: a original, se
// for pequena; senão uma cópia reduzida em JPEG. nil = não segue (o modelo
// fica só com o texto).
func modelContent(img ToolImage) map[string]any {
	mt := tools.ImageType(img.Data)
	if mt == "" {
		return nil
	}
	data := img.Data
	w, h := tools.ImageSize(data)
	if max(w, h) > modelImageSide || len(data) > modelImageBytes {
		small, ok := shrinkImage(data, w, h)
		if !ok {
			// Não se consegue reduzir (um WebP pesado, uma imagem com lados
			// enormes): o modelo fica sem ela.
			return nil
		}
		data, mt = small, "image/jpeg"
	}
	return map[string]any{"type": "image", "data": base64.StdEncoding.EncodeToString(data), "mimeType": mt}
}

// shrinkImage reduz a imagem para caber em modelImageSide e devolve-a em JPEG.
func shrinkImage(data []byte, w, h int) ([]byte, bool) {
	if w <= 0 || h <= 0 || w*h > maxImagePixels {
		return nil, false
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false
	}
	b := src.Bounds()
	rgba, ok := src.(*image.RGBA)
	if !ok {
		rgba = image.NewRGBA(b)
		draw.Draw(rgba, b, src, b.Min, draw.Src)
	}
	nw, nh := w, h
	if m := max(w, h); m > modelImageSide {
		nw, nh = max(1, w*modelImageSide/m), max(1, h*modelImageSide/m)
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	// Média de cada bloco de pixels de origem: o texto de um ecrã fica legível.
	for y := range nh {
		y0, y1 := y*h/nh, max((y+1)*h/nh, y*h/nh+1)
		for x := range nw {
			x0, x1 := x*w/nw, max((x+1)*w/nw, x*w/nw+1)
			var r, g, bl, n uint32
			for sy := y0; sy < y1; sy++ {
				row := rgba.Pix[(sy)*rgba.Stride+x0*4 : (sy)*rgba.Stride+x1*4]
				for i := 0; i < len(row); i += 4 {
					// Fundo branco por baixo das zonas transparentes.
					a := uint32(row[i+3])
					r += uint32(row[i]) + 255 - a
					g += uint32(row[i+1]) + 255 - a
					bl += uint32(row[i+2]) + 255 - a
					n++
				}
			}
			o := dst.Pix[y*dst.Stride+x*4:]
			o[0], o[1], o[2], o[3] = uint8(r/n), uint8(g/n), uint8(bl/n), 0xff
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 82}); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}

// imageGuidance diz ao modelo como se mostra uma imagem ao utilizador. Sem
// isto, um modelo que também tem ferramentas no hub copia o ficheiro para lá e
// abre-o para si: vê a imagem, mas o utilizador não.
func imageGuidance(names []string, prefix string) string {
	if !hasName(names, tools.ShowImageTool) {
		return ""
	}
	how := prefix + tools.ShowImageTool + " (an image file on the remote machine)"
	if hasName(names, tools.ScreenshotTool) {
		how += " or " + prefix + tools.ScreenshotTool + " (that machine's screen)"
	}
	return " Images: the user only sees an image when you show it with " + how + "; it then appears in the conversation, and you see it too. " +
		"When the user asks to see an image or a screenshot, use these tools. Do not copy the file to the hub to open it yourself, and do not describe an image in place of showing it."
}

// lightEvent tira os bytes das imagens de um evento do Claude Code antes de
// ele seguir para as apps: o resultado de uma ferramenta traz a imagem que o
// modelo viu, e as apps vão buscá-la ao hub pelo id (compilot_image).
func lightEvent(ev []byte) []byte {
	if !bytes.Contains(ev, []byte(`"tool_result"`)) || !bytes.Contains(ev, []byte(`"base64"`)) {
		return ev
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(ev, &top) != nil {
		return ev
	}
	var msg map[string]json.RawMessage
	if json.Unmarshal(top["message"], &msg) != nil {
		return ev
	}
	var blocks []map[string]any
	if json.Unmarshal(msg["content"], &blocks) != nil {
		return ev
	}
	changed := false
	for _, b := range blocks {
		if b["type"] != "tool_result" {
			continue
		}
		inner, _ := b["content"].([]any)
		for _, x := range inner {
			c, _ := x.(map[string]any)
			src, _ := c["source"].(map[string]any)
			if c["type"] == "image" && src != nil && src["type"] == "base64" {
				if s, _ := src["data"].(string); s != "" {
					src["data"] = ""
					changed = true
				}
			}
		}
	}
	if !changed {
		return ev
	}
	// tool_use_result repete o resultado, imagens incluídas, e as apps não o usam.
	delete(top, "tool_use_result")
	delete(top, "toolUseResult")
	var err error
	if msg["content"], err = json.Marshal(blocks); err != nil {
		return ev
	}
	if top["message"], err = json.Marshal(msg); err != nil {
		return ev
	}
	out, err := json.Marshal(top)
	if err != nil {
		return ev
	}
	return out
}
