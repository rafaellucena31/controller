package hub

// Conectores de partilha (memória externa, lado de quem partilha): criar,
// listar e pré-visualizar. A publicação (o ciclo) é memsync.go. Ver o plano
// «memória externa por conectores», secção 4.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/rafaellucena31/controller/internal/memory"
	"github.com/rafaellucena31/controller/internal/memshare"
	"github.com/rafaellucena31/controller/internal/relay"
)

// MemRelay é o relay onde o hub cria os conectores novos (o mesmo das salas).
// Cada conector guarda o seu e continua a publicar lá, mesmo que o hub mude.
type MemRelay struct {
	URL   string // wss://host (o do hub)
	Token string // token do relay: só para registar
	Pin   string
}

var errNoMemRelay = errors.New("este hub não está ligado a um relay: a partilha da memória precisa de um")

// compilotLinkRE apanha um link de coworking (/s/<id>#…) ou de memória
// (/m/<id>#…, também com ?# ou o caminho codificado): o que vem depois do # é
// um segredo. Basta um id de 32 hex seguido de # (é largo de propósito).
var compilotLinkRE = regexp.MustCompile(`(?i)[0-9a-f]{32}\??#`)

var pctRE = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

// unescapePct desfaz os %xx (um link com o caminho codificado continua a
// abrir; o filtro tem de o ver como os leitores o veem).
func unescapePct(s string) string {
	return pctRE.ReplaceAllStringFunc(s, func(m string) string {
		b, _ := hex.DecodeString(m[1:])
		return string(b)
	})
}

// heldReason diz porque uma nota não é partilhada ("" = vai).
func heldReason(n memory.Note) string {
	text := n.Name + "\n" + n.Description + "\n" + n.Body
	switch {
	case compilotLinkRE.MatchString(text) || compilotLinkRE.MatchString(unescapePct(text)):
		return "tem um link do COMPILOT (coworking ou memória)"
	case memory.LooksSecret(text):
		return "parece ter um segredo (password, token ou chave)"
	}
	return ""
}

// connScope é o âmbito pedido pela app.
type connScope struct {
	All      bool     `json:"all"`
	Projects []string `json:"projects"`
	Company  bool     `json:"company"`
}

// check valida o âmbito contra os projetos da instância e devolve a lista
// sem repetidos.
func (h *Hub) connCheckScope(inst string, sc connScope) (connScope, error) {
	if sc.All && len(sc.Projects) > 0 {
		return sc, errors.New("ou todos os projetos, ou uma lista")
	}
	seen := map[string]bool{}
	var list []string
	for _, id := range sc.Projects {
		if seen[id] {
			continue
		}
		if _, ok := h.cfg.Store.Project(id, inst); !ok {
			return sc, errors.New("projeto desconhecido")
		}
		seen[id] = true
		list = append(list, id)
	}
	sc.Projects = list
	if !sc.All && len(list) == 0 && !sc.Company {
		return sc, errors.New("escolha pelo menos um projeto, ou a empresa")
	}
	return sc, nil
}

// connProjects são os projetos que um âmbito cobre agora, com o nome.
func (h *Hub) connProjects(inst string, sc connScope) []Project {
	if sc.All {
		return h.cfg.Store.Projects(inst)
	}
	var out []Project
	for _, id := range sc.Projects {
		if p, ok := h.cfg.Store.Project(id, inst); ok {
			out = append(out, p)
		}
	}
	return out
}

// connPreviewItem é o que iria de um projeto (ou da empresa).
type connPreviewItem struct {
	ID      string      `json:"id"` // id do projeto, ou memshare.CompanyProject
	Name    string      `json:"name"`
	Notes   int         `json:"notes"`   // notas no projeto
	Sending int         `json:"sending"` // as que vão
	Held    []connHeldN `json:"held"`    // as que ficam, e porquê
}

type connHeldN struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Reason      string `json:"reason"`
}

func (h *Hub) connPreview(inst string, sc connScope) ([]connPreviewItem, error) {
	type part struct {
		id, name string
		scope    memory.Scope
	}
	var parts []part
	if sc.Company {
		parts = append(parts, part{memshare.CompanyProject, "Empresa", memory.Company()})
	}
	for _, p := range h.connProjects(inst, sc) {
		parts = append(parts, part{p.ID, p.Name, memory.ProjectScope(p.ID)})
	}
	out := []connPreviewItem{}
	for _, p := range parts {
		notes, err := h.cfg.Memory.Export(inst, p.scope)
		if err != nil {
			return nil, err
		}
		it := connPreviewItem{ID: p.id, Name: p.name, Notes: len(notes), Held: []connHeldN{}}
		for _, n := range notes {
			if r := heldReason(n); r != "" {
				it.Held = append(it.Held, connHeldN{n.Name, n.Description, r})
			} else {
				it.Sending++
			}
		}
		out = append(out, it)
	}
	return out, nil
}

func (h *Hub) memConnPreview(inst string, data []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var sc connScope
	if err := decode(data, &sc); err != nil {
		return nil, err
	}
	sc, err := h.connCheckScope(inst, sc)
	if err != nil {
		return nil, err
	}
	items, err := h.connPreview(inst, sc)
	if err != nil {
		return nil, err
	}
	resp := map[string]any{"items": items, "future": sc.All}
	if h.cfg.MemRelay != nil {
		if c, err := relay.MemClientFor(h.cfg.MemRelay.URL, h.cfg.MemRelay.Pin); err == nil {
			resp["relay"] = c.Base()
		}
	}
	return reply(resp)
}

// connView é o que a app vê de um conector: nunca as chaves.
type connView struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Relay    string        `json:"relay"`
	All      bool          `json:"all"`
	Projects []connProject `json:"projects"`
	Company  bool          `json:"company"`
	Created  time.Time     `json:"created"`
	State    string        `json:"state"`
	Seq      uint64        `json:"seq"`
	Error    string        `json:"error,omitempty"`

	// A última publicação confirmada: quando, a última confirmação do
	// relay, e o que foi (projetos e notas).
	Published time.Time   `json:"published,omitzero"`
	Checked   time.Time   `json:"checked,omitzero"`
	Sent      []connSentP `json:"sent"`
	Pending   bool        `json:"pending,omitempty"` // há uma publicação por confirmar
	Halted    bool        `json:"halted,omitempty"`  // parado até «Sincronizar agora»
}

type connSentP struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Notes int    `json:"notes"`
}

type connProject struct {
	ID   string `json:"id"`
	Name string `json:"name"` // "" se o projeto já não existe
}

func (h *Hub) connView(inst string, c memory.Connector) connView {
	v := connView{ID: c.ID, Name: c.Name, Relay: c.Relay, All: c.All, Company: c.Company,
		Created: c.Created, State: c.State, Seq: c.Seq, Error: c.Error, Projects: []connProject{},
		Published: c.Published, Checked: c.Checked, Sent: []connSentP{}, Pending: c.Pending != nil, Halted: c.Halt != ""}
	for _, b := range c.Blobs {
		v.Sent = append(v.Sent, connSentP{b.ID, b.Name, b.Notes})
	}
	for _, id := range c.Projects {
		p, _ := h.cfg.Store.Project(id, inst)
		v.Projects = append(v.Projects, connProject{ID: id, Name: p.Name})
	}
	return v
}

func (h *Hub) memConnList(inst string, _ []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	cs, err := h.cfg.Memory.Connectors(inst)
	if err != nil {
		return nil, err
	}
	out := []connView{}
	for _, c := range cs {
		out = append(out, h.connView(inst, c))
	}
	return reply(out)
}

// normPin escreve um pin como no link: hex minúsculo, sem ':' nem espaços.
func normPin(p string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(p))
}

// newConnPassword gera uma password de 20 caracteres, sem os que se confundem.
func newConnPassword() string {
	const alphabet = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 20)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			panic(err)
		}
		b[i] = alphabet[n.Int64()]
	}
	return string(b)
}

// connErrText descreve um erro do relay para a app e para o disco: só
// categorias fixas, nunca o texto do erro (pode trazer pedaços da resposta).
func connErrText(err error) string {
	var pe *memshare.Error
	switch {
	case errors.As(err, &pe):
		return "o relay respondeu " + string(pe.Code)
	case errors.Is(err, context.DeadlineExceeded):
		return "o relay não respondeu a tempo"
	case errors.Is(err, relay.ErrNoMem):
		return "o relay não tem memória externa"
	case errors.Is(err, relay.ErrRedirect):
		return "o relay respondeu com um redirecionamento"
	case errors.Is(err, relay.ErrForeign), errors.Is(err, relay.ErrTooLarge):
		return "uma resposta que não é do relay (um proxy pelo caminho?)"
	}
	return "falha de rede"
}

// regResult é o desfecho de um registo (ou da confirmação pelo estado).
type regResult int

const (
	regDone       regResult = iota // o relay tem o conector, com os tokens deste hub
	regRefused                     // o relay recusou o registo antes de gravar
	regRelayToken                  // o relay recusou o token do relay deste hub
	regForeignID                   // o id existe no relay com outro token de escrita
	regRevoked                     // o id é deste hub e está revogado
	regUnknown                     // o relay (com memória) não conhece o id
	regUnsure                      // não se sabe (rede, proxy, erro interno): repetir
)

// connRegister regista c no relay. Só dá regRefused ou regRelayToken com um
// erro do protocolo que o relay devolve antes de gravar. Um exists
// confirma-se pelo estado, com o token de escrita (connConfirm). Com
// regDone, st é o estado do relay quando o conector já lá estava.
func connRegister(ctx context.Context, client *relay.MemClient, relayToken string, c memory.Connector) (regResult, relay.MemState, error) {
	write, err := hex.DecodeString(c.WriteToken)
	if err != nil {
		return regRefused, relay.MemState{}, err
	}
	err = client.RegisterHashed(ctx, relayToken, c.ID, c.ReadHash, write)
	if err == nil {
		return regDone, relay.MemState{}, nil
	}
	var pe *memshare.Error
	if !errors.As(err, &pe) {
		return regUnsure, relay.MemState{}, err
	}
	switch pe.Code {
	case memshare.CodeBadToken:
		return regRelayToken, relay.MemState{}, err
	case memshare.CodeBadRequest, memshare.CodeTooLarge, memshare.CodeQuota, memshare.CodeBusy:
		return regRefused, relay.MemState{}, err
	case memshare.CodeExists:
		res, st, cerr := connConfirm(ctx, client, c.ID, write)
		if res == regUnknown {
			res = regUnsure // existe e não existe: o relay mudou a meio
		}
		return res, st, cerr
	}
	return regUnsure, relay.MemState{}, err
}

// connConfirm pergunta o estado de um conector com o token de escrita: se
// responde, o conector é deste hub (um registo cuja resposta se perdeu).
func connConfirm(ctx context.Context, client *relay.MemClient, id string, write []byte) (regResult, relay.MemState, error) {
	st, err := client.State(ctx, id, write)
	if err == nil {
		return regDone, st, nil
	}
	var pe *memshare.Error
	if errors.As(err, &pe) {
		switch pe.Code {
		case memshare.CodeRevoked:
			return regRevoked, st, err
		case memshare.CodeBadToken:
			return regForeignID, st, err
		case memshare.CodeUnknownConnector:
			return regUnknown, st, err
		}
	}
	return regUnsure, st, err
}

// memConnCreate cria um conector: confere que o relay tem memória externa,
// deriva as chaves, guarda o conector e regista-o no relay. Devolve o link e
// a password uma só vez: o hub guarda só a chave de cifra, o hash do token
// de leitura e o token de escrita.
//
// Com uma recusa do relay (token errado, cheio, ocupado), o conector sai. Na
// dúvida (rede, proxy, erro interno) fica «a registar» e devolve o link na
// mesma: o ciclo repete o registo com o que está guardado (RegisterHashed) e
// o link continua válido.
func (h *Hub) memConnCreate(inst string, data []byte) ([]byte, error) {
	if _, err := h.memScope(inst, ""); err != nil {
		return nil, err
	}
	var req struct {
		Name     string `json:"name"`
		Password string `json:"password"`
		connScope
	}
	if err := decode(data, &req); err != nil {
		return nil, err
	}
	req.Name = strings.TrimSpace(req.Name)
	if !memshare.ValidName(req.Name, memshare.MaxConnectorName) {
		return nil, fmt.Errorf("nome inválido (1 a %d caracteres, numa linha)", memshare.MaxConnectorName)
	}
	generated := req.Password == ""
	if generated {
		req.Password = newConnPassword()
	} else if err := memshare.CheckPassword(req.Password); err != nil {
		return nil, err
	}
	sc, err := h.connCheckScope(inst, req.connScope)
	if err != nil {
		return nil, err
	}
	if h.cfg.MemRelay == nil {
		return nil, errNoMemRelay
	}
	cs, err := h.cfg.Memory.Connectors(inst)
	if err != nil {
		return nil, err
	}
	live := 0
	for _, c := range cs {
		if c.State != memory.ConnRevoked {
			live++
		}
	}
	if live >= memory.MaxConnectors {
		return nil, memory.ErrConnLimit // o AddConnector volta a contar; isto evita ir ao relay
	}
	client, err := relay.MemClientFor(h.cfg.MemRelay.URL, h.cfg.MemRelay.Pin)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if _, err := client.Caps(ctx); err != nil {
		if errors.Is(err, relay.ErrNoMem) {
			return nil, fmt.Errorf("o relay %s não tem memória externa (falta --mem-store)", client.Base())
		}
		return nil, fmt.Errorf("o relay %s não está disponível: %s", client.Base(), connErrText(err))
	}

	if h.conns.relayTokenRefused() {
		return nil, errRelayTokenFix
	}

	id, secret, write := memshare.NewID(), memshare.NewSecret(), memshare.NewToken()
	keys := memshare.DeriveKeys(req.Password, secret)
	c := memory.Connector{
		ID: id, Name: req.Name, Instance: inst, Relay: client.Base(), Pin: normPin(h.cfg.MemRelay.Pin),
		EncKey: hex.EncodeToString(keys.Enc[:]), ReadHash: memshare.TokenHash(keys.Read[:]), WriteToken: hex.EncodeToString(write),
		All: sc.All, Projects: sc.Projects, Company: sc.Company, State: memory.ConnRegistering,
	}
	// O ciclo não toca no conector até o registo acabar aqui.
	release, _ := h.conns.hold(id)
	defer release()
	if err := h.cfg.Memory.AddConnector(inst, c); err != nil {
		return nil, err
	}
	link := memshare.Link{Relay: client.Base(), ID: id, Secret: secret, Pin: c.Pin}.String()

	res, st, rerr := connRegister(ctx, client, h.cfg.MemRelay.Token, c)
	warning := ""
	refuse := func(why string) ([]byte, error) {
		if err := h.cfg.Memory.RemoveRegistering(inst, id); err != nil {
			// Não saiu: fica «a registar» e o ciclo confirma-o pelo estado.
			h.cfg.Log.Printf("memória: conector %s… recusado e não apagado: %v", id[:8], err)
			h.cfg.Memory.UpdateConnector(inst, id, func(x *memory.Connector) error {
				x.Error = "o relay recusou o registo: " + why
				return nil
			})
		}
		return nil, errors.New("o relay recusou o registo: " + why)
	}
	switch res {
	case regDone:
		got, err := h.cfg.Memory.UpdateConnector(inst, id, func(x *memory.Connector) error {
			if x.State == memory.ConnRegistering {
				x.State, x.Error = memory.ConnRegistered, ""
			}
			x.Seq = max(x.Seq, st.Seq)
			return nil
		})
		if err != nil {
			// O relay tem-no; aqui fica «a registar» e o ciclo confirma-o.
			h.cfg.Log.Printf("memória: conector %s… registado, mas não gravado: %v", id[:8], err)
			warning = "o conector ficou registado no relay, mas não consegui gravá-lo neste hub; ele confirma-o mais tarde"
		} else {
			c = got
		}
	case regRelayToken:
		h.conns.setRelayTokenRefused()
		return refuse("o token do relay deste hub está errado")
	case regRefused:
		return refuse(connErrText(rerr))
	case regForeignID, regRevoked:
		return refuse("o id já existe no relay")
	default:
		got, err := h.cfg.Memory.UpdateConnector(inst, id, func(x *memory.Connector) error {
			x.Error = "registo por confirmar: " + connErrText(rerr)
			return nil
		})
		if err == nil {
			c = got
		}
		warning = "o relay não confirmou o registo (" + connErrText(rerr) + "); o hub tenta de novo, e o link continua válido"
	}
	h.cfg.Log.Printf("memória: conector %s… criado (%s)", id[:8], c.State)
	resp := map[string]any{"connector": h.connView(inst, c), "link": link, "password": req.Password, "generated": generated}
	if warning != "" {
		resp["warning"] = warning
	}
	return reply(resp)
}
