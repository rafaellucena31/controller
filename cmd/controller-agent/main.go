// controller-agent é o lado local do COMPILOT. Tem dois modos:
//
//   - --serve: abre um WebSocket em 127.0.0.1 para a interface (Electron) e só
//     se liga ao hub quando a interface o pedir;
//   - linha de comandos: --info, --projects, --new-project, --sessions,
//     --history e --chat, para usar e testar sem interface.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"app/internal/agent"
	"app/internal/config"
	"app/internal/hub"
	"app/internal/link"
	"app/internal/protocol"
	"app/internal/relay"
	"app/internal/secure"
	"app/internal/tools"
	"app/internal/tunnel"
)

func main() {
	pwFile := flag.String("password-file", "", "ficheiro com a password do link (alternativa a "+config.EnvPassword+")")
	hubAddr := flag.String("hub", os.Getenv("CONTROLLER_HUB"), "liga diretamente ao hub em host:porta, sem relay (ou CONTROLLER_HUB)")
	relayURL := flag.String("relay", os.Getenv(relay.EnvURL), "endereço do relay, ex.: wss://relay.exemplo (ou "+relay.EnvURL+")")
	relayRoom := flag.String("relay-room", envOr(relay.EnvRoom, "compilot"), "sala no relay (ou "+relay.EnvRoom+")")
	relayTokenFile := flag.String("relay-token-file", "", "ficheiro com o token do relay (alternativa a "+relay.EnvToken+")")
	relayPin := flag.String("relay-pin", os.Getenv(relay.EnvPin), "SHA-256 do certificado do relay, só com certificado autoassinado")

	connect := flag.Bool("connect", false, "com --serve: liga logo ao hub, sem esperar pela interface (uma máquina sem o COMPILOT aberto)")
	machineID := flag.String("machine-id", "", "com --serve e --instance: apresenta esta máquina ao hub com este id (8 a 64 letras, dígitos ou hífenes); a interface pode mudá-lo")
	machineName := flag.String("machine-name", "", "com --machine-id: o nome da máquina (omissão: o nome na rede)")
	machineShare := flag.String("machine-share", "", "com --machine-id: o que aceita de pedidos feitos noutros dispositivos: read, write ou nada")
	machineScreen := flag.Bool("machine-screen", false, "com --machine-id: deixa os outros dispositivos da mesma instância ver e controlar o ecrã desta máquina (só Windows; sem o COMPILOT aberto não há aviso no ecrã)")
	instance := flag.String("instance", os.Getenv("CONTROLLER_INSTANCE"), "código da instância: só vê os projetos e conversas criados com o mesmo código (ou CONTROLLER_INSTANCE)")

	var roots, checks multi
	flag.Var(&roots, "root", "pasta que o Claude pode ler nesta máquina (repetível); sem nenhuma, o Claude não vê ficheiros")
	flag.Var(&checks, "check", "comando de build/teste que o Claude pode correr, como nome=comando (repetível)")
	unrestricted := flag.Bool("unrestricted", false, "as pastas de --root deixam de ser um limite: a primeira é só o ponto de partida, e com --serve a interface escolhe a pasta em cada pedido")
	toolLog := flag.Bool("tool-log", false, "mostra no stderr cada ferramenta que o Claude usa")

	adminRoom := flag.String("admin-room", "admin", "com --serve: sala do relay usada pelo modo administração")
	adminTarget := flag.String("admin-target", "127.0.0.1:3000", "com --serve: controller-server local servido pelo modo administração")

	executor := flag.String("executor", "claude", "com --serve: quem escreve o código nos planos, claude ou copilot (omissão dos projetos)")
	copilotCmd := flag.String("copilot-cmd", "", "com --serve: comando do GitHub Copilot CLI com os argumentos fixos (omissão: \"copilot --allow-all-tools\")")

	serve := flag.Bool("serve", false, "abre o WebSocket local para a interface e fica a correr")
	info := flag.Bool("info", false, "mostra a versão do hub e do Claude")
	projects := flag.Bool("projects", false, "lista os projetos")
	machines := flag.Bool("machines", false, "lista as máquinas que o hub conhece (as desta instância e as visíveis das outras)")
	newProject := flag.String("new-project", "", "cria um projeto com este nome")
	sessions := flag.String("sessions", "", "lista as conversas do projeto (id ou nome)")
	history := flag.String("history", "", "mostra as mensagens da conversa com este id")
	deleteSession := flag.String("delete-session", "", "remove a conversa com este id (não tem volta)")
	deleteProject := flag.String("delete-project", "", "remove o projeto (id ou nome) e todas as suas conversas (não tem volta)")
	chat := flag.String("chat", "", "envia este pedido ao Claude; \"-\" lê do stdin")
	project := flag.String("project", "", "com --chat: projeto (id ou nome)")
	session := flag.String("session", "", "com --chat: continua a conversa com este id")
	raw := flag.Bool("raw", false, "com --chat: imprime os eventos tal como chegam (JSON por linha)")
	engine := flag.String("engine", "", "com --chat numa conversa nova: claude (omissão) ou codex")
	callMethod := flag.String("call", "", "chama este método do hub (ex.: memory.list) e imprime a resposta em JSON")
	callParams := flag.String("params", "", "com --call: parâmetros em JSON")
	proxy := flag.String("proxy", "", "abre um proxy HTTP local neste endereço (ex.: 127.0.0.1:8899) que navega através do hub (precisa do hub com --tunnel)")
	version := flag.Bool("version", false, "mostra a versão e sai")
	guestLink := flag.String("guest", "", "entra por este link de coworking como convidado e, com --chat, faz o pedido (ex.: https://relay/#<segredo>)")
	guestPwFile := flag.String("guest-password-file", "", "com --guest: ficheiro com a password do link de coworking")
	guestDevice := flag.String("device", "controller-agent", "com --guest: o nome com que o convidado aparece ao dono")
	guestMode := flag.String("mode", "", "com --guest: modo do pedido, readonly ou plan (omissão: o do link)")
	guestTimeout := flag.Duration("timeout", 10*time.Minute, "com --guest: quanto esperar pelo fim do pedido")
	flag.Parse()

	if *version {
		fmt.Println("controller-agent", protocol.Version)
		return
	}
	if *guestLink != "" {
		// O convidado não usa a password do hub nem o relay do dono: só o link.
		if *chat == "" {
			fail("--guest precisa de --chat")
		}
		pw, err := config.LoadPassword(*guestPwFile, nil)
		if err != nil {
			fail("%v", err)
		}
		prompt := *chat
		if prompt == "-" {
			if prompt, err = readAll(os.Stdin); err != nil {
				fail("ler stdin: %v", err)
			}
		}
		if err := runGuest(*guestLink, relay.Options{URL: *relayURL, Pin: *relayPin}, pw, *guestDevice, prompt, *guestMode, *raw, *guestTimeout); err != nil {
			fail("%v", err)
		}
		return
	}
	password, err := config.LoadPassword(*pwFile, nil)
	if err != nil {
		fail("%v", err)
	}
	if *instance != "" && !hub.ValidInstance(*instance) {
		fail("--instance inválida: 8 a 64 letras, dígitos ou hífenes")
	}
	t := agent.Target{HubAddr: *hubAddr, PSK: secure.DeriveKey(password), Instance: *instance}
	password = ""
	if *relayURL != "" {
		token, err := relay.LoadToken(*relayTokenFile)
		if err != nil {
			fail("%v", err)
		}
		t.Relay = relay.Options{URL: *relayURL, Room: *relayRoom, Token: token, Pin: *relayPin}
	} else {
		os.Unsetenv(relay.EnvToken)
	}
	if t.HubAddr == "" && !t.Relay.Enabled() {
		fail("indique --hub ou --relay")
	}
	checkMap := map[string]string{}
	for _, c := range checks {
		name, command, ok := strings.Cut(c, "=")
		if !ok || strings.TrimSpace(name) == "" || strings.TrimSpace(command) == "" {
			fail("--check espera nome=comando, recebeu %q", c)
		}
		checkMap[strings.TrimSpace(name)] = command
	}
	if t.Tools, err = tools.New(roots, checkMap); err != nil {
		fail("%v", err)
	}
	t.Tools.Unrestricted = *unrestricted
	if *toolLog || *serve {
		tl := log.New(os.Stderr, "", log.LstdFlags)
		t.Logf = tl.Printf
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *serve {
		if *executor != "claude" && *executor != "copilot" {
			fail("--executor tem de ser claude ou copilot")
		}
		s := &agent.Server{Target: t, Log: log.New(os.Stderr, "", log.LstdFlags), DefaultExecutor: *executor, CopilotCmd: strings.Fields(*copilotCmd), Unrestricted: *unrestricted}
		if *machineID != "" {
			m, err := flagMachine(*machineID, *machineName, *machineShare, *machineScreen)
			if err != nil {
				fail("%v", err)
			}
			s.Machine = m
		}
		if t.Relay.Enabled() {
			s.AdminRelay = t.Relay
			s.AdminRelay.Room = *adminRoom
			s.AdminTarget = *adminTarget
		}
		addr, token, err := s.Listen(ctx)
		if err != nil {
			fail("%v", err)
		}
		// Uma linha de JSON no stdout: é assim que a interface descobre a porta e o token.
		out, _ := json.Marshal(map[string]string{"url": "ws://" + addr + "/ui", "token": token, "version": protocol.Version})
		fmt.Println(string(out))
		if *connect {
			s.Connect(ctx)
		}
		<-ctx.Done()
		return
	}

	if *proxy != "" {
		tc := &tunnel.Client{DialHub: func(ctx context.Context) (tunnel.MsgConn, error) {
			dctx, cancel := context.WithTimeout(ctx, 40*time.Second)
			defer cancel()
			return agent.DialSecure(dctx, t)
		}}
		defer tc.Close()
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		err := tc.Check(cctx)
		cancel()
		if err != nil {
			fail("%v", err)
		}
		px := tunnel.NewProxy(tc.DialContext, log.New(os.Stderr, "", log.LstdFlags).Printf)
		addr, err := px.Listen(*proxy)
		if err != nil {
			fail("%v", err)
		}
		defer px.Close()
		fmt.Printf("proxy: http://%s:%s@%s\n", px.User, px.Pass, addr)
		<-ctx.Done()
		return
	}

	dctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	lc, err := agent.Dial(dctx, t)
	cancel()
	if err != nil {
		fail("%v", err)
	}
	defer lc.Close()

	switch {
	case *info:
		var inf hub.Info
		call(ctx, lc, "hub.info", nil, &inf, nil)
		fmt.Printf("hub %s em %s\nClaude Code: %s\n", inf.Version, inf.Hostname, inf.Claude)
	case *machines:
		var ms []hub.Machine
		call(ctx, lc, "machine.list", map[string]bool{"all": true}, &ms, nil)
		for _, m := range ms {
			state := "offline"
			if m.Online {
				state = "online"
			}
			share := m.Share
			if share == "" {
				share = "-"
			}
			fmt.Printf("%-7s  %-7s  %-5s  %s  (%s, instância %.8s…)\n", state, m.Kind, share, m.Name, m.ID, m.Instance)
		}
	case *projects:
		var ps []hub.Project
		call(ctx, lc, "project.list", nil, &ps, nil)
		for _, p := range ps {
			fmt.Printf("%s  %s\n", p.ID, p.Name)
		}
	case *newProject != "":
		var p hub.Project
		call(ctx, lc, "project.create", map[string]string{"name": *newProject}, &p, nil)
		fmt.Printf("%s  %s\n", p.ID, p.Name)
	case *sessions != "":
		var ss []hub.Session
		call(ctx, lc, "session.list", map[string]string{"project": resolveProject(ctx, lc, *sessions)}, &ss, nil)
		for _, s := range ss {
			fmt.Printf("%s  %s  %s\n", s.ID, s.Updated.Local().Format("2006-01-02 15:04"), s.Title)
		}
	case *history != "":
		var ms []hub.Message
		call(ctx, lc, "session.history", map[string]string{"session": *history}, &ms, nil)
		for _, m := range ms {
			fmt.Printf("[%s]\n%s\n\n", m.Role, m.Text)
		}
	case *deleteSession != "":
		call(ctx, lc, "session.delete", map[string]string{"session": *deleteSession}, nil, nil)
		fmt.Println("conversa removida")
	case *deleteProject != "":
		var res struct {
			Sessions int `json:"sessions"`
		}
		call(ctx, lc, "project.delete", map[string]string{"project": resolveProject(ctx, lc, *deleteProject)}, &res, nil)
		fmt.Printf("projeto removido, com %d conversa(s)\n", res.Sessions)
	case *chat != "":
		prompt := *chat
		if prompt == "-" {
			b, err := readAll(os.Stdin)
			if err != nil {
				fail("ler stdin: %v", err)
			}
			prompt = b
		}
		if *project == "" {
			fail("--chat precisa de --project")
		}
		req := hub.ChatRequest{Project: resolveProject(ctx, lc, *project), Session: *session, Prompt: prompt, Engine: *engine}
		var res hub.TurnResult
		printed := false
		call(ctx, lc, "chat.send", req, &res, func(ev []byte) {
			if *raw {
				fmt.Println(string(ev))
				return
			}
			if txt := textDelta(ev); txt != "" {
				fmt.Print(txt)
				printed = true
			}
		})
		if !*raw {
			if !printed {
				fmt.Print(res.Text) // sem eventos parciais: mostra o resultado final
			}
			fmt.Println()
		}
		fmt.Fprintf(os.Stderr, "[sessão %s]\n", res.SessionID)
		if res.IsError {
			os.Exit(1)
		}
	case *callMethod != "":
		var params any
		if *callParams != "" {
			params = json.RawMessage(*callParams)
		}
		var out json.RawMessage
		call(ctx, lc, *callMethod, params, &out, nil)
		fmt.Println(string(out))
	default:
		fail("nada a fazer: use --serve, --info, --projects, --new-project, --sessions, --history, --delete-session, --delete-project, --chat ou --call")
	}
}

// call faz um pedido ao hub e termina o programa se falhar.
// flagMachine é a máquina que as opções --machine-* descrevem.
func flagMachine(id, name, share string, screen bool) (*hub.Machine, error) {
	if !hub.ValidInstance(id) {
		return nil, errors.New("--machine-id inválido: 8 a 64 letras, dígitos ou hífenes")
	}
	if share != "" && share != hub.ShareRead && share != hub.ShareWrite {
		return nil, errors.New("--machine-share tem de ser read, write ou nada")
	}
	host, _ := os.Hostname()
	if name == "" {
		name = host
	}
	return &hub.Machine{ID: id, Name: name, Host: host, Kind: hub.KindDesktop, Share: share, Visible: true, Screen: screen}, nil
}

func call(ctx context.Context, lc *link.Conn, method string, req, resp any, onChunk func([]byte)) {
	var data []byte
	if req != nil {
		data, _ = json.Marshal(req)
	}
	out, err := lc.Call(ctx, method, data, onChunk)
	if err != nil {
		fail("%v", err)
	}
	if resp != nil {
		if err := json.Unmarshal(out, resp); err != nil {
			fail("resposta ilegível do hub: %v", err)
		}
	}
}

// resolveProject aceita o id ou o nome de um projeto e devolve o id.
func resolveProject(ctx context.Context, lc *link.Conn, ref string) string {
	var ps []hub.Project
	call(ctx, lc, "project.list", nil, &ps, nil)
	for _, p := range ps {
		if p.ID == ref || strings.EqualFold(p.Name, ref) {
			return p.ID
		}
	}
	fail("projeto %q não existe (use --projects para ver a lista)", ref)
	return ""
}

// textDelta extrai o texto de um evento parcial do Claude Code (stream-json).
func textDelta(ev []byte) string {
	var e struct {
		Type  string `json:"type"`
		Event struct {
			Type  string `json:"type"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		} `json:"event"`
	}
	if json.Unmarshal(ev, &e) != nil || e.Type != "stream_event" || e.Event.Delta.Type != "text_delta" {
		return ""
	}
	return e.Event.Delta.Text
}

func readAll(f *os.File) (string, error) {
	var sb strings.Builder
	r := bufio.NewReader(f)
	_, err := r.WriteTo(&sb)
	return sb.String(), err
}

// multi é uma opção que pode ser repetida.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ", ") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "erro: "+format+"\n", a...)
	os.Exit(1)
}
