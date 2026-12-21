package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"app/internal/hub"
	"app/internal/link"
	"app/internal/secure"
	"app/internal/tools"
)

// O agent só anuncia as ferramentas de imagem a um hub que diga que as sabe
// entregar, e devolve a imagem ao lado do texto.
func TestImageTools(t *testing.T) {
	a, b := net.Pipe()
	var sa, sb *secure.Conn
	var ea, eb error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); sa, ea = secure.Client(a, testPSK) }()
	go func() { defer wg.Done(); sb, eb = secure.Server(b, testPSK) }()
	wg.Wait()
	if ea != nil || eb != nil {
		t.Fatalf("handshake: %v / %v", ea, eb)
	}
	root := t.TempDir()
	var buf bytes.Buffer
	png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 12, 7)))
	data := buf.Bytes()
	os.WriteFile(filepath.Join(root, "foto.png"), data, 0600)
	os.WriteFile(filepath.Join(root, "notas.txt"), []byte("texto"), 0600)

	var mu sync.Mutex
	var lines []string
	target := Target{Tools: &tools.Set{Roots: []string{root}, Write: true}, Logf: func(f string, v ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(f, v...))
		mu.Unlock()
	}}
	agent, hubSide := link.New(sa), link.New(sb)
	target.registerTools(agent)
	go agent.Serve()
	go hubSide.Serve()
	defer agent.Close()

	list := func(ask string) string {
		t.Helper()
		var data []byte
		if ask != "" {
			data = []byte(ask)
		}
		out, err := hubSide.Call(context.Background(), "tool.list", data, nil)
		if err != nil {
			t.Fatal(err)
		}
		var specs []tools.Spec
		if err := json.Unmarshal(out, &specs); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, s := range specs {
			names = append(names, s.Name)
		}
		return "," + strings.Join(names, ",") + ","
	}
	// Um hub anterior não pede as imagens: fica sem ferramentas que não saberia entregar.
	for _, ask := range []string{"", `{}`, `{"images":false}`} {
		if got := list(ask); strings.Contains(got, ",show_image,") || strings.Contains(got, ",screenshot,") || !strings.Contains(got, ",read_file,") {
			t.Errorf("pedido %q: %s", ask, got)
		}
	}
	if got := list(`{"images":true}`); !strings.Contains(got, ",show_image,") || !strings.Contains(got, ",screenshot,") || !strings.Contains(got, ",read_file,") {
		t.Errorf("com images: %s", got)
	}

	invoke := func(name, args string) hub.ToolResult {
		t.Helper()
		call, _ := json.Marshal(hub.ToolCall{Name: name, Arguments: json.RawMessage(args)})
		// Os bytes da imagem vêm aos blocos, antes da resposta.
		var blocks [][]byte
		out, err := hubSide.Call(context.Background(), "tool.invoke", call, func(b []byte) {
			blocks = append(blocks, append([]byte(nil), b...))
		})
		if err != nil {
			t.Fatal(err)
		}
		var res hub.ToolResult
		if err := json.Unmarshal(out, &res); err != nil {
			t.Fatal(err)
		}
		for i, b := range blocks {
			// Todos cheios, menos o último.
			if len(b) == 0 || len(b) > tools.TransferBlock || (i < len(blocks)-1 && len(b) != tools.TransferBlock) {
				t.Errorf("bloco %d de %d bytes", i, len(b))
			}
		}
		if got := bytes.Join(blocks, nil); len(res.Images) == 1 {
			res.Images[0].Data = got
		} else if len(got) != 0 {
			t.Errorf("%d bytes de imagem sem imagem na resposta", len(got))
		}
		return res
	}
	host, _ := os.Hostname()
	res := invoke("show_image", `{"path":"foto.png"}`)
	if res.IsError || len(res.Images) != 1 || res.Host != host {
		t.Fatalf("resultado %+v", res)
	}
	if img := res.Images[0]; img.Name != "foto.png" || img.MediaType != "image/png" || img.Width != 12 || img.Height != 7 || img.Size != len(data) || !bytes.Equal(img.Data, data) {
		t.Errorf("imagem %s %s %dx%d", img.Name, img.MediaType, img.Width, img.Height)
	}
	// Uma imagem maior do que um bloco vai em vários, inteira e pela ordem.
	large := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 2*tools.TransferBlock+50)...)
	for i := 8; i < len(large); i++ {
		large[i] = byte(i * 31 >> 3)
	}
	os.WriteFile(filepath.Join(root, "grande.png"), large, 0600)
	if res := invoke("show_image", `{"path":"grande.png"}`); res.IsError || len(res.Images) != 1 || res.Images[0].Size != len(large) || !bytes.Equal(res.Images[0].Data, large) {
		t.Errorf("imagem grande: erro=%v imagens=%d", res.IsError, len(res.Images))
	}
	if res := invoke("show_image", `{"path":"notas.txt"}`); !res.IsError || len(res.Images) != 0 || !strings.Contains(res.Text, "is not a PNG") {
		t.Errorf("não-imagem: %+v", res)
	}
	// As outras ferramentas continuam como eram.
	if res := invoke("read_file", `{"path":"notas.txt"}`); res.IsError || len(res.Images) != 0 || !strings.Contains(res.Text, "texto") {
		t.Errorf("read_file: %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	all := strings.Join(lines, "\n")
	if strings.Contains(all, base64.StdEncoding.EncodeToString(data)[:40]) {
		t.Errorf("a imagem foi para o log:\n%s", all)
	}
	if !strings.Contains(all, "show_image") {
		t.Errorf("a chamada não ficou no log:\n%s", all)
	}
}
