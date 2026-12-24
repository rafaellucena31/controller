package hub

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"app/internal/link"
)

// Máquinas. Cada COMPILOT (e a app móvel) apresenta-se em hub.hello com um id
// estável e um nome escolhido nas suas definições. O hub guarda as que já viu
// e sabe quais estão ligadas agora (machine.list, machine.watch).
//
// Uma conversa tem a sua máquina (Session.Machine): o COMPILOT onde começou.
// Um pedido feito noutro dispositivo (a app móvel) pode dizer "machine": o hub
// pede então a essa máquina um bilhete (machine.grant) e as ferramentas do
// pedido passam a ser as dela, como se o pedido tivesse sido feito lá. Se ela
// não estiver ligada, o pedido corre sem as ferramentas da máquina.
//
// Quem decide o que o bilhete permite é a máquina (a opção «outros
// dispositivos» das definições do COMPILOT): nada, só leitura, ou tudo.

const (
	KindDesktop = "desktop" // um COMPILOT num computador: tem ferramentas
	KindMobile  = "mobile"  // a app móvel: só conversa

	ShareRead  = "read"  // aceita pedidos de outros dispositivos, só de leitura
	ShareWrite = "write" // aceita-os com escrita e comandos

	maxMachineName = 60

	// MachineHub marca, em Session.Machine, uma conversa que é só do hub: foi
	// começada noutro dispositivo sem escolher máquina. Não é um id de máquina
	// (é curto de mais para o ser).
	MachineHub = "hub"
)

// Machine é uma máquina que já se apresentou ao hub.
type Machine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Host é o nome da máquina na rede, para a distinguir de outra com o mesmo nome.
	Host string `json:"host,omitempty"`
	Kind string `json:"kind"`
	// Share é o que a máquina aceita de pedidos feitos noutros dispositivos:
	// vazio = nada, "read" ou "write".
	Share string `json:"share,omitempty"`
	// Visible: a máquina aparece, com o código da sua instância, a ligações de
	// outras instâncias que peçam machine.list com "all". É a própria máquina
	// que o decide: sem isto, o código da instância não sai dela.
	Visible bool `json:"visible,omitempty"`
	// Screen: a máquina deixa outro dispositivo da mesma instância ver e
	// controlar o ecrã dela (screen.go). É a própria máquina que o decide, e
	// é ela que volta a conferir em cada pedido.
	Screen bool `json:"screen,omitempty"`
	// ScreenOnly: a máquina foi registada aqui só para se chegar ao ecrã dela
	// pelo controller-server (screen.offer): o COMPILOT dela usa outro hub, e
	// não há conversas dela neste. Se um dia ele se apresentar aqui, deixa de o ser.
	ScreenOnly bool `json:"screen_only,omitempty"`
	// ScreenServer, só em machine.list: o controller-server dessa máquina
	// mostra o ecrã dela, mesmo com o COMPILOT fechado (screen.offer).
	ScreenServer bool      `json:"screen_server,omitempty"`
	Instance     string    `json:"instance,omitempty"`
	Seen         time.Time `json:"seen"` // a última vez que esteve ligada

	// Só em machine.list: está ligada agora, e é a ligação que pergunta.
	Online bool `json:"online,omitempty"`
	Self   bool `json:"self,omitempty"`
	// Busy: quantos pedidos estão a correr em conversas desta máquina. Quem
	// está a ver outra máquina (ou outra instância) sabe assim quando acabam.
	Busy int `json:"busy,omitempty"`
}

// clean valida e arruma o que uma máquina diz de si em hub.hello.
func (m *Machine) clean() error {
	if !ValidInstance(m.ID) {
		return errors.New("id de máquina inválido (8 a 64 letras, dígitos ou hífenes)")
	}
	tidy := func(s string) string {
		s = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, s)
		return strings.Join(strings.Fields(s), " ")
	}
	m.Name, m.Host = tidy(m.Name), tidy(m.Host)
	if utf8.RuneCountInString(m.Host) > 64 {
		m.Host = string([]rune(m.Host)[:64])
	}
	if m.Name == "" {
		m.Name = m.Host
	}
	if m.Name == "" {
		return errors.New("a máquina precisa de um nome")
	}
	if utf8.RuneCountInString(m.Name) > maxMachineName {
		return errors.New("nome de máquina demasiado longo (máximo 60 caracteres)")
	}
	switch m.Kind {
	case "":
		m.Kind = KindDesktop
	case KindDesktop, KindMobile:
	default:
		return errors.New("tipo de máquina inválido: use desktop ou mobile")
	}
	switch m.Share {
	case "", ShareRead, ShareWrite:
	default:
		return errors.New("share inválido: use read, write ou nada")
	}
	if m.Kind == KindMobile {
		m.Share = "" // não tem ferramentas para emprestar
		m.Screen, m.ScreenOnly = false, false
	}
	if m.ScreenOnly {
		m.Share, m.Screen = "", false // não há aqui COMPILOT que os cumpra
	}
	m.Online, m.Self, m.ScreenServer = false, false, false
	return nil
}

// SeeMachine guarda (ou atualiza) uma máquina da instância.
func (s *Store) SeeMachine(m Machine) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	m.Online, m.Self, m.ScreenServer, m.Busy = false, false, false, 0
	for i := range s.data.Machines {
		if x := &s.data.Machines[i]; x.ID == m.ID && x.Instance == m.Instance {
			*x = m
			return s.save()
		}
	}
	s.data.Machines = append(s.data.Machines, m)
	return s.save()
}

// machineSeen marca a hora em que a máquina deixou de estar ligada.
func (s *Store) machineSeen(id, instance string, when time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for i := range s.data.Machines {
		if x := &s.data.Machines[i]; x.ID == id && x.Instance == instance {
			x.Seen = when
			s.save()
			return
		}
	}
}

// Machine procura uma máquina da instância.
func (s *Store) Machine(id, instance string) (Machine, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for _, m := range s.data.Machines {
		if m.ID == id && m.Instance == instance {
			return m, true
		}
	}
	return Machine{}, false
}

// Machines devolve as máquinas da instância e, com all, também as de outras
// instâncias que se declararam visíveis.
func (s *Store) Machines(instance string, all bool) []Machine {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	out := []Machine{}
	for _, m := range s.data.Machines {
		if m.Instance == instance || (all && m.Visible) {
			out = append(out, m)
		}
	}
	return out
}

// ForgetMachine tira uma máquina da lista (volta a aparecer se se ligar).
func (s *Store) ForgetMachine(id, instance string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for i, m := range s.data.Machines {
		if m.ID == id && m.Instance == instance {
			s.data.Machines = append(s.data.Machines[:i], s.data.Machines[i+1:]...)
			return s.save()
		}
	}
	return errors.New("máquina desconhecida")
}

// SetSessionMachine dá à conversa a sua máquina, se ainda não tiver nenhuma.
func (s *Store) SetSessionMachine(id, machine string) error {
	if machine == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	for i := range s.data.Sessions {
		if x := &s.data.Sessions[i]; x.ID == id {
			if x.Machine != "" {
				return nil
			}
			x.Machine = machine
			return s.save()
		}
	}
	return nil // a conversa ainda não está no índice
}

type machineKey struct{ inst, id string }

// machineSet são as máquinas ligadas agora, e as ligações de cada uma (a mais
// recente no fim: é a que serve as ferramentas).
type machineSet struct {
	mu      sync.Mutex
	online  map[machineKey][]*link.Conn
	changed chan struct{}
}

func newMachineSet() *machineSet {
	return &machineSet{online: map[machineKey][]*link.Conn{}, changed: make(chan struct{})}
}

func (ms *machineSet) bump() {
	ms.mu.Lock()
	close(ms.changed)
	ms.changed = make(chan struct{})
	ms.mu.Unlock()
}

// wait devolve o canal que fecha na próxima mudança. Pede-se antes de olhar
// para o estado, para não perder nenhuma.
func (ms *machineSet) wait() <-chan struct{} {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.changed
}

func (ms *machineSet) add(k machineKey, lc *link.Conn) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	for _, x := range ms.online[k] {
		if x == lc {
			return
		}
	}
	ms.online[k] = append(ms.online[k], lc)
}

// remove tira a ligação e diz se a máquina ficou sem nenhuma.
func (ms *machineSet) remove(k machineKey, lc *link.Conn) (last bool) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	list := ms.online[k]
	for i, x := range list {
		if x == lc {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(ms.online, k)
		return true
	}
	ms.online[k] = list
	return false
}

// link devolve a ligação viva mais recente da máquina, ou nil.
// keyOf diz de que máquina é a ligação lc, se ela ainda estiver na lista.
func (ms *machineSet) keyOf(lc *link.Conn) (machineKey, bool) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	for k, list := range ms.online {
		for _, c := range list {
			if c == lc {
				return k, true
			}
		}
	}
	return machineKey{}, false
}

func (ms *machineSet) link(k machineKey) *link.Conn {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	list := ms.online[k]
	for i := len(list) - 1; i >= 0; i-- {
		if !linkDown(list[i]) {
			return list[i]
		}
	}
	return nil
}

// Machine devolve o id e o tipo da máquina desta ligação (vazios = não disse).
func (p *peer) Machine() (id, kind string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.machine, p.kind
}

// machineHello regista a máquina de uma ligação (ou atualiza o que ela diz de
// si: o nome e o que aceita mudam nas definições com a ligação aberta).
func (h *Hub) machineHello(lc *link.Conn, pr *peer, inst string, m Machine) error {
	if err := m.clean(); err != nil {
		return err
	}
	pr.mu.Lock()
	if pr.machine != "" && pr.machine != m.ID {
		pr.mu.Unlock()
		return errors.New("esta ligação já se apresentou como outra máquina")
	}
	first := pr.machine == ""
	pr.machine, pr.kind = m.ID, m.Kind
	pr.mu.Unlock()
	m.Instance, m.Seen = inst, time.Now().UTC()
	if err := h.cfg.Store.SeeMachine(m); err != nil {
		return err
	}
	h.machines.add(machineKey{inst, m.ID}, lc)
	h.machines.bump()
	if first {
		h.cfg.Log.Printf("máquina ligada: %s (%s, instância %s)", m.Name, m.Kind, shortInstance(inst))
		if m.Kind == KindDesktop {
			go h.machineBack(inst, m, lc)
		}
	}
	return nil
}

// machineGone: a ligação fechou.
func (h *Hub) machineGone(lc *link.Conn, pr *peer) {
	id, _ := pr.Machine()
	if id == "" {
		return
	}
	inst := pr.Instance()
	if h.machines.remove(machineKey{inst, id}, lc) {
		h.cfg.Store.machineSeen(id, inst, time.Now().UTC())
	}
	h.machines.bump()
}

// machineListing é a resposta de machine.list: as máquinas ligadas primeiro,
// depois por nome.
func (h *Hub) machineListing(pr *peer, all bool) []Machine {
	inst := pr.Instance()
	self, _ := pr.Machine()
	list := h.cfg.Store.Machines(inst, all)
	busy := h.machineBusy()
	for i := range list {
		m := &list[i]
		m.Online = h.machines.link(machineKey{m.Instance, m.ID}) != nil
		m.Self = m.ID == self && m.Instance == inst
		m.ScreenServer = m.Kind == KindDesktop && h.screens.link(screenKey(m.Instance, m.Host)) != nil
		m.Busy = busy[machineKey{m.Instance, m.ID}]
		if m.Online {
			m.Seen = time.Time{}
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Online != list[j].Online {
			return list[i].Online
		}
		return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
	})
	return list
}

// homeOf é a máquina da conversa de um pedido: a que a conversa já tem ou, se
// ainda não tem nenhuma, a do pedido.
func homeOf(existing *Session, home string) string {
	if existing != nil && existing.Machine != "" {
		return existing.Machine
	}
	return home
}

// machineBusy conta, por máquina, os pedidos a correr nas conversas dela. Uma
// conversa só do hub não conta para máquina nenhuma; uma anterior às máquinas
// conta para a única máquina da sua instância, se só houver uma (é onde as
// interfaces a mostram).
func (h *Hub) machineBusy() map[machineKey]int {
	type turn struct{ inst, session, home string }
	h.mu.Lock()
	var turns []turn
	for id, rt := range h.running {
		switch {
		case rt.run != nil:
			turns = append(turns, turn{rt.instance, id, rt.run.home})
		case rt.live != nil: // um pedido em controlo remoto
			turns = append(turns, turn{rt.instance, id, ""})
		}
	}
	h.mu.Unlock()
	out := map[machineKey]int{}
	loose := map[string]int{}
	for _, t := range turns {
		home := t.home
		if home == "" {
			if s, ok := h.cfg.Store.Session(t.session); ok {
				home = s.Machine
			}
		}
		switch home {
		case MachineHub:
		case "":
			loose[t.inst]++
		default:
			out[machineKey{t.inst, home}]++
		}
	}
	for inst, n := range loose {
		var only []string
		for _, m := range h.cfg.Store.Machines(inst, false) {
			if m.Kind == KindDesktop {
				only = append(only, m.ID)
			}
		}
		if len(only) == 1 {
			out[machineKey{inst, only[0]}] += n
		}
	}
	return out
}

func (h *Hub) machineList(pr *peer, data []byte) ([]byte, error) {
	var req struct {
		All bool `json:"all"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	return reply(h.machineListing(pr, req.All))
}

// machineWatch envia a lista das máquinas agora e de cada vez que muda.
func (h *Hub) machineWatch(ctx context.Context, pr *peer, data []byte, stream func([]byte) error) ([]byte, error) {
	var req struct {
		All bool `json:"all"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	var last string
	for {
		ch := h.machines.wait()
		b, _ := json.Marshal(h.machineListing(pr, req.All))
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

func (h *Hub) machineForget(inst string, data []byte) ([]byte, error) {
	var req struct {
		Machine string `json:"machine"`
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	if h.machines.link(machineKey{inst, req.Machine}) != nil {
		return nil, errors.New("a máquina está ligada: só se esquece uma máquina desligada")
	}
	if err := h.cfg.Store.ForgetMachine(req.Machine, inst); err != nil {
		return nil, err
	}
	h.machines.bump()
	return []byte("{}"), nil
}

// Os estados de um pedido feito «a partir de» uma máquina.
const (
	ViaOnline  = "online"  // as ferramentas do pedido são as da máquina
	ViaOffline = "offline" // a máquina não está ligada: o pedido corre sem elas
	ViaDenied  = "denied"  // a máquina não aceita pedidos de outros dispositivos
)

// viaMachine é a máquina a partir da qual um pedido de outro dispositivo corre.
type viaMachine struct {
	m     Machine
	write bool   // o pedido quer escrita
	state string // preenchido por toolsLink
	got   bool   // o bilhete dá escrita
}

// info é o que vai no primeiro evento do pedido, para a interface mostrar.
func (v *viaMachine) info() map[string]any {
	return map[string]any{"id": v.m.ID, "name": v.m.Name, "state": v.state, "write": v.got}
}

// away é a frase que explica ao modelo porque não tem as ferramentas da máquina.
func (v *viaMachine) away() string {
	if v == nil || v.state == ViaOnline || v.state == "" {
		return ""
	}
	why := "is offline right now (COMPILOT is not connected to the hub there)"
	if v.state == ViaDenied {
		why = "does not accept requests made from other devices (an option in COMPILOT's settings on that machine)"
	}
	name := strings.NewReplacer("\"", "'", "\\", "/").Replace(v.m.Name)
	return "In this request you have NO access to the user's files: they live on the machine \"" + name + "\", which " + why +
		", and this request was sent from another device. Never pretend to read files or run commands, and never invent their output. " +
		"Do what does not need that machine and tell the user what is left for when it is reachable."
}

// MachineGrant é a resposta de machine.grant, pedido pelo hub à máquina.
type MachineGrant struct {
	// Scope é o bilhete das ferramentas (vazio = as de leitura normais).
	Scope string `json:"scope,omitempty"`
	// Write: o bilhete dá escrita e comandos.
	Write bool `json:"write,omitempty"`
	// TitlePrefix é o prefixo dos títulos dessa máquina, para uma conversa nova.
	TitlePrefix string `json:"title_prefix,omitempty"`
}

// grantTimeout é quanto o hub espera pelo bilhete de uma máquina.
var grantTimeout = 15 * time.Second

// machineGrant pede à máquina um bilhete para um pedido do projeto.
func machineGrant(ctx context.Context, lc *link.Conn, project, session string, write bool) (MachineGrant, error) {
	gctx, cancel := context.WithTimeout(ctx, grantTimeout)
	defer cancel()
	ask, _ := json.Marshal(map[string]any{"project": project, "session": session, "write": write})
	out, err := lc.Call(gctx, "machine.grant", ask, nil)
	if err != nil {
		return MachineGrant{}, err
	}
	var g MachineGrant
	if err := json.Unmarshal(out, &g); err != nil || len(g.Scope) > 128 {
		return MachineGrant{}, errors.New("resposta inválida da máquina")
	}
	if utf8.RuneCountInString(g.TitlePrefix) > maxPrefix {
		g.TitlePrefix = ""
	}
	return g, nil
}

// toolsLink devolve a ligação cujas ferramentas o pedido usa: a de quem o fez
// ou, num pedido feito «a partir de» uma máquina, a dessa máquina, com um
// bilhete pedido agora. Sem a máquina, o pedido fica sem ferramentas dela.
func (h *Hub) toolsLink(ctx context.Context, lc *link.Conn, inst, project string, req *ChatRequest) *link.Conn {
	v := req.via
	if v == nil {
		return lc
	}
	req.Scope = "" // um bilhete de quem pede não vale noutra máquina
	ml := h.machines.link(machineKey{inst, v.m.ID})
	if ml == nil {
		v.state = ViaOffline
		return nil
	}
	g, err := machineGrant(ctx, ml, project, req.Session, v.write)
	if err != nil {
		v.state = ViaDenied
		if linkDown(ml) || errors.Is(err, context.DeadlineExceeded) {
			v.state = ViaOffline
		}
		h.cfg.Log.Printf("máquina %s: sem bilhete para o pedido (%s): %v", v.m.Name, v.state, err)
		return nil
	}
	v.state, v.got = ViaOnline, g.Write
	req.Scope = g.Scope
	if req.TitlePrefix == "" {
		req.TitlePrefix = g.TitlePrefix
	}
	return ml
}

// machineBack: uma máquina voltou a ligar-se. Os pedidos que corriam com as
// ferramentas dela, feitos de outro dispositivo, e que ficaram sem ligação,
// passam para a ligação nova com um bilhete novo.
func (h *Hub) machineBack(inst string, m Machine, lc *link.Conn) {
	h.mu.Lock()
	var runs []*turnRun
	for _, rt := range h.running {
		if r := rt.run; r != nil && r.via == m.ID && r.instance == inst && r.tools != nil {
			runs = append(runs, r)
		}
	}
	h.mu.Unlock()
	for _, r := range runs {
		if cur, _ := r.tools.target(); cur != nil && !linkDown(cur) {
			continue // alguém já as retomou (o próprio COMPILOT, com chat.attach)
		}
		g, err := machineGrant(context.Background(), lc, r.project, r.session, r.write.Load())
		if err != nil || !r.running() {
			continue
		}
		r.tools.retarget(lc, g.Scope)
		h.cfg.Log.Printf("máquina %s voltou: o pedido da sessão=%s retoma as ferramentas dela", m.Name, r.session)
	}
	// E os processos vivos (controlo remoto) ligados a partir de outro dispositivo.
	for _, e := range h.cfg.Store.RemoteSessions() {
		if e.Project.Instance == inst && e.Session.Remote.Machine == m.ID {
			go h.refreshLive(inst, e.Session.ID, m.ID)
		}
	}
}

// tagMachine dá à conversa a máquina do pedido, se ela ainda não tem nenhuma.
func (h *Hub) tagMachine(session, machine string) {
	if machine == "" {
		return
	}
	if err := h.cfg.Store.SetSessionMachine(session, machine); err != nil {
		h.cfg.Log.Printf("gravar a máquina da conversa: %v", err)
	}
}
