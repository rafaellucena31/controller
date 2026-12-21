package hub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"app/internal/link"
	"app/internal/tools"
)

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	pic := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range w * h {
		pic.Set(i%w, i/w, color.RGBA{uint8(i), uint8(i / w), 120, 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, pic); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// imageAgent é um agent com as ferramentas de imagem, como o do COMPILOT.
func imageAgent(t *testing.T, set *tools.Set, asked *[]byte) *link.Conn {
	t.Helper()
	return linkPair(t, func(agent *link.Conn) {
		agent.Handle("tool.list", func(_ context.Context, data []byte, _ func([]byte) error) ([]byte, error) {
			if asked != nil {
				*asked = append([]byte(nil), data...)
			}
			return json.Marshal(append(set.List(), set.ImageSpecs()...))
		})
		agent.Handle("tool.invoke", func(ctx context.Context, data []byte, stream func([]byte) error) ([]byte, error) {
			var c ToolCall
			if err := json.Unmarshal(data, &c); err != nil {
				return nil, err
			}
			res := ToolResult{Host: "PC"}
			if !tools.IsImageTool(c.Name) {
				res.Text, res.IsError = set.Invoke(ctx, c.Name, c.Arguments)
				return json.Marshal(res)
			}
			var img *tools.Image
			if res.Text, img, res.IsError = set.InvokeImage(ctx, c.Name, c.Arguments); img != nil {
				// Como o agent: os bytes aos blocos, antes da resposta.
				for off := 0; off < len(img.Data); off += 1000 {
					if err := stream(img.Data[off:min(off+1000, len(img.Data))]); err != nil {
						return nil, err
					}
				}
				res.Images = []ToolImage{{Name: img.Name, MediaType: img.MediaType, Size: len(img.Data), Width: img.Width, Height: img.Height}}
			}
			return json.Marshal(res)
		})
	})
}

func callTool(t *testing.T, m *mcpServer, sess *mcpSession, params string) (content []map[string]any, isErr bool) {
	t.Helper()
	var got rpcResponse
	m.handle(t.Context(), sess, rpcRequest{ID: json.RawMessage(`1`), Method: "tools/call", Params: json.RawMessage(params)}, func(r rpcResponse) { got = r })
	res, _ := got.Result.(map[string]any)
	if res == nil {
		t.Fatalf("sem resultado: %+v", got)
	}
	content, _ = res["content"].([]map[string]any)
	isErr, _ = res["isError"].(bool)
	return content, isErr
}

func getImage(t *testing.T, h *Hub, inst, id string) ([]byte, error) {
	t.Helper()
	var all []byte
	for {
		req, _ := json.Marshal(map[string]any{"id": id, "offset": len(all)})
		b, err := h.imageGet(inst, req)
		if err != nil {
			return nil, err
		}
		var out struct {
			Offset, Size int64
			Data         []byte
			EOF          bool
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		if out.Offset != int64(len(all)) {
			t.Fatalf("bloco em %d, pedido em %d", out.Offset, len(all))
		}
		all = append(all, out.Data...)
		if out.EOF {
			if out.Size != int64(len(all)) {
				t.Fatalf("tamanho %d, recebidos %d", out.Size, len(all))
			}
			return all, nil
		}
		if len(out.Data) == 0 {
			t.Fatal("bloco vazio antes do fim")
		}
	}
}

// Do pedido do modelo à imagem na conversa: o modelo recebe-a, quem acompanha
// o pedido é avisado, a app vai buscá-la, e ela fica no registo da conversa.
func TestImagesMCP(t *testing.T) {
	h, p, id := filesFixture(t)
	dir := t.TempDir()
	set, err := tools.New([]string{dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Maior do que um bloco de image.get, e em ruído para não comprimir.
	noise := image.NewRGBA(image.Rect(0, 0, 420, 300))
	rand.New(rand.NewSource(7)).Read(noise.Pix)
	for i := 3; i < len(noise.Pix); i += 4 {
		noise.Pix[i] = 0xff
	}
	var buf bytes.Buffer
	png.Encode(&buf, noise)
	data := buf.Bytes()
	if len(data) <= tools.TransferBlock {
		t.Fatalf("a imagem de teste (%d bytes) cabe num bloco", len(data))
	}
	os.WriteFile(filepath.Join(dir, "grafico.png"), data, 0600)
	os.WriteFile(filepath.Join(dir, "notas.txt"), []byte("texto"), 0600)

	l := h.trackFiles(p, id, EngineClaude, false)
	var events []string
	l.watch(func(ev []byte) { events = append(events, string(ev)) })
	sess := &mcpSession{changes: l, lc: imageAgent(t, set, nil)}
	m := &mcpServer{log: t.Logf}

	content, isErr := callTool(t, m, sess, `{"name":"show_image","arguments":{"path":"grafico.png"},"_meta":{"claudecode/toolUseId":"toolu_1"}}`)
	if isErr || len(content) != 2 {
		t.Fatalf("resultado %v erro=%v", content, isErr)
	}
	// O modelo vê a imagem e lê o que aconteceu.
	if content[0]["type"] != "image" || content[0]["mimeType"] != "image/png" || content[0]["data"] != base64.StdEncoding.EncodeToString(data) {
		t.Errorf("bloco da imagem: type=%v mime=%v", content[0]["type"], content[0]["mimeType"])
	}
	if text, _ := content[1]["text"].(string); content[1]["type"] != "text" || !strings.Contains(text, "shown to the user") {
		t.Errorf("texto %v", content[1])
	}

	if len(events) != 1 {
		t.Fatalf("eventos %v", events)
	}
	var ev struct {
		Type      string   `json:"type"`
		Image     ImageRef `json:"image"`
		ToolUseID string   `json:"tool_use_id"`
	}
	if err := json.Unmarshal([]byte(events[0]), &ev); err != nil {
		t.Fatal(err)
	}
	ref := ev.Image
	if ev.Type != "compilot_image" || ev.ToolUseID != "toolu_1" || ref.Name != "grafico.png" || ref.MediaType != "image/png" ||
		ref.Size != len(data) || ref.Width != 420 || ref.Height != 300 || ref.Host != "PC" || ref.Time.IsZero() || !imageIDRe.MatchString(ref.ID) {
		t.Fatalf("evento %+v", ev)
	}
	// O evento não leva os bytes.
	if len(events[0]) > 600 {
		t.Errorf("evento com %d bytes", len(events[0]))
	}

	got, err := getImage(t, h, p.Instance, ref.ID)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("image.get: %v (%d bytes)", err, len(got))
	}
	// Outra instância não a vê, nem com o id certo; um id inventado também não.
	for _, c := range []struct{ inst, id string }{
		{"instancia-b", ref.ID},
		{p.Instance, ref.ID[:17] + strings.Repeat("0", 32)},
		{p.Instance, "../" + ref.ID},
		{p.Instance, ""},
	} {
		if _, err := getImage(t, h, c.inst, c.id); err == nil || err.Error() != "imagem desconhecida" {
			t.Errorf("%s pediu %q: %v", c.inst, c.id, err)
		}
	}
	if req, _ := json.Marshal(map[string]any{"id": ref.ID, "offset": len(data) + 1}); true {
		if _, err := h.imageGet(p.Instance, req); err == nil {
			t.Error("um pedido para lá do fim passou")
		}
	}

	// Um ficheiro que não é imagem: erro para o modelo, nada para o utilizador.
	content, isErr = callTool(t, m, sess, `{"name":"show_image","arguments":{"path":"notas.txt"}}`)
	if text, _ := content[0]["text"].(string); !isErr || len(content) != 1 || !strings.Contains(text, "is not a PNG") {
		t.Errorf("não-imagem: %v erro=%v", content, isErr)
	}
	if len(events) != 1 {
		t.Errorf("eventos depois de um erro: %d", len(events))
	}

	// Fica no registo da conversa, também depois de o hub reiniciar.
	if imgs := h.sessionImages(id); len(imgs) != 1 || imgs[0].ID != ref.ID {
		t.Fatalf("registo %+v", imgs)
	}
	if again := h.trackFiles(p, id, EngineClaude, false); len(again.images) != 1 || again.images[0].ID != ref.ID {
		t.Fatalf("registo relido %+v", again.images)
	}
	// As outras ferramentas continuam a responder só com texto.
	content, isErr = callTool(t, m, sess, `{"name":"read_file","arguments":{"path":"notas.txt"}}`)
	if isErr || len(content) != 1 || content[0]["type"] != "text" {
		t.Errorf("read_file: %v erro=%v", content, isErr)
	}

	// Apagar a conversa leva as imagens dela.
	h.forgetFiles(id)
	if _, err := getImage(t, h, p.Instance, ref.ID); err == nil {
		t.Error("a imagem ficou depois de a conversa ser apagada")
	}
	if imgs := h.sessionImages(id); len(imgs) != 0 {
		t.Errorf("registo depois de apagar: %+v", imgs)
	}
}

// Um fork só sabe o id no fim: até lá a imagem já se vê, e fica no registo
// da conversa nova.
func TestImagesFork(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, true)
	var events int
	l.watch(func([]byte) { events++ })
	data := testPNG(t, 30, 20)
	ref, ok := l.shown(ToolImage{Name: `C:\pasta\print.png`, MediaType: "image/png", Data: data}, "PC", "")
	if !ok || events != 1 {
		t.Fatalf("shown=%v eventos=%d", ok, events)
	}
	if ref.Name != "print.png" && ref.Name != `C:\pasta\print.png` {
		t.Errorf("nome %q", ref.Name)
	}
	if got, err := getImage(t, h, p.Instance, ref.ID); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("antes do fim: %v", err)
	}
	if imgs := h.sessionImages(id); len(imgs) != 0 {
		t.Errorf("a imagem do fork entrou na conversa de origem: %+v", imgs)
	}
	fork := NewSessionID()
	l.finish(fork)
	if imgs := h.sessionImages(fork); len(imgs) != 1 || imgs[0].ID != ref.ID {
		t.Fatalf("registo do fork %+v", imgs)
	}
}

// Um fork herda as imagens da conversa de origem: apagar uma das duas não
// tira os bytes à outra.
func TestImagesForkKeepsParentImages(t *testing.T) {
	h, p, id := filesFixture(t)
	parent := h.trackFiles(p, id, EngineClaude, false)
	data := testPNG(t, 30, 20)
	old, ok := parent.shown(ToolImage{Name: "antes.png", Data: data}, "PC", "")
	if !ok {
		t.Fatal("a imagem da conversa de origem não foi aceite")
	}
	parent.finish(id)

	l := h.trackFiles(p, id, EngineClaude, true)
	own, ok := l.shown(ToolImage{Name: "depois.png", Data: testPNG(t, 10, 10)}, "PC", "")
	if !ok {
		t.Fatal("a imagem do fork não foi aceite")
	}
	fork := NewSessionID()
	l.finish(fork)
	if imgs := h.sessionImages(fork); len(imgs) != 2 || imgs[0].ID != old.ID || imgs[1].ID != own.ID {
		t.Fatalf("registo do fork %+v", imgs)
	}
	if imgs := h.sessionImages(id); len(imgs) != 1 || imgs[0].ID != old.ID {
		t.Fatalf("registo da origem %+v", imgs)
	}

	h.forgetFiles(id)
	if got, err := getImage(t, h, p.Instance, old.ID); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("apagar a origem tirou a imagem ao fork: %v", err)
	}
	if len(h.sessionImages(id)) != 0 {
		t.Error("o registo da origem ficou")
	}
	h.forgetFiles(fork)
	for _, ref := range []ImageRef{old, own} {
		if _, err := getImage(t, h, p.Instance, ref.ID); err == nil {
			t.Errorf("%s ficou depois de as duas conversas serem apagadas", ref.Name)
		}
	}
}

// Os bytes das imagens chegam aos blocos, pela ordem da resposta; uma que
// não chegue inteira não segue, nem as que vêm depois dela.
func TestTakeImageBytes(t *testing.T) {
	two := ToolResult{Text: "ok", Images: []ToolImage{{Name: "a", Size: 3}, {Name: "b", Size: 2}}}
	takeImageBytes(&two, []byte("aaabb"))
	if len(two.Images) != 2 || string(two.Images[0].Data) != "aaa" || string(two.Images[1].Data) != "bb" || two.Text != "ok" {
		t.Errorf("duas imagens: %+v", two)
	}
	// Juntar bytes a uma não pode escrever por cima da seguinte.
	if grown := append(two.Images[0].Data, 'x'); string(two.Images[1].Data) != "bb" || string(grown) != "aaax" {
		t.Errorf("as imagens partilham memória: %q", two.Images[1].Data)
	}
	for name, c := range map[string]struct {
		images []ToolImage
		blocks string
		keep   int
	}{
		"faltam bytes":           {[]ToolImage{{Name: "a", Size: 4}}, "aaa", 0},
		"sem tamanho":            {[]ToolImage{{Name: "a"}}, "aaa", 0},
		"tamanho negativo":       {[]ToolImage{{Name: "a", Size: -1}}, "aaa", 0},
		"nada chegou":            {[]ToolImage{{Name: "a", Size: 1}}, "", 0},
		"a segunda ficou a meio": {[]ToolImage{{Name: "a", Size: 2}, {Name: "b", Size: 5}}, "aabb", 1},
		"depois de uma em falta": {[]ToolImage{{Name: "a", Size: 9}, {Name: "b", Size: 2}}, "aabb", 0},
	} {
		res := ToolResult{Text: "ok", Images: c.images}
		takeImageBytes(&res, []byte(c.blocks))
		if len(res.Images) != c.keep || !strings.Contains(res.Text, "did not arrive complete") {
			t.Errorf("%s: ficaram %d imagens, texto %q", name, len(res.Images), res.Text)
		}
	}
	none := ToolResult{Text: "ok"}
	takeImageBytes(&none, []byte("sobras"))
	if none.Text != "ok" || none.Images != nil {
		t.Errorf("sem imagens: %+v", none)
	}
}

// image.get dá a imagem em blocos do tamanho das cópias e recusa o que não é
// um id desta instância, mesmo que aponte para um ficheiro que existe.
func TestImageGetBlocks(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, false)
	data := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 2*tools.TransferBlock+100)...)
	rand.New(rand.NewSource(7)).Read(data[8:])
	ref, ok := l.shown(ToolImage{Name: "grande.png", Data: data}, "PC", "")
	if !ok {
		t.Fatal("shown")
	}
	block := func(inst, id string, offset int) (size int, eof bool, err error) {
		req, _ := json.Marshal(map[string]any{"id": id, "offset": offset})
		b, err := h.imageGet(inst, req)
		if err != nil {
			return 0, false, err
		}
		var out struct {
			Data []byte
			EOF  bool
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out.Data, data[offset:offset+len(out.Data)]) {
			t.Errorf("o bloco em %d não é o da imagem", offset)
		}
		return len(out.Data), out.EOF, nil
	}
	for _, c := range []struct {
		offset, size int
		eof          bool
	}{{0, tools.TransferBlock, false}, {tools.TransferBlock, tools.TransferBlock, false}, {2 * tools.TransferBlock, 108, true}, {len(data), 0, true}} {
		if size, eof, err := block(p.Instance, ref.ID, c.offset); err != nil || size != c.size || eof != c.eof {
			t.Errorf("bloco em %d: %d bytes, fim=%v, %v", c.offset, size, eof, err)
		}
	}
	if _, _, err := block(p.Instance, ref.ID, len(data)+1); err == nil || !strings.Contains(err.Error(), "fora da imagem") {
		t.Errorf("depois do fim: %v", err)
	}
	for name, bad := range map[string]struct {
		inst, id string
		offset   int
	}{
		"offset negativo":     {p.Instance, ref.ID, -1},
		"outra instância":     {"instancia-b", ref.ID, 0},
		"id curto":            {p.Instance, ref.ID[:20], 0},
		"id vazio":            {p.Instance, "", 0},
		"caminho no id":       {p.Instance, ref.ID[:16] + "/../" + ref.ID, 0},
		"caminho com barras":  {p.Instance, ref.ID[:16] + `\..\` + ref.ID, 0},
		"id que não existe":   {p.Instance, ref.ID[:17] + strings.Repeat("0", 32), 0},
		"maiúsculas no id":    {p.Instance, strings.ToUpper(ref.ID), 0},
		"registo em vez dela": {p.Instance, ref.ID[:16] + "-../" + filepath.Base(h.imagesPath(id)), 0},
	} {
		if _, _, err := block(bad.inst, bad.id, bad.offset); err == nil || err.Error() != "imagem desconhecida" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Um agent que mande mais bytes do que o limite não enche a memória do hub: a
// imagem fica por entregar e o modelo é avisado.
func TestImageOverLimitFromAgent(t *testing.T) {
	sent := 0
	lc := linkPair(t, func(agent *link.Conn) {
		agent.Handle("tool.invoke", func(_ context.Context, _ []byte, stream func([]byte) error) ([]byte, error) {
			block := make([]byte, 1<<20)
			copy(block, "\x89PNG\r\n\x1a\n")
			for sent = 0; sent < maxToolImage+(3<<20); sent += len(block) {
				if err := stream(block); err != nil {
					return nil, err
				}
			}
			return json.Marshal(ToolResult{Text: "shown to the user: x.png", Host: "PC", Images: []ToolImage{{Name: "x.png", Size: sent}}})
		})
	})
	res := invokeAgent(t.Context(), lc, "", "show_image", nil, nil)
	if res.IsError || len(res.Images) != 0 || !strings.Contains(res.Text, "did not arrive complete") {
		t.Errorf("erro=%v imagens=%d texto=%q", res.IsError, len(res.Images), res.Text)
	}
	if sent <= maxToolImage {
		t.Fatalf("o agent de teste só mandou %d bytes", sent)
	}
	// No limite ainda cabe.
	lc = linkPair(t, func(agent *link.Conn) {
		agent.Handle("tool.invoke", func(_ context.Context, _ []byte, stream func([]byte) error) ([]byte, error) {
			if err := stream(make([]byte, maxToolImage)); err != nil {
				return nil, err
			}
			return json.Marshal(ToolResult{Text: "ok", Images: []ToolImage{{Name: "x.png", Size: maxToolImage}}})
		})
	})
	if res := invokeAgent(t.Context(), lc, "", "show_image", nil, nil); len(res.Images) != 1 || len(res.Images[0].Data) != maxToolImage || res.Text != "ok" {
		t.Errorf("no limite: imagens=%d texto=%q", len(res.Images), res.Text)
	}
}

// hugePNG é o cabeçalho de um PNG de 30000x30000, sem os dados: leve, mas com
// lados que não cabem no modelo e que não se consegue reduzir.
func hugePNG() []byte {
	ihdr := []byte("IHDR\x00\x00\x75\x30\x00\x00\x75\x30\x08\x02\x00\x00\x00")
	return binary.BigEndian.AppendUint32(append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0d"), ihdr...), crc32.ChecksumIEEE(ihdr))
}

// Uma imagem que o modelo não pode ver chega na mesma ao utilizador, e o
// modelo fica a saber que não a viu.
func TestImageTooLargeForTheModel(t *testing.T) {
	h, p, id := filesFixture(t)
	sess := &mcpSession{changes: h.trackFiles(p, id, EngineClaude, false)}
	content, text := sess.show(ToolResult{Text: "shown to the user: mapa.png", Host: "PC", Images: []ToolImage{{Name: "mapa.png", Data: hugePNG()}}}, "")
	if len(content) != 0 || !strings.HasPrefix(text, "shown to the user: mapa.png") || !strings.Contains(text, "too large for you to see") {
		t.Errorf("content=%d text=%q", len(content), text)
	}
	if imgs := h.sessionImages(id); len(imgs) != 1 || imgs[0].Name != "mapa.png" || imgs[0].Width != 30000 || imgs[0].Host != "PC" {
		t.Errorf("registo %+v", imgs)
	}
	// A que cabe segue sem avisos.
	content, text = sess.show(ToolResult{Text: "ok", Images: []ToolImage{{Name: "a.png", Data: testPNG(t, 4, 4)}}}, "")
	if len(content) != 1 || text != "ok" {
		t.Errorf("pequena: content=%d text=%q", len(content), text)
	}
}

func TestImagesRefused(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, false)
	var events int
	l.watch(func([]byte) { events++ })
	// O hub não confia no tipo que o agent diz: vê os bytes.
	for name, data := range map[string][]byte{
		"texto com tipo de imagem": []byte("<script>alert(1)</script>"),
		"vazia":                    nil,
		"grande demais":            append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, tools.MaxImageBytes+(1<<20))...),
	} {
		if _, ok := l.shown(ToolImage{Name: "x.png", MediaType: "image/png", Data: data}, "PC", ""); ok {
			t.Errorf("%s: aceite", name)
		}
	}
	if events != 0 || len(h.sessionImages(id)) != 0 {
		t.Errorf("eventos=%d registo=%v", events, h.sessionImages(id))
	}
	// O tipo é o dos bytes, não o que o agent diz; sem nome fica «imagem».
	ref, ok := l.shown(ToolImage{MediaType: "image/gif", Data: testPNG(t, 6, 4), Width: 99, Height: 99}, "PC", "")
	if !ok || ref.MediaType != "image/png" || ref.Name != "imagem" || ref.Width != 6 || ref.Height != 4 {
		t.Errorf("ficha %+v", ref)
	}
	// As dimensões que o agent diz só valem quando o hub não as consegue ler (um WebP).
	webp := append([]byte("RIFF\x10\x00\x00\x00WEBPVP8 "), make([]byte, 64)...)
	if ref, ok := l.shown(ToolImage{Name: "foto.webp", Data: webp, Width: 640, Height: 480}, "PC", ""); !ok || ref.MediaType != "image/webp" || ref.Width != 640 || ref.Height != 480 {
		t.Errorf("webp %+v", ref)
	}
	var none *fileLog
	none.watch(nil)
	if _, ok := none.shown(ToolImage{Data: testPNG(t, 2, 2)}, "", ""); ok {
		t.Error("sem registo da conversa não há onde guardar")
	}
	// Sem registo, o modelo é avisado de que o utilizador não a viu.
	sess := &mcpSession{}
	content, text := sess.show(ToolResult{Text: "shown to the user: x.png", Images: []ToolImage{{Name: "x.png", Data: testPNG(t, 2, 2)}}}, "")
	if len(content) != 0 || !strings.Contains(text, "could not be delivered to the user") {
		t.Errorf("content=%v text=%q", content, text)
	}
}

func TestModelContent(t *testing.T) {
	small := testPNG(t, 300, 200)
	if b := modelContent(ToolImage{Data: small}); b == nil || b["mimeType"] != "image/png" || b["data"] != base64.StdEncoding.EncodeToString(small) || b["type"] != "image" {
		t.Errorf("uma imagem pequena não seguiu como está: %v", b["mimeType"])
	}
	// Um ecrã grande é reduzido: o lado maior fica no limite e as proporções mantêm-se.
	b := modelContent(ToolImage{Data: testPNG(t, 3840, 2160)})
	if b == nil || b["mimeType"] != "image/jpeg" {
		t.Fatalf("grande: %v", b)
	}
	raw, _ := base64.StdEncoding.DecodeString(b["data"].(string))
	if w, h := tools.ImageSize(raw); w != modelImageSide || h != 882 {
		t.Errorf("reduzida para %dx%d", w, h)
	}
	// Ao alto, o limite é a altura.
	raw, _ = base64.StdEncoding.DecodeString(modelContent(ToolImage{Data: testPNG(t, 1000, 3136)})["data"].(string))
	if w, h := tools.ImageSize(raw); w != 500 || h != modelImageSide {
		t.Errorf("ao alto: %dx%d", w, h)
	}
	if b := modelContent(ToolImage{Data: []byte("não é imagem")}); b != nil {
		t.Errorf("lixo seguiu: %v", b)
	}
	// Um WebP não se consegue reduzir: leve segue como está, pesado não segue.
	webp := append([]byte("RIFF\x10\x00\x00\x00WEBPVP8 "), make([]byte, 64)...)
	if b := modelContent(ToolImage{Data: webp}); b == nil || b["mimeType"] != "image/webp" {
		t.Errorf("webp leve: %v", b)
	}
	if b := modelContent(ToolImage{Data: append(webp, make([]byte, modelImageBytes)...)}); b != nil {
		t.Error("um webp pesado seguiu para o modelo")
	}
	// Pequena nos lados mas pesada: também é recodificada, sem mudar de tamanho.
	noise := image.NewRGBA(image.Rect(0, 0, 900, 700))
	rand.New(rand.NewSource(3)).Read(noise.Pix)
	for i := 3; i < len(noise.Pix); i += 4 {
		noise.Pix[i] = 0xff
	}
	var heavy bytes.Buffer
	png.Encode(&heavy, noise)
	if heavy.Len() <= modelImageBytes {
		t.Fatalf("a imagem de teste só tem %d bytes", heavy.Len())
	}
	hb := modelContent(ToolImage{Data: heavy.Bytes()})
	if hb == nil || hb["mimeType"] != "image/jpeg" {
		t.Fatalf("pesada: %v", hb)
	}
	raw, _ = base64.StdEncoding.DecodeString(hb["data"].(string))
	if w, h := tools.ImageSize(raw); w != 900 || h != 700 || len(raw) >= heavy.Len() {
		t.Errorf("pesada: %dx%d, %d bytes", w, h, len(raw))
	}
	// Uma imagem com lados que não cabem no modelo e que não se reduz não segue,
	// por leve que seja (o cabeçalho diz 30000x30000 e os dados não existem).
	huge := hugePNG()
	if w, h := tools.ImageSize(huge); w != 30000 || h != 30000 {
		t.Fatalf("a imagem de teste diz %dx%d", w, h)
	}
	if b := modelContent(ToolImage{Data: huge}); b != nil {
		t.Error("uma imagem de 30000x30000 seguiu para o modelo")
	}
	// As zonas transparentes ficam brancas, não pretas.
	clear := image.NewNRGBA(image.Rect(0, 0, 2000, 400))
	var cb bytes.Buffer
	png.Encode(&cb, clear)
	raw, _ = base64.StdEncoding.DecodeString(modelContent(ToolImage{Data: cb.Bytes()})["data"].(string))
	if pic, _, err := image.Decode(bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	} else if r, g, bl, _ := pic.At(700, 100).RGBA(); r>>8 < 250 || g>>8 < 250 || bl>>8 < 250 {
		t.Errorf("transparente ficou %d,%d,%d", r>>8, g>>8, bl>>8)
	}
	// A cor mantém-se: uma imagem toda de uma cor continua dessa cor.
	flat := image.NewRGBA(image.Rect(0, 0, 3200, 1800))
	for i := 0; i < len(flat.Pix); i += 4 {
		flat.Pix[i], flat.Pix[i+1], flat.Pix[i+2], flat.Pix[i+3] = 200, 40, 90, 255
	}
	var buf bytes.Buffer
	png.Encode(&buf, flat)
	raw, _ = base64.StdEncoding.DecodeString(modelContent(ToolImage{Data: buf.Bytes()})["data"].(string))
	pic, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	r, g, bl, _ := pic.At(800, 400).RGBA()
	if d := func(a uint32, b int) int { return max(int(a>>8)-b, b-int(a>>8)) }; d(r, 200) > 6 || d(g, 40) > 6 || d(bl, 90) > 6 {
		t.Errorf("cor %d,%d,%d", r>>8, g>>8, bl>>8)
	}
}

func TestWithImages(t *testing.T) {
	at := func(min int) time.Time { return time.Date(2026, 12, 21, 10, min, 0, 0, time.UTC) }
	msgs := []Message{
		{Role: "user", Text: "tira um print", Time: at(0)},
		{Role: "assistant", Text: "vou tirar", Time: at(1)},
		{Role: "assistant", Text: "aqui está", Time: at(3)},
		{Role: "user", Text: "outro", Time: at(10)},
		{Role: "assistant", Text: "feito", Time: at(12)},
	}
	a, b, c := ImageRef{ID: "a", Time: at(2)}, ImageRef{ID: "b", Time: at(11)}, ImageRef{ID: "c", Time: at(20)}
	ids := func(m Message) string {
		var out []string
		for _, i := range m.Images {
			out = append(out, i.ID)
		}
		return strings.Join(out, ",")
	}
	out := withImages(msgs, []ImageRef{a, b, c}, false)
	// Cada imagem fica na primeira resposta escrita depois dela; a que não tem
	// resposta a seguir, na última.
	if got := []string{ids(out[0]), ids(out[1]), ids(out[2]), ids(out[3]), ids(out[4])}; strings.Join(got, "|") != "||a||b,c" {
		t.Errorf("sem pedido a correr: %v", got)
	}
	// Com um pedido a correr, a que não tem resposta é dele: chega por chat.attach.
	out = withImages(msgs, []ImageRef{a, b, c}, true)
	if got := ids(out[2]) + "|" + ids(out[4]); got != "a|b" {
		t.Errorf("com pedido a correr: %s", got)
	}
	// As mensagens de quem chamou não mudam.
	if len(msgs[2].Images) != 0 || len(msgs[4].Images) != 0 {
		t.Error("a lista original foi alterada")
	}
	// Entre uma resposta e o pedido seguinte: é da resposta a esse pedido, não do pedido.
	if out := withImages(msgs, []ImageRef{{ID: "e", Time: at(5)}}, false); ids(out[3]) != "" || ids(out[4]) != "e" {
		t.Errorf("antes de um pedido: %q %q", ids(out[3]), ids(out[4]))
	}
	// Uma resposta com a mesma data da imagem já é «depois dela».
	if out := withImages(msgs, []ImageRef{{ID: "d", Time: at(1)}}, false); ids(out[1]) != "d" || ids(out[2]) != "" {
		t.Errorf("mesma data: %q %q", ids(out[1]), ids(out[2]))
	}
	// Registos antigos, sem data: vai para a última resposta.
	old := []Message{{Role: "user", Text: "x"}, {Role: "assistant", Text: "y"}, {Role: "user", Text: "z"}}
	if out := withImages(old, []ImageRef{a}, false); ids(out[1]) != "a" || ids(out[2]) != "" {
		t.Errorf("sem datas: %+v", out)
	}
	// Sem nenhuma resposta não há onde a pôr.
	if out := withImages([]Message{{Role: "user", Text: "x", Time: at(0)}}, []ImageRef{a}, false); len(out[0].Images) != 0 {
		t.Error("imagem numa mensagem do utilizador")
	}
	if out := withImages(nil, []ImageRef{a}, false); out != nil {
		t.Error("histórico vazio")
	}
}

// session.history traz as imagens da conversa nas mensagens.
func TestImagesHistory(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, false)
	ref, ok := l.shown(ToolImage{Name: "print.png", Data: testPNG(t, 8, 8)}, "PC", "")
	if !ok {
		t.Fatal("shown")
	}
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".claude", "projects", encodeDir(p.Dir))
	os.MkdirAll(dir, 0700)
	later := ref.Time.Add(time.Minute).Format(time.RFC3339)
	lines := []string{
		`{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"tira um print"}}`,
		`{"type":"assistant","timestamp":"` + later + `","message":{"role":"assistant","content":[{"type":"text","text":"aqui está"}]}}`,
	}
	os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(strings.Join(lines, "\n")), 0600)
	b, err := h.sessionHistory(p.Instance, fileRequest(id))
	if err != nil {
		t.Fatal(err)
	}
	var msgs []Message
	if err := json.Unmarshal(b, &msgs); err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || len(msgs[0].Images) != 0 || len(msgs[1].Images) != 1 || msgs[1].Images[0].ID != ref.ID || msgs[1].Images[0].Name != "print.png" {
		t.Fatalf("histórico %s", b)
	}
	// Uma conversa sem imagens não ganha o campo.
	if strings.Contains(string(b[:strings.Index(string(b), "aqui")]), `"images"`) {
		t.Errorf("a mensagem do utilizador tem images: %s", b)
	}

	// Imagens mais novas do que a última resposta: com a conversa parada ficam
	// nessa resposta; com um pedido a correr são dele, e chegam por chat.attach.
	late, ok := l.shown(ToolImage{Name: "depois.png", Data: testPNG(t, 4, 4)}, "PC", "")
	if !ok {
		t.Fatal("shown")
	}
	lines[1] = strings.Replace(lines[1], later, "2026-01-01T00:00:05Z", 1)
	os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(strings.Join(lines, "\n")), 0600)
	history := func() []Message {
		t.Helper()
		b, err := h.sessionHistory(p.Instance, fileRequest(id))
		if err != nil {
			t.Fatal(err)
		}
		var msgs []Message
		if err := json.Unmarshal(b, &msgs); err != nil {
			t.Fatal(err)
		}
		return msgs
	}
	if msgs := history(); len(msgs[1].Images) != 2 || msgs[1].Images[1].ID != late.ID {
		t.Fatalf("conversa parada: %+v", msgs[1].Images)
	}
	h.mu.Lock()
	h.running[id] = runningTurn{instance: p.Instance, project: p.ID, run: &turnRun{keep: true, instance: p.Instance, session: id, base: -1}}
	h.mu.Unlock()
	if msgs := history(); len(msgs) != 2 || len(msgs[1].Images) != 0 {
		t.Fatalf("com um pedido a correr: %+v", msgs)
	}
}

func TestLightEvent(t *testing.T) {
	big := strings.Repeat("QUJD", 5000)
	ev := `{"type":"user","session_id":"s","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"` + big + `"}},{"type":"text","text":"shown to the user: x.png"}]}]},"tool_use_result":[{"type":"image","source":{"data":"` + big + `"}}]}`
	out := lightEvent([]byte(ev))
	if len(out) > 600 || strings.Contains(string(out), "QUJD") {
		t.Fatalf("ficou com %d bytes", len(out))
	}
	var got struct {
		Type      string `json:"type"`
		SessionID string `json:"session_id"`
		Message   struct {
			Role    string `json:"role"`
			Content []struct {
				Type      string `json:"type"`
				ToolUseID string `json:"tool_use_id"`
				Content   []struct {
					Type, Text string
					Source     struct {
						Type      string `json:"type"`
						MediaType string `json:"media_type"`
						Data      string `json:"data"`
					}
				}
			}
		}
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	c := got.Message.Content
	if got.Type != "user" || got.SessionID != "s" || got.Message.Role != "user" || len(c) != 1 || c[0].Type != "tool_result" || c[0].ToolUseID != "toolu_1" ||
		len(c[0].Content) != 2 || c[0].Content[0].Source.MediaType != "image/jpeg" || c[0].Content[0].Source.Data != "" || c[0].Content[1].Text != "shown to the user: x.png" {
		t.Errorf("evento %s", out)
	}
	// O que não traz imagens num resultado de ferramenta segue tal como veio.
	for _, same := range []string{
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"texto com base64 no meio"}]}}`,
		`{"type":"user","message":{"content":[{"type":"image","source":{"type":"base64","data":"QUJD"}},{"type":"text","text":"o anexo do utilizador"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"tool_result e base64 só no texto"}]}}`,
		`{"type":"user","message":{"content":[{"type":"outro","content":[{"type":"image","source":{"type":"base64","data":"QUJD"}}]},{"type":"tool_result","tool_use_id":"a","content":"sem imagem"}]}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta"}}`,
		`tool_result base64 mas não é JSON`,
	} {
		if out := lightEvent([]byte(same)); string(out) != same {
			t.Errorf("mudou: %s -> %s", same, out)
		}
	}
}

// Os dois modelos ficam a saber que só show_image e screenshot mostram uma
// imagem ao utilizador (o Codex, sem isto, copiava o ficheiro para o hub e
// abria-o só para si).
func TestImageGuidance(t *testing.T) {
	if got := imageGuidance([]string{"read_file", "download_file"}, ""); got != "" {
		t.Errorf("sem ferramentas de imagem: %q", got)
	}
	for _, write := range []bool{false, true} {
		set, err := tools.New([]string{t.TempDir()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		set.Write = write
		h, _, _ := filesFixture(t)
		sess := &mcpSession{}
		args, cleanup, names, err := h.turnArgs(t.Context(), imageAgent(t, set, nil), "", t.TempDir(), sess, nil, "bypassPermissions")
		if err != nil {
			t.Fatal(err)
		}
		if h.mcp != nil {
			t.Cleanup(func() { h.mcp.ln.Close() })
		}
		t.Cleanup(cleanup)
		if !hasName(names, "show_image") || hasName(names, "screenshot") != write {
			t.Fatalf("escrita=%v: ferramentas %v", write, names)
		}
		claude, codex := strings.Join(args, "\n"), codexInstructions(true, sess)
		for who, c := range map[string]struct{ text, show, shot string }{
			"Claude": {claude, "show it with mcp__remote__show_image (an image file", "or mcp__remote__screenshot (that machine's screen)"},
			"Codex":  {codex, "show it with show_image (an image file", "or screenshot (that machine's screen)"},
		} {
			if !strings.Contains(c.text, c.show) || strings.Contains(c.text, c.shot) != write || !strings.Contains(c.text, "Do not copy the file to the hub to open it yourself") {
				t.Errorf("%s, escrita=%v: %s", who, write, c.text)
			}
		}
	}
	// Sem ferramentas da máquina, nenhum dos dois ouve falar de imagens.
	if text := codexInstructions(true, nil); strings.Contains(text, "show_image") {
		t.Errorf("sem máquina: %s", text)
	}
}

// O hub diz ao agent que sabe entregar imagens; sem isso o agent não as anuncia.
func TestAgentToolsAskForImages(t *testing.T) {
	set, err := tools.New([]string{t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	set.Write = true
	var asked []byte
	lc := imageAgent(t, set, &asked)
	_, names := agentTools(t.Context(), lc, "bilhete", false)
	var ask struct {
		Scope  string `json:"scope"`
		Images bool   `json:"images"`
	}
	if err := json.Unmarshal(asked, &ask); err != nil || !ask.Images || ask.Scope != "bilhete" {
		t.Fatalf("pedido %s", asked)
	}
	if !hasName(names, "show_image") || !hasName(names, "screenshot") {
		t.Errorf("ferramentas %v", names)
	}
	agentTools(t.Context(), lc, "", false)
	if json.Unmarshal(asked, &ask); !ask.Images {
		t.Errorf("sem bilhete: %s", asked)
	}
	if !hasName(hubFeatures, "images") {
		t.Error("hub.info não anuncia images")
	}
}

// O hub aceita tudo o que o agent pode mandar: uma imagem no limite do agent passa.
func TestImageAtTheAgentLimit(t *testing.T) {
	h, p, id := filesFixture(t)
	l := h.trackFiles(p, id, EngineClaude, false)
	data := make([]byte, tools.MaxImageBytes)
	copy(data, testPNG(t, 4, 4))
	ref, ok := l.shown(ToolImage{Name: "grande.png", Data: data}, "PC", "")
	if !ok || ref.Size != tools.MaxImageBytes {
		t.Fatalf("no limite do agent: ok=%v %+v", ok, ref)
	}
}

// Numa conversa do Codex: a imagem que o modelo mostra pela ponte chega a quem
// acompanha o pedido e fica na conversa.
func TestImagesCodexChat(t *testing.T) {
	h, p, _ := filesFixture(t)
	t.Setenv(envFakeCodex, filepath.Join(t.TempDir(), "codex.json"))
	h.cfg.Codex = &CodexCLI{Bin: os.Args[0]}
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "logo.png"), testPNG(t, 20, 10), 0600)
	set, err := tools.New([]string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var seen events
	req := ChatRequest{Project: p.ID, Engine: EngineCodex, Prompt: "mostrar imagem remota"}
	out, err := h.codexChat(t.Context(), imageAgent(t, set, nil), p.Instance, p, nil, req, func(b []byte) error { seen.add(b); return nil })
	if h.mcp != nil {
		defer h.mcp.ln.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	var result TurnResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatal(err)
	}
	images := h.sessionImages(result.SessionID)
	if len(images) != 1 || images[0].Name != "logo.png" || images[0].Width != 20 || images[0].Height != 10 || images[0].Host != "PC" {
		t.Fatalf("imagens da conversa: %+v", images)
	}
	if !seen.has(`"type":"compilot_image"`) || !seen.has(images[0].ID) {
		t.Errorf("quem acompanha não soube da imagem: %v", seen.list)
	}
	// O Codex soube como mostrar imagens.
	rec, _ := os.ReadFile(os.Getenv(envFakeCodex))
	if !strings.Contains(string(rec), "show_image (an image file on the remote machine)") {
		t.Errorf("faltam as instruções das imagens: %s", rec)
	}
}

// Com o controlo remoto ligado: quem vigia a conversa sabe da imagem, e o
// resultado da ferramenta chega-lhe sem os bytes.
func TestImagesLive(t *testing.T) {
	h, lc, _, s := liveHub(t)
	if err := call(t, lc, "remote.set", RemoteRequest{Session: s.ID, Enabled: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	other := dialHub(t, h, "")
	var seen events
	go other.Call(t.Context(), "remote.watch", []byte(`{"session":"`+s.ID+`"}`), seen.add)
	seen.wait(t, `"state":"on"`)

	h.mu.Lock()
	lv := h.live[s.ID]
	h.mu.Unlock()
	if lv == nil {
		t.Fatal("sem processo vivo")
	}
	ref, ok := lv.tools.changes.shown(ToolImage{Name: "print.png", Data: testPNG(t, 8, 8)}, "PC", "toolu_vivo")
	if !ok {
		t.Fatal("shown")
	}
	seen.wait(t, `"type":"compilot_image"`)
	seen.wait(t, ref.ID)

	var res TurnResult
	if err := call(t, lc, "chat.send", ChatRequest{Project: s.Project, Session: s.ID, Prompt: "ver imagem"}, &res, nil); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, `eco: ver imagem`)
	seen.wait(t, `shown to the user: x.png`)
	if seen.has("QUJDQUJD") {
		t.Error("os bytes da imagem foram para quem vigia")
	}
}
