// controller-relay emparelha duas máquinas que só conseguem ligar para fora.
// Corre numa máquina com endereço público. Só copia bytes cifrados: não tem
// a password do controller nem consegue ler o que passa.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"app/internal/protocol"
	"app/internal/relay"
)

const minTokenLen = 24

func main() {
	listen := flag.String("listen", ":443", "endereço de escuta")
	tokenFile := flag.String("token-file", "", "ficheiro com o token exigido aos clientes (alternativa a "+relay.EnvToken+")")
	tlsMode := flag.String("tls", "selfsigned", "selfsigned: certificado próprio, os clientes usam --relay-pin; "+
		"acme: Let's Encrypt para --acme-host; files: --tls-cert e --tls-key; off: sem TLS (só atrás de um proxy)")
	acmeHost := flag.String("acme-host", "", "tls=acme: nomes DNS do relay, separados por vírgula, ex.: 203-0-113-10.sslip.io,*.exemplo.com "+
		"(*.exemplo.com: um certificado por subdomínio, para os que tiverem DNS)")
	acmeListen := flag.String("acme-listen", "", "tls=acme com --listen noutra porta: endereço onde o relay responde só ao desafio "+
		"do Let's Encrypt, ex.: :443 (o desafio chega sempre à porta 443). Nessa porta não serve mais nada")
	certFile := flag.String("tls-cert", "", "tls=files: certificado (PEM)")
	keyFile := flag.String("tls-key", "", "tls=files: chave privada (PEM)")
	names := flag.String("names", "", "tls=selfsigned: IPs e nomes a incluir no certificado, separados por vírgula")
	stateDir := flag.String("state-dir", defaultStateDir(), "pasta para certificados")
	maxConns := flag.Int("max-conns", 256, "ligações simultâneas máximas")
	memStore := flag.Bool("mem-store", false, "liga a memória externa dos conectores do COMPILOT: guarda os pacotes cifrados "+
		"que os hubs publicam, em <state-dir>/mem (o relay nunca vê o texto)")
	memTotal := flag.Int("mem-max-total-mb", 2048, "memória externa: espaço total, em MiB")
	memConnsMax := flag.Int("mem-max-connectors", 256, "memória externa: conectores vivos (os revogados não contam)")
	memConnMB := flag.Int("mem-max-connector-mb", 64, "memória externa: por conector, em MiB, para a geração em vigor "+
		"(os envios à espera de commit têm outro tanto)")
	proxies := flag.String("trusted-proxies", "", "IPs ou redes dos proxies à frente do relay, separados por vírgula: "+
		"só de uma ligação vinda deles se lê X-Forwarded-For (o limitador dos tokens errados)")
	legacyRooms := flag.Bool("legacy-rooms", false, "aceita ainda as salas pelo caminho antigo (/v1/room, com o token à vista "+
		"no cabeçalho), só durante a atualização dos clientes antigos; os novos usam sempre o túnel cifrado. "+
		"Depois de atualizar todos: tirar esta opção e trocar o token")
	version := flag.Bool("version", false, "mostra a versão e sai")
	flag.Parse()

	if *version {
		fmt.Println("controller-relay", protocol.Version)
		return
	}
	logger := log.New(os.Stderr, "", log.LstdFlags)
	token, err := relay.LoadToken(*tokenFile)
	if err != nil {
		logger.Fatal(err)
	}
	if len(token) < minTokenLen {
		logger.Fatalf("o token tem de ter pelo menos %d caracteres (use --token-file ou %s)", minTokenLen, relay.EnvToken)
	}
	if relay.WeakToken(token) {
		logger.Printf("AVISO: o token parece fraco (menos de 32 caracteres, ou pouco variado); a chave do túnel sai dele: " +
			"use um token aleatório de 32 bytes")
	}

	var trusted []string
	for _, p := range strings.Split(*proxies, ",") {
		if p = strings.TrimSpace(p); p != "" {
			trusted = append(trusted, p)
		}
	}
	if err := relay.CheckProxies(trusted); err != nil {
		logger.Fatal(err)
	}
	if *tlsMode == "off" && len(trusted) == 0 {
		logger.Printf("AVISO: tls=off sem --trusted-proxies: o limitador vê o IP do proxy, " +
			"e um cliente com tokens errados bloqueia todos os que passam por ele")
	}
	var mem *relay.MemStore
	if *memStore {
		if *memTotal <= 0 || *memConnsMax <= 0 || *memConnMB <= 0 {
			logger.Fatal("os limites da memória externa têm de ser positivos")
		}
		dir := filepath.Join(*stateDir, "mem")
		mem, err = relay.OpenMem(relay.MemConfig{
			Dir:             dir,
			MaxTotal:        int64(*memTotal) << 20,
			MaxConns:        *memConnsMax,
			MaxConnBytes:    int64(*memConnMB) << 20,
			MaxPendingBytes: int64(*memConnMB) << 20,
			TrustedProxies:  trusted,
			Log:             logger,
		})
		if err != nil {
			logger.Fatalf("memória externa: %v", err)
		}
		st := mem.Stats()
		logger.Printf("memória externa ligada em %s: %d conectores vivos, %d revogados, %.1f MiB",
			dir, st.Live, st.Revoked, float64(st.Bytes)/(1<<20))
		if st.Broken > 0 {
			logger.Printf("AVISO: memória externa: %d conectores com o estado ilegível, fora de serviço (ver acima)", st.Broken)
		}
	}
	hub := relay.NewHub(relay.HubConfig{Token: token, MaxConns: *maxConns, Log: logger, Mem: mem,
		LegacyRooms: *legacyRooms, TrustedProxies: trusted})
	if *legacyRooms {
		logger.Printf("AVISO: salas pelo caminho antigo aceites (--legacy-rooms): o token vai à vista nesses clientes; " +
			"tirar a opção e trocar o token depois de atualizar todos")
	}
	srv := relay.HTTPServer(hub)
	srv.Addr = *listen
	srv.ErrorLog = log.New(filterTLSNoise{logger}, "", 0)

	if *acmeListen != "" && *tlsMode != "acme" {
		logger.Fatal("--acme-listen só se usa com --tls acme")
	}
	var acmeOnly *tls.Config // com --acme-listen: a porta que só responde ao desafio
	switch *tlsMode {
	case "off":
		logger.Printf("AVISO: sem TLS; use só atrás de um proxy que termine o TLS")
	case "files":
		if *certFile == "" || *keyFile == "" {
			logger.Fatal("tls=files precisa de --tls-cert e --tls-key")
		}
		// Lê do disco a cada handshake novo para apanhar renovações sem reiniciar.
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: reloadingCert(*certFile, *keyFile)}
		if _, err := srv.TLSConfig.GetCertificate(nil); err != nil {
			logger.Fatalf("certificado: %v", err)
		}
	case "acme":
		policy, err := acmePolicy(*acmeHost, net.DefaultResolver.LookupHost)
		if err != nil {
			logger.Fatal(err)
		}
		m := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: policy,
			Cache:      autocert.DirCache(filepath.Join(*stateDir, "acme")),
		}
		logger.Printf("acme: nomes autorizados: %s", *acmeHost)
		// O desafio TLS-ALPN-01 chega sempre à porta 443: ou o relay escuta
		// lá, ou responde-lhe lá à parte (--acme-listen).
		srv.TLSConfig = m.TLSConfig()
		srv.TLSConfig.MinVersion = tls.VersionTLS12
		if *acmeListen != "" {
			acmeOnly = acmeOnlyConfig(m.GetCertificate)
		} else if _, port, _ := net.SplitHostPort(*listen); port != "443" && port != "https" {
			logger.Printf("AVISO: tls=acme a escutar em %s: o Let's Encrypt só valida pela porta 443. "+
				"Sem a 443 a chegar a este relay (um reencaminhamento ou --acme-listen :443), o certificado não se renova", *listen)
		}
	case "selfsigned":
		cert, pin, err := selfSigned(*stateDir, *names)
		if err != nil {
			logger.Fatalf("certificado autoassinado: %v", err)
		}
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
		logger.Printf("certificado autoassinado; nos clientes use --relay-pin %s", pin)
	default:
		logger.Fatalf("--tls inválido: %q", *tlsMode)
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		logger.Fatalf("não foi possível escutar em %s: %v", *listen, err)
	}
	logger.Printf("controller-relay %s a escutar em %s (tls=%s)", protocol.Version, ln.Addr(), *tlsMode)
	var aln net.Listener // com --acme-listen: fecha-se ao encerrar
	if acmeOnly != nil {
		aln, err = net.Listen("tcp", *acmeListen)
		if err != nil {
			logger.Fatalf("não foi possível escutar em %s (--acme-listen): %v", *acmeListen, err)
		}
		logger.Printf("acme: %s responde só ao desafio do Let's Encrypt", aln.Addr())
		go serveACMEOnly(aln, acmeOnly)
	}
	if !relay.HasCoworkPage() {
		logger.Printf("AVISO: compilado sem a página dos links de coworking: eles não abrem (ver app/cowork.mjs)")
	}

	done := make(chan error, 1)
	go func() {
		if srv.TLSConfig != nil {
			done <- srv.ServeTLS(ln, "", "")
		} else {
			done <- srv.Serve(ln)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sig:
		logger.Printf("a encerrar")
		if aln != nil {
			aln.Close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		srv.Shutdown(ctx)
		cancel()
		if mem != nil {
			mem.Close()
		}
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Fatal(err)
		}
	}
}

// acmeOnlyConfig é o TLS da porta de --acme-listen: só completa o handshake
// do desafio TLS-ALPN-01 (o Let's Encrypt pede o protocolo "acme-tls/1").
// Qualquer outro cliente é recusado antes de haver certificado: a porta não
// serve o relay nem faz pedir certificados para nomes que alguém invente.
func acmeOnlyConfig(get func(*tls.ClientHelloInfo) (*tls.Certificate, error)) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{acme.ALPNProto},
		GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			// Exatamente como o autocert reconhece o desafio: só esse protocolo.
			// Com outro à mistura, ele trataria o pedido como um certificado normal.
			if len(h.SupportedProtos) != 1 || h.SupportedProtos[0] != acme.ALPNProto {
				return nil, errors.New("esta porta só responde ao desafio do Let's Encrypt")
			}
			return get(h)
		},
	}
}

// serveACMEOnly aceita ligações em ln só para o handshake do desafio: não
// lê nem escreve mais nada, e fecha. Poucas de cada vez e com prazo curto.
func serveACMEOnly(ln net.Listener, cfg *tls.Config) {
	slots := make(chan struct{}, 32)
	for {
		c, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			c.Close()
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer c.Close()
			c.SetDeadline(time.Now().Add(15 * time.Second))
			tls.Server(c, cfg).Handshake()
		}()
	}
}

// maxWildcardNames limita os subdomínios que um padrão "*.dominio" aceita
// enquanto o relay corre, para não gastar os limites do Let's Encrypt.
const maxWildcardNames = 100

// acmePolicy lê --acme-host: nomes exatos e padrões "*.dominio", separados por
// vírgula. O Let's Encrypt só emite certificados wildcard por DNS, que o relay
// não usa; por isso um padrão aceita cada subdomínio direto do domínio e o
// relay pede um certificado para cada um. Só aceita os que têm DNS: sem isso,
// qualquer pessoa gastava os limites do Let's Encrypt com nomes inventados.
func acmePolicy(spec string, lookup func(context.Context, string) ([]string, error)) (autocert.HostPolicy, error) {
	exact := map[string]bool{}
	var suffixes []string
	for _, h := range strings.Split(spec, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		rest, wild := strings.CutPrefix(h, "*.")
		switch {
		case h == "":
		case strings.Contains(rest, "*") || (wild && !strings.Contains(strings.Trim(rest, "."), ".")):
			return nil, fmt.Errorf("--acme-host inválido: %q (use um nome ou *.dominio.tld)", h)
		case wild:
			suffixes = append(suffixes, "."+rest)
		default:
			exact[h] = true
		}
	}
	if len(exact) == 0 && len(suffixes) == 0 {
		return nil, errors.New("tls=acme precisa de --acme-host")
	}
	var mu sync.Mutex
	seen := map[string]bool{} // subdomínios já aceites: o DNS só é consultado uma vez
	return func(ctx context.Context, name string) error {
		name = strings.ToLower(strings.TrimSuffix(name, "."))
		if exact[name] {
			return nil
		}
		for _, s := range suffixes {
			label, ok := strings.CutSuffix(name, s)
			if !ok || label == "" || strings.Contains(label, ".") {
				continue
			}
			mu.Lock()
			known, full := seen[name], len(seen) >= maxWildcardNames
			mu.Unlock()
			if known {
				return nil
			}
			if full {
				return fmt.Errorf("acme: %q recusado: limite de %d subdomínios atingido", name, maxWildcardNames)
			}
			lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := lookup(lctx, name)
			cancel()
			if err != nil {
				return fmt.Errorf("acme: %q recusado: sem DNS", name)
			}
			mu.Lock()
			seen[name] = true
			mu.Unlock()
			return nil
		}
		return fmt.Errorf("acme: nome não autorizado: %q", name)
	}, nil
}

func defaultStateDir() string {
	if d := os.Getenv("STATE_DIRECTORY"); d != "" { // definido pelo systemd
		return d
	}
	if d, err := os.UserConfigDir(); err == nil {
		return filepath.Join(d, "controller-relay")
	}
	return "."
}

// selfSigned devolve o certificado guardado em dir, ou cria um novo. O pin é o
// SHA-256 do certificado, que os clientes fixam com --relay-pin.
func selfSigned(dir, names string) (tls.Certificate, string, error) {
	certPath, keyPath := filepath.Join(dir, "relay-cert.pem"), filepath.Join(dir, "relay-key.pem")
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return cert, "", err
		}
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return cert, "", err
		}
		serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
		tmpl := &x509.Certificate{
			SerialNumber: serial,
			Subject:      pkix.Name{CommonName: "controller-relay"},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().AddDate(10, 0, 0),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		for _, n := range strings.Split(names, ",") {
			if n = strings.TrimSpace(n); n == "" {
				continue
			}
			if ip := net.ParseIP(n); ip != nil {
				tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
			} else {
				tmpl.DNSNames = append(tmpl.DNSNames, n)
			}
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			return cert, "", err
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return cert, "", err
		}
		if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
			return cert, "", err
		}
		if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
			return cert, "", err
		}
		if cert, err = tls.LoadX509KeyPair(certPath, keyPath); err != nil {
			return cert, "", err
		}
	}
	sum := sha256.Sum256(cert.Certificate[0])
	return cert, hex.EncodeToString(sum[:]), nil
}

// reloadingCert relê o certificado quando o ficheiro muda (renovações).
func reloadingCert(certFile, keyFile string) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	var cached *tls.Certificate
	var mod time.Time
	var mu sync.Mutex
	return func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		mu.Lock()
		defer mu.Unlock()
		st, err := os.Stat(certFile)
		if err == nil && cached != nil && st.ModTime().Equal(mod) {
			return cached, nil
		}
		c, err2 := tls.LoadX509KeyPair(certFile, keyFile)
		if err2 != nil {
			if cached != nil {
				return cached, nil // mantém o anterior se o novo estiver a meio de ser escrito
			}
			return nil, err2
		}
		if err == nil {
			mod = st.ModTime()
		}
		cached = &c
		return cached, nil
	}
}

// filterTLSNoise cala os erros de handshake TLS de scanners da internet.
type filterTLSNoise struct{ l *log.Logger }

func (f filterTLSNoise) Write(p []byte) (int, error) {
	if !strings.Contains(string(p), "TLS handshake error") {
		f.l.Print(strings.TrimRight(string(p), "\n"))
	}
	return len(p), nil
}
