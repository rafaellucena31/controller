package agent

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// shareBase devolve o endereço web do relay por onde este agent chega ao hub
// (wss://relay -> https://relay), ou "" numa ligação direta. É o endereço que
// esta máquina sabe que alcança: o hub pode estar no mesmo relay por outro
// nome, e é esse que ele põe nos links de coworking.
func (t Target) shareBase() string {
	if t.HubAddr != "" || !t.Relay.Enabled() {
		return ""
	}
	u, err := url.Parse(t.Relay.URL)
	if err != nil || u.Host == "" {
		return ""
	}
	switch u.Scheme {
	case "wss", "https":
		return "https://" + u.Host
	case "ws", "http":
		return "http://" + u.Host
	}
	return ""
}

// localShareURLs troca, numa resposta cowork.* do hub, o endereço de cada link
// por base, mantendo o caminho e o segredo do fragmento. Serve para um
// link (cowork.create, cowork.attach) e para a lista (cowork.list,
// cowork.watch). O que não for um link fica como veio.
func localShareURLs(base string, out []byte) []byte {
	if base == "" {
		return out
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(out, &obj) != nil || obj == nil {
		return out
	}
	changed := localShareURL(base, obj)
	var list []map[string]json.RawMessage
	if raw, ok := obj["shares"]; ok && json.Unmarshal(raw, &list) == nil {
		any := false
		for _, s := range list {
			if localShareURL(base, s) {
				any = true
			}
		}
		if any {
			if b, err := json.Marshal(list); err == nil {
				obj["shares"] = b
				changed = true
			}
		}
	}
	if !changed {
		return out
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return out
	}
	return b
}

var shareSecretRE = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// ShareRoot reconhece o link de coworking sem id. O segredo tem de vir
// literalmente no fragmento, sem escapes nem parâmetros.
func ShareRoot(u *url.URL) bool {
	return u.Hostname() != "" && u.User == nil && (u.Path == "" || u.Path == "/") &&
		u.RawPath == "" && !u.ForceQuery && u.RawQuery == "" &&
		u.RawFragment == "" && shareSecretRE.MatchString(u.Fragment)
}

// localShareURL troca o endereço do campo "url" de um link. Diz se mudou.
func localShareURL(base string, s map[string]json.RawMessage) bool {
	var link string
	if json.Unmarshal(s["url"], &link) != nil {
		return false
	}
	u, err := url.Parse(link)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	if !ShareRoot(u) && !strings.HasPrefix(u.Path, "/s/") {
		return false
	}
	local := base + u.RequestURI() + "#" + u.Fragment
	if local == link {
		return false
	}
	b, err := json.Marshal(local)
	if err != nil {
		return false
	}
	s["url"] = b
	return true
}
