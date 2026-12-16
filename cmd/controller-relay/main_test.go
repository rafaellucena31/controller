package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestAcmePolicy(t *testing.T) {
	lookups := 0
	lookup := func(_ context.Context, name string) ([]string, error) {
		lookups++
		if name == "feed.exemplo.com" || name == "api.exemplo.com" {
			return []string{"203.0.113.10"}, nil
		}
		return nil, errors.New("no such host")
	}
	p, err := acmePolicy(" 203-0-113-10.sslip.io, *.Exemplo.com ", lookup)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, name := range []string{"203-0-113-10.sslip.io", "feed.exemplo.com", "FEED.exemplo.com.", "api.exemplo.com"} {
		if err := p(ctx, name); err != nil {
			t.Errorf("%s: recusado: %v", name, err)
		}
	}
	// Sem DNS, o domínio em si, dois níveis, e nomes de outros domínios.
	for _, name := range []string{"inventado.exemplo.com", "exemplo.com", "a.feed.exemplo.com", "feed.exemplo.com.evil.org", "xexemplo.com", "outro.sslip.io"} {
		if err := p(ctx, name); err == nil {
			t.Errorf("%s: aceite", name)
		}
	}
	// O nome exato não consulta o DNS; cada subdomínio aceite consulta uma vez.
	lookups = 0
	p(ctx, "203-0-113-10.sslip.io")
	p(ctx, "feed.exemplo.com")
	p(ctx, "api.exemplo.com")
	if lookups != 0 {
		t.Errorf("consultas de DNS repetidas: %d", lookups)
	}
}

func TestAcmePolicyLimit(t *testing.T) {
	p, err := acmePolicy("*.exemplo.com", func(context.Context, string) ([]string, error) { return []string{"203.0.113.10"}, nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < maxWildcardNames; i++ {
		if err := p(ctx, fmt.Sprintf("n%d.exemplo.com", i)); err != nil {
			t.Fatalf("nome %d recusado: %v", i, err)
		}
	}
	if err := p(ctx, "mais-um.exemplo.com"); err == nil {
		t.Error("aceitou acima do limite")
	}
	if err := p(ctx, "n0.exemplo.com"); err != nil {
		t.Errorf("nome já aceite recusado: %v", err)
	}
}

func TestAcmePolicyInvalid(t *testing.T) {
	for _, spec := range []string{"", " , ", "*", "*.com", "*.", "feed.*.com", "*.*.exemplo.com", "*.exemplo.com.*"} {
		if _, err := acmePolicy(spec, nil); err == nil {
			t.Errorf("%q: aceite", spec)
		}
	}
}
