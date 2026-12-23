// controller-hub é o lado "casa" do COMPILOT: corre o Claude Code a pedido do
// controller-agent e guarda o índice de projetos e conversas. Liga-se para fora
// a um relay (e/ou escuta numa porta local) e exige a password do link.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"app/internal/config"
	"app/internal/hub"
	"app/internal/mdns"
	"app/internal/memory"
	"app/internal/protocol"
	"app/internal/relay"
	"app/internal/screen"
	"app/internal/secure"
	"app/internal/tunnel"
	"app/internal/tunnelwire"
)

func main() {
	pwFile := flag.String("password-file", "", "ficheiro com a password do link (alternativa a "+config.EnvPassword+"); use uma diferente da do controller")
	stateDir := flag.String("state-dir", defaultStateDir(), "pasta do índice e dos projetos criados pelo agent")
	listen := flag.String("listen", "", "também escuta neste endereço TCP, ex.: 127.0.0.1:5600 (para uso na rede local)")
	mdnsName := flag.String("mdns-name", "", "com --listen: anuncia este nome na rede local (mDNS), ex.: hub.local, para os COMPILOT "+
		"ligarem a <nome>:<porta> sem saberem o IP desta máquina")
	relayURL := flag.String("relay", os.Getenv(relay.EnvURL), "aceita ligações por este relay, ex.: wss://relay.exemplo (ou "+relay.EnvURL+")")
	relayRoom := flag.String("relay-room", envOr(relay.EnvRoom, "compilot"), "sala no relay (ou "+relay.EnvRoom+")")
	relayTokenFile := flag.String("relay-token-file", "", "ficheiro com o token do relay (alternativa a "+relay.EnvToken+")")
	relayPin := flag.String("relay-pin", os.Getenv(relay.EnvPin), "SHA-256 do certificado do relay, só com certificado autoassinado")
	claudeBin := flag.String("claude-bin", "claude", "executável do Claude Code")
	claudeTools := flag.String("claude-tools", "", "ferramentas embutidas do Claude (--tools); vazio desliga todas, \"default\" liga todas")
	artifacts := flag.Bool("artifacts", false, "o Claude pode criar e ler artefactos do claude.ai da conta desta máquina, quando lho pedirem")
	tunnelOn := flag.Bool("tunnel", false, "o browser do COMPILOT pode navegar através deste hub (a rede local do hub fica sempre bloqueada)")
	screenOn := flag.Bool("screen", false, "quem tiver a password do link pode ver e controlar o ecrã desta máquina na app móvel, sem COMPILOT (só Windows, com sessão iniciada; sem aviso no ecrã)")
	connectors := flag.Bool("connectors", false, "o Claude pode usar os conectores do claude.ai da conta desta máquina (correio, calendário, documentos, ...)")
	model := flag.String("model", "", "modelo a usar (vazio = o padrão do Claude Code)")
	codexOn := flag.Bool("codex", false, "o Claude pode lançar agentes do Codex (OpenAI) nesta máquina, com a conta que tem sessão iniciada no Codex CLI")
	codexBin := flag.String("codex-bin", "", "executável do Codex CLI (vazio = procurar no PATH, no npm e na extensão do VS Code)")
	codexModel := flag.String("codex-model", "", "modelo dos agentes do Codex quando o pedido não escolhe um (vazio = o padrão do Codex)")
	addProject := flag.String("add-project", "", "regista uma pasta existente como projeto e sai: nome=caminho")
	instance := flag.String("instance", "", "com --add-project, --import-session e --import-memory: código da instância do COMPILOT dona do projeto")
	importSession := flag.String("import-session", "", "copia uma conversa local do Claude Code (ficheiro .jsonl ou id da sessão) para um projeto e sai; precisa de --project e --instance")
	importProject := flag.String("project", "", "com --import-session e --import-memory: projeto de destino (id ou nome)")
	memoryOn := flag.Bool("memory", false, "memória entre conversas: notas da empresa (instância) e dos projetos, guardadas no hub e dadas ao Claude e ao Codex")
	memoryExtract := flag.Bool("memory-extract", false, "com --memory, permite a memória automática: o hub lê as conversas paradas e guarda o que o modelo se esqueceu (cada instância liga-a nas Definições do COMPILOT)")
	autoMemory := flag.Bool("claude-auto-memory", false, "com --memory, deixa ligada a memória automática do próprio Claude Code (só para migrar: importar e aprovar as notas antigas antes de a desligar)")
	importMemory := flag.String("import-memory", "", "propõe as notas de uma pasta de memória (por exemplo a do Claude Code) para \"Por rever\" e sai; precisa de --instance; com --project vão para esse projeto, senão para a empresa. Pode correr com o hub ligado e ser repetido")
	importTitle := flag.String("title", "", "com --import-session: título da conversa (omissão: o primeiro pedido)")
	assignLegacy := flag.String("assign-legacy", "", "entrega a esta instância os projetos sem instância (anteriores às instâncias) e sai; correr com o hub parado")
	logPath := flag.String("log", "-", "ficheiro de log; \"-\" escreve no stderr")
	mcpBridge := flag.String("mcp-bridge", "", "modo interno: liga stdin/stdout ao servidor MCP do hub neste endereço")
	version := flag.Bool("version", false, "mostra a versão e sai")
	flag.Parse()

	if *mcpBridge != "" {
		if err := hub.RunMCPBridge(*mcpBridge, flag.Arg(0)); err != nil {
			fmt.Fprintln(os.Stderr, "mcp-bridge:", err)
			os.Exit(1)
		}
		return
	}

	if *version {
		fmt.Println("controller-hub", protocol.Version)
		return
	}
	logger := log.New(os.Stderr, "", log.LstdFlags)
	if *logPath != "-" && *logPath != "" {
		if err := os.MkdirAll(filepath.Dir(*logPath), 0o700); err != nil {
			logger.Fatal(err)
		}
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			logger.Fatalf("abrir log: %v", err)
		}
		logger = log.New(f, "", log.LstdFlags)
	}

	store, err := hub.OpenStore(*stateDir)
	if err != nil {
		logger.Fatal(err)
	}
	if *addProject != "" {
		name, dir, ok := strings.Cut(*addProject, "=")
		if !ok || dir == "" {
			logger.Fatal("--add-project espera nome=caminho")
		}
		if *instance != "" && !hub.ValidInstance(*instance) {
			logger.Fatal("--instance inválida (8 a 64 letras, dígitos ou hífenes)")
		}
		p, err := store.CreateProject(name, dir, *instance)
		if err != nil {
			logger.Fatal(err)
		}
		fmt.Printf("projeto %q registado (id %s) em %s\n", p.Name, p.ID, p.Dir)
		return
	}
	if *importSession != "" {
		if *importProject == "" {
			logger.Fatal("--import-session precisa de --project")
		}
		s, err := hub.ImportSession(store, *importSession, *importProject, *instance, *importTitle)
		if err != nil {
			logger.Fatal(err)
		}
		fmt.Printf("conversa importada: %s  %s\n", s.ID, s.Title)
		return
	}
	if *importMemory != "" {
		if !hub.ValidInstance(*instance) {
			logger.Fatal("--import-memory precisa de --instance válida (8 a 64 letras, dígitos ou hífenes)")
		}
		mem, err := memory.Open(filepath.Join(*stateDir, "memory"))
		if err != nil {
			logger.Fatal(err)
		}
		scope := memory.Company()
		if *importProject != "" {
			p, ok := store.FindProject(*importProject, *instance)
			if !ok {
				logger.Fatalf("o projeto %q não existe nessa instância", *importProject)
			}
			scope = memory.ProjectScope(p.ID)
		}
		r, err := mem.Import(*instance, scope, *importMemory, memory.Origin{Author: "import"})
		if err != nil {
			logger.Fatal(err)
		}
		fmt.Printf("%s: %s\n", scope, r.Summary())
		if err := r.SkippedError(); err != nil {
			fmt.Println(err)
		}
		return
	}
	if *assignLegacy != "" {
		moved, skipped, err := store.AssignLegacy(*assignLegacy)
		if err != nil {
			logger.Fatal(err)
		}
		fmt.Printf("%d projeto(s) entregue(s) à instância %s", moved, *assignLegacy)
		if skipped > 0 {
			fmt.Printf("; %d ficaram sem instância por já existir lá um com o mesmo nome", skipped)
		}
		fmt.Println()
		return
	}

	password, err := config.LoadPassword(*pwFile, nil)
	if err != nil {
		logger.Fatal(err)
	}
	if len([]rune(password)) < config.MinPasswordLen {
		logger.Fatalf("a password tem de ter pelo menos %d caracteres", config.MinPasswordLen)
	}
	var ro relay.Options
	if *relayURL != "" {
		token, err := relay.LoadToken(*relayTokenFile)
		if err != nil {
			logger.Fatal(err)
		}
		ro = relay.Options{URL: *relayURL, Room: *relayRoom, Token: token, Pin: *relayPin}
		if err := ro.Validate(); err != nil {
			logger.Fatal(err)
		}
		if relay.WeakToken(token) {
			logger.Printf("AVISO: o token do relay parece fraco; a chave do túnel cifrado sai dele: use um token aleatório de 32 bytes")
		}
	} else {
		os.Unsetenv(relay.EnvToken)
	}
	if !ro.Enabled() && *listen == "" {
		logger.Fatal("indique --relay e/ou --listen")
	}

	// Com tudo ligado o Artifact já vem incluído e não há pasta de artefactos
	// nem modo dontAsk: o Claude usa as ferramentas embutidas à vontade.
	open := *claudeTools == "default"
	withArtifacts := *artifacts
	if open {
		*artifacts = false
	}
	if *artifacts && *claudeTools != "default" {
		list := append([]string{}, hub.ArtifactTools...)
		if *claudeTools != "" {
			list = append([]string{*claudeTools}, list...)
		}
		*claudeTools = strings.Join(list, ",")
	}
	be := hub.ClaudeCLI{Bin: *claudeBin, Tools: *claudeTools}
	// Com a memória do hub, a do Claude Code fica desligada: senão continuava
	// a escrever na pasta de cada projeto, que já ninguém lê.
	var claudeEnv []string
	if *memoryOn && !*autoMemory {
		claudeEnv = []string{hub.EnvNoAutoMemory}
	}
	be.Env = claudeEnv
	if withArtifacts {
		be.Env = append(be.Env, hub.ArtifactEnv)
	}
	if *model != "" {
		be.ExtraArgs = append(be.ExtraArgs, "--model", *model)
	}
	cfg := hub.Config{PSK: secure.DeriveKey(password), Store: store, Backend: be, Log: logger, Artifacts: *artifacts, Connectors: *connectors, LocalTools: open}
	if *memoryOn {
		mem, err := memory.Open(filepath.Join(*stateDir, "memory"))
		if err != nil {
			logger.Fatal(err)
		}
		// Antes de servir pedidos: nenhuma descarga pode estar a meio.
		if err := mem.CleanExternals(); err != nil {
			logger.Printf("memória externa: limpeza: %v", err)
		}
		cfg.Memory = mem
		cfg.MemoryExtract = *memoryExtract
		logger.Printf("memória entre conversas ligada (%s)", filepath.Join(*stateDir, "memory"))
		if *memoryExtract {
			logger.Printf("memória automática permitida: cada instância liga-a nas Definições do COMPILOT")
		}
	} else if *memoryExtract {
		logger.Fatal("--memory-extract precisa de --memory")
	}
	if *tunnelOn {
		pol := tunnel.DefaultPolicy()
		cfg.Tunnel = &pol
	}
	if *screenOn && screen.Supported() {
		cfg.Screen = &screen.Host{Logf: logger.Printf}
	}
	if *codexOn {
		cfg.Codex = &hub.CodexCLI{Bin: *codexBin, Model: *codexModel}
	}
	if withArtifacts {
		cfg.ArtifactBackend = hub.ClaudeCLI{Bin: *claudeBin, Tools: "Artifact,ArtifactComments,ArtifactData", Env: append([]string{hub.ArtifactEnv}, claudeEnv...)}
	}
	if ro.Enabled() {
		// Os links de coworking passam pelo mesmo relay, cada um na sua sala.
		cfg.ShareListen = shareListener(ro, logger.Printf)
		cfg.ShareURL = strings.Replace(ro.URL, "ws", "http", 1) // wss:// -> https://
		if strings.HasPrefix(ro.URL, "http") {
			cfg.ShareURL = ro.URL
		}
	}
	if ro.Enabled() && cfg.Memory != nil {
		// Por omissão, a memória usa o relay das salas.
		cfg.MemRelay = &hub.MemRelay{URL: ro.URL, Token: ro.Token, Pin: ro.Pin}
	}
	h := hub.New(cfg)
	password = ""

	logger.Printf("controller-hub %s (pid %d), estado em %s", protocol.Version, os.Getpid(), *stateDir)
	if *tunnelOn {
		logger.Printf("AVISO: túnel ligado: quem tiver a password do link pode usar este hub como saída para a internet (a rede local fica bloqueada)")
	}
	if cfg.Screen != nil {
		logger.Printf("AVISO: ecrã ligado: quem tiver a password do link pode ver e controlar o ecrã desta máquina")
	} else if *screenOn {
		logger.Printf("AVISO: --screen ignorado: %v", screen.ErrUnsupported)
	}
	if *connectors {
		logger.Printf("AVISO: conectores do claude.ai ligados: quem tiver a password do link pode usá-los em nome desta conta")
	}
	if withArtifacts {
		logger.Printf("artefactos ligados: quem tiver a password do link pode criar e ler artefactos do claude.ai desta conta")
	}
	if cfg.Codex != nil {
		if v, err := cfg.Codex.Version(context.Background()); err != nil {
			logger.Printf("AVISO: agentes do Codex ligados, mas o Codex CLI não responde: %v", err)
		} else {
			logger.Printf("agentes do Codex ligados (%s): quem tiver a password do link pode gastar a conta do Codex desta máquina", v)
			if open {
				logger.Printf("AVISO: com as ferramentas embutidas ligadas, os agentes do Codex também agem nesta máquina sem sandbox nem aprovações (em «Bypass permissions»)")
			}
		}
	}
	if *claudeTools == "" {
		logger.Printf("ferramentas embutidas do Claude desligadas (--claude-tools vazio)")
	} else if *claudeTools != strings.Join(hub.ArtifactTools, ",") {
		logger.Printf("AVISO: ferramentas embutidas do Claude ligadas (%s): quem tiver a password do link pode agir nesta máquina", *claudeTools)
	}

	if *mdnsName != "" {
		if *listen == "" {
			logger.Fatal("--mdns-name precisa de --listen: o nome serve para chegar ao hub pela rede local")
		}
		if _, err := mdns.Name(*mdnsName); err != nil {
			logger.Fatal(err)
		}
	}
	startShares := h.LoadCowork()
	errc := make(chan error, 2)
	if *listen != "" {
		ln, err := net.Listen("tcp", *listen)
		if err != nil {
			logger.Fatalf("não foi possível escutar em %s: %v", *listen, err)
		}
		logger.Printf("a escutar em %s", ln.Addr())
		go func() { errc <- h.Serve(ln) }()
		if *mdnsName != "" {
			// Um nome por anunciar não impede o hub de servir: fica o aviso.
			go func() {
				if err := mdns.Serve(context.Background(), *mdnsName, logger.Printf); err != nil {
					logger.Printf("AVISO: mDNS: o nome %s não está a ser anunciado: %v", *mdnsName, err)
				}
			}()
		}
	}
	if ro.Enabled() {
		rl, err := relay.NewListener(ro, logger.Printf)
		if err != nil {
			logger.Fatal(err)
		}
		logger.Printf("relay: %s, sala %q", ro.URL, ro.Room)
		go func() { errc <- h.Serve(rl) }()
	}

	startShares()

	// As conversas que tinham o controlo remoto ligado voltam a ficar abertas
	// no claude.ai (sem as ferramentas do COMPILOT até ele se ligar).
	h.ResumeRemote()
	h.StartExtractor(context.Background())
	h.StartConnectors(context.Background())
	stopExternals := h.StartExternals(context.Background())

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sig:
		logger.Printf("a encerrar")
	case err := <-errc:
		logger.Printf("parou: %v", err)
	}
	stopExternals()
	h.StopRemote()
}

func shareListener(ro relay.Options, logf func(string, ...any)) func(ctx context.Context, id, secret string) (net.Listener, error) {
	return func(ctx context.Context, id, secret string) (net.Listener, error) {
		o := ro
		o.Room = relay.ShareRoom(id)
		o.GuestKey = tunnelwire.GuestKey(secret)
		return relay.ListenContext(ctx, o, logf)
	}
}

func defaultStateDir() string {
	if d, err := os.UserConfigDir(); err == nil {
		return filepath.Join(d, "controller-hub")
	}
	return "controller-hub"
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
