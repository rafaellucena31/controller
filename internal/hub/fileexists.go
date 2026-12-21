package hub

// Os ficheiros da lista de uma conversa que já não existem. A lista é o diário
// do que as ferramentas escreveram: um ficheiro apagado por um comando (rm, git
// clean, um build que refaz a pasta) continua lá como «criado». Com "exists"
// em session.files, o hub pergunta onde cada um está se ainda existe, sem ler
// o conteúdo:
//
//	ficheiro do hub:          os.Lstat
//	ficheiro de uma máquina:  transfer.read depois do fim (0 bytes), com o bilhete de leitura
//
// O transfer.read já existe no COMPILOT: não é preciso atualizá-lo. Uma
// máquina desligada, ou que não deixa ler, fica por saber (gone a falso). As
// respostas ficam existKeep em memória: com a folha aberta e um pedido a
// correr, a app volta a pedir a lista a cada 3 s.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"

	"app/internal/link"
	"app/internal/tools"
)

const (
	existKeep    = 20 * time.Second
	existTimeout = 8 * time.Second
	existWorkers = 6
	existMax     = 300 // quantos ficheiros se perguntam de cada vez
)

type existKey struct {
	lc   *link.Conn
	path string
}

type existEntry struct {
	gone bool
	at   time.Time
}

// existCache guarda as respostas das máquinas por pouco tempo.
type existCache struct {
	mu sync.Mutex
	m  map[existKey]existEntry
}

func (c *existCache) get(k existKey, now time.Time) (gone, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	if !ok || now.Sub(e.at) > existKeep {
		return false, false
	}
	return e.gone, true
}

func (c *existCache) put(k existKey, gone bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[existKey]existEntry{}
	}
	if len(c.m) > 4*existMax {
		for old, e := range c.m {
			if now.Sub(e.at) > existKeep || linkDown(old.lc) {
				delete(c.m, old)
			}
		}
	}
	c.m[k] = existEntry{gone, now}
}

// markGone marca nos ficheiros da lista os que já não existem.
func (h *Hub) markGone(inst string, s Session, files []conversationFile) {
	ctx, cancel := context.WithTimeout(context.Background(), existTimeout)
	defer cancel()
	host, _ := os.Hostname()
	now := time.Now()
	type job struct {
		i  int
		ml *link.Conn
	}
	var jobs []job
	links := map[*link.Conn]bool{}
	for i := range files {
		f := &files[i]
		if f.Action == "deleted" || i >= existMax {
			continue
		}
		if f.Machine == "hub" {
			if f.Host == host {
				_, err := os.Lstat(f.Path)
				f.Gone = os.IsNotExist(err)
			}
			continue
		}
		m, ok := h.fileMachine(inst, s, *f)
		if !ok {
			continue
		}
		ml := h.machines.link(machineKey{inst, m.ID})
		if ml == nil {
			continue // desligada: fica por saber
		}
		if gone, ok := h.exists.get(existKey{ml, f.Path}, now); ok {
			f.Gone = gone
			continue
		}
		jobs = append(jobs, job{i, ml})
		links[ml] = true
	}
	// Um bilhete por máquina antes de começar: senão cada pergunta pedia o seu.
	for ml := range links {
		if _, err := h.fileScope(ctx, ml, s.Project, s.ID); err != nil {
			links[ml] = false
		}
	}
	work := make(chan job)
	var wg sync.WaitGroup
	for w := 0; w < existWorkers && w < len(jobs); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range work {
				gone, known := h.probeFile(ctx, j.ml, s, files[j.i].Path)
				if known {
					files[j.i].Gone = gone
					h.exists.put(existKey{j.ml, files[j.i].Path}, gone, time.Now())
				}
			}
		}()
	}
	for _, j := range jobs {
		if links[j.ml] {
			work <- j
		}
	}
	close(work)
	wg.Wait()
}

// probeFile pergunta à máquina se o ficheiro ainda existe: um transfer.read
// depois do fim do ficheiro não traz bytes nenhuns, mas falha se ele não
// existir. known a falso: não se soube (a máquina não deixou, ou não
// respondeu a tempo).
func (h *Hub) probeFile(ctx context.Context, ml *link.Conn, s Session, path string) (gone, known bool) {
	args, _ := json.Marshal(tools.TransferArgs{Path: path, Offset: tools.MaxTransfer})
	for again := false; ; again = true {
		scope, err := h.fileScope(ctx, ml, s.Project, s.ID)
		if err != nil {
			return false, false
		}
		text, isErr := callAgentTool(ctx, ml, scope, tools.TransferPrefix+"read", args)
		if !isErr {
			return false, true
		}
		if !again && strings.Contains(text, scopeEnded) {
			h.dropFileScope(ml, s.Project)
			continue
		}
		switch {
		case strings.Contains(text, "does not exist"):
			return true, true
		// Estes só se dizem de um ficheiro que lá está.
		case strings.Contains(text, "too large"), strings.Contains(text, "is a directory"),
			strings.Contains(text, "outside the allowed folders"), strings.Contains(text, "not a regular file"):
			return false, true
		}
		return false, false
	}
}
