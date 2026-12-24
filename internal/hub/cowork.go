package hub

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"app/internal/link"
	"app/internal/secure"
)

// Coworking: um link secreto, com uma password própria, que abre uma conversa
// (do Claude ou do Codex) no browser de outra máquina ou do telemóvel.
//
//	COMPILOT ── cowork.* ──► hub ◄══ cifrado com a chave do link ══ browser
//	                          │              (o relay só passa os bytes)
//	                          └─ ferramentas: as da máquina do COMPILOT
//
// Quem entra pelo link só chega à conversa dele (ver cowork_guest.go). As
// ferramentas são as da máquina do dono, com os bilhetes que o COMPILOT dele
// deu: com o COMPILOT fechado, ou desligado do hub, pode-se ler a conversa mas
// não pedir nada. O link não tem prazo: vale até o dono o revogar.

const (
	// ShareFull deixa conversar e mexer em ficheiros; ShareView só deixa ver.
	ShareFull = "full"
	ShareView = "view"

	// MinSharePassword é o tamanho mínimo da password de um link.
	MinSharePassword = 8

	maxShares      = 32 // links por hub: cada um mantém uma ligação ao relay
	maxShareGuests = 8  // ligados ao mesmo tempo num link
	maxShareFails  = 5  // passwords erradas antes de o link obrigar a esperar
)

var (
	// shareLock é a primeira espera depois de maxShareFails; dobra a cada nova.
	shareLock    = 30 * time.Second
	maxShareLock = time.Hour
	shareRetry   = 30 * time.Second
)

// Share é um link de coworking, como fica guardado no hub. A password não é
// guardada: só a chave que sai dela e do segredo do link.
type Share struct {
	ID       string    `json:"id"`
	Secret   string    `json:"secret"`
	Key      []byte    `json:"key"`
	Session  string    `json:"session"`
	Instance string    `json:"instance,omitempty"`
	Level    string    `json:"level"`
	Created  time.Time `json:"created"`
	// MemoryWrite: «pode corrigir a memória». O convidado grava na memória
	// como o dono (alguém de confiança, um chefe); sem isto, só propõe.
	MemoryWrite bool `json:"memory_write,omitempty"`
}

// ShareOwner é o que o COMPILOT do dono dá a um link enquanto está ligado: os
// bilhetes das ferramentas da máquina dele e os modelos por omissão.
type ShareOwner struct {
	Scope     string `json:"scope,omitempty"`      // com escrita
	ReadScope string `json:"read_scope,omitempty"` // só leitura
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
}

func (o ShareOwner) check() error {
	if len(o.Scope) > 128 || len(o.ReadScope) > 128 {
		return errors.New("scope inválido")
	}
	if (o.Model != "" && !modelRe.MatchString(o.Model)) || len(o.Effort) > 16 {
		return errors.New("modelo ou esforço inválido")
	}
	return nil
}

// ShareInfo descreve um link ao COMPILOT do dono.
type ShareInfo struct {
	Pending bool      `json:"pending"`
	ID      string    `json:"id"`
	URL     string    `json:"url"`
	Session string    `json:"session"`
	Project string    `json:"project"`
	Title   string    `json:"title"`
	Engine  string    `json:"engine,omitempty"`
	Level   string    `json:"level"`
	Created time.Time `json:"created"`
	// MemoryWrite: «pode corrigir a memória».
	MemoryWrite bool `json:"memory_write"`
	// Online: o link tem as ferramentas de um COMPILOT ligado.
	Online bool `json:"online"`
	// Guests são os dispositivos ligados agora pelo link.
	Guests []string `json:"guests"`
	// Turn é o pedido a correr que alguém fez por um link desta conversa, para
	// o COMPILOT o acompanhar.
	Turn string `json:"turn,omitempty"`
}

// share é um link em vigor.
type share struct {
	Share
	ln       net.Listener
	ctx      context.Context
	cancel   context.CancelFunc
	creating bool

	// Com o mutex do cowork.
	owner       *link.Conn
	give        ShareOwner
	guests      map[*guest]struct{}
	fails       int
	lockedUntil time.Time
	revoked     bool
}

// cowork são os links em vigor. O mutex dele nunca se segura a chamar o resto
// do hub.
type cowork struct {
	mu      sync.Mutex
	shares  map[string]*share
	changed chan struct{} // fechado (e trocado) sempre que algo muda
}

func newCowork() *cowork {
	return &cowork{shares: map[string]*share{}, changed: make(chan struct{})}
}

// bump acorda quem acompanha links ou conversas: algo mudou.
func (c *cowork) bump() {
	c.mu.Lock()
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
}

// wait devolve o canal que fecha na próxima mudança. Pede-se antes de olhar
// para o estado, para não perder nenhuma.
func (c *cowork) wait() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.changed
}

// gate devolve a ligação do dono do link, se ele tiver o COMPILOT ligado.
func (c *cowork) gate(s *share) (lc *link.Conn, give ShareOwner, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s.revoked || s.owner == nil || linkDown(s.owner) {
		return nil, ShareOwner{}, false
	}
	return s.owner, s.give, true
}

// admit diz se o link aceita agora uma tentativa de entrar.
func (c *cowork) admit(s *share) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !s.revoked && len(s.guests) < maxShareGuests && !time.Now().Before(s.lockedUntil)
}

// failed conta uma password errada no link. As dos outros links e as do
// COMPILOT não contam aqui, nem estas contam lá.
func (c *cowork) failed(s *share) (n int, wait time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s.fails++
	if over := s.fails - maxShareFails; over >= 0 {
		wait = min(shareLock<<min(over, 10), maxShareLock)
		s.lockedUntil = time.Now().Add(wait)
	}
	return s.fails, wait
}

func (h *Hub) sharesPath() string { return filepath.Join(h.cfg.Store.dir, "cowork.json") }

// saveShares grava os links. Chamar com h.cowork.mu.
func (h *Hub) saveShares() error {
	list := make([]Share, 0, len(h.cowork.shares))
	for _, s := range h.cowork.shares {
		if !s.creating {
			list = append(list, s.Share)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Created.Before(list[j].Created) })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := h.sharesPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, h.sharesPath())
}

// LoadCowork reserva os links antes de Serve. A função devolvida inicia
// os registos em paralelo, sem esperar pela rede.
func (h *Hub) LoadCowork() func() {
	noop := func() {}
	b, err := os.ReadFile(h.sharesPath())
	if errors.Is(err, os.ErrNotExist) {
		return noop
	}
	var list []Share
	if err == nil {
		err = json.Unmarshal(b, &list)
	}
	if err != nil {
		h.cfg.Log.Printf("coworking: não consegui ler os links: %v", err)
		return noop
	}
	// Reservar também os links ainda sem confirmação. Uma gravação
	// concorrente (ou uma falha de rede) não pode apagá-los do disco.
	var saved []*share
	for _, x := range list {
		if _, ok := h.cfg.Store.Session(x.Session); ok && len(x.Key) == 32 {
			saved = append(saved, &share{Share: x, guests: map[*guest]struct{}{}})
		}
	}
	h.cowork.mu.Lock()
	for _, s := range saved {
		s.ctx, s.cancel = context.WithCancel(context.Background())
		h.cowork.shares[s.ID] = s
	}
	h.cowork.mu.Unlock()
	if h.cfg.ShareListen == nil {
		return noop
	}
	return func() {
		for _, s := range saved {
			go h.restoreShare(s, shareRetry)
		}
	}
}

func (h *Hub) restoreShare(s *share, retry time.Duration) {
	for s.ctx.Err() == nil {
		if err := h.openShare(s); err == nil {
			h.cowork.bump()
			return
		} else if s.ctx.Err() == nil {
			h.cfg.Log.Printf("coworking: o link %s não abriu: %v", shortInstance(s.ID), err)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// A reserva já está no mapa. Só divulgar o link depois do registo e,
// nas criações, depois de gravar com sucesso.
func (h *Hub) openShare(s *share) error {
	ln, err := h.cfg.ShareListen(s.ctx, s.ID, s.Secret)
	if err != nil {
		return err
	}
	if err := h.installShare(s, ln); err != nil {
		ln.Close()
		return err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go h.serveGuest(s, c)
		}
	}()
	return nil
}

// A eliminação da sessão não se pode intercalar entre a validação e
// a gravação. Adquirir sempre o mutex do índice antes do dos links.
func (h *Hub) installShare(s *share, ln net.Listener) error {
	store := h.cfg.Store
	store.mu.Lock()
	defer store.mu.Unlock()
	session, ok := store.sessionLocked(s.Session)
	if !ok {
		return errors.New("conversa apagada")
	}
	if _, ok := store.projectLocked(session.Project, s.Instance); !ok {
		return errors.New("projeto desconhecido")
	}
	h.cowork.mu.Lock()
	defer h.cowork.mu.Unlock()
	if s.revoked || h.cowork.shares[s.ID] != s {
		return errors.New("link revogado")
	}
	if s.creating {
		s.creating = false
		if err := h.saveShares(); err != nil {
			s.creating = true
			return fmt.Errorf("gravar o link: %w", err)
		}
	}
	s.ln = ln
	return nil
}

// shareInfo descreve um link ao dono.
func (h *Hub) shareInfo(s *share) ShareInfo {
	inf := ShareInfo{
		ID:      s.ID,
		Session: s.Session, Level: s.Level, Created: s.Created, Guests: []string{},
	}
	if x, ok := h.cfg.Store.Session(s.Session); ok {
		inf.Project, inf.Title, inf.Engine = x.Project, x.Title, x.Engine
	}
	_, _, inf.Online = h.cowork.gate(s)
	h.cowork.mu.Lock()
	inf.Pending = s.ln == nil || s.revoked
	if !inf.Pending {
		inf.URL = strings.TrimRight(h.cfg.ShareURL, "/") + "/#" + s.Secret
	}
	inf.MemoryWrite = s.MemoryWrite
	for g := range s.guests {
		if g.in {
			inf.Guests = append(inf.Guests, g.device)
		}
	}
	h.cowork.mu.Unlock()
	sort.Strings(inf.Guests)
	if r := h.runOf(s.Session, s.Instance, false); r != nil && r.by != "" {
		inf.Turn = r.id
	}
	return inf
}

// coworkList é a resposta de cowork.list e cada evento de cowork.watch.
type coworkList struct {
	Enabled bool        `json:"enabled"` // este hub pode criar links (está ligado a um relay)
	Shares  []ShareInfo `json:"shares"`
}

func (h *Hub) coworkListing(inst string) coworkList {
	h.cowork.mu.Lock()
	var mine []*share
	for _, s := range h.cowork.shares {
		if s.Instance == inst && !s.creating {
			mine = append(mine, s)
		}
	}
	h.cowork.mu.Unlock()
	out := coworkList{Enabled: h.cfg.ShareListen != nil, Shares: make([]ShareInfo, 0, len(mine))}
	for _, s := range mine {
		out.Shares = append(out.Shares, h.shareInfo(s))
	}
	sort.Slice(out.Shares, func(i, j int) bool { return out.Shares[i].Created.Before(out.Shares[j].Created) })
	return out
}

// coworkWatch envia ao COMPILOT a lista dos links dele sempre que muda.
func (h *Hub) coworkWatch(ctx context.Context, inst string, stream func([]byte) error) ([]byte, error) {
	var last string
	for {
		ch := h.cowork.wait()
		b, _ := json.Marshal(h.coworkListing(inst))
		if string(b) != last {
			last = string(b)
			if err := stream(b); err != nil {
				return nil, err
			}
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// shareOf procura um link da instância.
func (h *Hub) shareOf(id, inst string) *share {
	h.cowork.mu.Lock()
	defer h.cowork.mu.Unlock()
	if s := h.cowork.shares[id]; s != nil && s.ln != nil && s.Instance == inst {
		return s
	}
	return nil
}

// coworkCreate cria um link para uma conversa da instância.
func (h *Hub) coworkCreate(lc *link.Conn, inst string, data []byte) ([]byte, error) {
	var req struct {
		Session     string `json:"session"`
		Password    string `json:"password"`
		Level       string `json:"level"`
		MemoryWrite bool   `json:"memory_write"`
		ShareOwner
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if h.cfg.ShareListen == nil {
		return nil, errors.New("este hub não está ligado a um relay: não há por onde abrir o link")
	}
	if utf8.RuneCountInString(req.Password) < MinSharePassword {
		return nil, fmt.Errorf("a password do link tem de ter pelo menos %d caracteres", MinSharePassword)
	}
	if req.Level != ShareFull && req.Level != ShareView {
		return nil, errors.New("nível inválido: use full ou view")
	}
	if err := req.ShareOwner.check(); err != nil {
		return nil, err
	}
	s, ok := h.cfg.Store.Session(req.Session)
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	p, ok := h.cfg.Store.Project(s.Project, inst)
	if !ok {
		return nil, errors.New("sessão desconhecida")
	}
	var id [16]byte
	var sec [32]byte
	rand.Read(id[:])
	rand.Read(sec[:])
	x := Share{
		ID: hex.EncodeToString(id[:]), Secret: base64.RawURLEncoding.EncodeToString(sec[:]),
		Session: s.ID, Instance: inst, Level: req.Level, Created: time.Now(), MemoryWrite: req.MemoryWrite,
	}
	sh := &share{Share: x, creating: true, owner: lc, give: req.ShareOwner, guests: map[*guest]struct{}{}}
	h.cowork.mu.Lock()
	if n := len(h.cowork.shares); n >= maxShares {
		h.cowork.mu.Unlock()
		return nil, fmt.Errorf("já há %d links em vigor: revoga algum primeiro", n)
	}
	sh.ctx, sh.cancel = context.WithCancel(context.Background())
	h.cowork.shares[x.ID] = sh
	h.cowork.mu.Unlock()
	sh.Key = secure.DeriveShareKey(req.Password, x.Secret)
	if err := h.openShare(sh); err != nil {
		sh.cancel()
		h.cowork.mu.Lock()
		delete(h.cowork.shares, x.ID)
		h.cowork.mu.Unlock()
		return nil, err
	}
	h.cowork.bump()
	h.cfg.Log.Printf("coworking: link %s criado (%s): projeto=%s sessão=%s", shortInstance(x.ID), x.Level, p.Name, s.ID)
	return reply(h.shareInfo(sh))
}

// coworkAttach dá a um link as ferramentas desta ligação: o COMPILOT fá-lo em
// cada ligação ao hub, para os links dele voltarem a funcionar.
func (h *Hub) coworkAttach(lc *link.Conn, inst string, data []byte) ([]byte, error) {
	var req struct {
		ID string `json:"id"`
		ShareOwner
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if err := req.ShareOwner.check(); err != nil {
		return nil, err
	}
	s := h.shareOf(req.ID, inst)
	if s == nil {
		return nil, errors.New("link desconhecido")
	}
	h.cowork.mu.Lock()
	s.owner, s.give = lc, req.ShareOwner
	h.cowork.mu.Unlock()
	// Um pedido feito pelo link que ficou à espera desta máquina continua nela.
	if r := h.runOf(s.Session, inst, false); r != nil && r.by != "" && r.tools != nil {
		scope := req.ReadScope
		if r.write.Load() {
			scope = req.Scope
		}
		r.tools.retarget(lc, scope)
	}
	h.cowork.bump()
	return reply(h.shareInfo(s))
}

func (h *Hub) coworkRevoke(inst string, data []byte) ([]byte, error) {
	var req struct {
		ID string `json:"id"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	// O dono pode revogar pelo id mesmo enquanto a escuta guardada
	// ainda espera pela confirmação do relay.
	h.cowork.mu.Lock()
	s := h.cowork.shares[req.ID]
	h.cowork.mu.Unlock()
	if s == nil || s.Instance != inst {
		return reply(map[string]bool{"revoked": false})
	}
	if err := h.dropShare(s); err != nil {
		return nil, fmt.Errorf("o link foi cortado, mas não consegui gravar isso (volta se o hub reiniciar): %w", err)
	}
	h.cfg.Log.Printf("coworking: link %s revogado: sessão=%s", shortInstance(s.ID), s.Session)
	return reply(map[string]bool{"revoked": true})
}

// coworkSetMemory liga ou desliga «pode corrigir a memória» num link. Vale
// para os pedidos seguintes do convidado.
func (h *Hub) coworkSetMemory(inst string, data []byte) ([]byte, error) {
	var req struct {
		ID          string `json:"id"`
		MemoryWrite bool   `json:"memory_write"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	s := h.shareOf(req.ID, inst)
	if s == nil {
		return nil, errors.New("link desconhecido")
	}
	h.cowork.mu.Lock()
	old := s.MemoryWrite
	s.MemoryWrite = req.MemoryWrite
	err := h.saveShares()
	if err != nil {
		s.MemoryWrite = old // não ficou gravado: não vale
	}
	h.cowork.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("gravar o link: %w", err)
	}
	h.cowork.bump()
	h.cfg.Log.Printf("coworking: link %s: pode corrigir a memória = %v", shortInstance(s.ID), req.MemoryWrite)
	return reply(h.shareInfo(s))
}

// trusted diz se o convidado deste link pode corrigir a memória.
func (h *Hub) trusted(s *share) bool {
	h.cowork.mu.Lock()
	defer h.cowork.mu.Unlock()
	return s.MemoryWrite
}

// linkTrusted diz se o link ainda dá «pode corrigir a memória»: conferido em
// cada escrita, para valer logo que o dono a tire ou revogue o link.
func (h *Hub) linkTrusted(s *share) bool {
	if s == nil {
		return false
	}
	h.cowork.mu.Lock()
	defer h.cowork.mu.Unlock()
	return s.MemoryWrite && !s.revoked
}

// dropShare acaba com um link: deixa de atender e corta quem estiver ligado.
func (h *Hub) dropShare(s *share) error {
	h.cowork.mu.Lock()
	delete(h.cowork.shares, s.ID)
	s.revoked = true
	s.cancel()
	var conns []net.Conn
	for g := range s.guests {
		conns = append(conns, g.raw)
	}
	err := h.saveShares()
	h.cowork.mu.Unlock()
	if s.ln != nil {
		s.ln.Close()
	}
	for _, c := range conns {
		c.Close()
	}
	h.cowork.bump()
	return err
}

// dropShares acaba com os links de uma conversa que foi apagada.
func (h *Hub) dropShares(session string) {
	h.cowork.mu.Lock()
	var gone []*share
	for _, s := range h.cowork.shares {
		if s.Session == session {
			gone = append(gone, s)
		}
	}
	h.cowork.mu.Unlock()
	for _, s := range gone {
		if err := h.dropShare(s); err != nil {
			h.cfg.Log.Printf("coworking: gravar os links: %v", err)
		}
	}
}

// ownerGone: uma ligação ao COMPILOT fechou; os links dela ficam sem máquina.
func (h *Hub) ownerGone(lc *link.Conn) {
	h.cowork.mu.Lock()
	hit := false
	for _, s := range h.cowork.shares {
		if s.owner == lc {
			s.owner, hit = nil, true
		}
	}
	h.cowork.mu.Unlock()
	if hit {
		h.cowork.bump()
	}
}

// serveGuest autentica quem chega por um link e atende-o até sair.
func (h *Hub) serveGuest(s *share, c net.Conn) {
	defer c.Close()
	lg, name := h.cfg.Log, shortInstance(s.ID)
	if !h.cowork.admit(s) {
		lg.Printf("coworking: o link %s recusou uma ligação (cheio, ou à espera por passwords erradas)", name)
		return
	}
	c.SetDeadline(time.Now().Add(15 * time.Second))
	sc, err := secure.Server(c, s.Key)
	if err != nil {
		if errors.Is(err, secure.ErrAuth) {
			n, wait := h.cowork.failed(s)
			if wait > 0 {
				lg.Printf("coworking: password errada no link %s (%d seguidas): fica %s sem aceitar ninguém", name, n, wait)
			} else {
				lg.Printf("coworking: password errada no link %s (%d seguidas)", name, n)
			}
			time.Sleep(time.Second)
		}
		return
	}
	c.SetDeadline(time.Time{})

	g := &guest{h: h, s: s, raw: c, lc: link.New(sc), device: "browser"}
	h.cowork.mu.Lock()
	if s.revoked || len(s.guests) >= maxShareGuests {
		h.cowork.mu.Unlock()
		return
	}
	s.fails, s.lockedUntil = 0, time.Time{}
	s.guests[g] = struct{}{}
	h.cowork.mu.Unlock()
	defer func() {
		h.cowork.mu.Lock()
		delete(s.guests, g)
		in := g.in
		h.cowork.mu.Unlock()
		if in {
			lg.Printf("coworking: %s saiu do link %s", g.device, name)
			h.cowork.bump()
		}
	}()
	g.register()
	g.lc.Serve()
}
