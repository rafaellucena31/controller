// controller-server aceita ligações cifradas e executa os comandos recebidos.
// No Windows fica no system tray; no Linux/WSL corre em primeiro plano ou com --daemon.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"app/internal/config"
	"app/internal/desk"
	"app/internal/protocol"
	"app/internal/relay"
	"app/internal/runner"
	"app/internal/screen"
	"app/internal/sealed"
	"app/internal/secure"
	"app/internal/server"
)

func main() {
	// O ajudante do ecrã (ver internal/desk): só fala pelos pipes, não lê
	// configuração nenhuma, e não pode trocar o stdout pela consola.
	if len(os.Args) == 2 && os.Args[1] == desk.HelperFlag {
		desk.RunHelper(os.Stdin, os.Stdout, (&screen.Host{}).Call)
		return
	}
	if len(os.Args) == 2 && os.Args[1] == desk.LoginFlag {
		desk.RunHelper(os.Stdin, os.Stdout, (&screen.Host{Env: screen.LoginEnv}).Call)
		return
	}
	platformInit()

	port := flag.Int("port", 0, "porta TCP a escutar (obrigatório)")
	bind := flag.String("bind", "0.0.0.0", "endereço de escuta; 127.0.0.1 restringe a esta máquina")
	allow := flag.String("allow", "", "IPs/CIDRs autorizados, separados por vírgula (ex.: 192.168.1.0/24)")
	pwFile := flag.String("password-file", "", "ficheiro com a password (alternativa a "+config.EnvPassword+")")
	maxConns := flag.Int("max-conns", 16, "ligações simultâneas máximas")
	timeout := flag.Duration("timeout", 60*time.Second, "timeout padrão de cada comando")
	maxTimeout := flag.Duration("max-timeout", time.Hour, "timeout máximo que um cliente pode pedir")
	maxOutput := flag.Int("max-output", 10<<20, "bytes máximos de stdout e de stderr por comando")
	maxFile := flag.Int("max-file", 40<<20, "bytes máximos numa transferência de ficheiro (--get/--put)")
	shell := flag.String("shell", runner.DefaultShell(), "shell padrão: "+strings.Join(runner.Known(), ", "))
	idle := flag.Duration("idle-timeout", 10*time.Minute, "fecha sessões sem pedidos durante este tempo")
	logPath := flag.String("log", defaultLogPath(), "ficheiro de log; \"-\" escreve no stderr")
	daemon := flag.Bool("daemon", false, "Linux/WSL: arranca em background e devolve o terminal")
	noTray := flag.Bool("no-tray", false, "Windows: corre sem ícone no tray (para correr como SYSTEM ou serviço)")
	allowUpdate := flag.Bool("allow-update", true, "aceita atualizações do executável enviadas por um cliente")
	updateTask := flag.String("update-task", "controller-update", "nome da tarefa agendada que aplica a atualização")
	applyUpdate := flag.Bool("apply-update", false, "modo interno: aplica um executável novo já preparado e reinicia o serviço")
	applyTarget := flag.String("apply-target", "", "apply-update: caminho do executável a substituir")
	applyServerTask := flag.String("apply-server-task", "controller-server", "apply-update: nome da tarefa do servidor a reiniciar")
	relayURL := flag.String("relay", os.Getenv(relay.EnvURL), "também aceita ligações por este relay, ex.: wss://203.0.113.10 (ou "+relay.EnvURL+")")
	relayRoom := flag.String("relay-room", envOr(relay.EnvRoom, "admin"), "sala no relay (ou "+relay.EnvRoom+")")
	relayTokenFile := flag.String("relay-token-file", "", "ficheiro com o token do relay (alternativa a "+relay.EnvToken+")")
	relayPin := flag.String("relay-pin", os.Getenv(relay.EnvPin), "SHA-256 do certificado do relay, para certificados autoassinados (ou "+relay.EnvPin+")")
	relayConfig := flag.String("relay-config", "", "em vez de --relay: ficheiro JSON com url, room e token do relay. É vigiado: "+
		"sem ficheiro o relay fica à espera, e uma alteração muda de relay sem reiniciar")
	screenOn := flag.Bool("screen", false, "Windows: deixa ver e controlar o ecrã desta máquina na app móvel, através do hub, mesmo com o COMPILOT fechado. Precisa de --screen-instance e --screen-password-file")
	screenInstance := flag.String("screen-instance", "", "com --screen: código da instância (o do COMPILOT); só os dispositivos dela veem o ecrã")
	screenPwFile := flag.String("screen-password-file", "", "com --screen: ficheiro com a password do link do hub (não é a do servidor)")
	screenRoom := flag.String("screen-room", "compilot", "com --screen: sala do hub no relay (o relay é o de --relay ou --relay-config)")
	screenHub := flag.String("screen-hub", "", "com --screen: o hub em host:porta, para a ligação direta (a rede local); sem alcance, vai pelo relay, se houver")
	screenLogin := flag.Bool("screen-login", false, "com --screen, a correr como SYSTEM: também o ecrã bloqueado e o de início de sessão, para entrar no Windows à distância (depois de um reinício, por exemplo)")
	version := flag.Bool("version", false, "mostra a versão e sai")
	sealedCheck := flag.Bool("sealed-check", false, "modo interno: confirma que este executável é selado e que a configuração dele serve nesta máquina, sem arrancar o servidor (saída 0: serve; 3: não é selado; 4: a shell não existe aqui; 5: não abre; 6: é de outra máquina)")
	flag.Parse()

	if *version {
		v := protocol.Version
		if sealed.Present() {
			v += " (selado)"
		}
		fmt.Println("controller-server", v)
		return
	}

	// Um executável selado traz os parâmetros, a password e o token dentro
	// dele (ver internal/sealed): não aceita nada de fora.
	die := fatal
	if *sealedCheck {
		// Sem caixa de diálogo: quem chama só lê o código de saída.
		die = func(msg string) { exit(sealedInvalid, msg) }
	}
	var seal *sealed.Config
	if sealed.Present() {
		var given []string
		flag.Visit(func(f *flag.Flag) { given = append(given, f.Name) })
		if err := sealedArgs(given, flag.NArg()); err != nil {
			die(err.Error())
		}
		c, err := sealed.Open()
		if err != nil {
			die(err.Error())
		}
		if host, _ := os.Hostname(); !sameHost(host, c.Host) {
			// Com a password e a sala de outra máquina, ficavam duas no mesmo lugar.
			if *sealedCheck {
				exit(sealedOther, "este executável selado é de outra máquina")
			}
			fatal("este executável selado é de outra máquina")
		}
		if err := applySealed(c, flag.Set); err != nil {
			die(err.Error())
		}
		for _, k := range []string{config.EnvPassword, config.EnvPasswordFD, relay.EnvToken} {
			os.Unsetenv(k)
		}
		seal = &c
	} else if *sealedCheck {
		exit(sealedAbsent, sealed.ErrAbsent.Error())
	}

	if *applyUpdate {
		// Selado, o executável novo sabe a porta em que o servidor tem de subir.
		applyPort := 3000
		if seal != nil {
			applyPort = *port
		}
		runApplyUpdate(*applyTarget, *applyServerTask, applyPort)
		return
	}
	if *port <= 0 || *port > 65535 {
		die("indique a porta com --port (1-65535)")
	}

	var password string
	var err error
	if seal != nil {
		password = seal.Password
	} else if password, err = config.LoadPassword(*pwFile, func(w string) { fmt.Fprintln(os.Stderr, "aviso:", w) }); err != nil {
		die(err.Error())
	}
	if len([]rune(password)) < config.MinPasswordLen {
		die(fmt.Sprintf("a password tem de ter pelo menos %d caracteres", config.MinPasswordLen))
	}
	nets, err := server.ParseAllow(*allow)
	if err != nil {
		die(err.Error())
	}
	if err := runner.Check(*shell); err != nil {
		if *sealedCheck {
			exit(sealedNoShell, err.Error())
		}
		fatal(err.Error())
	}

	if *daemon {
		if err := daemonize(password, *logPath); err != nil {
			fatal(err.Error())
		}
		return
	}

	// Depois do --daemon: o processo filho ainda precisa de herdar o token do ambiente.
	var relayOpts relay.Options
	if *relayConfig != "" && *relayURL != "" {
		fatal("use --relay ou --relay-config, não os dois")
	}
	// No ficheiro, a sala por omissão é o nome da máquina: cada servidor
	// precisa da sua, e "admin" é a do modo administração do COMPILOT.
	fileRoom := hostRoom()
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "relay-room" {
			fileRoom = *relayRoom
		}
	})
	if *relayURL != "" {
		var token string
		if seal != nil {
			token = seal.RelayToken
		} else if token, err = relay.LoadToken(*relayTokenFile); err != nil {
			die(err.Error())
		}
		relayOpts = relay.Options{URL: *relayURL, Room: *relayRoom, Token: token, Pin: *relayPin}
		if err := relayOpts.Validate(); err != nil {
			die(err.Error())
		}
	} else {
		os.Unsetenv(relay.EnvToken)
	}
	if *sealedCheck {
		return
	}

	logger, logFile, err := openLog(*logPath)
	if err != nil {
		fatal(err.Error())
	}
	var screenPw string
	var red *redactor
	if seal != nil {
		// Os valores selados também não vão em texto para o log.
		red = &redactor{w: logger.Writer(), secrets: seal.Secrets()}
		logger.SetOutput(red)
		screenPw = seal.ScreenPassword
	}

	cfg := server.Config{
		Addr:           net.JoinHostPort(*bind, strconv.Itoa(*port)),
		PSK:            secure.DeriveKey(password),
		Allow:          nets,
		MaxConns:       *maxConns,
		DefaultShell:   *shell,
		AllowUpdate:    *allowUpdate,
		Sealed:         seal != nil,
		UpdateTask:     *updateTask,
		DefaultTimeout: *timeout,
		MaxTimeout:     *maxTimeout,
		MaxOutput:      *maxOutput,
		MaxFile:        *maxFile,
		IdleTimeout:    *idle,
		Log:            logger,
	}
	password = ""

	srv := server.New(cfg)
	if err := srv.Listen(); err != nil {
		fatal(fmt.Sprintf("não foi possível escutar em %s: %v", cfg.Addr, err))
	}
	if seal != nil {
		// O executável é o segredo: uma instalação anterior, não selada, pode
		// ter dado leitura dele aos utilizadores (para o ajudante do ecrã).
		if err := desk.DenyUsers(); err != nil {
			logger.Printf("AVISO: não consegui fechar o executável aos utilizadores da máquina: %v", err)
		}
		logger.Printf("controller-server %s a escutar (pid %d); executável selado: os parâmetros não vão para o log", protocol.Version, os.Getpid())
	} else {
		logger.Printf("controller-server %s a escutar em %s (pid %d)", protocol.Version, srv.Addr(), os.Getpid())
		logger.Printf("shell padrão: %s; disponíveis por pedido: %s", *shell, strings.Join(runner.Shells(), ", "))
	}
	if ip := net.ParseIP(*bind); ip == nil || !ip.IsLoopback() {
		if len(nets) == 0 {
			logger.Printf("AVISO: exposto à rede sem --allow; qualquer máquina que alcance a porta pode tentar autenticar-se")
		} else if seal == nil {
			logger.Printf("IPs autorizados: %s", *allow)
		}
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve() }()
	var relayNow func() relay.Options
	if seal != nil && seal.RelayKey != "" {
		// Selado: vale o relay do executável, até o COMPILOT desta máquina
		// entregar outro, cifrado para este executável.
		ov := newRelayOverride(*seal, relayOpts, sealedDir(), red, logger.Printf)
		if err := ov.publish(); err != nil {
			logger.Printf("AVISO: não consegui preparar %s (%v): o COMPILOT não vai poder mudar o relay deste servidor", ov.pubPath(), err)
		}
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		active := func(relay.Options) {
			logger.Printf("relay ativo (ligações de saída; a password continua a ser exigida)")
		}
		go relay.FollowWith(ctx, ov.boxPath(), relay.FollowEvery, ov.parse, active, logger.Printf, func(ln net.Listener) { srv.ServeRelay(ln) })
		relayNow = ov.now
	} else if relayOpts.Enabled() {
		rl, err := relay.NewListener(relayOpts, logger.Printf)
		if err != nil {
			fatal(err.Error())
		}
		if seal != nil {
			logger.Printf("relay ativo (ligações de saída; a password continua a ser exigida)")
		} else {
			logger.Printf("relay ativo: %s, sala %q (ligações de saída; a password continua a ser exigida)", relayOpts.URL, relayOpts.Room)
		}
		go srv.ServeRelay(rl)
	}
	if *relayConfig != "" {
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		logger.Printf("configuração do relay em %s (a password continua a ser exigida)", *relayConfig)
		go relay.Follow(ctx, *relayConfig, fileRoom, relay.FollowEvery, logger.Printf, func(ln net.Listener) { srv.ServeRelay(ln) })
	}
	if *screenLogin && !*screenOn {
		logger.Printf("AVISO: --screen-login não faz nada sem --screen")
	}
	if *screenOn {
		stop, err := startScreen(screenOptions{
			instance: *screenInstance, pwFile: *screenPwFile, password: screenPw, room: *screenRoom, hub: *screenHub, login: *screenLogin,
			relay: relayOpts, relayFile: *relayConfig, relayNow: relayNow, private: seal != nil,
		}, logger)
		if err != nil {
			// O ecrã é um extra: sem ele o servidor continua a servir.
			logger.Printf("AVISO: ecrã desligado: %v", err)
		} else {
			defer stop()
		}
	}
	if *noTray {
		logger.Printf("modo sem tray: a correr até receber um sinal de paragem")
		runHeadless(serveErr)
	} else {
		runUI(srv, logFile, serveErr)
	}

	logger.Printf("a encerrar")
	srv.Close()
}

// hostRoom devolve o nome da máquina em minúsculas, só com os caracteres que
// uma sala do relay aceita.
func hostRoom() string {
	h, _ := os.Hostname()
	h = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '-'
	}, strings.ToLower(h))
	if h == "" {
		return "servidor"
	}
	if len(h) > 64 {
		h = h[:64]
	}
	return h
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// openLog abre o ficheiro de log, rodando-o quando passa de 10 MB.
// Devolve também o caminho, vazio quando o log vai para o stderr.
func openLog(path string) (*log.Logger, string, error) {
	if path == "" || path == "-" {
		return log.New(os.Stderr, "", log.LstdFlags), "", nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, "", err
	}
	if st, err := os.Stat(abs); err == nil && st.Size() > 10<<20 {
		os.Rename(abs, abs+".1")
	}
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("abrir log: %w", err)
	}
	return log.New(f, "", log.LstdFlags), abs, nil
}
