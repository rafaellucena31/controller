package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindSecrets(t *testing.T) {
	pat := strings.Repeat("abcdefgh23", 5) + "xy" // 52 em base32 minúsculo
	cases := []struct {
		text string
		want []string // valores, por ordem
	}{
		{"token: ghp_" + strings.Repeat("A1b2", 9), []string{"ghp_" + strings.Repeat("A1b2", 9)}},
		{"chave sk-ant-api03-" + strings.Repeat("x", 30) + " no ficheiro", []string{"sk-ant-api03-" + strings.Repeat("x", 30)}},
		{"AWS AKIAABCDEFGHIJKLMNOP e mais", []string{"AKIAABCDEFGHIJKLMNOP"}},
		{"password: Xk9-2fq!w", []string{"Xk9-2fq!w"}},
		{"senha=Segredo2026.", []string{"Segredo2026"}},
		{"ligação https://admin:pa55word@db.local/x", []string{"pa55word"}},
		{"PAT do ADO: " + pat, []string{pat}},
		{"-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----", []string{"-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----"}},
		// Referências e palavras não são segredos.
		{"password: $env:HETZNER_PASS", nil},
		{"token: ADO_PAT_NEW (variável do utilizador)", nil},
		{"senha: guardada-no-cofre", nil},
		{"password: %RELAY_PASSWORD%", nil},
		{"token: C:\\git\\controller\\relay-token", nil},
		{"o token é passado pelo header", nil},
		{"commit 0123456789abcdef0123456789abcdef01234567", nil},
	}
	for _, c := range cases {
		got := FindSecrets(c.text)
		var vals []string
		for _, s := range got {
			if c.text[s.Start:s.End] != s.Value {
				t.Fatalf("%q: posição errada %+v", c.text, s)
			}
			vals = append(vals, s.Value)
		}
		if strings.Join(vals, "|") != strings.Join(c.want, "|") {
			t.Errorf("%q: %q, queria %q", c.text, vals, c.want)
		}
	}
}

// RedactSecret tira o segredo da nota, do histórico, do lixo, das propostas
// e dos resumos, e deixa o resto como estava.
func TestRedactSecret(t *testing.T) {
	s := open(t)
	const secret = `Xk9-2f"q!w` // com aspas: escapado no JSON
	const marker = "[segredo → variável de ambiente RELAY_PASS]"
	p := ProjectScope("p1")
	o := Origin{Author: "user"}
	a, err := s.Create(instA, p, Note{Name: "relay", Description: "acesso ao relay", Type: "reference", Body: "password: " + secret}, o)
	if err != nil {
		t.Fatal(err)
	}
	// Uma versão anterior com o segredo fica no histórico; uma nota apagada, no lixo.
	if _, err := s.Update(instA, p, Note{Name: "relay", Description: "acesso ao relay", Type: "reference", Body: "password: " + secret + "\nporta 443"}, a.Version, o); err != nil {
		t.Fatal(err)
	}
	old, _ := s.Create(instA, Scope{}, Note{Name: "antiga", Description: "x", Type: "project", Body: "usava " + secret}, o)
	if _, err := s.Delete(instA, Scope{}, "antiga", old.Version, o); err != nil {
		t.Fatal(err)
	}
	other, _ := s.Create(instA, Scope{}, Note{Name: "sem", Description: "nada", Type: "project", Body: "sem segredos"}, o)
	if _, err := s.Propose(instA, Proposal{Scope: p, Action: ActCreate, Note: Note{Name: "nova", Description: "y", Type: "project", Body: "a password é " + secret}, Quote: secret}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSessionState(instA, SessionState{Session: "s1", Project: "p1", Summary: "falou-se de " + secret}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.RedactSecret(instA, "curto", marker, o); err == nil {
		t.Fatal("segredo curto aceite")
	}
	res, err := s.RedactSecret(instA, secret, marker, Origin{Author: "assessment"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notes) != 1 || res.Notes[0] != "p1/relay" || res.Journal == 0 || res.Proposals != 1 || res.Sessions != 1 {
		t.Fatalf("resultado %+v", res)
	}
	n, _ := s.Read(instA, p, "relay")
	if strings.Contains(n.Body, secret) || !strings.Contains(n.Body, marker) || !strings.Contains(n.Body, "porta 443") {
		t.Fatalf("nota %q", n.Body)
	}
	if o2, _ := s.Read(instA, Scope{}, "sem"); o2.Version != other.Version {
		t.Fatal("nota sem o segredo mudou")
	}
	// Nenhum ficheiro da instância tem o segredo, nem escapado.
	esc := strings.ReplaceAll(secret, `"`, `\"`)
	filepath.Walk(s.root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			b, _ := os.ReadFile(path)
			if strings.Contains(string(b), secret) || strings.Contains(string(b), esc) {
				t.Errorf("o segredo ficou em %s", path)
			}
		}
		return nil
	})
	// O histórico e o lixo continuam legíveis, e a nota apagada recupera-se sem o segredo.
	hist, err := s.Journal(instA, Filter{Name: "relay"})
	if err != nil || len(hist) != 3 {
		t.Fatalf("histórico %d %v", len(hist), err)
	}
	trash, _ := s.Trash(instA)
	if len(trash) != 1 || !strings.Contains(trash[0].Prev.Body, marker) {
		t.Fatalf("lixo %+v", trash)
	}
	ps, _ := s.Proposals(instA, "pending")
	if len(ps) != 1 || !strings.Contains(ps[0].Note.Body, marker) || !strings.Contains(ps[0].Quote, marker) {
		t.Fatalf("proposta %+v", ps)
	}
	st, _, _ := s.SessionState(instA, "s1")
	if !strings.Contains(st.Summary, marker) {
		t.Fatalf("resumo %q", st.Summary)
	}
	if MaskSecret(secret) == secret || strings.Contains(MaskSecret("ghp_abcdefghijklmnop"), "efgh") {
		t.Fatal("máscara")
	}
}
