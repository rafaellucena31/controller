package hub

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Project é uma pasta de trabalho do Claude na máquina do hub. As sessões do
// Claude Code são agrupadas por pasta, por isso cada projeto tem uma pasta fixa.
type Project struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Dir     string    `json:"dir"`
	Created time.Time `json:"created"`
	// Instance é o código da instância do COMPILOT dona do projeto. Só as
	// ligações que se apresentam com o mesmo código o veem. Vazio = projeto
	// anterior às instâncias, visível só a agents que não indicam nenhuma.
	Instance string `json:"instance,omitempty"`
	// MemoryFrom são os projetos da mesma instância cuja memória as conversas
	// novas deste projeto leem (além da da empresa e da do próprio projeto).
	MemoryFrom []string `json:"memory_from,omitempty"`
}

// Session é uma conversa. O conteúdo de uma conversa do Claude Code vive no
// armazenamento do próprio Claude Code; aqui fica só o índice.
type Session struct {
	ID      string    `json:"id"`
	Project string    `json:"project"`
	Title   string    `json:"title"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	// Engine é o motor da conversa: vazio = Claude Code, "codex" = Codex CLI.
	// Fica decidido no primeiro pedido e não muda.
	Engine string `json:"engine,omitempty"`
	// Thread é a conversa no Codex CLI (o id que `codex exec resume` recebe).
	Thread string `json:"thread,omitempty"`
	// Última janela anunciada pelo Claude Code. Zero enquanto não se souber.
	ContextWindow int `json:"context_window,omitempty"`
	// Remote: o controlo remoto está ligado. No índice diz ao hub que o deve
	// voltar a ligar quando arranca; em session.list só aparece se estiver mesmo
	// a correr, com o link.
	Remote *RemoteConf `json:"remote,omitempty"`
	// MemoryFrom, se não for nil, substitui a lista de memórias ligadas do
	// projeto nesta conversa ([] = nenhuma). nil = segue o projeto.
	MemoryFrom *[]string `json:"memory_from,omitempty"`
	// ForkOf é a conversa de onde esta nasceu por fork, e ForkAt quantas
	// mensagens de texto ela tinha nesse momento: a leitura da memória
	// começa aí, porque o que está antes já foi lido na original.
	ForkOf string `json:"fork_of,omitempty"`
	ForkAt int    `json:"fork_at,omitempty"`
	// Running só existe em session.list (nunca no índice): a conversa tem um
	// pedido a correr no hub que pode ser retomado com chat.attach.
	Running *RunInfo `json:"running,omitempty"`
	// RemoteLater também só existe em session.list: o controlo remoto liga-se
	// quando o pedido acabar (later.go).
	RemoteLater *RemoteLater `json:"remote_later,omitempty"`
	// Machine é a máquina da conversa (o id de Machine): o COMPILOT onde ela
	// começou, ou a que foi escolhida ao criá-la noutro dispositivo. É a
	// máquina cujas ferramentas os pedidos feitos de fora (a app móvel) usam.
	// Vazio = uma conversa só do hub, ou anterior às máquinas.
	Machine string `json:"machine,omitempty"`
}

// RemoteConf é o controlo remoto de uma conversa: o link do claude.ai e as
// opções com que o processo foi lançado.
type RemoteConf struct {
	URL    string `json:"url,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	Mode   string `json:"mode,omitempty"`
	// Memory é "read" quando a conversa só pode ler a memória (modo Só
	// leitura da app); vazio = pode escrever. Fica aqui para que, ao voltar a
	// ligar o controlo remoto, o processo nasça com o mesmo papel.
	Memory string `json:"memory,omitempty"`
	// Machine é a máquina que empresta as ferramentas, quando o controlo remoto
	// foi ligado noutro dispositivo (a app móvel); vazio = as de quem o ligou.
	Machine      string `json:"machine,omitempty"`
	MachineWrite bool   `json:"machine_write,omitempty"`
}

type storeData struct {
	Projects []Project `json:"projects"`
	Sessions []Session `json:"sessions"`
	// Machines são as máquinas que já se apresentaram ao hub (machines.go).
	Machines []Machine `json:"machines,omitempty"`
}

// Store guarda o índice de projetos e sessões num ficheiro JSON.
type Store struct {
	dir  string
	mu   sync.Mutex
	data storeData
	// stamp identifica a versão do ficheiro que está em memória. Outro processo
	// (o próprio controller-hub em modo de administração) pode alterar o índice
	// com o hub a correr; refresh nota a diferença e volta a ler.
	stamp fileStamp
}

type fileStamp struct {
	mod  time.Time
	size int64
}

func stampOf(path string) fileStamp {
	st, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{mod: st.ModTime(), size: st.Size()}
}

// refresh volta a ler o índice se o ficheiro mudou desde a última leitura ou
// gravação. Chama-se com o mutex na mão. Um ficheiro ilegível é ignorado: fica
// o que estava em memória.
func (s *Store) refresh() {
	now := stampOf(s.path())
	if now == s.stamp || now == (fileStamp{}) {
		return
	}
	b, err := os.ReadFile(s.path())
	if err != nil {
		return
	}
	var d storeData
	if json.Unmarshal(b, &d) != nil {
		return
	}
	s.data, s.stamp = d, now
}

// OpenStore abre (ou cria) o índice em dir.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir}
	b, err := os.ReadFile(s.path())
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &s.data); err != nil {
			return nil, fmt.Errorf("índice corrompido em %s: %w", s.path(), err)
		}
		s.stamp = stampOf(s.path())
	}
	return s, nil
}

func (s *Store) path() string { return filepath.Join(s.dir, "index.json") }

func (s *Store) save() error {
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path()); err != nil {
		return err
	}
	s.stamp = stampOf(s.path())
	return nil
}

// Projects devolve os projetos da instância, por ordem de nome.
func (s *Store) Projects(instance string) []Project {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	out := []Project{}
	for _, p := range s.data.Projects {
		if p.Instance == instance {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// Project procura um projeto da instância pelo id. Um projeto de outra
// instância é tratado como inexistente.
func (s *Store) Project(id, instance string) (Project, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	return s.projectLocked(id, instance)
}

func (s *Store) projectLocked(id, instance string) (Project, bool) {
	for _, p := range s.data.Projects {
		if p.ID == id && p.Instance == instance {
			return p, true
		}
	}
	return Project{}, false
}

// CreateProject regista um projeto. Com dir vazio, cria uma pasta própria
// dentro do estado do hub; caso contrário usa a pasta indicada, que tem de existir.
// O nome só tem de ser único dentro da instância.
func (s *Store) CreateProject(name, dir, instance string) (Project, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return Project{}, errors.New("nome do projeto inválido (1 a 80 caracteres)")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for _, p := range s.data.Projects {
		if p.Instance == instance && strings.EqualFold(p.Name, name) {
			return Project{}, fmt.Errorf("já existe um projeto chamado %q", name)
		}
	}
	id := newID()
	if dir == "" {
		dir = filepath.Join(s.dir, "projects", id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return Project{}, err
		}
	} else {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return Project{}, err
		}
		if st, err := os.Stat(abs); err != nil || !st.IsDir() {
			return Project{}, fmt.Errorf("a pasta %q não existe", abs)
		}
		dir = abs
	}
	p := Project{ID: id, Name: name, Dir: dir, Created: time.Now().UTC(), Instance: instance}
	s.data.Projects = append(s.data.Projects, p)
	return p, s.save()
}

// AssignLegacy entrega à instância os projetos que ainda não têm nenhuma (os
// criados antes de haver instâncias) e devolve quantos mudaram. Se a instância
// já tiver um projeto com o mesmo nome, o antigo fica como está e é contado
// em skipped.
func (s *Store) AssignLegacy(instance string) (moved, skipped int, err error) {
	if !ValidInstance(instance) {
		return 0, 0, errors.New("código de instância inválido")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	taken := map[string]bool{}
	for _, p := range s.data.Projects {
		if p.Instance == instance {
			taken[strings.ToLower(p.Name)] = true
		}
	}
	for i := range s.data.Projects {
		p := &s.data.Projects[i]
		if p.Instance != "" {
			continue
		}
		if taken[strings.ToLower(p.Name)] {
			skipped++
			continue
		}
		p.Instance = instance
		taken[strings.ToLower(p.Name)] = true
		moved++
	}
	if moved == 0 {
		return moved, skipped, nil
	}
	return moved, skipped, s.save()
}

// ValidInstance diz se s serve de código de instância: 8 a 64 letras, dígitos
// ou hífenes (um GUID, por exemplo).
func ValidInstance(s string) bool {
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
		default:
			return false
		}
	}
	return true
}

// Sessions devolve as sessões de um projeto, da mais recente para a mais antiga.
func (s *Store) Sessions(project string) []Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	var out []Session
	for _, x := range s.data.Sessions {
		if x.Project == project {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	return out
}

// Session procura uma sessão pelo id.
func (s *Store) Session(id string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionLocked(id)
}

func (s *Store) sessionLocked(id string) (Session, bool) {
	s.refresh()
	for _, x := range s.data.Sessions {
		if x.ID == id {
			return x, true
		}
	}
	return Session{}, false
}

// AddSession regista no índice uma sessão que já existe no armazenamento do
// Claude Code (uma conversa importada).
func (s *Store) AddSession(id, project, sessionTitle string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for _, x := range s.data.Sessions {
		if x.ID == id {
			return Session{}, fmt.Errorf("a sessão %s já está no índice", id)
		}
	}
	now := time.Now().UTC()
	x := Session{ID: id, Project: project, Title: title(sessionTitle), Created: now, Updated: now}
	s.data.Sessions = append(s.data.Sessions, x)
	return x, s.save()
}

// FindProject procura um projeto da instância pelo id ou pelo nome.
func (s *Store) FindProject(ref, instance string) (Project, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for _, p := range s.data.Projects {
		if p.Instance == instance && (p.ID == ref || strings.EqualFold(p.Name, ref)) {
			return p, true
		}
	}
	return Project{}, false
}

// SetRemote liga (rc não nil) ou desliga o controlo remoto de uma sessão no índice.
func (s *Store) SetRemote(id string, rc *RemoteConf) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for i := range s.data.Sessions {
		if s.data.Sessions[i].ID == id {
			s.data.Sessions[i].Remote = rc
			return s.save()
		}
	}
	return errors.New("sessão desconhecida")
}

// RemoteEntry é uma sessão com o controlo remoto ligado, e o seu projeto.
type RemoteEntry struct {
	Session Session
	Project Project
}

// RemoteSessions devolve as sessões com o controlo remoto ligado.
func (s *Store) RemoteSessions() []RemoteEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	var out []RemoteEntry
	for _, x := range s.data.Sessions {
		if x.Remote == nil {
			continue
		}
		for _, p := range s.data.Projects {
			if p.ID == x.Project {
				out = append(out, RemoteEntry{x, p})
			}
		}
	}
	return out
}

// DeleteSession tira uma sessão do índice.
func (s *Store) DeleteSession(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for i, x := range s.data.Sessions {
		if x.ID == id {
			s.data.Sessions = append(s.data.Sessions[:i], s.data.Sessions[i+1:]...)
			return s.save()
		}
	}
	return errors.New("sessão desconhecida")
}

// DeleteProject tira do índice um projeto da instância e as suas sessões, e
// devolve-os. Managed diz se a pasta do projeto foi criada pelo hub (dentro
// do seu estado) e pode, por isso, ser apagada por quem chama.
func (s *Store) DeleteProject(id, instance string) (p Project, sessions []Session, managed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	at := -1
	for i, x := range s.data.Projects {
		if x.ID == id && x.Instance == instance {
			at = i
			break
		}
	}
	if at < 0 {
		return Project{}, nil, false, errors.New("projeto desconhecido")
	}
	p = s.data.Projects[at]
	s.data.Projects = append(s.data.Projects[:at], s.data.Projects[at+1:]...)
	keep := s.data.Sessions[:0:0]
	for _, x := range s.data.Sessions {
		if x.Project == id {
			sessions = append(sessions, x)
		} else {
			keep = append(keep, x)
		}
	}
	s.data.Sessions = keep
	managed = filepath.Clean(p.Dir) == filepath.Join(s.dir, "projects", p.ID)
	return p, sessions, managed, s.save()
}

// TouchSession cria a sessão no índice, ou atualiza a data se já existir.
func (s *Store) TouchSession(id, project, firstPrompt string) error {
	return s.TouchSessionPrefixed(id, project, firstPrompt, "")
}

// TouchSessionPrefixed é TouchSession com um prefixo à frente do título de uma
// sessão nova. Numa sessão que já existe o título fica como está.
func (s *Store) TouchSessionPrefixed(id, project, firstPrompt, prefix string) error {
	return s.touch(id, project, firstPrompt, prefix, nil)
}

// Aproveita a gravação da data no fim do turno, sem escritas adicionais.
func (s *Store) touchClaude(id, project, prompt, prefix string, window int) error {
	return s.touch(id, project, prompt, prefix, func(x *Session) {
		if window > 0 && window != x.ContextWindow {
			x.ContextWindow = window
		}
	})
}

// TouchCodexSession é TouchSessionPrefixed para uma conversa do Codex: guarda
// também o motor e a conversa do Codex CLI que a continua.
func (s *Store) TouchCodexSession(id, project, firstPrompt, prefix, thread string) error {
	return s.touch(id, project, firstPrompt, prefix, func(x *Session) {
		x.Engine = EngineCodex
		if thread != "" {
			x.Thread = thread
		}
	})
}

func (s *Store) touch(id, project, firstPrompt, prefix string, set func(*Session)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	now := time.Now().UTC()
	for i := range s.data.Sessions {
		if s.data.Sessions[i].ID == id {
			s.data.Sessions[i].Updated = now
			if set != nil {
				set(&s.data.Sessions[i])
			}
			return s.save()
		}
	}
	t := title(firstPrompt)
	if p := strings.Join(strings.Fields(prefix), " "); p != "" {
		t = p + " " + t
	}
	x := Session{ID: id, Project: project, Title: t, Created: now, Updated: now}
	if set != nil {
		set(&x)
	}
	s.data.Sessions = append(s.data.Sessions, x)
	return s.save()
}

// RenameProject muda o nome de um projeto da instância. A pasta não muda (tem
// o id, não o nome), por isso as conversas continuam onde estavam.
func (s *Store) RenameProject(id, instance, name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len(name) > 80 {
		return "", errors.New("nome do projeto inválido (1 a 80 caracteres)")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	at := -1
	for i, p := range s.data.Projects {
		if p.Instance != instance {
			continue
		}
		if p.ID == id {
			at = i
		} else if strings.EqualFold(p.Name, name) {
			return "", fmt.Errorf("já existe um projeto chamado %q", name)
		}
	}
	if at < 0 {
		return "", errors.New("projeto desconhecido")
	}
	if s.data.Projects[at].Name == name {
		return name, nil
	}
	s.data.Projects[at].Name = name
	return name, s.save()
}

// MoveSession passa uma sessão para outro projeto, no índice. O registo da
// conversa no Claude Code tem de ser mudado de pasta à parte (moveTranscript).
func (s *Store) MoveSession(id, project string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for i := range s.data.Sessions {
		if s.data.Sessions[i].ID == id {
			s.data.Sessions[i].Project = project
			return s.save()
		}
	}
	return errors.New("sessão desconhecida")
}

// maxTitle é o tamanho máximo de um título escolhido pelo utilizador.
const maxTitle = 120

// RenameSession muda o título de uma sessão e devolve-o já arrumado (espaços
// juntos, sem caracteres de controlo).
func (s *Store) RenameSession(id, newTitle string) (string, error) {
	t := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, newTitle)), " ")
	if t == "" {
		return "", errors.New("o título não pode ficar vazio")
	}
	if r := []rune(t); len(r) > maxTitle {
		t = string(r[:maxTitle])
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for i := range s.data.Sessions {
		if s.data.Sessions[i].ID == id {
			if s.data.Sessions[i].Title == t {
				return t, nil
			}
			s.data.Sessions[i].Title = t
			return t, s.save()
		}
	}
	return "", errors.New("sessão desconhecida")
}

func title(prompt string) string {
	t := strings.Join(strings.Fields(prompt), " ")
	if r := []rune(t); len(r) > 60 {
		t = string(r[:60]) + "…"
	}
	if t == "" {
		t = "(sem título)"
	}
	return t
}

func newID() string {
	var b [6]byte
	rand.Read(b[:])
	return fmt.Sprintf("%x", b)
}

// NewSessionID gera um UUID v4, o formato que o Claude Code exige em --session-id.
func NewSessionID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
