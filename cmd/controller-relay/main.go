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

	"golang.org/x/crypto/acme/autocert"

	"github.com/rafaellucena31/controller/internal/protocol"
	"github.com/rafaellucena31/controller/internal/relay"
)

const minTokenLen = 24

func main() {
	listen := flag.String("listen", ":443", "endereço de escuta")
	tokenFile := flag.String("token-file", "", "ficheiro com o token exigido aos clientes (alternativa a "+relay.EnvToken+")")
	tlsMode := flag.String("tls", "selfsigned", "selfsigned: certificado próprio, os clientes usam --relay-pin; "+
		"acme: Let's Encrypt para --acme-host; files: --tls-cert e --tls-key; off: sem TLS (só atrás de um proxy)")
	acmeHost := flag.String("acme-host", "", "tls=acme: nomes DNS do relay, separados por vírgula, ex.: 203-0-113-10.sslip.io,*.exemplo.com "+
		"(*.exemplo.com: um certificado por subdomínio, para os que tiverem DNS)")
	certFile := flag.String("tls-cert", "", "tls=files: certificado (PEM)")
	keyFile := flag.String("tls-key", "", "tls=files: chave privada (PEM)")
	names := flag.String("names", "", "tls=selfsigned: IPs e nomes a incluir no certificado, separados por vírgula")
	stateDir := flag.String("state-dir", defaultStateDir(), "pasta para certificados")
	maxConns := flag.Int("max-conns", 256, "ligações simultâneas máximas")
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

	hub := relay.NewHub(relay.HubConfig{Token: token, MaxConns: *maxConns, Log: logger})
	srv := &http.Server{
		Addr:              *listen,
		Handler:           hub,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          log.New(filterTLSNoise{logger}, "", 0),
	}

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
		srv.TLSConfig = m.TLSConfig() // desafio TLS-ALPN-01: a escuta tem de ser na porta 443
		srv.TLSConfig.MinVersion = tls.VersionTLS12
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
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		srv.Shutdown(ctx)
		cancel()
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Fatal(err)
		}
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
