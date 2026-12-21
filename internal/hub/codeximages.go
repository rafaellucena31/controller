package hub

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// As imagens que o Codex gera com a ferramenta de imagens dele (image_gen)
// ficam no hub, em CODEX_HOME/generated_images/<thread>/, e não chegam ao hub
// pelos eventos do codex exec. O hub procura lá as que o pedido gravou, a cada
// item acabado e no fim, e mostra-as na conversa como as do show_image.
//
//	codex exec ── image_gen ──► generated_images/<thread>/exec-….png
//	hub (cada item.completed, e no fim) ── as novas ──► fileLog.shown ──► {"type":"compilot_image"} ──► apps
//
// Serve as conversas com o Codex e os agentes do Codex lançados pelo Claude
// (a imagem aparece na conversa do Claude).

// codexImageSettle: uma imagem gravada há menos do que isto pode estar a
// meio; fica para a volta seguinte (no fim do pedido vai sempre).
const codexImageSettle = time.Second

type codexImages struct {
	dir    string // CODEX_HOME/generated_images
	thread string
	since  time.Time // o início do pedido: as anteriores são de outros pedidos
	seen   map[string]bool
	host   string
	now    func() time.Time
}

func newCodexImages(thread string, since time.Time) *codexImages {
	host, _ := os.Hostname()
	return &codexImages{dir: filepath.Join(codexHome(), "generated_images"), thread: thread,
		since: since.Add(-2 * time.Second), seen: map[string]bool{}, host: host, now: time.Now}
}

// see olha para um evento do codex exec: aprende o id da conversa e, quando um
// item acaba, procura imagens novas.
func (c *codexImages) see(line []byte, l *fileLog) {
	if !bytes.Contains(line, []byte(`"thread.started"`)) && !bytes.Contains(line, []byte(`"item.completed"`)) && !bytes.Contains(line, []byte(`"turn.completed"`)) {
		return
	}
	var ev struct {
		Type     string `json:"type"`
		ThreadID string `json:"thread_id"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	if ev.Type == "thread.started" && ev.ThreadID != "" {
		c.thread = ev.ThreadID
	}
	c.scan(l, false)
}

// scan mostra as imagens novas da conversa. last: o Codex já acabou, e uma
// imagem acabada de gravar já não está a meio.
func (c *codexImages) scan(l *fileLog, last bool) {
	if l == nil || !codexThreadRe.MatchString(c.thread) {
		return
	}
	entries, err := os.ReadDir(filepath.Join(c.dir, c.thread))
	if err != nil {
		return
	}
	type found struct {
		name string
		at   time.Time
	}
	var list []found
	for _, e := range entries {
		if e.IsDir() || c.seen[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Before(c.since) || info.Size() > maxToolImage {
			c.seen[e.Name()] = true // de um pedido anterior, ou grande demais
			continue
		}
		if !last && c.now().Sub(info.ModTime()) < codexImageSettle {
			continue
		}
		list = append(list, found{e.Name(), info.ModTime()})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].at.Before(list[j].at) })
	for _, f := range list {
		data, err := os.ReadFile(filepath.Join(c.dir, c.thread, f.name))
		if err != nil {
			continue
		}
		c.seen[f.name] = true
		if _, ok := l.shown(ToolImage{Name: f.name, Data: data}, c.host, ""); !ok && l.hub != nil {
			l.hub.cfg.Log.Printf("imagem do Codex não mostrada (%d bytes)", len(data))
		}
	}
}
